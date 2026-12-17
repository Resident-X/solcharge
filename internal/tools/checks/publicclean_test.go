package main

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The bad values are built from parts so this file is itself clean.
var (
	siteAddr = strings.Join([]string{"10", "1", "2", "3"}, ".")
	lanAddr  = strings.Join([]string{"192", "168", "0", "8"}, ".")
	mac      = strings.Join([]string{"b8", "27", "eb", "12", "34", "56"}, ":")
)

func has(f []Leak, sub string) bool {
	for _, x := range f {
		if strings.Contains(x.What, sub) {
			return true
		}
	}
	return false
}

// moduleRoot is the repository root, found from the test's own directory.
func moduleRoot(t *testing.T) string {
	t.Helper()
	d, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	for ; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
		if d == filepath.Dir(d) {
			t.Fatal("no go.mod above the test")
		}
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: every tracked file is free of recorded site
// data, addresses outside loopback and the documentation ranges, hardware
// addresses and hosts outside the reserved names.
func TestRepositoryHoldsNoRecordedSiteData(t *testing.T) {
	found, err := ScanRepository(moduleRoot(t), nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: where the owner's private list is supplied the
// whole repository is also free of every name on it; otherwise that part is
// reported skipped, with its reason.
func TestRepositoryHoldsNoPrivateNames(t *testing.T) {
	names, skipped := Private(os.Getenv)
	if skipped != "" {
		t.Skipf("private-name check skipped: %s", skipped)
	}
	found, err := ScanRepository(moduleRoot(t), names)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range found {
		t.Error(f)
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: addresses, hardware addresses and hosts outside
// the allowed ones are found, each by what it is.
func TestScanTextFindsAddressesHardwareAddressesAndHosts(t *testing.T) {
	text := strings.Join([]string{
		"charger at " + siteAddr + ":8887",
		"lan " + lanAddr,
		"nic " + mac,
		"nic " + strings.ToUpper(strings.ReplaceAll(mac, ":", "-")),
		"url tcp://" + "pi-garage" + ".lan:1883",
		"url https://user:pw@" + "evbox" + ".home.arpa/x",
		`host: "` + "solar-gw" + `.lan"`,
		`"hostname": "` + "heatpump" + `.internal"`,
		"addr tcp://" + siteAddr + ":1883",
	}, "\n")
	f := ScanText("f.txt", text)
	for _, w := range []string{"address " + siteAddr, "address " + lanAddr, "hardware address " + mac, "pi-garage.lan", "evbox.home.arpa", "solar-gw.lan", "heatpump.internal"} {
		if !has(f, w) {
			t.Errorf("not found: %q in %v", w, f)
		}
	}
	if !has(f, "hardware address "+strings.ToUpper(strings.ReplaceAll(mac, ":", "-"))) {
		t.Errorf("dash-separated hardware address not found: %v", f)
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: an IPv6 literal outside loopback and the
// documentation prefix, and a host in a snake_case or kebab-case key, are found;
// the allowed forms stay clean.
func TestScanTextFindsIPv6AndPrefixedHostKeys(t *testing.T) {
	// Built from parts so this file holds no literal the scan would flag.
	v6a := strings.Join([]string{"fe80", "", "1234", "5678", "9abc", "def0"}, ":")
	v6b := strings.Join([]string{"2a01", "4f8", "", "1"}, ":")
	hA, hB, hC := "foo", "bar", "baz"
	for _, c := range []struct{ text, want string }{
		{"link " + v6a + " here", "address " + v6a},
		{"site " + v6b + " here", "address " + v6b},
		{"url http://[" + v6b + "]:80/x", "address " + v6b},
		{"MQTT_HOST=" + hA + ".lan", "host " + hA + ".lan"},
		{"mqtt_host: " + hB + ".lan", "host " + hB + ".lan"},
		{"broker-host: " + hC + ".lan", "host " + hC + ".lan"},
	} {
		if f := ScanText("t.txt", c.text); !has(f, c.want) {
			t.Errorf("%q: not found %q in %v", c.text, c.want, f)
		}
	}
	for _, ok := range []string{"::1", "[::1]:8887", "2001:db8::1", "2001:db8:1:2::3", "std::vector and a::b_c", "12:34:56", "mqtt_host: broker.example.com", "broker-host: localhost"} {
		if f := ScanText("t.txt", ok); len(f) != 0 {
			t.Errorf("%q flagged: %v", ok, f)
		}
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: loopback, the documentation ranges and the reserved
// names are clean, and so are version strings, placeholders and prose.
func TestScanTextAllowsLoopbackDocumentationAndReservedNames(t *testing.T) {
	text := strings.Join([]string{
		"127.0.0.1:1883 ::1 [::1]:8887",
		"192.0.2.8 198.51.100.7 203.0.113.250",
		"tcp://localhost:1883 ssl://broker.example.com:8883 http://charger.test/x http://x.invalid",
		`host: "charger.example.org"`,
		"https://github.com/Resident-X/solcharge",
		"version 1.26.1 and 1.2.3.4.5 and 10.0.0",
		"write it as tcp://host:port, or the broker host and port",
		"mac-like 12:34:56 and 00:11:22:33:44",
		"host: the",
	}, "\n")
	// 1.2.3.4.5 is a dotted version, not an address.
	if f := ScanText("f.txt", text); len(f) != 0 {
		t.Errorf("clean text flagged: %v", f)
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: a recording, a feed file or an export header outside a
// synthetic fixture directory is recorded site data; inside one it is not,
// and the engine's event log is exempt by path.
func TestScanFileFlagsRecordedDataOutsideSyntheticFixtures(t *testing.T) {
	gz := func(b []byte) []byte {
		var buf bytes.Buffer
		w := gzip.NewWriter(&buf)
		if _, err := w.Write(b); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return buf.Bytes()
	}
	export := []byte("time,epoch_s,grid_w,pv_w,home_w,meter_w,voltage_v\n")
	rec := []byte(`{"received":"2026-01-02T03:04:05Z","source":null,"role":"site","name":"grid","origin":"real","value":1}` + "\n")
	for name, c := range map[string]struct {
		path    string
		content []byte
		want    bool
	}{
		"export header":            {"docs/day.csv", export, true},
		"feed name":                {"data/feed.csv", []byte("x\n"), true},
		"recording by name":        {"data/day.jsonl", []byte("x\n"), true},
		"compressed recording":     {"data/day.jsonl.gz", []byte{0x1f, 0x8b, 0}, true},
		"recording line":           {"data/day.txt", rec, true},
		"synthetic export":         {"internal/realdays/testdata/synthetic/feed.csv", export, false},
		"synthetic recording":      {"internal/x/testdata/synthetic/day.jsonl", rec, false},
		"reordered keys":           {"data/day.json", []byte(`{"origin":"real","value":1,"received":"2026-01-02T03:04:05Z"}` + "\n"), true},
		"blank first line":         {"data/day.txt", append([]byte("\n\n"), rec...), true},
		"recording after prose":    {"data/day.dat", append([]byte("notes\n"), rec...), true},
		"gzip under a plain name":  {"data/day.bin", gz(rec), true},
		"gzip of nothing real":     {"data/day.bin", gz([]byte("hello\n")), false},
		"other binary plain name":  {"data/day.bin", []byte{0, 1, 2}, false},
		"json without recording":   {"data/x.json", []byte(`{"received":1}` + "\n"), false},
		"engine event log":         {"specs/.events/lifecycle_events.jsonl", rec, false},
		"source naming the header": {"internal/realdays/realdays.go", []byte("package realdays\n// epoch_s, grid_w\n"), false},
	} {
		if got := has(ScanFile(c.path, c.content), "recorded site data"); got != c.want {
			t.Errorf("%s: flagged %v, want %v", name, got, c.want)
		}
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: the owner's private list is read from the file the
// environment names, matched in any case, and never echoed in a finding; unset
// or unreadable, the part is skipped with a reason.
func TestPrivateNamesAreFoundWithoutBeingEchoed(t *testing.T) {
	list := filepath.Join(t.TempDir(), "names")
	if err := os.WriteFile(list, []byte("# real names\n\nGarage-Charger\nsn-12345\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	names, skipped := Private(func(string) string { return list })
	if skipped != "" || len(names) != 2 {
		t.Fatalf("names %v, skipped %q", names, skipped)
	}
	f := ScanPrivate("f", "the garage-charger is at fault", names)
	if len(f) != 1 || strings.Contains(f[0].String(), "arage") {
		t.Errorf("findings %v, want one that does not echo the name", f)
	}
	if f := ScanPrivate("f", "nothing real here", names); len(f) != 0 {
		t.Errorf("clean text flagged: %v", f)
	}
	for _, env := range []string{"", filepath.Join(t.TempDir(), "absent")} {
		if n, s := Private(func(string) string { return env }); n != nil || s == "" {
			t.Errorf("env %q: names %v, skipped %q; want skipped with a reason", env, n, s)
		}
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: the same scan runs on staged changes and on a commit
// message before a commit, and refuses with a non-zero status naming the leak.
func TestScanRunsOnStagedChangesAndCommitMessages(t *testing.T) {
	repo := t.TempDir()
	for _, args := range [][]string{{"init", "-q"}, {"config", "user.email", "t@example.com"}, {"config", "user.name", "t"}} {
		if out, err := exec.Command("git", append([]string{"-C", repo}, args...)...).CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v %s", err, out)
		}
	}
	t.Chdir(repo)
	stage := func(name, body string) {
		if err := os.WriteFile(filepath.Join(repo, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if out, err := exec.Command("git", "add", name).CombinedOutput(); err != nil {
			t.Fatalf("git add: %v %s", err, out)
		}
	}
	run := func(args ...string) (int, string) {
		var so, se bytes.Buffer
		code := publicClean(args, strings.NewReader(""), &so, &se, func(string) string { return "" })
		return code, so.String() + se.String()
	}
	stage("ok.txt", "tcp://localhost:1883\n")
	if code, out := run("staged"); code != 0 {
		t.Fatalf("clean staged change refused: %s", out)
	}
	stage("bad.txt", "charger "+siteAddr+"\n")
	code, out := run("staged")
	if code == 0 || !strings.Contains(out, "bad.txt:1") || !strings.Contains(out, siteAddr) {
		t.Errorf("staged leak: code %d, %s", code, out)
	}
	if !strings.Contains(out, "private-name check skipped") {
		t.Errorf("skipped private part not reported: %s", out)
	}
	if out, err := exec.Command("git", "mv", "bad.txt", "moved.txt").CombinedOutput(); err != nil {
		t.Fatalf("git mv: %v %s", err, out)
	}
	if err := os.Remove(filepath.Join(repo, "ok.txt")); err == nil {
		_ = exec.Command("git", "rm", "-q", "--cached", "ok.txt").Run()
	}
	if code, out = run("staged"); code == 0 || !strings.Contains(out, "moved.txt:1") {
		t.Errorf("renamed leak: code %d, %s", code, out)
	}
	msg := filepath.Join(repo, "msg")
	if err := os.WriteFile(msg, []byte("fix charger at "+lanAddr+"\n# a comment "+siteAddr+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out = run("message", msg)
	if code == 0 || !strings.Contains(out, "commit message:1") || strings.Contains(out, "commit message:2") {
		t.Errorf("message leak: code %d, %s", code, out)
	}
	if err := os.WriteFile(msg, []byte("fix the charger\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if code, out = run("message", msg); code != 0 {
		t.Errorf("clean message refused: %s", out)
	}
	if code, _ = run("bogus"); code != 2 {
		t.Errorf("unknown mode: code %d, want 2", code)
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: the tracked hooks call the one Go scan on staged
// changes and on the commit message, and are executable.
func TestHooksCallTheScan(t *testing.T) {
	root := moduleRoot(t)
	for hook, call := range map[string]string{
		"pre-commit": "publicclean staged",
		"commit-msg": `publicclean message "$1"`,
	} {
		p := filepath.Join(root, ".githooks", hook)
		fi, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		b, _ := os.ReadFile(p)
		if fi.Mode()&0o111 == 0 || !strings.Contains(string(b), "./internal/tools/checks "+call) {
			t.Errorf("%s: executable %v, calls the scan %v", hook, fi.Mode()&0o111 != 0, strings.Contains(string(b), call))
		}
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: the engine's event log is exempt from the
// address and host patterns only; a private name in it is still found.
func TestEventLogIsStillScannedForPrivateNames(t *testing.T) {
	body := []byte("host " + siteAddr + " and the garage-charger\n")
	f := scanContent("specs/.events/x.jsonl", body, []string{"garage-charger"})
	if len(f) != 1 {
		t.Fatalf("event log findings %+v, want the private name alone", f)
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: every judge reads the shared candidates, so each
// shape is found through every separator style and a new judge cannot draw its own boundary.
func TestScanTextEveryJudgeEveryShapeEverySeparator(t *testing.T) {
	// Built from parts so this file holds no literal the scan would flag.
	v6 := strings.Join([]string{"2a01", "4f8", "", "1"}, ":")
	v6ll := strings.Join([]string{"fe80", "", "1"}, ":")
	v4 := strings.Join([]string{"10", "9", "8", "7"}, ".")
	mac := strings.Join([]string{"02", "aa", "bb", "cc", "dd", "ee"}, ":")
	shapes := []struct{ lit, want string }{
		{v6, "address " + v6}, {v6ll, "address " + v6ll}, {v4, "address " + v4}, {mac, "hardware address " + mac},
	}
	seps := []string{"ip:", "addr:", "host:", "ip=", "ip: ", "ip = ", `"ip": "`, "x-", "x_", "(", "[", " ", "@", "//"}
	for _, s := range shapes {
		for _, sep := range seps {
			text := sep + s.lit
			if f := ScanText("t.txt", text); !has(f, s.want) {
				t.Errorf("%q: not found %q in %v", text, s.want, f)
			}
		}
	}
	h := "foo"
	for _, key := range []string{"mqttHost", "brokerHost", "MQTT_HOST", "mqtt_host", "broker-host", "mqtt-server", "hostname", "deviceAddr"} {
		for _, form := range []string{`%s: %s.lan`, `%s: "%s.lan"`, `%s=%s.lan`, `"%s": "%s.lan"`} {
			text := fmt.Sprintf(form, key, h)
			if f := ScanText("t.txt", text); !has(f, "host "+h+".lan") {
				t.Errorf("%q: host not found in %v", text, f)
			}
		}
	}
	for _, ok := range []string{"ip:::1", "addr:2001:db8::1", "mqttHost: example.com", "brokerHost: localhost", "ip=127.0.0.1", "std::vector", "12:34:56"} {
		if f := ScanText("t.txt", ok); len(f) != 0 {
			t.Errorf("%q flagged: %v", ok, f)
		}
	}
}

// historyRepo makes a repository with one clean commit on main and a branch
// whose commit has the given message, patch text and author email.
func historyRepo(t *testing.T, msg, body, email string) string {
	t.Helper()
	repo := t.TempDir()
	g := func(env []string, args ...string) {
		cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
		cmd.Env = append(os.Environ(), env...)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Skipf("git unavailable: %v %s", err, out)
		}
	}
	author := func(e string) []string {
		return []string{"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=" + e, "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com"}
	}
	g(nil, "init", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(repo, "a.txt"), []byte("clean\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g(nil, "add", "a.txt")
	g(author("t@example.com"), "commit", "-q", "-m", "first")
	g(nil, "checkout", "-q", "-b", "side")
	if err := os.WriteFile(filepath.Join(repo, "b.txt"), []byte(body+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	g(nil, "add", "b.txt")
	g(author(email), "commit", "-q", "-m", msg)
	g(nil, "checkout", "-q", "main") // the commit is reachable from the side branch only
	return repo
}

func privateList(t *testing.T, entries string) func(string) string {
	t.Helper()
	list := filepath.Join(t.TempDir(), "names")
	if err := os.WriteFile(list, []byte(entries), 0o600); err != nil {
		t.Fatal(err)
	}
	return func(string) string { return list }
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: the history mode checks every commit on every
// branch, its message, its patch and its author email, against the private list,
// reports the count of matches and the entry number, and never the text matched.
func TestHistoryScanFindsPrivateNamesOnAnyBranchWithoutEchoingThem(t *testing.T) {
	const name = "garage-charger-77"
	env := privateList(t, "# real\nunrelated-name\n"+name+"\n")
	cases := []struct {
		label, msg, body, email string
		want                    int
	}{
		{"clean", "fix the charger", "nothing here", "t@example.com", 0},
		{"in the message of a commit off main", "move " + strings.ToUpper(name), "nothing here", "t@example.com", 1},
		{"in the patch of a commit off main", "tidy", "host " + name, "t@example.com", 1},
		{"in the author email", "tidy", "nothing here", "me@" + name + ".test", 1},
		{"near miss: a prefix of the name", "tidy", "garage-charger-7", "t@example.com", 0},
		{"boundary: the name alone and exact", "tidy", name, "t@example.com", 1},
	}
	for _, c := range cases {
		t.Run(c.label, func(t *testing.T) {
			t.Chdir(historyRepo(t, c.msg, c.body, c.email))
			var so, se bytes.Buffer
			code := publicClean([]string{"history"}, strings.NewReader(""), &so, &se, env)
			out := so.String() + se.String()
			if want := fmt.Sprintf("%d matches", c.want); !strings.Contains(out, want) {
				t.Errorf("want %q in %s", want, out)
			}
			if (code != 0) != (c.want > 0) {
				t.Errorf("code %d for %d matches", code, c.want)
			}
			if !strings.Contains(out, "2 commits scanned") {
				t.Errorf("commits not counted: %s", out)
			}
			if c.want > 0 && !strings.Contains(out, "(entry 2)") {
				t.Errorf("entry number missing: %s", out)
			}
			if strings.Contains(strings.ToLower(out), "garage") {
				t.Errorf("the private name was echoed: %s", out)
			}
		})
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: the text mode reads standard input, for pull-request,
// issue, comment and log text, and counts and numbers matches without quoting them.
func TestTextScanReadsStandardInputAndCountsMatches(t *testing.T) {
	env := privateList(t, "alpha-host\nbeta-serial\n")
	run := func(in string) (int, string) {
		var so, se bytes.Buffer
		code := publicClean([]string{"text", "-"}, strings.NewReader(in), &so, &se, env)
		return code, so.String() + se.String()
	}
	if code, out := run("a clean comment"); code != 0 || !strings.Contains(out, "0 matches") {
		t.Errorf("clean text: code %d, %s", code, out)
	}
	if code, out := run("alpha-hos"); code != 0 || !strings.Contains(out, "0 matches") {
		t.Errorf("near miss: code %d, %s", code, out)
	}
	code, out := run("log: ALPHA-HOST and beta-serial")
	if code == 0 || !strings.Contains(out, "2 matches") || !strings.Contains(out, "entry 1") || !strings.Contains(out, "entry 2") {
		t.Errorf("two matches: code %d, %s", code, out)
	}
	if strings.Contains(strings.ToLower(out), "alpha") || strings.Contains(strings.ToLower(out), "beta") {
		t.Errorf("a private name was echoed: %s", out)
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: with no private list the history and text modes fail,
// naming why, so a count nothing produced is never taken as zero matches; a
// wrong argument list is a usage error.
func TestHistoryAndTextFailWithoutThePrivateListAndRefuseOtherUsage(t *testing.T) {
	none := func(string) string { return "" }
	for _, args := range [][]string{{"history"}, {"text", "-"}} {
		var so, se bytes.Buffer
		if code := publicClean(args, strings.NewReader("x"), &so, &se, none); code != 1 || !strings.Contains(se.String(), "not run") {
			t.Errorf("%v: code %d, %s", args, code, se.String())
		}
	}
	// near miss: the variable names a file holding only comments and blanks.
	empty := privateList(t, "# nothing real yet\n\n   \n")
	for _, args := range [][]string{{"history"}, {"text", "-"}} {
		var so, se bytes.Buffer
		if code := publicClean(args, strings.NewReader("x"), &so, &se, empty); code != 1 || !strings.Contains(se.String(), "not run") || strings.Contains(so.String(), "matches") {
			t.Errorf("%v with an empty list: code %d, %s %s", args, code, so.String(), se.String())
		}
	}
	for _, args := range [][]string{{"text"}, {"text", "file"}, {"history", "x"}} {
		var so, se bytes.Buffer
		if code := publicClean(args, strings.NewReader(""), &so, &se, none); code != 2 {
			t.Errorf("%v: code %d, want 2", args, code)
		}
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: the licence file alone is exempt from the host
// pattern, for the licence's own public web address; a private name in it, or a
// host in any other file, even one named like it, is still found.
func TestLicenceFileIsExemptFromTheHostPatternOnly(t *testing.T) {
	host := "see http://" + strings.Join([]string{"www", "apache", "org"}, ".") + "/licenses/\n"
	if f := scanContent("LICENSE", []byte(host), nil); len(f) != 0 {
		t.Errorf("the licence's web address flagged: %v", f)
	}
	if f := scanContent("LICENSE", []byte(host+"garage-charger\n"), []string{"garage-charger"}); len(f) != 1 {
		t.Errorf("a private name in the licence: %v, want it found", f)
	}
	for _, p := range []string{"LICENSE.txt", "docs/LICENSE", "LICENSES"} {
		if f := scanContent(p, []byte(host), nil); len(f) == 0 {
			t.Errorf("%s: a host outside the reserved names was not found", p)
		}
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C2: a shallow repository is refused, since its
// history is incomplete; a change made only in a merge's conflict resolution is
// still scanned.
func TestHistoryRefusesAShallowRepositoryAndScansMergePatches(t *testing.T) {
	const name = "garage-charger-77"
	env := privateList(t, name+"\n")
	t.Run("shallow", func(t *testing.T) {
		src := historyRepo(t, "tidy", "nothing here", "t@example.com")
		clone := filepath.Join(t.TempDir(), "c")
		if out, err := exec.Command("git", "clone", "-q", "--depth=1", "file://"+src, clone).CombinedOutput(); err != nil {
			t.Skipf("shallow clone unavailable: %v %s", err, out)
		}
		t.Chdir(clone)
		var so, se bytes.Buffer
		if code := publicClean([]string{"history"}, strings.NewReader(""), &so, &se, env); code == 0 || !strings.Contains(se.String(), "shallow") {
			t.Errorf("code %d, %s %s", code, so.String(), se.String())
		}
	})
	t.Run("merge resolution", func(t *testing.T) {
		repo := historyRepo(t, "tidy", "nothing here", "t@example.com")
		g := func(args ...string) {
			cmd := exec.Command("git", append([]string{"-C", repo}, args...)...)
			cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com")
			if out, err := cmd.CombinedOutput(); err != nil {
				t.Skipf("git unavailable: %v %s", err, out)
			}
		}
		// both sides change a.txt; the resolution alone carries the name.
		g("checkout", "-q", "-b", "left", "main")
		os.WriteFile(filepath.Join(repo, "a.txt"), []byte("left\n"), 0o644)
		g("commit", "-q", "-am", "left")
		g("checkout", "-q", "-b", "right", "main")
		os.WriteFile(filepath.Join(repo, "a.txt"), []byte("right\n"), 0o644)
		g("commit", "-q", "-am", "right")
		cmd := exec.Command("git", "-C", repo, "merge", "-q", "left")
		cmd.Env = os.Environ()
		_ = cmd.Run() // conflicts
		os.WriteFile(filepath.Join(repo, "a.txt"), []byte("resolved "+name+"\n"), 0o644)
		g("add", "a.txt")
		g("commit", "-q", "-m", "merge left")
		t.Chdir(repo)
		var so, se bytes.Buffer
		code := publicClean([]string{"history"}, strings.NewReader(""), &so, &se, env)
		if code == 0 || !strings.Contains(so.String()+se.String(), "1 matches") {
			t.Errorf("code %d, %s %s", code, so.String(), se.String())
		}
	})
}
