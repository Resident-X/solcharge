package main

import (
	"bytes"
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"maps"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
)

// REQ-SELF-CONTAINED-ARTEFACT-001.C2: every device type a compiled driver serves has
// a commented example installation configuration in the release, that the
// validate command accepts, and the release task puts the examples, the setup
// documentation and the state file's documentation beside the static binary
// with a checksum file.
func TestEveryCompiledDeviceTypeHasAnExampleInTheRelease(t *testing.T) {
	passwordSet(t)
	files, err := filepath.Glob("../../examples/*.yaml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no example configuration: %v", err)
	}
	have := map[string]bool{}
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Count(string(b), "\n#") < 20 {
			t.Errorf("%s is not commented", f)
		}
		var out, errOut bytes.Buffer
		if code := run([]string{"validate", f}, &out, &errOut); code != exitOK {
			t.Errorf("the example %s is refused:\n%s", f, out.String())
		}
		for _, m := range regexp.MustCompile(`(?m)^\s+type: ([a-z0-9-]+)$`).FindAllStringSubmatch(string(b), -1) {
			have[m[1]] = true
		}
	}
	for _, d := range device.Compiled().All() {
		if drivers[d.Type] != nil && !have[d.Type] {
			t.Errorf("device type %s is served by a compiled driver but has no example configuration", d.Type)
		}
	}
	task, err := os.ReadFile("../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	i := strings.Index(string(task), "\n  release:\n")
	if i < 0 {
		t.Fatal("the Taskfile has no release task")
	}
	rel := string(task)[i:]
	if j := strings.Index(rel, "\n\n"); j >= 0 {
		rel = rel[:j]
	}
	for _, want := range []string{"CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build", "cp examples/*.yaml", "docs/SETUP.md", "docs/STATE.md", "docs/MQTT.md", "cp LICENSE dist/release/", "SHA256SUMS"} {
		if !strings.Contains(rel, want) {
			t.Errorf("the release task does not do %q:\n%s", want, rel)
		}
	}
}

// REQ-SELF-CONTAINED-ARTEFACT-001.C2: the release carries the home-automation
// card beside the artefact, and the release fails when the card in it is
// missing or differs from the repository's copy: the release task copies the
// card and, once the release is built, runs the release check on it (whose
// behaviour internal/tools/checks tests). The setup documentation gives the card's
// installation steps, with the card's settings and their defaults.
func TestTheReleaseCarriesTheCardAndItsInstallationSteps(t *testing.T) {
	if _, err := os.Stat("../../ha-card/solcharge-card.js"); err != nil {
		t.Fatalf("the repository has no card: %v", err)
	}
	task, err := os.ReadFile("../../Taskfile.yml")
	if err != nil {
		t.Fatal(err)
	}
	var tf struct {
		Tasks map[string]struct {
			Cmds []any `yaml:"cmds"`
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(task, &tf); err != nil {
		t.Fatal(err)
	}
	at := map[string]int{}
	for i, c := range tf.Tasks["release"].Cmds {
		if s, ok := c.(string); ok {
			at[s] = i + 1
		}
	}
	cp, check := at["cp ha-card/solcharge-card.js dist/release/"], at["go run ./internal/tools/checks release-card -release dist/release -card ha-card/solcharge-card.js"]
	sums := 0
	for s, i := range at {
		if strings.Contains(s, "SHA256SUMS") {
			sums = i
		}
	}
	if cp == 0 || check == 0 || sums == 0 || !(cp < sums && sums < check) {
		t.Errorf("the release task does not copy the card, build the release, then run the release check on it (at %d, %d, %d)", cp, sums, check)
	}

	b, err := os.ReadFile("../../docs/SETUP.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	i := strings.Index(doc, "the card to Home Assistant")
	if i < 0 {
		t.Fatal("the setup documentation has no section on the card")
	}
	sec := doc[i:]
	if j := strings.Index(sec, "\n## "); j >= 0 {
		sec = sec[:j]
	}
	for _, want := range []string{"`solcharge-card.js`", "`www`", "`/local/solcharge-card.js`", "JavaScript module", "type: custom:solcharge-card",
		"`base_topic`", "`node_id`", "`home_automation.base_topic`", "`home_automation.node_id`", "`" + config.DefaultBaseTopic + "`"} {
		if !strings.Contains(sec, want) {
			t.Errorf("the card's installation steps do not give %q", want)
		}
	}
	card, err := os.ReadFile("../../ha-card/solcharge-card.js")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(card), `customElements.define("solcharge-card"`) {
		t.Error("the card does not define the element the installation steps name")
	}
}

// REQ-SELF-CONTAINED-ARTEFACT-001.C2: the setup documentation covers the control,
// validate, commissioning and simulation modes, and names only commands the
// artefact runs, settings its installation configuration reads and the
// environment variable it reads the broker password from.
func TestSetupDocumentationNamesOnlyRealCommandsAndSettings(t *testing.T) {
	b, err := os.ReadFile("../../docs/SETUP.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(b)
	ex, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	for c := range commands {
		if !regexp.MustCompile("(?m)^## .*`" + c + "`").MatchString(doc) {
			t.Errorf("the setup documentation has no section for the %s command", c)
		}
		if !strings.Contains(usage, "solcharge "+c+" <configuration file>") {
			t.Errorf("the usage does not give the %s command", c)
		}
	}
	for _, m := range regexp.MustCompile(`solcharge ([a-z]+) <`).FindAllStringSubmatch(doc, -1) {
		if !commands[m[1]] {
			t.Errorf("the setup documentation names the command %q, which does not exist", m[1])
		}
	}
	// every setting path the documentation names is made of items the example
	// shows, commented out or not
	keys := map[string]bool{}
	for _, m := range regexp.MustCompile(`(?m)^[ #-]*([a-z_]+):`).FindAllStringSubmatch(string(ex), -1) {
		keys[m[1]] = true
	}
	settings := 0
	for _, m := range regexp.MustCompile("`([a-z_]+(?:\\.[a-z_]+)+|state_dir|loads)`").FindAllStringSubmatch(doc, -1) {
		settings++
		for _, seg := range strings.Split(m[1], ".") {
			if !keys[seg] {
				t.Errorf("the setup documentation names the setting %s, but the example has no %q", m[1], seg)
			}
		}
	}
	for _, m := range regexp.MustCompile("`(charge_point_id|hard_limit_a)`").FindAllStringSubmatch(doc, -1) {
		if !keys[m[1]] {
			t.Errorf("the setup documentation names %s, which the example does not have", m[1])
		}
	}
	if settings < 8 {
		t.Errorf("only %d settings recognised in the setup documentation", settings)
	}
	for _, m := range regexp.MustCompile("`(SOLCHARGE_[A-Z_]+)`").FindAllStringSubmatch(doc, -1) {
		if m[1] != config.PasswordEnv {
			t.Errorf("the setup documentation names the environment variable %s", m[1])
		}
	}
	if !strings.Contains(doc, config.PasswordEnv) {
		t.Errorf("the setup documentation does not name %s", config.PasswordEnv)
	}
	if !strings.Contains(doc, "STATE.md") || !strings.Contains(doc, "MQTT.md") || !strings.Contains(doc, "SHA256SUMS") {
		t.Error("the setup documentation does not point to the files that ship beside it")
	}
}

// OBL-LOCAL-CORE-001.C1, OBL-LOCAL-CORE-001.C2, OBL-LOCAL-CORE-001.C3: no code of the artefact
// contacts a peer the configuration does not name. Outside tests, the only
// dials are the message broker link (the broker address the file names), the
// simulated charge point, which dials the loopback address the simulation mode
// listens on, and the commission command's local control channel, which dials a
// socket in the state directory the file names, on this host only; nothing else starts an outbound connection or request
// or looks a name up, so there is no feature that sends site data off site.
func TestNoCodeOfTheArtefactDialsAPeerTheConfigurationDoesNotName(t *testing.T) {
	allowed := map[string]bool{"internal/broker/broker.go": true, "internal/simcp/simcp.go": true, "internal/ctlchan/ctlchan.go": true}
	found := dialingFiles(t, "../..")
	for rel, what := range found {
		if !allowed[rel] {
			t.Errorf("%s starts an outbound connection or looks a name up: %s", rel, what)
		}
	}
	for f := range allowed {
		if _, ok := found[f]; !ok {
			t.Errorf("%s no longer dials: update the guard", f)
		}
	}
}

// dialPattern matches, in a file's text, the calls that start an outbound
// connection or request.
var dialPattern = regexp.MustCompile(`net\.Dial|net\.Dialer|DialContext|DialTimeout|http\.Get|http\.Post|http\.Head|http\.NewRequest|http\.Client|http\.DefaultClient|websocket\.Dial|mqtt\.NewClient|net\.LookupHost|smtp\.|rpc\.Dial|tls\.Dial`)

// dialSelectors are, by import path, the names that start an outbound connection
// or request, look a name up, or send a request through a transport: each name
// dialPattern matches, which an aliased import hides from the text, and the
// further ones. A name ending in * is a prefix, so one a later release of the
// package adds is caught too. http.Head is not a prefix: it would take in
// http.Header.
var dialSelectors = map[string][]string{
	"net":                                 {"Dial*", "Lookup*", "Resolver", "DefaultResolver", "ResolveTCPAddr", "ResolveUDPAddr", "ResolveIPAddr"},
	"net/http":                            {"Get*", "Head", "Post*", "NewRequest*", "Client*", "DefaultClient", "DefaultTransport", "Transport"},
	"net/http/httputil":                   {"ReverseProxy", "NewSingleHostReverseProxy"},
	"net/rpc":                             {"Dial*"},
	"net/rpc/jsonrpc":                     {"Dial*"},
	"net/smtp":                            {"*"},
	"crypto/tls":                          {"Dial*"},
	"github.com/coder/websocket":          {"Dial*"},
	"github.com/gorilla/websocket":        {"Dial*", "DefaultDialer"},
	"golang.org/x/net/websocket":          {"Dial*"},
	"github.com/eclipse/paho.mqtt.golang": {"NewClient*"},
}

// dials reports whether a name of the package at the import path is one of
// dialSelectors.
func dials(from, name string) bool {
	return slices.ContainsFunc(dialSelectors[from], func(want string) bool {
		if prefix, ok := strings.CutSuffix(want, "*"); ok {
			return strings.HasPrefix(name, prefix)
		}
		return name == want
	})
}

// outboundCall judges one file's source: the first call in it that starts an
// outbound connection or request or looks a name up, or empty when it has none.
// The names in dialSelectors are matched by import path and selector, so an
// aliased import is caught; a dot import of one of their packages leaves no
// selector to match, so it is itself refused.
func outboundCall(src []byte) (string, error) {
	if m := dialPattern.Find(src); m != nil {
		return string(m), nil
	}
	f, err := parser.ParseFile(token.NewFileSet(), "", src, parser.SkipObjectResolution)
	if err != nil {
		return "", err
	}
	imported := map[string]string{} // local name -> import path
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		local := path.Base(p)
		if im.Name != nil {
			local = im.Name.Name
		}
		if _, listed := dialSelectors[p]; listed && local == "." {
			return "dot import of " + p, nil
		}
		imported[local] = p
	}
	found := ""
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || found != "" {
			return found == ""
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		from, name := imported[x.Name], sel.Sel.Name
		if dials(from, name) {
			found = from + "." + name
		}
		return true
	})
	return found, nil
}

// OBL-LOCAL-CORE-001.C1, OBL-LOCAL-CORE-001.C2: the dial guard's judge catches each call that
// starts a connection or request, looks a name up or sends a request through a
// transport, under the package's own name and under an alias, and a dot import
// of a package that has one; a call that does none of these passes, so the guard can neither pass vacuously nor refuse
// the program's own listeners.
func TestTheDialGuardCatchesEachOutboundCall(t *testing.T) {
	judge := func(imports, expr string) string {
		t.Helper()
		got, err := outboundCall([]byte("package p\n\nimport " + imports + "\n\nvar x = " + expr + "\n"))
		if err != nil {
			t.Fatalf("%s with %s: %v", expr, imports, err)
		}
		return got
	}
	outbound := map[string][]string{
		"net": {"Dial", "Dialer", "DialIP", "DialTCP", "DialTimeout", "DialUDP", "DialUnix",
			"LookupAddr", "LookupCNAME", "LookupHost", "LookupIP", "LookupMX", "LookupNS", "LookupPort", "LookupSRV", "LookupTXT",
			"Resolver", "DefaultResolver", "ResolveTCPAddr", "ResolveUDPAddr", "ResolveIPAddr"},
		"net/http": {"Get", "Head", "Post", "PostForm", "NewRequest", "NewRequestWithContext", "Client", "ClientConn", "DefaultClient",
			"DefaultTransport", "Transport"},
		"net/http/httputil":                   {"ReverseProxy", "NewSingleHostReverseProxy"},
		"net/rpc":                             {"Dial", "DialHTTP", "DialHTTPPath"},
		"net/rpc/jsonrpc":                     {"Dial"},
		"net/smtp":                            {"Dial", "SendMail", "NewClient", "Client"},
		"crypto/tls":                          {"Dial", "DialWithDialer", "Dialer"},
		"github.com/coder/websocket":          {"Dial", "DialOptions"},
		"github.com/gorilla/websocket":        {"Dialer", "DefaultDialer"},
		"golang.org/x/net/websocket":          {"Dial", "DialConfig"},
		"github.com/eclipse/paho.mqtt.golang": {"NewClient", "NewClientOptions"},
	}
	for pkg := range dialSelectors {
		if len(outbound[pkg]) == 0 {
			t.Errorf("%s is guarded, but no name of it is tried here", pkg)
		}
	}
	for pkg, names := range outbound {
		own := path.Base(pkg)
		if own == "paho.mqtt.golang" {
			own = "mqtt" // the one package here whose name is not the last part of its path
		}
		for _, name := range names {
			for imports, local := range map[string]string{strconv.Quote(pkg): own, "aliased " + strconv.Quote(pkg): "aliased"} {
				// The judge gives the import path and name, or the part of the
				// call the text pattern matched.
				call := local + "." + name
				if got := judge(imports, call); got != pkg+"."+name && (got == "" || !strings.Contains(call, got)) {
					t.Errorf("%s with import %s: the guard found %q", call, imports, got)
				}
			}
		}
		if got := judge(". "+strconv.Quote(pkg), names[0]); got != "dot import of "+pkg {
			t.Errorf("a dot import of %s: the guard found %q", pkg, got)
		}
	}
	// A dial through a value, whose package the source does not show.
	for _, call := range []string{"d.DialContext", "d.DialTimeout"} {
		if got := judge(`"fmt"`, call); got == "" || !strings.Contains(call, got) {
			t.Errorf("%s: the guard found %q", call, got)
		}
	}
	for _, c := range []struct{ imports, expr string }{
		{`"net"`, "net.Listen"},
		{`"net"`, "net.ListenConfig{}"},
		{`"net"`, "net.ParseIP"},
		{`"net"`, "net.JoinHostPort"},
		{`"net/http"`, "http.ListenAndServe"},
		{`"net/http"`, "http.Server{}"},
		{`h "net/http"`, "h.Header{}"},
		{`h "net/http"`, "h.MethodGet"},
		{`"net/http/httputil"`, "httputil.DumpRequest"},
		{`c "crypto/tls"`, "c.Config{}"},
		{`ws "github.com/coder/websocket"`, "ws.Accept"},
		{`. "strings"`, "ToUpper"},                         // a dot import of a package that is not listed
		{`"example.org/other/net"`, "net.DefaultResolver"}, // another package of the same name
		{`"net"`, "site.LookupIP"},                         // the name on something that is not the package
		{`"net"`, `"net.DefaultResolver"`},                 // the name in a string
	} {
		if got := judge(c.imports, c.expr); got != "" {
			t.Errorf("%s with %s neither dials nor looks a name up, but the guard found %q", c.expr, c.imports, got)
		}
	}
	if got, err := outboundCall([]byte("package p\nfunc {")); err == nil {
		t.Errorf("source that cannot be read was judged %q, want an error", got)
	}
}

// OBL-LOCAL-CORE-001.C1, OBL-LOCAL-CORE-001.C2: the walk hands each non-test file to the
// judge, so a lookup only the judge sees (under an aliased import, which the
// text pattern misses) is found in a file, and a file that only listens and a
// test file that dials are not.
func TestTheDialGuardJudgesEachFileItWalks(t *testing.T) {
	root := t.TempDir()
	for rel, src := range map[string]string{
		"internal/lookup/lookup.go":      "package lookup\n\nimport n \"net\"\n\nvar r = n.DefaultResolver\n",
		"internal/listen/listen.go":      "package listen\n\nimport \"net\"\n\nvar l = net.Listen\n",
		"internal/listen/listen_test.go": "package listen\n\nimport \"net\"\n\nvar d = net.Dial\n",
	} {
		file := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want := map[string]string{"internal/lookup/lookup.go": "net.DefaultResolver"}
	if got := dialingFiles(t, root); !maps.Equal(got, want) {
		t.Errorf("the walk found %v, want %v", got, want)
	}
}

// dialingFiles walks the non-test source under root, the repository's for the
// artefact, and returns each file that starts an outbound connection or request
// or looks a name up, with the call the judge found. The walk is the one the dial guard and the off-site import
// rule share, so a newly permitted dial is judged off-site with no second list
// to keep.
func dialingFiles(t *testing.T, root string) map[string]string {
	t.Helper()
	found := map[string]string{}
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, path)
		if d.IsDir() && (rel == "engine" || rel == ".git" || rel == "dist" || rel == ".tools" || rel == "internal/broker/brokertest") {
			return filepath.SkipDir
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		b, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		call, err := outboundCall(b)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if call != "" {
			found[filepath.ToSlash(rel)] = call
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// OBL-LOCAL-CORE-001.C2: the open sockets of the simulation mode's process are
// only listeners and connections on the loopback address. This is a structural
// check of each socket's own and peer address, as the clean-host
// demonstration's listing is, not a judgement of what is sent. It reads the
// sockets this process owns from /proc, so it runs on Linux.
func TestSimulationOpensOnlyLoopbackSockets(t *testing.T) {
	if _, err := os.Stat("/proc/self/net/tcp"); err != nil {
		t.Skip("reads the process's sockets from /proc: Linux only")
	}
	fakeBroker(t, nil) // the view's own link to the broker is not what this test judges
	passwordSet(t)
	path := writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+fastMeter)
	wasCheck := checkLoad
	defer func() { checkLoad = wasCheck }()
	checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
	before := socketInodes(t)
	var socks []procSocket
	wait := stopped
	defer func() { stopped = wait }()
	stopped = func() {
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			socks = socketsSince(t, before)
			connected := 0
			for _, s := range socks {
				if s.state == "01" {
					connected++
				}
			}
			if connected >= 2 { // a charger's link: both its ends
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	listeners := 0
	for _, s := range socks {
		if s.state == "0A" {
			listeners++
		}
		if !s.local.Addr().Unmap().IsLoopback() || (s.state != "0A" && !s.remote.Addr().Unmap().IsLoopback()) {
			t.Errorf("a socket of the simulation mode is not on the loopback address: %+v", s)
		}
	}
	if listeners == 0 || len(socks) < 3 {
		t.Errorf("the listing does not show the simulation mode's listener and the charger's link: %+v", socks)
	}
}

type procSocket struct {
	local, remote netip.AddrPort
	state         string
}

// socketInodes are the inodes of every socket this process holds open.
func socketInodes(t *testing.T) map[string]bool {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, e := range ents {
		if l, err := os.Readlink("/proc/self/fd/" + e.Name()); err == nil && strings.HasPrefix(l, "socket:[") {
			got[strings.TrimSuffix(strings.TrimPrefix(l, "socket:["), "]")] = true
		}
	}
	return got
}

// socketsSince lists the TCP sockets this process opened since before was taken.
func socketsSince(t *testing.T, before map[string]bool) []procSocket {
	t.Helper()
	now := socketInodes(t)
	var out []procSocket
	for _, f := range []string{"/proc/self/net/tcp", "/proc/self/net/tcp6"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, parseProcTCP(t, string(b), func(inode string) bool { return now[inode] && !before[inode] })...)
	}
	return out
}

// parseProcTCP reads the sockets of a /proc/net/tcp listing whose inode keep accepts.
func parseProcTCP(t *testing.T, listing string, keep func(inode string) bool) []procSocket {
	t.Helper()
	var out []procSocket
	for i, line := range strings.Split(listing, "\n") {
		f := strings.Fields(line)
		if i == 0 || len(f) < 10 || !keep(f[9]) {
			continue
		}
		out = append(out, procSocket{local: hexAddr(t, f[1]), remote: hexAddr(t, f[2]), state: f[3]})
	}
	return out
}

// hexAddr reads an address as /proc/net/tcp writes it: each 32-bit word of the
// address in the host's byte order, then the port.
func hexAddr(t *testing.T, s string) netip.AddrPort {
	t.Helper()
	i := strings.IndexByte(s, ':')
	h, port := s[:i], s[i+1:]
	var raw []byte
	for j := 0; j+2 <= len(h); j += 2 {
		var v byte
		for _, c := range h[j : j+2] {
			v = v<<4 | byte(strings.IndexRune("0123456789ABCDEF", c))
		}
		raw = append(raw, v)
	}
	for j := 0; j+4 <= len(raw); j += 4 {
		raw[j], raw[j+1], raw[j+2], raw[j+3] = raw[j+3], raw[j+2], raw[j+1], raw[j]
	}
	var p uint16
	for _, c := range port {
		p = p<<4 | uint16(strings.IndexRune("0123456789ABCDEF", c))
	}
	a, ok := netip.AddrFromSlice(raw)
	if !ok {
		t.Fatalf("cannot read the address %q", s)
	}
	return netip.AddrPortFrom(a, p)
}

// OBL-LOCAL-CORE-001.C2: the socket listing reads the addresses /proc writes
// (loopback and not, IPv4 and IPv6) as the addresses they are, so the
// structural check judges each peer by its address.
func TestSocketListingReadsAddresses(t *testing.T) {
	listing := `  sl  local_address rem_address   st tx_queue rx_queue tr tm->when retrnsmt   uid  timeout inode
   0: 0100007F:22B7 00000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 11 1 0 100 0 0 10 0
   1: 080200C0:D8E4 090200C0:01BB 01 00000000:00000000 00:00000000 00000000     0        0 12 1 0 100 0 0 10 0
   2: 00000000000000000000000001000000:22B7 00000000000000000000000000000000:0000 0A 00000000:00000000 00:00000000 00000000     0        0 13 1 0 100 0 0 10 0
   3: 0000000000000000FFFF00000100007F:22B7 0000000000000000FFFF0000C0A80008:D8E4 01 00000000:00000000 00:00000000 00000000     0        0 14 1 0 100 0 0 10 0
`
	got := parseProcTCP(t, listing, func(string) bool { return true })
	if len(got) != 4 {
		t.Fatalf("%d sockets read, want 4: %+v", len(got), got)
	}
	want := []struct {
		loop, peerLoop bool
		local          string
	}{{true, true, "127.0.0.1:8887"}, {false, false, "192.0.2.8:55524"}, {true, true, "[::1]:8887"}, {true, false, "[::ffff:127.0.0.1]:8887"}}
	for i, w := range want {
		s := got[i]
		if s.local.Addr().Unmap().IsLoopback() != w.loop || s.local.String() != w.local {
			t.Errorf("socket %d: local %s, want %s (loopback %v)", i, s.local, w.local, w.loop)
		}
		if s.state != "0A" && s.remote.Addr().Unmap().IsLoopback() != w.peerLoop {
			t.Errorf("socket %d: peer %s, loopback want %v", i, s.remote, w.peerLoop)
		}
	}
}
