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

// OBL-LOCAL-CORE-001.C1, OBL-LOCAL-CORE-001.C2, OBL-LOCAL-CORE-001.C3: which files of the
// repository dial. Outside tests, the dials it knows by name are in the message
// broker link, the simulated charge point and the commission command's local
// control channel. This judges names only: what each shipped file may use, and
// how often it dials, is the program gate's (offsite_names_test.go), and the
// address a listed dial is handed is held by review: it is one the
// configuration names, or loopback (DEC-OFFSITE-GATES-REFUSE-UNLISTED).
func TestNoCodeOfTheArtefactDialsAPeerTheConfigurationDoesNotName(t *testing.T) {
	allowed := map[string]bool{"internal/broker/broker.go": true, "internal/simcp/simcp.go": true, "internal/ctlchan/ctlchan.go": true}
	found := dialingFiles(t, "../..")
	for rel, what := range found {
		if !allowed[rel] {
			t.Errorf("%s:%d: found %s. Refused: it starts an outbound connection or looks a name up. Instead: leave it out, or permit the file here, where review checks what it can send and to where.", rel, what.line, what.name)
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
	"net": {"Dial*", "Lookup*", "Resolver", "DefaultResolver", "ResolveTCPAddr", "ResolveUDPAddr", "ResolveIPAddr",
		"ListenPacket", "ListenUDP", "ListenIP", "ListenMulticastUDP", "ListenUnixgram", "FileConn", "FilePacketConn"},
	"net/http":                            {"Get*", "Head", "Post*", "NewRequest*", "Client*", "DefaultClient", "DefaultTransport", "Transport"},
	"net/http/httputil":                   {"ReverseProxy", "NewSingleHostReverseProxy"},
	"net/rpc":                             {"Dial*"},
	"net/rpc/jsonrpc":                     {"Dial*"},
	"net/smtp":                            {"*"},
	"crypto/tls":                          {"Dial*"},
	"log/syslog":                          {"*"},
	"github.com/coder/websocket":          {"Dial*"},
	"github.com/gorilla/websocket":        {"Dial*", "DefaultDialer"},
	"golang.org/x/net/websocket":          {"Dial*"},
	"github.com/eclipse/paho.mqtt.golang": {"NewClient*"},
}

// dials reports whether a name of the package at the import path is one of
// dialSelectors.
func dials(from, name string) bool { return named(dialSelectors, from, name) }

// named reports whether a name of the package at the import path is one of
// selectors.
func named(selectors map[string][]string, from, name string) bool {
	return slices.ContainsFunc(selectors[from], func(want string) bool {
		if prefix, ok := strings.CutSuffix(want, "*"); ok {
			return strings.HasPrefix(name, prefix)
		}
		return name == want
	})
}

// dialCall is a call that dials, and its line.
type dialCall struct {
	name string
	line int
}

// outboundCall judges one file's source: the first call in it that starts an
// outbound connection or request or looks a name up, or none (an empty name).
// The names in dialSelectors are matched by import path and selector, so an
// aliased import is caught; a dot import of one of their packages leaves no
// selector to match, so it is itself refused.
func outboundCall(src []byte) (dialCall, error) {
	if m := dialPattern.FindIndex(src); m != nil {
		return dialCall{string(src[m[0]:m[1]]), 1 + bytes.Count(src[:m[0]], []byte("\n"))}, nil
	}
	return selectedName(src, dialSelectors)
}

// selectedName is the first use in one file's source of a name in selectors,
// matched by import path and selector, or none (an empty name). A dot import of
// one of their packages, or an unaliased one whose package name is not stated,
// is itself a use.
func selectedName(src []byte, selectors map[string][]string) (dialCall, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, "", src, parser.SkipObjectResolution)
	if err != nil {
		return dialCall{}, err
	}
	imported := map[string]string{} // local name -> import path
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		local, known := "", true
		if im.Name != nil {
			local = im.Name.Name
		} else {
			local, known = packageName(p)
		}
		_, listed := selectors[p]
		if !known {
			if listed {
				return dialCall{"unaliased import of " + p + ", whose package name is not stated", fset.Position(im.Pos()).Line}, nil
			}
			continue
		}
		if listed && local == "." {
			return dialCall{"dot import of " + p, fset.Position(im.Pos()).Line}, nil
		}
		imported[local] = p
	}
	var found dialCall
	ast.Inspect(f, func(n ast.Node) bool {
		sel, ok := n.(*ast.SelectorExpr)
		if !ok || found.name != "" {
			return found.name == ""
		}
		x, ok := sel.X.(*ast.Ident)
		if !ok {
			return true
		}
		from, name := imported[x.Name], sel.Sel.Name
		if named(selectors, from, name) {
			found = dialCall{from + "." + name, fset.Position(sel.Pos()).Line}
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
		if want := 5; got.name != "" && got.line != want && !strings.Contains(got.name, "import of") {
			t.Errorf("%s with %s: found on line %d, want %d", expr, imports, got.line, want)
		}
		return got.name
	}
	outbound := map[string][]string{
		"net": {"Dial", "Dialer", "DialIP", "DialTCP", "DialTimeout", "DialUDP", "DialUnix",
			"LookupAddr", "LookupCNAME", "LookupHost", "LookupIP", "LookupMX", "LookupNS", "LookupPort", "LookupSRV", "LookupTXT",
			"Resolver", "DefaultResolver", "ResolveTCPAddr", "ResolveUDPAddr", "ResolveIPAddr",
			"ListenPacket", "ListenUDP", "ListenIP", "ListenMulticastUDP", "ListenUnixgram", "FileConn", "FilePacketConn"},
		"log/syslog": {"Dial", "New", "NewLogger"},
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
		own, known := packageName(pkg)
		if !known {
			own = path.Base(pkg)
		}
		for _, name := range names {
			for imports, local := range map[string]string{strconv.Quote(pkg): own, "aliased " + strconv.Quote(pkg): "aliased"} {
				// The judge gives the import path and name, or the part of the
				// call the text pattern matched.
				call := local + "." + name
				got := judge(imports, call)
				unstated := !known && local == own && strings.HasPrefix(got, "unaliased import of "+pkg)
				if got != pkg+"."+name && !unstated && (got == "" || !strings.Contains(call, got)) {
					t.Errorf("%s with import %s: the guard found %q", call, imports, got)
				}
			}
		}
		if got := judge(". "+strconv.Quote(pkg), names[0]); got != "dot import of "+pkg {
			t.Errorf("a dot import of %s: the guard found %q", pkg, got)
		}
	}
	if got := judge(`"github.com/gorilla/websocket"`, "websocket.Upgrader{}"); !strings.HasPrefix(got, "unaliased import of github.com/gorilla/websocket") {
		t.Errorf("a guarded package whose name is not stated: the guard found %q", got)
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
		t.Errorf("source that cannot be read was judged %v, want an error", got)
	}
}

// OBL-LOCAL-CORE-001.C1, OBL-LOCAL-CORE-001.C2: each non-test file is handed to the
// judge, those of an imported package in a directory the walk skips included, so a lookup only the judge sees (under an aliased import, which the
// text pattern misses) is found in a file, and a file that only listens and a
// test file that dials are not.
func TestTheDialGuardJudgesEachFileItWalks(t *testing.T) {
	root := t.TempDir()
	for rel, src := range map[string]string{
		"cmd/solcharge/main.go":          "package main\n\nimport _ " + strconv.Quote(offSiteModule+"dist/a") + "\n",
		"dist/a/a.go":                    "package a\n\nimport \"net\"\n\nvar d = net.Dial\n",
		"dist/unimported/u.go":           "package u\n\nimport \"net\"\n\nvar d = net.Dial\n",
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
	want := map[string]dialCall{"internal/lookup/lookup.go": {"net.DefaultResolver", 5}, "dist/a/a.go": {"net.Dial", 5}}
	if got := dialingFiles(t, root); !maps.Equal(got, want) {
		t.Errorf("the walk found %v, want %v", got, want)
	}
}

// dialingFiles judges the non-test source under root, the repository's for the
// artefact, and returns each file that starts an outbound connection or request
// or looks a name up, with the call the judge found. It judges every file of
// every package the program imports, whatever its directory is called, and
// beyond those walks the tree, leaving out what is not the program's: a skipped
// directory never hides an imported package. The dial guard and the off-site
// import rule share it, so a newly permitted dial is judged off-site with no
// second list to keep.
func dialingFiles(t *testing.T, root string) map[string]dialCall {
	t.Helper()
	found := map[string]dialCall{}
	judge := func(rel string) error {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(rel)))
		if err != nil {
			return err
		}
		call, err := outboundCall(b)
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if call.name != "" {
			found[rel] = call
		}
		return nil
	}
	for _, pkg := range shippedPackages(t, root) {
		for _, rel := range sourceFiles(t, root, pkg) {
			if err := judge(rel); err != nil {
				t.Fatal(err)
			}
		}
	}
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
		return judge(filepath.ToSlash(rel))
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// OBL-LOCAL-CORE-001.C2: the open TCP and UDP sockets of the simulation mode's
// process are on the loopback address. This is a structural check of each
// socket's own and peer address, by the rule the clean-host demonstration's
// listing applies, not a judgement of what is sent. It covers the simulation
// mode on Linux only, as it reads the sockets this process owns from /proc; and
// an unconnected UDP socket bound to every interface passes it, though it can
// send anywhere (what may open one is the program gate's).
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
				if s.proto == "tcp" && s.state == "01" {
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
	listeners, tcp := 0, 0
	for _, s := range socks {
		if s.proto == "tcp" {
			tcp++
			if s.state == "0A" {
				listeners++
			}
		}
	}
	for _, f := range offLoopback(socks) {
		t.Error(f)
	}
	if listeners == 0 || tcp < 3 {
		t.Errorf("the listing does not show the simulation mode's listener and the charger's link: %+v", socks)
	}
}

type procSocket struct {
	proto         string // tcp or udp
	local, remote netip.AddrPort
	state         string
}

// offLoopback is a finding for each socket that leads off this host. A TCP
// socket's own address, and its peer's unless it listens, are loopback. A UDP
// socket has no listener state, so each of its addresses is loopback or empty
// (0.0.0.0 or ::), as release/clean-host.sh judges it.
func offLoopback(socks []procSocket) []string {
	// ::ffff:127.0.0.1 is how a dual-stack socket holds the IPv4 loopback.
	loop := func(a netip.AddrPort) bool {
		return a.Addr().Is4() && a.Addr().IsLoopback() || a.Addr() == netip.IPv6Loopback() || a.Addr() == netip.MustParseAddr("::ffff:127.0.0.1")
	}
	var out []string
	for _, s := range socks {
		local, remote := loop(s.local), s.state == "0A" || loop(s.remote)
		if s.proto == "udp" {
			local = local || s.local.Addr().IsUnspecified()
			remote = loop(s.remote) || s.remote.Addr().IsUnspecified()
		}
		if !local || !remote {
			out = append(out, fmt.Sprintf("found a %s socket off the loopback address: local %s, remote %s. Refused: it can carry data off this host. Instead: listen and connect on a loopback address in the simulation mode.", s.proto, s.local, s.remote))
		}
	}
	return out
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

// socketsSince lists the TCP and UDP sockets this process opened since before
// was taken.
func socketsSince(t *testing.T, before map[string]bool) []procSocket {
	t.Helper()
	now := socketInodes(t)
	return procSockets(t, os.ReadFile, func(inode string) bool { return now[inode] && !before[inode] })
}

// procSockets reads the sockets whose inode keep accepts from each of /proc's
// TCP and UDP listings.
func procSockets(t *testing.T, read func(file string) ([]byte, error), keep func(inode string) bool) []procSocket {
	t.Helper()
	var out []procSocket
	for _, proto := range []string{"tcp", "udp"} {
		for _, f := range []string{"/proc/self/net/" + proto, "/proc/self/net/" + proto + "6"} {
			b, err := read(f)
			if err != nil {
				t.Fatal(err)
			}
			for _, s := range parseProcNet(t, string(b), keep) {
				s.proto = proto
				out = append(out, s)
			}
		}
	}
	return out
}

// parseProcNet reads the sockets of a /proc/net/tcp or udp listing, which share
// their columns, whose inode keep accepts.
func parseProcNet(t *testing.T, listing string, keep func(inode string) bool) []procSocket {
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
	got := parseProcNet(t, listing, func(string) bool { return true })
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

// OBL-LOCAL-CORE-001.C2: the UDP listings are read with the TCP ones and judged
// by the clean-host run's rule: a socket with a loopback or empty address passes,
// an unconnected one bound to every interface included, and any other address,
// its own or its peer's, is reported with the protocol.
func TestTheLoopbackCheckJudgesUDPSockets(t *testing.T) {
	const (
		any4, lo4 = "00000000:0000", "0100007F:22B7"
		any6      = "00000000000000000000000000000000:0000"
		lo6       = "00000000000000000000000001000000:22B7"
		mapped    = "0000000000000000FFFF00000100007F:22B7"
		peer      = "090200C0:0035" // 192.0.2.9:53
		own       = "080200C0:D8E4" // 192.0.2.8:55524
	)
	judge := func(file, local, remote, state string) []string {
		t.Helper()
		read := func(f string) ([]byte, error) {
			if f != "/proc/self/net/"+file {
				return []byte("header\n"), nil
			}
			return []byte("header\n   0: " + local + " " + remote + " " + state + " 00000000:00000000 00:00000000 00000000     0        0 11 1 0\n"), nil
		}
		socks := procSockets(t, read, func(string) bool { return true })
		if len(socks) != 1 {
			t.Fatalf("%s: %d sockets read, want 1", file, len(socks))
		}
		return offLoopback(socks)
	}
	for _, c := range []struct {
		name, file, local, remote, state string
		says                             []string // nil passes
	}{
		{"unconnected on every interface", "udp", any4, any4, "07", nil},
		{"unconnected on every interface, IPv6", "udp6", any6, any6, "07", nil},
		{"connected over loopback", "udp", lo4, lo4, "01", nil},
		{"the last loopback address", "udp", "FFFFFF7F:22B7", any4, "07", nil},
		{"IPv6 loopback", "udp6", lo6, lo6, "01", nil},
		{"the mapped loopback", "udp6", mapped, mapped, "01", nil},
		{"past the loopback range", "udp", "01000080:22B7", any4, "07", []string{"udp", ":8887"}},
		{"bound to the site's network", "udp", own, any4, "07", []string{"udp", "192.0.2.8:55524", "0.0.0.0:0"}},
		{"a name lookup off the host", "udp", lo4, peer, "01", []string{"udp", "127.0.0.1:8887", "192.0.2.9:53"}},
		{"a peer off the host, IPv6", "udp6", lo6, "B80D0120000000000000000001000000:0035", "01", []string{"udp", "[2001:db8::1]:53"}},
		{"a TCP listener on every interface", "tcp", any4, any4, "0A", []string{"tcp", "0.0.0.0:0"}},
		{"a TCP connection off the host", "tcp", lo4, peer, "01", []string{"tcp", "192.0.2.9:53"}},
		{"a TCP listener on loopback", "tcp", lo4, any4, "0A", nil},
		{"a TCP connection with an empty peer", "tcp6", lo6, any6, "01", []string{"tcp"}},
	} {
		got := judge(c.file, c.local, c.remote, c.state)
		if c.says == nil {
			if len(got) != 0 {
				t.Errorf("%s: refused %v", c.name, got)
			}
			continue
		}
		if len(got) != 1 {
			t.Errorf("%s: %d findings %v, want 1", c.name, len(got), got)
			continue
		}
		for _, w := range append(c.says, "off the loopback address", "Instead:") {
			if !strings.Contains(got[0], w) {
				t.Errorf("%s: %q does not say %q", c.name, got[0], w)
			}
		}
	}
}

// REQ-RELEASE-001.C3, DEC-RELEASE-PROVENANCE-FROM-ISOLATED-BUILDER: the setup
// documentation that ships in the release says how to verify each of the three
// attested files against the signing workflow, the main branch, the release
// tag's commit and hosted runners only, which releases that applies to, what it
// shows and what is not claimed.
func TestSetupSaysHowToVerifyADownload(t *testing.T) {
	doc := readRepoFile(t, "docs", "SETUP.md")
	_, section, found := strings.Cut(doc, "\n## Verify your download\n")
	if !found {
		t.Fatal("SETUP.md has no section on verifying a download")
	}
	section, _, _ = strings.Cut(section, "\n## ")
	joined := strings.ReplaceAll(section, "\\\n ", "")
	var verified []string
	for _, line := range strings.Split(joined, "\n") {
		f := strings.Fields(line)
		if len(f) < 4 || strings.Join(f[:3], " ") != "gh attestation verify" {
			continue
		}
		verified = append(verified, f[3])
		for _, flag := range []string{
			"--repo Resident-X/solcharge ",
			"--signer-workflow Resident-X/solcharge/.github/workflows/release-build.yml ",
			"--source-ref refs/heads/main ",
			`--source-digest "$commit" `,
			"--deny-self-hosted-runners",
		} {
			if !strings.Contains(strings.Join(f, " "), strings.TrimSpace(flag)) {
				t.Errorf("verifying %s lacks %q", f[3], flag)
			}
		}
	}
	want := []string{"solcharge-vX.Y.Z-linux-amd64.tar.gz", "SHA256SUMS", "release/solcharge"}
	if !slices.Equal(verified, want) {
		t.Errorf("verified %q, want %q", verified, want)
	}
	words := strings.Join(strings.Fields(section), " ")
	for _, s := range []string{
		"commit=$(gh api repos/Resident-X/solcharge/commits/vX.Y.Z --jq .sha)",
		"releases after v0.1.0",
		"release/SHA256SUMS", "a different file",
		"at the commit the release's tag names",
		"built with GitHub's SLSA Build L3 reusable-workflow arrangement",
		"Two points of that level are not claimed",
		"does not record the version step",
		"not from someone able to change the workflows on the main branch",
	} {
		if !strings.Contains(words, s) {
			t.Errorf("the section lacks %q", s)
		}
	}
	if m := regexp.MustCompile(`(?i)\b(is|are|meets?|achieves?|reaches?) SLSA\b`).FindString(strings.Join(strings.Fields(doc+" "+readRepoFile(t, "README.md")), " ")); m != "" {
		t.Errorf("a document claims a SLSA level outright: %q", m)
	}
}
