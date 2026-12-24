package main

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"os/exec"
	"path"
	"regexp"
	"strings"
)

// PrivateNamesEnv names the owner's private list of real hostnames and device
// identifiers: a file, one name per line, kept outside the repository.
const PrivateNamesEnv = "SOLCHARGE_PRIVATE_NAMES"

// Leak is one thing the public-clean scan found, and where.
type Leak struct {
	Where string
	What  string
}

func (f Leak) String() string { return f.Where + ": " + f.What }

var (
	// urlRe finds the authority part of a URL.
	urlRe = regexp.MustCompile(`(?i)[a-z][a-z0-9+.-]*://([^\s/"'<>)\]\\` + "`" + `]+)`)
	// keyValueRe finds key: value and key=value pairs; the key is a run of letters, digits, _ and -.
	keyValueRe = regexp.MustCompile(`([A-Za-z0-9_-]+)["']?\s*[:=]\s*(?:"([^"]*)"|'([^']*)'|([^\s,;}"']+))`)

	documentationNets = []netip.Prefix{
		netip.MustParsePrefix("2001:db8::/32"),
		netip.MustParsePrefix("192.0.2.0/24"),
		netip.MustParsePrefix("198.51.100.0/24"),
		netip.MustParsePrefix("203.0.113.0/24"),
	}
)

// publicHosts are well-known public hosts that name no device of the site's:
// the project's own source host and the documentation sites it links to.
var publicHosts = map[string]bool{
	"github.com": true, "raw.githubusercontent.com": true, "pkg.go.dev": true, "go.dev": true,
	"golang.org": true, "proxy.golang.org": true, "claude.com": true, "docs.claude.com": true,
	"www.rfc-editor.org": true, "json-schema.org": true, "www.w3.org": true, "semver.org": true,
	"keepachangelog.com": true, "taskfile.dev": true, "gh.io": true, "ocpp-spec.org": true, "www.openchargealliance.org": true, "www.home-assistant.io": true,
}

func reservedHost(h string) bool {
	h = strings.ToLower(strings.TrimSuffix(h, "."))
	switch h {
	case "localhost", "example", "invalid", "test", "host":
		return true
	}
	if publicHosts[h] {
		return true
	}
	labels := strings.Split(h, ".")
	last := labels[len(labels)-1]
	if last == "test" || last == "invalid" || last == "localhost" || last == "example" {
		return true
	}
	if len(labels) >= 2 && labels[len(labels)-2] == "example" { // example.com, example.org, example.net
		return true
	}
	return false
}

func allowedAddr(a netip.Addr) bool {
	a = a.Unmap()
	if a.IsLoopback() || a.IsUnspecified() {
		return true
	}
	for _, p := range documentationNets {
		if p.Contains(a) {
			return true
		}
	}
	return false
}

// hostOf strips the userinfo and port from a URL's authority.
func hostOf(authority string) string {
	if i := strings.LastIndex(authority, "@"); i >= 0 {
		authority = authority[i+1:]
	}
	if strings.HasPrefix(authority, "[") {
		if i := strings.Index(authority, "]"); i > 0 {
			return authority[1:i]
		}
	}
	if i := strings.LastIndex(authority, ":"); i >= 0 {
		authority = authority[:i]
	}
	return authority
}

func hostLike(h string) bool {
	if h == "" || strings.ContainsAny(h, "${}%*<>[]()") {
		return false
	}
	for _, r := range h {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || r == '.' || r == '-') {
			return false
		}
	}
	return true
}

// hostKeySuffixes end the lower-cased name of a host field, however it is
// cased or joined: mqttHost, MQTT_HOST, broker-host.
var hostKeySuffixes = []string{"host", "hostname", "broker", "server", "addr"}

func isHostKey(k string) bool {
	k = strings.ToLower(k)
	for _, s := range hostKeySuffixes {
		if strings.HasSuffix(k, s) {
			return true
		}
	}
	return false
}

const maxRun = 256 // a longer run is judged whole only: no literal hides in it

func isTokenByte(b byte) bool {
	return isWordByte(b) || b == '.' || b == ':' || b == '-' || b == '[' || b == ']' || b == '%'
}

// candidates is the ONE tokeniser (DEC-PUBLIC-CLEAN-SCAN-ONE-TOKENISER): it
// splits a line into maximal runs of letters, digits and . : _ - [ ] %, and
// yields for each run the run itself, then its suffixes after every ':' '_' or
// '-', then its prefixes before every ':'. A key separator other than those
// ('=', a space, a quote) ends a run, so what follows it is a run of its own.
// Every address and identifier judge reads these candidates and none draws a
// word boundary of its own.
func candidates(ln string) [][]string {
	var out [][]string
	for i := 0; i < len(ln); {
		if !isTokenByte(ln[i]) {
			i++
			continue
		}
		j := i
		for j < len(ln) && isTokenByte(ln[j]) {
			j++
		}
		run := ln[i:j]
		c := []string{run}
		if len(run) <= maxRun {
			for k := 0; k < len(run); k++ {
				if run[k] == ':' || run[k] == '_' || run[k] == '-' {
					c = append(c, run[k+1:])
				}
			}
			for k := 0; k < len(run); k++ {
				if run[k] == ':' {
					c = append(c, run[:k])
				}
			}
		}
		out = append(out, c)
		i = j
	}
	return out
}

// bare reduces a candidate to the literal it may hold: inside brackets when
// bracketed, without a trailing full stop and edge - or _.
func bare(c string) string {
	if i, j := strings.IndexByte(c, '['), strings.IndexByte(c, ']'); i >= 0 && i < j {
		c = c[i+1 : j]
	}
	return strings.Trim(strings.TrimRight(c, "."), "-_[]")
}

// judges read candidates; each returns whether the candidate is a literal of
// its kind, and what it finds wrong with it ("" when allowed). The first
// candidate of a run that is a literal decides the run, so an allowed address
// is not re-judged through one of its own suffixes.
var judges = []func(c string) (literal bool, what string){judgeAddress, judgeHardware}

func judgeAddress(c string) (bool, string) {
	a, err := netip.ParseAddr(bare(c))
	if err != nil {
		return false, ""
	}
	if allowedAddr(a) {
		return true, ""
	}
	return true, "address " + a.WithZone("").String() + " is outside loopback and the documentation ranges"
}

func judgeHardware(c string) (bool, string) {
	c = bare(c)
	if strings.Count(c, ":") != 5 && strings.Count(c, "-") != 5 {
		return false, ""
	}
	if m, err := net.ParseMAC(c); err == nil && len(m) == 6 {
		return true, "hardware address " + c
	}
	return false, ""
}

// judgeHost judges a host value against the reserved names; an address is left
// to the address judge, which reads the same text as candidates.
func judgeHost(h string) string {
	if !hostLike(h) {
		return ""
	}
	if _, err := netip.ParseAddr(h); err == nil {
		return ""
	}
	if !strings.Contains(h, ".") && !strings.ContainsAny(h, "0123456789") && len(h) < 3 {
		return ""
	}
	if reservedHost(h) {
		return ""
	}
	return "host " + h + " is outside the reserved names (localhost, example.*, *.test, *.invalid)"
}

// ScanText finds, in text read from where, an address outside loopback and
// the documentation ranges, a hardware address, and a host in a URL or host
// field outside the reserved names. Addresses and hardware addresses are read
// from the shared candidates; a host field is a key whose name ends as
// isHostKey says, its value judged against the reserved names.
func ScanText(where, text string) []Leak {
	var out []Leak
	for i, ln := range strings.Split(text, "\n") {
		at := fmt.Sprintf("%s:%d", where, i+1)
		for _, run := range candidates(ln) {
			for _, j := range judges {
				for _, c := range run {
					if lit, w := j(c); lit {
						if w != "" {
							out = append(out, Leak{at, w})
						}
						break
					}
				}
			}
		}
		var hosts []string
		for _, m := range urlRe.FindAllStringSubmatch(ln, -1) {
			hosts = append(hosts, hostOf(m[1]))
		}
		for _, m := range keyValueRe.FindAllStringSubmatch(ln, -1) {
			if !isHostKey(m[1]) {
				continue
			}
			v := m[2] + m[3]
			if v == "" {
				if v = m[4]; !strings.Contains(v, ".") {
					continue // an unquoted word with no dot is prose, not a host
				}
			}
			if _, err := netip.ParseAddr(v); err != nil {
				v = hostOf(v)
			}
			hosts = append(hosts, v)
		}
		for _, h := range hosts {
			if w := judgeHost(h); w != "" {
				out = append(out, Leak{at, w})
			}
		}
	}
	return dedupe(out)
}

func isWordByte(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9' || b == '_'
}

func dedupe(f []Leak) []Leak {
	seen := map[Leak]bool{}
	var out []Leak
	for _, x := range f {
		if !seen[x] {
			seen[x] = true
			out = append(out, x)
		}
	}
	return out
}

// exemptPaths are tracked files that hold no site data by their nature: the
// engine's own event log of graph changes, and the licence text, whose
// standard wording names the licence's public web address. They skip the
// address, host and recording patterns only; the private-name scan still covers
// them. A directory ends in a slash; any other entry is one file.
var exemptPaths = []string{"specs/.events/", "LICENSE"}

func exempt(p string) bool {
	for _, e := range exemptPaths {
		if strings.HasSuffix(e, "/") && strings.HasPrefix(p, e) || p == e {
			return true
		}
	}
	return false
}

func syntheticFixture(p string) bool {
	for _, seg := range strings.Split(path.Dir(p), "/") {
		if seg == "synthetic" {
			return true
		}
	}
	return false
}

var exportHeadRe = regexp.MustCompile(`(?i)\bepoch_s\b.*\bgrid_w\b|\bgrid_w\b.*\bepoch_s\b`)

const (
	// recordingProbeLines bounds the probe: only the first 20 non-blank lines
	// are looked at for a recording line, so a recording behind 20 or more
	// leading non-recording lines is not recognised by content.
	recordingProbeLines = 20
	gzipLimit           = 64 << 20 // bytes read from a compressed file
)

// recordingLine reports whether ln is a JSON object holding both the
// "received" and "origin" members, in any order: the recording format's line
// (realdays.ReadRecording), recognised by content so the scan and the reader
// agree on what a recording is whatever the file is called.
func recordingLine(ln []byte) bool {
	var m map[string]json.RawMessage
	if json.Unmarshal(bytes.TrimSpace(ln), &m) != nil {
		return false
	}
	_, r := m["received"]
	_, o := m["origin"]
	return r && o
}

// decompressed returns content gunzipped, bounded, when it opens with the
// gzip magic; otherwise content itself.
func decompressed(content []byte) ([]byte, bool) {
	if !bytes.HasPrefix(content, []byte{0x1f, 0x8b}) {
		return content, false
	}
	zr, err := gzip.NewReader(bytes.NewReader(content))
	if err != nil {
		return content, false
	}
	defer func() { _ = zr.Close() }() // read-only reader: nothing to flush
	b, _ := io.ReadAll(io.LimitReader(zr, gzipLimit))
	return b, true
}

// ScanFile scans one tracked file's content: recorded site data outside a
// synthetic fixture directory, and then the text. Recorded site data is
// recognised by content, never by name or key order: a file named as a
// recording or feed, one that opens with the home-automation export header,
// or one with a recording line among its first lines; a compressed file is
// decompressed first, whatever it is called.
func ScanFile(p string, content []byte) []Leak {
	if exempt(p) {
		return nil
	}
	body, _ := decompressed(content)
	binary := bytes.IndexByte(body, 0) >= 0
	var out []Leak
	if !syntheticFixture(p) {
		switch {
		case isRecordingName(p):
			out = append(out, Leak{p, "recorded site data: a recording or feed file outside a synthetic fixture directory"})
		case !binary && firstLineIsExportHeader(body):
			out = append(out, Leak{p, "recorded site data: a home-automation export header outside a synthetic fixture directory"})
		case !binary && hasRecordingLine(body):
			out = append(out, Leak{p, "recorded site data: a recording line outside a synthetic fixture directory"})
		}
	}
	if binary {
		return out
	}
	return append(out, ScanText(p, string(body))...)
}

func firstLineIsExportHeader(b []byte) bool {
	for _, ln := range bytes.SplitN(b, []byte("\n"), 21) {
		if len(bytes.TrimSpace(ln)) > 0 {
			return exportHeadRe.Match(ln)
		}
	}
	return false
}

func hasRecordingLine(b []byte) bool {
	n := 0
	for _, ln := range bytes.Split(b, []byte("\n")) {
		if len(bytes.TrimSpace(ln)) == 0 {
			continue
		}
		if n++; n > recordingProbeLines {
			return false
		}
		if recordingLine(ln) {
			return true
		}
	}
	return false
}

func isRecordingName(p string) bool {
	b := path.Base(p)
	return strings.HasPrefix(b, "feed") || strings.HasSuffix(b, ".jsonl") || strings.HasSuffix(b, ".jsonl.gz")
}

// LoadPrivateNames reads the owner's private list: one name per line, blank
// lines and lines starting # ignored.
func LoadPrivateNames(file string) ([]string, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var names []string
	sc := bufio.NewScanner(bytes.NewReader(b))
	for sc.Scan() {
		n := strings.TrimSpace(sc.Text())
		if n != "" && !strings.HasPrefix(n, "#") {
			names = append(names, n)
		}
	}
	return names, sc.Err()
}

// ScanPrivate finds each private name in text, whatever its case. The name
// itself is never put in a finding: a report is not a place to copy it.
func ScanPrivate(where, text string, names []string) []Leak {
	var out []Leak
	low := strings.ToLower(text)
	for i, n := range names {
		if strings.Contains(low, strings.ToLower(n)) {
			out = append(out, Leak{where, fmt.Sprintf("a name from the private list (entry %d) appears", i+1)})
		}
	}
	return out
}

// Private is the owner's private list as the environment names it: the names,
// and the reason the part is skipped when it cannot be read.
func Private(getenv func(string) string) (names []string, skipped string) {
	f := getenv(PrivateNamesEnv)
	if f == "" {
		return nil, PrivateNamesEnv + " is unset"
	}
	names, err := LoadPrivateNames(f)
	if err != nil {
		return nil, PrivateNamesEnv + " names a file that cannot be read"
	}
	return names, ""
}

func git(dir string, stdin []byte, args ...string) ([]byte, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Stdin = bytes.NewReader(stdin)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}

// ScanRepository scans every tracked file under dir, in the working tree.
func ScanRepository(dir string, names []string) ([]Leak, error) {
	list, err := git(dir, nil, "ls-files", "-z", "--cached")
	if err != nil {
		return nil, err
	}
	var out []Leak
	for _, p := range strings.Split(string(list), "\x00") {
		if p == "" {
			continue
		}
		b, err := os.ReadFile(dir + "/" + p)
		if errors.Is(err, os.ErrNotExist) {
			continue // tracked, deleted in the working tree
		}
		if err != nil {
			return nil, err
		}
		out = append(out, scanContent(p, b, names)...)
	}
	return out, nil
}

// ScanStaged scans the staged content of each added, copied, modified or renamed file.
func ScanStaged(dir string, names []string) ([]Leak, error) {
	list, err := git(dir, nil, "diff", "--cached", "--name-only", "--diff-filter=ACMR", "-z")
	if err != nil {
		return nil, err
	}
	var out []Leak
	for _, p := range strings.Split(string(list), "\x00") {
		if p == "" {
			continue
		}
		b, err := git(dir, nil, "show", ":"+p)
		if err != nil {
			return nil, err
		}
		out = append(out, scanContent(p, b, names)...)
	}
	return out, nil
}

func scanContent(p string, b []byte, names []string) []Leak {
	out := ScanFile(p, b)
	if body, _ := decompressed(b); len(names) > 0 && bytes.IndexByte(body, 0) < 0 {
		out = append(out, ScanPrivate(p, string(body), names)...)
	}
	return out
}

// ScanMessage scans a commit message.
func ScanMessage(file string, names []string) ([]Leak, error) {
	b, err := os.ReadFile(file)
	if err != nil {
		return nil, err
	}
	var kept []string
	for _, ln := range strings.Split(string(b), "\n") {
		if !strings.HasPrefix(ln, "#") { // git's own comment lines
			kept = append(kept, ln)
		}
	}
	text := strings.Join(kept, "\n")
	return append(ScanText("commit message", text), ScanPrivate("commit message", text, names)...), nil
}

// ScanHistory scans every commit reachable from any ref of the repository at
// dir (each commit's author and committer name and email, message and patch)
// against the private list. A commit is named by its hash, a match by the
// entry's number, never by the text matched. It also returns the number of
// commits scanned.
func ScanHistory(dir string, names []string) ([]Leak, int, error) {
	if sh, err := git(dir, nil, "rev-parse", "--is-shallow-repository"); err != nil {
		return nil, 0, err
	} else if strings.TrimSpace(string(sh)) == "true" {
		return nil, 0, errors.New("the repository is shallow: its history is incomplete, so a count would not be evidence; fetch the full history first")
	}
	// -m gives a merge commit its patch against each parent, so a change made
	// only in a conflict resolution is scanned too.
	out, err := git(dir, nil, "log", "--all", "-m", "-p", "--no-color", "--format=%x00%H%n%an%n%ae%n%cn%n%ce%n%B")
	if err != nil {
		return nil, 0, err
	}
	var leaks []Leak
	n := 0
	seen := map[string]bool{} // a merge is listed once per parent
	for _, c := range strings.Split(string(out), "\x00") {
		if c == "" {
			continue
		}
		hash, body, _ := strings.Cut(c, "\n")
		hash, _, _ = strings.Cut(hash, " ")
		if !seen[hash] {
			seen[hash] = true
			n++
		}
		leaks = append(leaks, ScanPrivate("commit "+hash, body, names)...)
	}
	return dedupe(leaks), n, nil
}

// publicClean runs "checks publicclean repo|staged|history|text -|message <file>",
// printing each finding and reporting the private-list part skipped, with its
// reason, when it was. The history and text modes judge the private list only
// and, with no list, fail instead of skipping, since a count nothing produced
// is not evidence.
func publicClean(args []string, stdin io.Reader, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("publicclean", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	valid := len(rest) > 0 && (rest[0] == "repo" || rest[0] == "staged" || rest[0] == "history") && len(rest) == 1 ||
		len(rest) == 2 && (rest[0] == "message" || rest[0] == "text" && rest[1] == "-")
	if !valid {
		sayln(stderr, "usage: checks publicclean repo|staged|history|text -|message <file>")
		return 2
	}
	names, skipped := Private(getenv)
	if skipped == "" && len(names) == 0 && (rest[0] == "history" || rest[0] == "text") {
		skipped = PrivateNamesEnv + " names a file with no names in it"
	}
	if skipped != "" && (rest[0] == "history" || rest[0] == "text") {
		sayln(stderr, "publicclean: not run:", skipped)
		return 1
	}
	scanned := ""
	var f []Leak
	var err error
	switch rest[0] {
	case "repo":
		f, err = ScanRepository(".", names)
	case "staged":
		f, err = ScanStaged(".", names)
	case "message":
		f, err = ScanMessage(rest[1], names)
	case "history":
		var n int
		f, n, err = ScanHistory(".", names)
		scanned = fmt.Sprintf("%d commits", n)
	case "text":
		var b []byte
		if b, err = io.ReadAll(stdin); err == nil {
			f = ScanPrivate("text", string(b), names)
			scanned = fmt.Sprintf("%d bytes", len(b))
		}
	}
	if err != nil {
		sayln(stderr, "checks publicclean:", err)
		return 1
	}
	if skipped != "" {
		sayln(stdout, "publicclean: private-name check skipped:", skipped)
	}
	if scanned != "" {
		sayln(stdout, fmt.Sprintf("publicclean: %s: %s scanned, %d matches", rest[0], scanned, len(f)))
	}
	for _, x := range f {
		sayln(stderr, "publicclean:", x)
	}
	if len(f) > 0 {
		sayln(stderr, "publicclean: nothing real may be committed: use loopback, documentation addresses (192.0.2.0/24, 198.51.100.0/24, 203.0.113.0/24) and reserved names (example.*, *.test, *.invalid, localhost)")
		return 1
	}
	return 0
}
