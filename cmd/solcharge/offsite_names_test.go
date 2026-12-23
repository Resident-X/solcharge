package main

// The program's off-site gate by plain name (PER-OWNER-001.C5,
// OBL-LOCAL-CORE-001.C2, DEC-OFFSITE-GATES-REFUSE-UNLISTED): in every non-test
// file of every package of this module that the shipped program imports, a file
// uses only the names on its own list from the packages that open connections,
// run programs, call the system or come from outside the standard library, and
// uses each dialling name exactly as many times as its list states. It infers
// nothing about what the code would do.
//
// What it cannot hold is held by review. A reviewer of a change checks:
//
//   - the address handed to a listed dial or listen, including an option that
//     adds one, is one the configuration names or is loopback;
//   - a run-time part inside the card's markup, or in text given to a style
//     element built in code, is escaped, is markup the card itself wrote, or is
//     a number;
//   - a member reached by a computed name, or by a string no gate refuses, such
//     as window["open"], does not load, send or navigate;
//   - a change to a gate's lists or shapes: what the newly permitted name can
//     send, and to where.
//
// Deliberate disguise (a name assembled from parts, escaped characters, a linker
// directive, assembly) and what home automation itself sends are covered by
// neither.

import (
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
)

// yamlParser is the one package outside the standard library whose names are
// not listed: it reads the configuration format.
const yamlParser = "go.yaml.in/yaml/v3"

// fileList is what one file may use: by import path, the names of the listed
// packages ("_" permits a blank import), and how many times it uses each
// dialling name.
type fileList struct {
	names map[string][]string
	dials map[string]int
}

const (
	pahoPath      = "github.com/eclipse/paho.mqtt.golang"
	websocketPath = "github.com/coder/websocket"
)

// programLists is the whole of what the shipped program's files may use from the
// listed packages. A change to it is checked by review: what the newly permitted
// name can send, and to where.
var programLists = map[string]fileList{
	"cmd/solcharge/main.go": {names: map[string][]string{
		"net": {"Listen", "JoinHostPort", "SplitHostPort"}, "net/http": {"Server"}, "syscall": {"SIGTERM"}}},
	"internal/broker/broker.go": {
		names: map[string][]string{pahoPath: {"Client", "Message", "NewClient", "NewClientOptions", "SubscribeToken"}},
		dials: map[string]int{"NewClient": 1, "NewClientOptions": 1}},
	"internal/config/config.go": {names: map[string][]string{"net": {"SplitHostPort"}}},
	"internal/ctlchan/ctlchan.go": {
		names: map[string][]string{"net": {"Conn", "Listener", "Listen", "Dialer", "DialTimeout"}},
		dials: map[string]int{"Dialer": 1, "DialTimeout": 1, "DialContext": 1}},
	"internal/ocpp/central.go": {names: map[string][]string{
		"net/http":    {"Error", "NotFound", "Request", "ResponseWriter", "StatusServiceUnavailable", "StatusUnauthorized"},
		websocketPath: {"Accept", "AcceptOptions"}}},
	"internal/ocpp/driver.go": {names: map[string][]string{websocketPath: {"Conn"}}},
	"internal/ocpp/link.go":   {names: map[string][]string{websocketPath: {"Conn", "MessageText"}}},
	"internal/recorder/lock_unix.go": {names: map[string][]string{
		"syscall": {"Flock", "LOCK_EX", "LOCK_NB"}}},
	"internal/simcp/simcp.go": {
		names: map[string][]string{"net/http": {"Header"}, websocketPath: {"Conn", "Dial", "DialOptions", "MessageText"}},
		dials: map[string]int{"Dial": 1, "DialOptions": 1}},
}

// toolchain is what the go command prints for args.
func toolchain(args ...string) []byte {
	out, err := exec.Command("go", args...).Output()
	if err != nil {
		panic(fmt.Sprintf("go %s: %v", strings.Join(args, " "), err))
	}
	return out
}

// standardLibrary is the toolchain's own list of the standard library. A
// path's shape does not say where a package comes from: a module may be named
// without a dot.
var standardLibrary = sync.OnceValue(func() map[string]bool {
	std := map[string]bool{}
	for _, p := range strings.Fields(string(toolchain("list", "std"))) {
		std[p] = true
	}
	return std
})

// requiredModules is the modules go.mod requires or replaces.
var requiredModules = sync.OnceValue(func() []string {
	var mod struct {
		Require []struct{ Path string }
		Replace []struct{ Old struct{ Path string } }
	}
	if err := json.Unmarshal(toolchain("mod", "edit", "-json"), &mod); err != nil {
		panic(err)
	}
	var out []string
	for _, r := range mod.Require {
		out = append(out, r.Path)
	}
	for _, r := range mod.Replace {
		out = append(out, r.Old.Path)
	}
	return out
})

// ownPackage reports a package of this module: under its path and in no module
// go.mod requires or replaces, whatever that module is named.
func ownPackage(p string) bool {
	_, under := moduleDir(p)
	return under && !slices.ContainsFunc(requiredModules(), func(m string) bool {
		return p == m || strings.HasPrefix(p, m+"/")
	})
}

// standardOrExempt reports a package whose names are not listed: the YAML parser
// and the standard library's other than those that open connections, run
// programs or call the system.
func standardOrExempt(p string) bool {
	switch {
	case p == yamlParser || p == "net/url":
		return true
	case p == "net" || strings.HasPrefix(p, "net/"):
		return false
	case slices.Contains([]string{"crypto/tls", "log/syslog", "os/exec", "syscall", "plugin", "unsafe", "C", "expvar"}, p):
		return false
	}
	return standardLibrary()[p]
}

// listed reports a package a file uses only the listed names of.
func listed(p string) bool {
	return !ownPackage(p) && !standardOrExempt(p)
}

// dialMethod reports a dialling name met as a method on a value, or as a name of
// one of the module's own packages. A bare Lookup is no network lookup.
func dialMethod(name string) bool {
	return strings.HasPrefix(name, "Dial") || strings.HasPrefix(name, "NewClient") ||
		strings.HasPrefix(name, "Lookup") && name != "Lookup" ||
		slices.Contains([]string{"ListenPacket", "ListenUDP", "ListenIP", "ListenMulticastUDP", "ListenUnixgram", "FileConn", "FilePacketConn"}, name)
}

var versionElement = regexp.MustCompile(`^v[0-9]+$`)

// packageNames states the name each package outside the standard library is
// used by when imported without an alias. A name is never worked out from such
// a path: an import of a listed package that is neither here nor aliased is
// refused.
var packageNames = map[string]string{pahoPath: "mqtt", websocketPath: "websocket"}

// packageName is the name an import of p without an alias is used by, or false
// where it is not stated. The standard library's is its path's last element,
// before any version, and cgo's is C.
func packageName(p string) (string, bool) {
	if name, ok := packageNames[p]; ok {
		return name, true
	}
	if p == "C" {
		return p, true
	}
	if !standardLibrary()[p] {
		return "", false
	}
	if versionElement.MatchString(path.Base(p)) {
		p = path.Dir(p)
	}
	return path.Base(p), true
}

// namedOtherwise is every name the file has anywhere but on either side of a
// selector's dot: what it declares, and any value of that name. A selector on
// an import's name is certainly on the package only where the name is not one
// of these.
func namedOtherwise(f *ast.File) map[string]bool {
	named := map[string]bool{}
	inSelector := map[ast.Expr]bool{}
	for _, d := range f.Decls {
		ast.Inspect(d, func(n ast.Node) bool {
			switch n := n.(type) {
			case *ast.ImportSpec:
				return false
			case *ast.SelectorExpr:
				inSelector[n.X], inSelector[n.Sel] = true, true
			case *ast.Ident:
				if !inSelector[n] {
					named[n.Name] = true
				}
			}
			return true
		})
	}
	return named
}

// programFinding is one thing the gate refuses. Its line is 0 for too few uses
// of a listed dialling name, which stand on no line.
type programFinding struct {
	file  string
	line  int
	found string
	why   string
}

const (
	whyName    = "the file's list does not have it, and what its package offers can open a connection, run a program or call the system"
	whyDot     = "a dot import leaves its names with nothing to match them by"
	whyBlank   = "the file's list does not permit the blank import, which runs the package's start-up code"
	whyStart   = "it runs another program, which can send anything anywhere"
	whyMore    = "each further use of a dialling name is a further way to send"
	whyFewer   = "the list permits a use the file no longer makes"
	whyUnnamed = "the name its package is used by is not stated, so its uses cannot be judged"
)

const nameInstead = "give the import an explicit alias, or state its name in packageNames in cmd/solcharge/offsite_names_test.go"

const programInstead = "use only what the file's list already has, or change programLists in cmd/solcharge/offsite_names_test.go, where review checks what the newly permitted name can send and to where"

func (f programFinding) String() string {
	at := f.file
	if f.line > 0 {
		at = fmt.Sprintf("%s:%d", f.file, f.line)
	}
	instead := programInstead
	if f.why == whyUnnamed {
		instead = nameInstead
	}
	return fmt.Sprintf("%s: found %s. Refused: %s. Instead: %s.", at, f.found, f.why, instead)
}

// judgeProgramFile is what the gate refuses in one file's source against its
// list.
func judgeProgramFile(file string, src []byte, list fileList) ([]programFinding, error) {
	fset := token.NewFileSet()
	f, err := parser.ParseFile(fset, file, src, parser.SkipObjectResolution)
	if err != nil {
		return nil, err
	}
	var out []programFinding
	add := func(at token.Pos, why, found string) {
		out = append(out, programFinding{file, fset.Position(at).Line, found, why})
	}
	imports := map[string]string{} // local name -> import path
	osDotted := false
	for _, im := range f.Imports {
		p, _ := strconv.Unquote(im.Path.Value)
		local, known := "", true
		if im.Name != nil {
			local = im.Name.Name
		} else {
			local, known = packageName(p)
		}
		switch {
		case !known:
			if listed(p) {
				add(im.Pos(), whyUnnamed, "an import of "+p)
			}
		case local == ".":
			osDotted = osDotted || p == "os"
			if listed(p) || ownPackage(p) {
				add(im.Pos(), whyDot, "a dot import of "+p)
			}
		case local == "_":
			if listed(p) && !slices.Contains(list.names[p], "_") {
				add(im.Pos(), whyBlank, "a blank import of "+p)
			}
		default:
			imports[local] = p
		}
	}
	named := namedOtherwise(f)
	uses := map[string][]token.Pos{} // dialling name -> where
	ast.Inspect(f, func(n ast.Node) bool {
		if id, ok := n.(*ast.Ident); ok && osDotted && id.Name == "StartProcess" {
			add(id.Pos(), whyStart, "os.StartProcess")
		}
		sel, ok := n.(*ast.SelectorExpr)
		if !ok {
			return true
		}
		name, at := sel.Sel.Name, sel.Sel.Pos()
		p, certain := "", false // whether sel.X is certainly the package p
		if x, ok := sel.X.(*ast.Ident); ok {
			p = imports[x.Name]
			certain = p != "" && !named[x.Name]
		}
		switch {
		case p == "os" && name == "StartProcess":
			add(at, whyStart, "os.StartProcess")
		case p != "" && listed(p):
			if !slices.Contains(list.names[p], name) {
				add(at, whyName, p+"."+name)
			} else if dials(p, name) || !certain && dialMethod(name) {
				uses[name] = append(uses[name], at)
			}
		case certain && standardOrExempt(p):
		case dialMethod(name):
			uses[name] = append(uses[name], at)
		}
		return true
	})
	names := slices.Collect(maps.Keys(uses))
	for name := range list.dials {
		if uses[name] == nil {
			names = append(names, name)
		}
	}
	slices.Sort(names)
	for _, name := range names {
		got, want := uses[name], list.dials[name]
		var lines []string
		for _, at := range got {
			lines = append(lines, strconv.Itoa(fset.Position(at).Line))
		}
		switch {
		case len(got) > want:
			add(got[want], whyMore, fmt.Sprintf("%d uses of the dialling name %s (lines %s) where the list states %d", len(got), name, strings.Join(lines, ", "), want))
		case len(got) < want:
			out = append(out, programFinding{file, 0, fmt.Sprintf("%d uses of the dialling name %s where the list states %d", len(got), name, want), whyFewer})
		}
	}
	return out, nil
}

// shippedPackages is the module's packages the shipped program is built from
// under any build constraint: the command and all it imports, directly or not.
func shippedPackages(graph map[string][]string) []string {
	seen := map[string]bool{"cmd/solcharge": true}
	queue := []string{"cmd/solcharge"}
	for len(queue) > 0 {
		for _, n := range graph[queue[0]] {
			if !seen[n] {
				seen[n] = true
				queue = append(queue, n)
			}
		}
		queue = queue[1:]
	}
	return slices.Sorted(maps.Keys(seen))
}

// programFindings judges every non-test file of every package of the program
// under root against lists. A listed file that is not there has too few uses.
func programFindings(t *testing.T, root string, lists map[string]fileList) []programFinding {
	t.Helper()
	var out []programFinding
	judged := map[string]bool{}
	judge := func(rel string, src []byte) {
		got, err := judgeProgramFile(rel, src, lists[rel])
		if err != nil {
			t.Fatalf("%s: %v", rel, err)
		}
		out = append(out, got...)
	}
	for _, pkg := range shippedPackages(importGraphUnder(t, root)) {
		files, err := filepath.Glob(filepath.Join(root, filepath.FromSlash(pkg), "*.go"))
		if err != nil {
			t.Fatal(err)
		}
		for _, file := range files {
			if strings.HasSuffix(file, "_test.go") {
				continue
			}
			src, err := os.ReadFile(file)
			if err != nil {
				t.Fatal(err)
			}
			rel := path.Join(pkg, filepath.Base(file))
			judged[rel] = true
			judge(rel, src)
		}
	}
	for _, rel := range slices.Sorted(maps.Keys(lists)) {
		if !judged[rel] && len(lists[rel].dials) > 0 {
			judge(rel, []byte("package gone"))
		}
	}
	return out
}

// OBL-LOCAL-CORE-001.C2: the shipped program uses nothing its files' lists do
// not have, and the gate judges every package the toolchain builds it from, the
// command's own main.go included.
func TestTheShippedProgramUsesOnlyItsListedNames(t *testing.T) {
	for _, f := range programFindings(t, "../..", programLists) {
		t.Error(f)
	}
	judged := shippedPackages(importGraphUnder(t, "../.."))
	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	built := 0
	for _, pkg := range strings.Fields(string(out)) {
		if dir, ok := moduleDir(pkg); ok {
			built++
			if !slices.Contains(judged, dir) {
				t.Errorf("the program is built from %s, which the gate does not judge", dir)
			}
		}
	}
	if built < 20 {
		t.Fatalf("the toolchain lists only %d packages of the module", built)
	}
	for p, want := range packageNames {
		got, err := exec.Command("go", "list", "-f", "{{.Name}}", p).Output()
		if err != nil || strings.TrimSpace(string(got)) != want {
			t.Errorf("packageNames states %s for %s, but the toolchain says %q (%v)", want, p, got, err)
		}
	}
	without := maps.Clone(programLists)
	delete(without, "cmd/solcharge/main.go")
	got := programFindings(t, "../..", without)
	if len(got) == 0 || slices.ContainsFunc(got, func(f programFinding) bool { return f.file != "cmd/solcharge/main.go" }) {
		t.Errorf("without its list, main.go and only main.go should be refused: %v", got)
	}
}

// programWant is a finding a case expects: its line and what was found.
type programWant struct {
	line  int
	found string
}

func checkProgramFindings(t *testing.T, file string, got []programFinding, want []programWant) {
	t.Helper()
	if len(got) != len(want) {
		t.Errorf("%d findings, want %d: %v", len(got), len(want), got)
		return
	}
	for i, w := range want {
		at := file + ": "
		if w.line > 0 {
			at = fmt.Sprintf("%s:%d: ", file, w.line)
		}
		msg := got[i].String()
		if !strings.HasPrefix(msg, at+"found "+w.found) || !strings.Contains(msg, ". Refused: ") ||
			!strings.Contains(msg, "Instead: use only what the file's list already has, or change programLists") &&
				!strings.Contains(msg, "Instead: give the import an explicit alias") {
			t.Errorf("finding %d is %q, want it to start %q and say what to do", i, msg, at+"found "+w.found)
		}
	}
}

// OBL-LOCAL-CORE-001.C2: each way of sending the program gate covers is refused
// on its line, and the listed names, the packages that are not listed and a
// listed count of dials pass.
func TestTheProgramGateRefusesWhatAFileDoesNotList(t *testing.T) {
	list := fileList{
		names: map[string][]string{"net": {"Listen", "Dialer", "DialTimeout"}, "net/http": {"Server"}, "crypto/tls": {"_"},
			"example.org/x/go-thing": {"Do"}},
		dials: map[string]int{"Dialer": 1, "DialTimeout": 1, "DialContext": 1},
	}
	// the file as listed: lines 1 to 8
	const base = "package p\n\nimport \"net\"\n\nvar l = net.Listen\nvar d net.Dialer\nvar a = net.DialTimeout\nvar c = d.DialContext\n"
	judge := func(t *testing.T, src string, l fileList) []programFinding {
		t.Helper()
		got, err := judgeProgramFile("p.go", []byte(src), l)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	one := func(imports, expr string, want ...programWant) func(*testing.T) {
		return func(t *testing.T) {
			checkProgramFindings(t, "p.go", judge(t, "package p\n\nimport "+imports+"\n\nvar x = "+expr+"\n", fileList{}), want)
		}
	}
	t.Run("the file as listed", func(t *testing.T) { checkProgramFindings(t, "p.go", judge(t, base, list), nil) })
	for _, c := range []struct{ pkg, local, name string }{
		{"log/syslog", "syslog", "Dial"},
		{"net", "net", "ListenPacket"},
		{"net", "net", "ListenUDP"},
		{"net", "net", "FileConn"},
		{"net", "net", "Listen"},
		{"net/http", "http", "NewRequest"},
		{"net/smtp", "smtp", "SendMail"},
		{"net/textproto", "textproto", "Dial"},
		{"crypto/tls", "tls", "Dial"},
		{"os/exec", "exec", "Command"},
		{"syscall", "syscall", "Connect"},
		{"plugin", "plugin", "Open"},
		{"unsafe", "unsafe", "Pointer"},
		{"C", "C", "connect"},
		{"expvar", "expvar", "Publish"},
		{"golang.org/x/net/websocket", "websocket", "Dial"},
		{pahoPath, "mqtt", "NewClient"},
		{"example.org/x/send/v2", "send", "Now"},
		{"helper", "helper", "Send"},
		{"helper/sub", "sub", "Send"},
	} {
		unaliased := []programWant{{5, c.pkg + "." + c.name}}
		if _, known := packageName(c.pkg); !known {
			unaliased = []programWant{{3, "an import of " + c.pkg}}
			if dialMethod(c.name) {
				unaliased = append(unaliased, programWant{5, "1 uses of the dialling name " + c.name})
			}
		}
		t.Run("unlisted "+c.pkg+"."+c.name, one(strconv.Quote(c.pkg), c.local+"."+c.name, unaliased...))
		t.Run("aliased "+c.pkg+"."+c.name, one("z "+strconv.Quote(c.pkg), "z."+c.name, programWant{5, c.pkg + "." + c.name}))
	}
	for _, p := range []string{"net", "net/http", "crypto/tls", "os/exec", "syscall", "unsafe", "example.org/x/send", "helper"} {
		t.Run("dot import of "+p, one(". "+strconv.Quote(p), "1", programWant{3, "a dot import of " + p}))
		t.Run("blank import of "+p, one("_ "+strconv.Quote(p), "1", programWant{3, "a blank import of " + p}))
	}
	for _, p := range []string{strings.TrimSuffix(offSiteModule, "/"), offSiteModule + "internal/simcp"} {
		t.Run("dot import of the module's own "+p, one(". "+strconv.Quote(p), "1", programWant{3, "a dot import of " + p}))
	}
	t.Run("a required module under this module's path is not its own", func(t *testing.T) {
		read := requiredModules
		defer func() { requiredModules = read }()
		requiredModules = func() []string { return []string{offSiteModule + "helper"} }
		for _, c := range []struct {
			pkg  string
			want []programWant
		}{
			{"helper", []programWant{{5, offSiteModule + "helper.Send"}}},
			{"helper/sub", []programWant{{5, offSiteModule + "helper/sub.Send"}}},
			{"helpers", nil},
		} {
			one("z "+strconv.Quote(offSiteModule+c.pkg), "z.Send", c.want...)(t)
		}
	})
	t.Run("a listed blank import", func(t *testing.T) {
		checkProgramFindings(t, "p.go", judge(t, "package p\n\nimport _ \"crypto/tls\"\n", fileList{names: list.names}), nil)
	})
	t.Run("a listed path is still refused dot imported", func(t *testing.T) {
		checkProgramFindings(t, "p.go", judge(t, "package p\n\nimport . \"net/http\"\n", fileList{names: list.names}), []programWant{{3, "a dot import of net/http"}})
	})
	t.Run("a package known by another name than its path's", one(`"example.org/x/go-thing"`, "thing.Do",
		programWant{3, "an import of example.org/x/go-thing"}))
	t.Run("a dotless outside package's name is not guessed either", one(`"helper"`, "helper.Send",
		programWant{3, "an import of helper"}))
	t.Run("a listed one known by another name than its path's", func(t *testing.T) {
		checkProgramFindings(t, "p.go", judge(t, "package p\n\nimport \"example.org/x/go-thing\"\n\nvar x = thing.Do\n", list),
			[]programWant{{3, "an import of example.org/x/go-thing"}, {0, "0 uses of the dialling name DialContext where the list states 1"},
				{0, "0 uses of the dialling name DialTimeout where the list states 1"}, {0, "0 uses of the dialling name Dialer where the list states 1"}})
	})
	t.Run("an unstated name is not guessed from the path", func(t *testing.T) {
		src := "package p\n\nimport \"example.org/x/go-thing\"\n\nvar thing, x = 1, gothing.Do\n"
		l := fileList{names: map[string][]string{"example.org/x/go-thing": {"Do"}}}
		checkProgramFindings(t, "p.go", judge(t, src, l), []programWant{{3, "an import of example.org/x/go-thing"}})
	})
	for _, c := range []struct{ name, src string }{
		{"a variable", "var url dialer\nvar x = url.Dial\n"},
		{"a parameter", "func f(url dialer) { url.Dial() }\n"},
		{"a result", "func f() (url dialer) { url.Dial(); return }\n"},
		{"a receiver", "func (url dialer) f() { url.Dial() }\n"},
		{"a short declaration", "func f() { url := d(); url.Dial() }\n"},
		{"a range variable", "func f() { for _, url := range ds { url.Dial() } }\n"},
		{"a constant in another function", "func g() { const url = 1 }\nfunc f() { url.Dial() }\n"},
	} {
		t.Run("a dial on "+c.name+" with an import's name", func(t *testing.T) {
			got := judge(t, "package p\n\nimport \"net/url\"\n\n"+c.src, fileList{})
			if len(got) != 1 || !strings.HasPrefix(got[0].found, "1 uses of the dialling name Dial ") {
				t.Errorf("want the one dial counted, got %v", got)
			}
		})
	}
	t.Run("the name on what is certainly the package", one(`"net/url"`, "url.Dial"))
	t.Run("a selected name like the import's does not hide the package", one(`"net/url"`, "[]any{a.url, url.Dial}"))
	t.Run("a listed name on a value with a listed import's name is counted", func(t *testing.T) {
		src := "package p\n\nimport \"example.org/x/send\"\n"
		src = strings.Replace(src, "import ", "import send ", 1) + "\nfunc f(send dialer) { send.DialUp() }\n"
		l := fileList{names: map[string][]string{"example.org/x/send": {"DialUp"}}}
		checkProgramFindings(t, "p.go", judge(t, src, l), []programWant{{5, "1 uses of the dialling name DialUp "}})
	})
	t.Run("os.StartProcess", one(`"os"`, "os.StartProcess", programWant{5, "os.StartProcess"}))
	t.Run("os.StartProcess aliased", one(`o "os"`, "o.StartProcess", programWant{5, "os.StartProcess"}))
	t.Run("os.StartProcess dot imported", one(`. "os"`, "StartProcess", programWant{5, "os.StartProcess"}))
	t.Run("another name of os", one(`"os"`, "os.LookupEnv"))
	t.Run("another name of a dot import of os", one(`. "os"`, "Getenv"))
	for _, c := range []struct{ imports, expr string }{
		{`"net/url"`, "url.Parse"},
		{`"strings"`, "strings.ToUpper"},
		{`"path/filepath"`, "filepath.Join"},
		{`"math/rand/v2"`, "rand.Int"},
		{`"go.yaml.in/yaml/v3"`, "yaml.Unmarshal"},
		{`"github.com/Resident-X/solcharge/internal/core"`, "core.Decide"},
		{`"strings"`, "registry.Lookup"},
	} {
		t.Run("passes "+c.expr, one(c.imports, c.expr))
	}
	for _, call := range []string{"v.Dial", "v.DialContext", "v.LookupHost", "v.NewClient", "v.ListenPacket", "v.FileConn", "a.b.DialUDP"} {
		name := call[strings.LastIndex(call, ".")+1:]
		t.Run("a method "+call+" in a file that lists no dial", one(`"fmt"`, call, programWant{5, "1 uses of the dialling name " + name + " (lines 5) where the list states 0"}))
	}
	t.Run("a dial of one of the module's own packages", one(`"github.com/Resident-X/solcharge/internal/simcp"`, "simcp.Dial",
		programWant{5, "1 uses of the dialling name Dial (lines 5)"}))
	for _, c := range []struct {
		name, src string
		want      []programWant
	}{
		{"a second method use", base + "var e = d.DialContext\n", []programWant{{9, "2 uses of the dialling name DialContext (lines 8, 9) where the list states 1"}}},
		{"a second package use", base + "var e = net.DialTimeout\n", []programWant{{9, "2 uses of the dialling name DialTimeout (lines 7, 9) where the list states 1"}}},
		{"a listed dial gone", strings.Replace(base, "var c = d.DialContext\n", "", 1), []programWant{{0, "0 uses of the dialling name DialContext where the list states 1"}}},
	} {
		t.Run(c.name, func(t *testing.T) { checkProgramFindings(t, "p.go", judge(t, c.src, list), c.want) })
	}
	if got, err := judgeProgramFile("p.go", []byte("package p\nfunc {"), fileList{}); err == nil {
		t.Errorf("source that cannot be read was judged %v, want an error", got)
	}
}

// OBL-LOCAL-CORE-001.C2: a send added to a shipped file that may already dial is
// refused, so no file is exempt as a whole.
func TestTheProgramGateRefusesASendAddedToAShippedFile(t *testing.T) {
	for _, c := range []struct{ file, add, found string }{
		{"internal/simcp/simcp.go", "var _ = http.NewRequest", "net/http.NewRequest"},
		{"internal/simcp/simcp.go", "var _ = websocket.Dial", "2 uses of the dialling name Dial "},
		{"internal/ctlchan/ctlchan.go", "var _ = (&net.Dialer{}).DialContext", "2 uses of the dialling name DialContext "},
		{"internal/broker/broker.go", "var _ = mqtt.NewClient", "2 uses of the dialling name NewClient "},
		{"internal/ocpp/central.go", "var _ = http.Get", "net/http.Get"},
		{"cmd/solcharge/main.go", "var _ = net.ListenPacket", "net.ListenPacket"},
	} {
		src, err := os.ReadFile(filepath.Join("../..", filepath.FromSlash(c.file)))
		if err != nil {
			t.Fatal(err)
		}
		got, err := judgeProgramFile(c.file, append(src, "\n"+c.add+"\n"...), programLists[c.file])
		if err != nil {
			t.Fatal(err)
		}
		if !slices.ContainsFunc(got, func(f programFinding) bool {
			return strings.Contains(f.String(), ": found "+c.found) && f.line > 0
		}) {
			t.Errorf("%s with %q: want a finding of %q on a line, got %v", c.file, c.add, c.found, got)
		}
	}
}

// OBL-LOCAL-CORE-001.C2: the gate judges the command, every package it imports
// under any build constraint, and no test file or package it does not import; a
// listed dialling file that is gone is reported with both counts.
func TestTheProgramGateJudgesEveryFileTheProgramImports(t *testing.T) {
	root := t.TempDir()
	const run = "import \"os/exec\"\n\nvar x = exec.Command\n"
	mod := func(p string) string { return strconv.Quote(offSiteModule + p) }
	for rel, src := range map[string]string{
		"cmd/solcharge/main.go":        "package main\n\nimport _ " + mod("internal/a") + "\n",
		"cmd/solcharge/send.go":        "package main\n\n" + run,
		"cmd/solcharge/send_test.go":   "package main\n\n" + run,
		"internal/a/a.go":              "package a\n",
		"internal/a/a_windows.go":      "//go:build windows\n\npackage a\n\nimport _ " + mod("internal/b") + "\n",
		"internal/b/b.go":              "package b\n\n" + run,
		"internal/unimported/other.go": "package unimported\n\n" + run,
		"root.go":                      "package solcharge\n\n" + run,
		"internal/a/root.go":           "package a\n\nimport _ " + strconv.Quote(strings.TrimSuffix(offSiteModule, "/")) + "\n",
	} {
		file := filepath.Join(root, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte(src), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got := programFindings(t, root, map[string]fileList{"internal/gone/gone.go": {dials: map[string]int{"Dial": 1}}})
	var at []string
	for _, f := range got {
		at = append(at, fmt.Sprintf("%s:%d", f.file, f.line))
	}
	want := []string{"root.go:5", "cmd/solcharge/send.go:5", "internal/b/b.go:5", "internal/gone/gone.go:0"}
	if !slices.Equal(at, want) {
		t.Errorf("the gate refused %v, want %v: %v", at, want, got)
	}
}
