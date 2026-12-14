package main

import (
	"bytes"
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
		code := publicClean(args, &so, &se, func(string) string { return "" })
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
