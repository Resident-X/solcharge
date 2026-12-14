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
	ipv4Re = regexp.MustCompile(`(?:^|[^0-9.])((?:\d{1,3}\.){3}\d{1,3})(?:$|[^0-9.]|\.(?:$|[^0-9]))`)
	macRe  = regexp.MustCompile(`(?i)(?:^|[^0-9a-f:-])((?:[0-9a-f]{2}:){5}[0-9a-f]{2}|(?:[0-9a-f]{2}-){5}[0-9a-f]{2})(?:$|[^0-9a-f:-])`)
	urlRe  = regexp.MustCompile(`(?i)\b[a-z][a-z0-9+.-]*://([^\s/"'<>)\]\\` + "`" + `]+)`)
	// hostFieldRe finds a host given as a field: host: x, "hostname": "x", broker = x.
	// A key may carry a prefix in any style: mqtt_host, broker-host, MQTT_HOST.
	hostFieldRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:host|hostname|server|broker)["']?\s*[:=]\s*(?:["']([A-Za-z0-9][A-Za-z0-9.-]*)["']|([A-Za-z0-9][A-Za-z0-9-]*(?:\.[A-Za-z0-9-]+)+))`)

	// ipv6Re finds a run that may be an IPv6 literal; it is one only when it parses as one.
	ipv6Re = regexp.MustCompile(`(?i)[0-9a-f:]*:[0-9a-f:]*:[0-9a-f:.]*`)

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
	"keepachangelog.com": true, "taskfile.dev": true, "ocpp-spec.org": true, "www.openchargealliance.org": true, "www.home-assistant.io": true,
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

// ScanText finds, in text read from where, an IPv4 address outside loopback
// and the documentation ranges, a hardware address, and a host in a URL or
// host field outside the reserved names.
func ScanText(where, text string) []Leak {
	var out []Leak
	for i, ln := range strings.Split(text, "\n") {
		at := fmt.Sprintf("%s:%d", where, i+1)
		for _, m := range ipv4Re.FindAllStringSubmatchIndex(ln, -1) {
			s := ln[m[2]:m[3]]
			a, err := netip.ParseAddr(s)
			if err != nil || allowedAddr(a) {
				continue
			}
			out = append(out, Leak{at, "address " + s + " is outside loopback and the documentation ranges"})
		}
		for _, m := range ipv6Re.FindAllStringIndex(ln, -1) {
			if m[0] > 0 && isWordByte(ln[m[0]-1]) || m[1] < len(ln) && isWordByte(ln[m[1]]) {
				continue // inside a word (std::vector), not a literal
			}
			a, err := netip.ParseAddr(ln[m[0]:m[1]])
			if err != nil || !a.Is6() || allowedAddr(a) {
				continue
			}
			out = append(out, Leak{at, "address " + a.String() + " is outside loopback and the documentation ranges"})
		}
		for _, m := range macRe.FindAllStringSubmatch(ln, -1) {
			out = append(out, Leak{at, "hardware address " + m[1]})
		}
		var hosts []string
		for _, m := range urlRe.FindAllStringSubmatch(ln, -1) {
			hosts = append(hosts, hostOf(m[1]))
		}
		for _, m := range hostFieldRe.FindAllStringSubmatch(ln, -1) {
			hosts = append(hosts, m[1]+m[2])
		}
		for _, h := range hosts {
			if !hostLike(h) {
				continue
			}
			if a, err := netip.ParseAddr(h); err == nil {
				if !allowedAddr(a) && !strings.Contains(ln, h+".") { // an address is reported by the address rule
					out = append(out, Leak{at, "address " + h + " is outside loopback and the documentation ranges"})
				}
				continue
			}
			if !strings.Contains(h, ".") && !strings.ContainsAny(h, "0123456789") && len(h) < 3 {
				continue
			}
			if !reservedHost(h) {
				out = append(out, Leak{at, "host " + h + " is outside the reserved names (localhost, example.*, *.test, *.invalid)"})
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
// engine's own event log of graph changes. They skip the address, host and
// recording patterns only; the private-name scan still covers them.
var exemptPaths = []string{"specs/.events/"}

func exempt(p string) bool {
	for _, e := range exemptPaths {
		if strings.HasPrefix(p, e) {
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
	recordingProbeLines = 20       // non-blank lines probed for a recording line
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
	defer zr.Close()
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

// publicClean runs "checks publicclean repo|staged|message <file>", printing
// each finding and reporting the private-list part skipped, with its reason,
// when it was.
func publicClean(args []string, stdout, stderr io.Writer, getenv func(string) string) int {
	fs := flag.NewFlagSet("publicclean", flag.ContinueOnError)
	fs.SetOutput(stderr)
	if err := fs.Parse(args); err != nil {
		return 2
	}
	rest := fs.Args()
	if len(rest) == 0 || !(rest[0] == "repo" || rest[0] == "staged" || rest[0] == "message" && len(rest) == 2) || rest[0] != "message" && len(rest) != 1 {
		sayln(stderr, "usage: checks publicclean repo|staged|message <file>")
		return 2
	}
	names, skipped := Private(getenv)
	var f []Leak
	var err error
	switch rest[0] {
	case "repo":
		f, err = ScanRepository(".", names)
	case "staged":
		f, err = ScanStaged(".", names)
	case "message":
		f, err = ScanMessage(rest[1], names)
	}
	if err != nil {
		sayln(stderr, "checks publicclean:", err)
		return 1
	}
	if skipped != "" {
		sayln(stdout, "publicclean: private-name check skipped:", skipped)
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
