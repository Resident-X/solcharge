package ha_test

// The card's off-site check (PER-OWNER-001.C5, OBL-LOCAL-CORE-001.C2): it reads
// every script in the card directory, never running it, and finds what would
// let the card reach a host other than its own.
//
// It guards against an unnoticed change, not against disguise: escaped
// characters and names assembled from parts pass it. Nor does it cover
// assigning an object's data or a form's action in code, a worklet's addModule
// or a cache's add.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

type cardKind int

const (
	refusedName cardKind = iota
	refusedNameString
	otherHost
	unfixedAddress
	unreadableSource
	unreadableScript
	noCard
)

// cardAdvice is why each kind of finding is refused and what to do instead.
var cardAdvice = map[cardKind]struct{ why, instead string }{
	refusedName: {
		"the card may not use what can open a connection, load a resource or run code the check cannot read",
		`go through Home Assistant (this._hass.callService, callWS or callApi), or leave it out`,
	},
	refusedNameString: {
		`a string that is exactly this name can use it indirectly, as window["fetch"] does`,
		"word the string differently, or remove the indirect use",
	},
	otherHost: {
		`"//" can name another host, protocol-relative addresses included, and no host is allowed`,
		"use a same-host path such as /local/…, and put a link to an outside page in the documentation",
	},
	unfixedAddress: {
		"the card loads from here, and the literal text does not fix the host as the card's own",
		"write a same-host path, a # fragment or an image or font data: address, with any run-time part after a later slash",
	},
	unreadableSource: {
		"the check cannot read the script correctly past this point, so it cannot say what the script reaches",
		"terminate what is left open; after a closing brace, end the statement with ; before a regular expression, or put what is divided in parentheses",
	},
	unreadableScript: {
		"a script that was not read was not checked",
		"make it a readable file, or remove it from the card directory",
	},
	noCard: {
		"the shipped card was not checked",
		"restore the card, or point the check at where it moved",
	},
}

// cardFinding is one thing the check refuses. Its line is 0 where there is none.
type cardFinding struct {
	file  string
	line  int
	kind  cardKind
	found string
}

func (f cardFinding) String() string {
	at := f.file
	if f.line > 0 {
		at = fmt.Sprintf("%s:%d", f.file, f.line)
	}
	return fmt.Sprintf("%s: found %s. Refused: %s. Instead: %s.", at, f.found, cardAdvice[f.kind].why, cardAdvice[f.kind].instead)
}

var cardRefused = map[string]bool{
	"fetch": true, "Request": true, "XMLHttpRequest": true, "WebSocket": true, "WebSocketStream": true,
	"EventSource": true, "WebTransport": true, "RTCPeerConnection": true, "sendBeacon": true, "fetchLater": true,
	"import": true, "importScripts": true, "Worker": true, "SharedWorker": true, "Image": true, "Audio": true,
	"FontFace": true, "eval": true, "Function": true,
}

const (
	svgNamespace = "http://www.w3.org/2000/svg"
	// The names, as markup or code spells them, whose value the card loads.
	cardLoadingNames = `src|srcset|imageSrcset|poster|ping|formAction|href(?:\s*\.\s*baseVal)?`
	cardAssignment   = `\s*(\|\||&&|\?\?|\+)?=`
)

var (
	cardWord       = regexp.MustCompile(`[$_\p{L}\p{N}]+`)
	cardMember     = regexp.MustCompile(`\.\s*(` + cardLoadingNames + `)` + cardAssignment)
	cardKey        = regexp.MustCompile(`[{,]\s*(` + cardLoadingNames + `)\s*:`)
	cardComputed   = regexp.MustCompile("\\[\\s*[\"'`]")
	cardComputedOn = regexp.MustCompile(`^\s*\]` + cardAssignment)
	cardSetCall    = regexp.MustCompile(`\bsetAttribute(NS)?\s*\(`)
	cardNSBefore   = regexp.MustCompile(`(createElementNS\s*\(|\.\s*xmlns\s*=|[{,]\s*xmlns\s*:)\s*$`)
	cardXMLNS      = regexp.MustCompile(`((?:^|[\s"'\x00])xmlns(?::[\w-]+)?\s*=\s*["']?)` + regexp.QuoteMeta(svgNamespace) + `(["'\s>)]|$)`)
	cardData       = regexp.MustCompile(`(?i)data:(?:image|font)/[\w.+\x00-]*((?:;[\w.+\x00-]+(?:=[\w.+"\x00-]*)?)*),`)
	cardDataKind   = regexp.MustCompile(`(?i)^data:(?:image|font)/`)
	cardBase64     = regexp.MustCompile(`^[A-Za-z0-9+/=\x00]*`)
	cardCSS        = regexp.MustCompile(`(?i)url\(|image-set\(|@import`)
	cardRunTimeW   = regexp.MustCompile(`^\s*\x00[wx]\s*$`)
	cardLoadingOne = regexp.MustCompile(`^(?:` + cardLoadingNames + `)$`)
)

// cardJudge is the reading of one script and what it has found so far.
type cardJudge struct {
	file, src string
	read      *jsRead
	code      string
	quotedAt  map[int]jsQuoted
	findings  []cardFinding
}

// judgeCard is what the check refuses in one script's source.
func judgeCard(file, src string) []cardFinding {
	j := &cardJudge{file: file, src: src, read: newJSRead(src), quotedAt: map[int]jsQuoted{}}
	if _, err := jsScan(src, 0, false, j.read); err != nil {
		var at jsError
		errors.As(err, &at)
		j.add(at.at, unreadableSource, at.what)
		return j.findings
	}
	j.code = string(j.read.code)
	for _, l := range j.read.literals {
		j.quotedAt[l.at] = l
	}
	j.names()
	for _, l := range j.read.literals {
		j.literal(l)
	}
	j.assignments()
	slices.SortStableFunc(j.findings, func(a, b cardFinding) int { return a.line - b.line })
	return j.findings
}

func (j *cardJudge) add(at int, kind cardKind, found string) {
	j.findings = append(j.findings, cardFinding{j.file, 1 + strings.Count(j.src[:min(at, len(j.src))], "\n"), kind, found})
}

func (j *cardJudge) names() {
	for _, m := range cardWord.FindAllStringIndex(j.code, -1) {
		if name := j.code[m[0]:m[1]]; cardRefused[name] {
			j.add(m[0], refusedName, "a use of "+name+" in code")
		}
	}
}

// literal judges one literal's text: as a name, for another host, and for the
// addresses its markup and styles load.
func (j *cardJudge) literal(l jsQuoted) {
	if cardRefused[l.text] {
		j.add(l.at, refusedNameString, `the string "`+l.text+`"`)
	}
	at := func(i int) int {
		if i < len(l.offs) {
			return l.offs[i]
		}
		return l.end - 1
	}
	if !j.namespaceArgument(l) {
		masked := maskExempt(l.text)
		for i := 0; ; i += 2 {
			n := strings.Index(masked[i:], "//")
			if n < 0 {
				break
			}
			i += n
			j.add(at(i), otherHost, fmt.Sprintf(`"//" in the string %q`, shown(l.text[i:])))
		}
	}
	if cardDataAddress(l.text) {
		return // an address, not markup or styles
	}
	for _, a := range append(markupAddresses(l.text), styleAddresses(l.text)...) {
		j.address(at(a.at), a.name, a.value)
	}
}

// namespaceArgument reports the SVG namespace given where it names a namespace:
// to createElementNS, or as the value of xmlns.
func (j *cardJudge) namespaceArgument(l jsQuoted) bool {
	if l.text != svgNamespace {
		return false
	}
	before := j.code[max(0, l.at-200):l.at]
	if cardNSBefore.MatchString(before) {
		return true
	}
	comma := strings.TrimRight(j.code[:l.at], " \t\r\n")
	if !strings.HasSuffix(comma, ",") {
		return false
	}
	end := len(strings.TrimRight(strings.TrimSuffix(comma, ","), " \t\r\n"))
	return slices.ContainsFunc(j.read.literals, func(p jsQuoted) bool { return p.end == end && p.text == "xmlns" })
}

// cardDataAddress reports an image or font data: address.
func cardDataAddress(s string) bool {
	return cardDataKind.MatchString(strings.TrimLeft(s, cardSpace))
}

// maskExempt blanks what may hold "//" without naming a host: the payload of an
// image or font data: address, and the SVG namespace as an xmlns value.
func maskExempt(text string) string {
	out := []byte(text)
	for _, m := range cardData.FindAllStringSubmatchIndex(text, -1) {
		if m[0] > 0 && (isJSWord(text[m[0]-1]) || text[m[0]-1] == '-') {
			continue
		}
		before, rest := strings.TrimRight(text[:m[0]], " \t\r\n\f"), text[m[1]:]
		end := strings.IndexAny(rest, " \t\r\n\f") // in a list or in prose
		switch {
		case strings.Contains(strings.ToLower(text[m[2]:m[3]]), ";base64"):
			end = len(cardBase64.FindString(rest))
		case before == "":
			end = len(rest)
		case strings.HasSuffix(before, `"`) || strings.HasSuffix(before, `'`):
			end = strings.IndexByte(rest, before[len(before)-1])
		case strings.HasSuffix(strings.ToLower(before), "url("):
			end = strings.IndexByte(rest, ')')
		case strings.HasSuffix(before, "="):
			end = strings.IndexAny(rest, " \t\r\n\f>")
		}
		if end < 0 {
			end = len(rest)
		}
		for i := m[1]; i < m[1]+end; i++ {
			out[i] = '_'
		}
	}
	return cardXMLNS.ReplaceAllString(string(out), "${1}"+strings.Repeat("_", len(svgNamespace))+"${2}")
}

// cardAddress is one value the card loads from, as its literal fixes it: a NUL
// stands for each run-time part.
type cardAddress struct {
	name, value string
	at          int // its offset in the literal's text
}

const cardSpace = " \t\r\n\f"

func skipSpace(s string, i int) int {
	for i < len(s) && strings.IndexByte(cardSpace, s[i]) >= 0 {
		i++
	}
	return i
}

// quotedOrBare reads the value at i: quoted to its quote, or bare up to one of
// stop. A value the text ends inside goes on at run time.
func quotedOrBare(s string, i int, stop string) (value string, next int) {
	if i < len(s) && (s[i] == '"' || s[i] == '\'') {
		if n := strings.IndexByte(s[i+1:], s[i]); n >= 0 {
			return s[i+1 : i+1+n], i + n + 2
		}
		return s[i+1:] + "\x00", len(s)
	}
	if n := strings.IndexAny(s[i:], stop); n >= 0 {
		return s[i : i+n], i + n
	}
	return s[i:] + "\x00", len(s)
}

func markupLoads(tag, name string) bool {
	switch name {
	case "src", "srcset", "imagesrcset", "poster", "ping", "formaction":
		return true
	case "href", "xlink:href":
		return tag == "" || tag == "link" || tag == "image" || tag == "use" // "": the text does not show the element
	case "data":
		return tag == "object"
	case "action":
		return tag == "form"
	}
	return false
}

// markupAddresses is the values of the loading attributes in the text, whole
// markup or a fragment of it.
func markupAddresses(s string) []cardAddress {
	const ends = cardSpace + "\"'<>/=\x00"
	var out []cardAddress
	tag, inText := "", false
	for i := 0; i < len(s); {
		c := s[i]
		letter := c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
		switch {
		case c == '<' && i+1 < len(s) && strings.IndexByte(cardSpace+"=\"'", s[i+1]) < 0:
			n := strings.IndexAny(s[i+1:], ends)
			if n < 0 {
				n = len(s) - i - 1
			}
			tag, inText = strings.ToLower(s[i+1:i+1+n]), false
			i += n + 1
		case c == '>':
			inText = true
			i++
		case !inText && letter && (i == 0 || strings.IndexByte(cardSpace+"\"'/\x00", s[i-1]) >= 0):
			n := strings.IndexAny(s[i:], ends)
			if n < 0 {
				n = len(s) - i
			}
			name := strings.ToLower(s[i : i+n])
			i += n
			eq := skipSpace(s, i)
			if eq >= len(s) || s[eq] != '=' {
				continue
			}
			at := skipSpace(s, eq+1)
			value, next := quotedOrBare(s, at, cardSpace+">")
			i = next
			if markupLoads(tag, name) {
				out = append(out, cardAddress{name, value, at})
			}
		default:
			i++
		}
	}
	return out
}

// styleAddresses is what url(, image-set( and @import name in the text.
func styleAddresses(s string) []cardAddress {
	var out []cardAddress
	for _, m := range cardCSS.FindAllStringIndex(s, -1) {
		name, at := strings.ToLower(s[m[0]:m[1]]), skipSpace(s, m[1])
		switch name {
		case "url(":
			if m[0] > 0 && isJSWord(s[m[0]-1]) {
				continue
			}
			value, _ := quotedOrBare(s, at, cardSpace+")")
			out = append(out, cardAddress{name, value, at})
		case "@import":
			if at >= len(s) || s[at] == 0 {
				out = append(out, cardAddress{name, "\x00", at})
			} else if s[at] == '"' || s[at] == '\'' {
				value, _ := quotedOrBare(s, at, "")
				out = append(out, cardAddress{name, value, at})
			}
		default:
			out = append(out, imageSetAddresses(s, m[1])...)
		}
	}
	return out
}

// imageSetAddresses is the strings and run-time parts that open a candidate of
// the image-set( whose arguments start at i; its url( candidates are read as
// url( anywhere.
func imageSetAddresses(s string, i int) []cardAddress {
	var out []cardAddress
	depth, opens := 0, true
	for i < len(s) {
		c := s[i]
		switch {
		case c == '"' || c == '\'':
			value, next := quotedOrBare(s, i, "")
			if depth == 0 && opens {
				out = append(out, cardAddress{"image-set(", value, i})
			}
			i, opens = next, false
			continue
		case c == '(':
			depth++
		case c == ')' && depth == 0:
			return out
		case c == ')':
			depth--
		case c == ',' && depth == 0:
			i, opens = i+1, true
			continue
		case c == 0 && depth == 0 && opens:
			out = append(out, cardAddress{"image-set(", "\x00", i})
		}
		if strings.IndexByte(cardSpace, c) < 0 {
			opens = false
		}
		i++
	}
	return append(out, cardAddress{"image-set(", "\x00", len(s)})
}

// cardCandidates is each address in a value: a srcset lists several with their
// descriptors, a ping several apart.
func cardCandidates(name, value string) []string {
	switch strings.ToLower(name) {
	case "ping":
		return strings.Fields(value)
	case "srcset", "imagesrcset":
	default:
		return []string{value}
	}
	var out []string
	for rest := strings.TrimLeft(value, cardSpace+","); rest != ""; rest = strings.TrimLeft(rest, cardSpace+",") {
		end := strings.IndexAny(rest, cardSpace)
		if end < 0 {
			end = len(rest)
		}
		url := rest[:end]
		rest = rest[end:]
		if trimmed := strings.TrimRight(url, ","); trimmed != url {
			out = append(out, trimmed)
			continue
		}
		out = append(out, url)
		descriptor, after, _ := strings.Cut(rest, ",")
		rest = after
		// A run-time part among the descriptors could add an address.
		if strings.Contains(descriptor, "\x00") && !cardRunTimeW.MatchString(descriptor) {
			out = append(out, "\x00")
		}
	}
	return out
}

// ownHost reports an address whose literal text fixes its host as the card's
// own, or loads nothing from a host.
func ownHost(address string) bool {
	a := strings.ReplaceAll(strings.Trim(address, cardSpace), `\`, "/")
	fixed, _, runTime := strings.Cut(a, "\x00")
	switch {
	case strings.HasPrefix(a, "#") || cardDataAddress(a):
		return true
	case strings.HasPrefix(a, "//"):
		return false
	case strings.HasPrefix(a, "/"):
		return !runTime || len(fixed) > 1
	}
	switch i := strings.IndexAny(fixed, ":/?#"); {
	case i < 0:
		return !runTime
	default:
		return fixed[i] != ':'
	}
}

func shown(s string) string {
	s = strings.ReplaceAll(s, "\x00", "${…}")
	if r := []rune(s); len(r) > 60 {
		return string(r[:60]) + "…"
	}
	return s
}

func (j *cardJudge) address(at int, name, value string) {
	for _, c := range cardCandidates(name, value) {
		if !ownHost(c) {
			j.add(at, unfixedAddress, fmt.Sprintf("the %s address %q", name, shown(c)))
		}
	}
}

// assignments judges the code that assigns or sets a loading name.
func (j *cardJudge) assignments() {
	for _, m := range cardMember.FindAllStringSubmatchIndex(j.code, -1) {
		if m[1] < len(j.code) && (j.code[m[1]] == '=' || j.code[m[1]] == '>') {
			continue // a comparison
		}
		appends := m[4] >= 0 && j.code[m[4]:m[5]] == "+"
		j.assigned(j.code[m[2]:m[3]], m[1], appends)
	}
	for _, m := range cardKey.FindAllStringSubmatchIndex(j.code, -1) {
		j.assigned(j.code[m[2]:m[3]], m[1], false)
	}
	for _, m := range cardComputed.FindAllStringIndex(j.code, -1) {
		l, ok := j.quotedAt[m[1]-1]
		if !ok || !cardLoadingOne.MatchString(l.text) {
			continue
		}
		on := cardComputedOn.FindStringSubmatchIndex(j.code[l.end:])
		if on == nil || strings.HasPrefix(j.code[l.end+on[1]:], "=") {
			continue
		}
		j.assigned(l.text, l.end+on[1], on[2] >= 0 && j.code[l.end+on[2]:l.end+on[3]] == "+")
	}
	for _, m := range cardSetCall.FindAllStringSubmatchIndex(j.code, -1) {
		args := j.arguments(m[1])
		name := 0
		if m[2] >= 0 {
			name = 1 // setAttributeNS(namespace, name, value)
		}
		if len(args) < name+2 {
			continue
		}
		l, ok := j.quotedAt[skipSpace(j.code, args[name])]
		if attr := strings.ToLower(l.text); ok && markupLoads("", attr) {
			j.assigned(attr, args[name+1], false)
		}
	}
}

// arguments is where each argument of the call starts, i being just past its
// opening parenthesis.
func (j *cardJudge) arguments(i int) []int {
	out := []int{i}
	for depth := 0; i < len(j.code); i++ {
		switch j.code[i] {
		case '(', '[', '{':
			depth++
		case ')', ']', '}':
			if depth == 0 {
				return out
			}
			depth--
		case ',':
			if depth == 0 {
				out = append(out, i+1)
			}
		}
	}
	return out
}

// assigned judges the value code gives a loading name from offset i. Only a
// literal fixes anything, and what follows it is a run-time part.
func (j *cardJudge) assigned(name string, i int, appends bool) {
	i = skipSpace(j.code, i)
	l, ok := j.quotedAt[i]
	if !ok || appends {
		j.add(i, unfixedAddress, "a value for "+name+" that is not written out")
		return
	}
	value := l.text
	if !j.ends(l.end) {
		value += "\x00"
	}
	j.address(i, name, value)
}

// ends reports that the expression ending at i goes no further.
func (j *cardJudge) ends(i int) bool {
	next := skipSpace(j.code, i)
	if next == len(j.code) || strings.IndexByte(";),}]:", j.code[next]) >= 0 {
		return true
	}
	return strings.Contains(j.code[i:next], "\n") && strings.IndexByte("+-*/%.[(`?&|^=<>!", j.code[next]) < 0
}

// judgeCardDir is what the check refuses in every script the directory holds.
func judgeCardDir(dir string) []cardFinding {
	var out []cardFinding
	card := false
	base := filepath.Base(dir)
	// The walk goes on past what it cannot read, which is a finding.
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		rel, relErr := filepath.Rel(dir, p)
		if relErr != nil {
			rel = p
		}
		name := path.Join(base, filepath.ToSlash(rel))
		if err != nil {
			out = append(out, cardFinding{file: name, kind: unreadableScript, found: "what could not be read (" + err.Error() + ")"})
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if d.IsDir() || ext != ".js" && ext != ".mjs" && ext != ".cjs" {
			return nil
		}
		card = card || rel == filepath.Base(cardPath)
		b, err := os.ReadFile(p)
		if err != nil {
			out = append(out, cardFinding{file: name, kind: unreadableScript, found: "a script that could not be read (" + err.Error() + ")"})
			return nil
		}
		out = append(out, judgeCard(name, string(b))...)
		return nil
	})
	if !card {
		out = append(out, cardFinding{file: base, kind: noCard, found: "no " + filepath.Base(cardPath) + " in the directory"})
	}
	return out
}

// cardWant is a finding a case expects: its line, kind and part of what was
// found.
type cardWant struct {
	line  int
	kind  cardKind
	found string
}

// cardAdviceWant is, for each kind, words of why it is refused and of what to
// do instead, stated here so a finding that loses either part fails.
var cardAdviceWant = map[cardKind][2]string{
	refusedName:       {"open a connection, load a resource or run code", "go through Home Assistant"},
	refusedNameString: {"use it indirectly", "word the string differently"},
	otherHost:         {"can name another host", "use a same-host path"},
	unfixedAddress:    {"does not fix the host as the card's own", "write a same-host path"},
	unreadableSource:  {"cannot read the script correctly", "terminate what is left open"},
	unreadableScript:  {"was not checked", "make it a readable file"},
	noCard:            {"was not checked", "restore the card"},
}

// checkCardFindings fails unless got is exactly want, each message naming the
// file, the line where there is one, what was found, why and what to do.
func checkCardFindings(t *testing.T, file string, got []cardFinding, want []cardWant) {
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
		advice := cardAdviceWant[w.kind]
		if got[i].kind != w.kind || !strings.HasPrefix(msg, at+"found ") || !strings.Contains(got[i].found, w.found) ||
			!strings.Contains(msg, got[i].found) || !strings.Contains(msg, advice[0]) || !strings.Contains(msg, advice[1]) {
			t.Errorf("finding %d is %q (kind %d), want line %d, kind %d, finding %q, why %q, instead %q",
				i, msg, got[i].kind, w.line, w.kind, w.found, advice[0], advice[1])
		}
	}
}

type cardCase struct {
	name, src string
	want      []cardWant
}

func runCardCases(t *testing.T, cases []cardCase) {
	t.Helper()
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			checkCardFindings(t, "card.js", judgeCard("card.js", c.src), c.want)
		})
	}
}

// PER-OWNER-001.C5: what opens a connection, loads or runs code is refused in
// code and as a string, whatever the address.
func TestCardOffSiteRefusedNames(t *testing.T) {
	var cases []cardCase
	for _, name := range strings.Fields("fetch Request XMLHttpRequest WebSocket WebSocketStream EventSource WebTransport " +
		"RTCPeerConnection sendBeacon fetchLater import importScripts Worker SharedWorker Image Audio FontFace eval Function") {
		cases = append(cases,
			cardCase{name + " in code", "const a = 1;\nx = window." + name + ";", []cardWant{{2, refusedName, "a use of " + name}}},
			cardCase{name + " as a string", "const a = 1;\nwindow[\"" + name + "\"](u);", []cardWant{{2, refusedNameString, `"` + name + `"`}}},
		)
	}
	cases = append(cases,
		cardCase{"a relative fetch", `fetch("/api/states");`, []cardWant{{1, refusedName, "fetch"}}},
		cardCase{"in a template's expression", "f() { return `<b>\n${await fetch(u)}</b>`; }", []cardWant{{2, refusedName, "fetch"}}},
		cardCase{"a spread", "f(...fetch(u));", []cardWant{{1, refusedName, "fetch"}}},
		cardCase{"a longer name", `this._fetched = prefetch(Requests, imported, "Request command", "Grid import", "fetch ");`, nil},
		cardCase{"a name in a comment", "// fetch new WebSocket(\"//example.org\")\n/* import eval */ let a;", nil},
		cardCase{"a name in a regular expression", `const r = /fetch|eval/g;`, nil},
	)
	runCardCases(t, cases)
}

// OBL-LOCAL-CORE-001.C2: "//" in a literal is refused whatever the host, and
// home automation's calls and the card's own resources pass.
func TestCardOffSiteOtherHosts(t *testing.T) {
	host := func(line int) []cardWant { return []cardWant{{line, otherHost, `"//"`}} }
	both := []cardWant{{1, otherHost, `"//"`}, {1, unfixedAddress, "example.org"}}
	runCardCases(t, []cardCase{
		{"an absolute address", `const u = "https://example.org/x";`, host(1)},
		{"a protocol-relative address", `const u = "//example.org/x";`, host(1)},
		{"a host the repository allows", `const u = "https://github.com/x";`, host(1)},
		{"a socket's address built at run time", `const u = "wss:" + "//" + h;`, host(1)},
		{"a plain link to an outside page", "x = `<a href=\"https://example.org\">docs</a>`;", host(1)},
		{"an address on a template's later line", "x = `<p>\n</p>\n<i>//example.org</i>`;", host(3)},
		{"an address in a style block", "const STYLE = `<style>\n  a { background: url(//example.org/a.png); }\n</style>`;",
			[]cardWant{{2, otherHost, `"//"`}, {2, unfixedAddress, "//example.org/a.png"}}},
		{"an outside address navigated to", `window.open("https://example.org");`, host(1)},
		{"a protocol-relative image", `x = '<img src="//example.org/a.png">';`, both},
		{"service calls", `this._hass.callService("text", "set_value", {entity_id: id, value: v}); this._hass.callWS({type: "x"}); this._hass.callApi("GET", "states");`, nil},
		{"navigating without an address", `window.open(u, "_blank"); location.assign(u);`, nil},
		{"an inline style and SVG", "x = `<div style=\"width: ${w}%\"><svg xmlns=\"http://www.w3.org/2000/svg\"><path d=\"M0/0\"/></svg></div>`;", nil},
		{"the namespace unquoted", `x = "<svg xmlns=http://www.w3.org/2000/svg>";`, nil},
		{"the namespace to createElementNS", `document.createElementNS("http://www.w3.org/2000/svg", "path");`, nil},
		{"the namespace set as xmlns", `e.setAttribute("xmlns", "http://www.w3.org/2000/svg");`, nil},
		{"the namespace as a src", `i.src = "http://www.w3.org/2000/svg";`,
			[]cardWant{{1, otherHost, `"//"`}, {1, unfixedAddress, "www.w3.org"}}},
		{"the namespace in a src attribute", `x = '<img src="http://www.w3.org/2000/svg">';`,
			[]cardWant{{1, otherHost, `"//"`}, {1, unfixedAddress, "www.w3.org"}}},
		{"the namespace on its own", `const ns = "http://www.w3.org/2000/svg";`, host(1)},
		{"the namespace as a second argument", `f(a, "http://www.w3.org/2000/svg");`, host(1)},
		{"a longer namespace", `x = '<svg xmlns="http://www.w3.org/2000/svg.example.org">';`, host(1)},
		{"an image data: payload", `x = '<img src="data:image/png;base64,iVBO////">';`, nil},
		{"run-time parts of an image data: address", "x = `<img src=\"data:image/${ext};base64,${head}////\">`;", nil},
		{"an image data: payload assigned", `i.src = "data:image/svg+xml,<svg xmlns='x'>//</svg>";`, nil},
		{"a font data: payload", "x = `@font-face { src: url(data:font/woff2;base64,d09G//8) }`;", nil},
		{"a quoted data: payload", "x = `a { background: url(\"data:image/svg+xml;utf8,<svg a='//'/>\") }`;", nil},
		{"after a data: payload", `x = '<img src="data:image/png;base64,AA" alt="//example.org">';`, host(1)},
		{"another data: kind", `const u = "data:text/html,<a href=//example.org>";`, host(1)},
		{"a same-host image path", "x = `<img src=\"/local/a.png\">`;", nil},
	})
}

// PER-OWNER-001.C5: a loading position passes only when its literal text fixes
// the host as the card's own or loads nothing from a host.
func TestCardOffSiteLoadingPositions(t *testing.T) {
	bad := func(found string) []cardWant { return []cardWant{{1, unfixedAddress, found}} }
	markup := func(s string) string { return "x = `" + s + "`;" }
	var cases []cardCase
	for _, c := range []struct{ name, pre, post string }{
		{"src", `<img src="`, `">`},
		{"an unquoted src", `<img src=`, `>`},
		{"srcset", `<img srcset="/a.png 1x, `, ` 2x">`},
		{"imagesrcset", `<link imagesrcset="`, ` 1x">`},
		{"poster", `<video poster="`, `">`},
		{"ping", `<a ping="/p `, `">`},
		{"formaction", `<button formaction="`, `">`},
		{"a link's href", `<link rel="stylesheet" href="`, `">`},
		{"an image's href", `<image href="`, `"/>`},
		{"a use's href", `<use xlink:href="`, `"/>`},
		{"an href with no element shown", ` href="`, `"`},
		{"an object's data", `<object data="`, `">`},
		{"a form's action", `<form action="`, `">`},
		{"url(", `a { background: url(`, `) }`},
		{"a quoted url(", `a { background: url('`, `') }`},
		{"image-set(", `a { background: image-set("/a.png" 1x, "`, `" 2x) }`},
		{"@import", `@import "`, `";`},
	} {
		cases = append(cases,
			cardCase{c.name + " set at run time", markup(c.pre + "${u}" + c.post), bad("${…}")},
			cardCase{c.name + " with another scheme", markup(c.pre + "blob:x" + c.post), bad("blob:x")},
			cardCase{c.name + " on the card's host", markup(c.pre + "/local/a" + c.post), nil},
		)
	}
	for _, c := range []struct {
		address string
		ok      bool
	}{
		{"#${id}", true}, {"data:image/png;base64,${d}", true}, {"data:font/woff2;base64,AA", true}, {"a.png", true},
		{"./${n}", true}, {"img/${n}.png", true}, {"/a${n}", true}, {"/local/${n}", true}, {"?v=${n}", true}, {"", true},
		{"/${n}", false}, {"icon-${n}.png", false}, {"ht${n}", false}, {"data:${m};base64,AA", false},
		{"data:image${m}", false}, {"data:text/css,a", false}, {"javascript:x", false}, {`/\\example.org`, false},
	} {
		want := bad("src address")
		if c.ok {
			want = nil
		}
		cases = append(cases, cardCase{"the address " + c.address, markup(`<img src="` + c.address + `">`), want})
	}
	cases = append(cases,
		cardCase{"an anchor's href set at run time", markup(`<a title="a>b" href="${u}">x</a>`), nil},
		cardCase{"a data- attribute", markup(`<img data-src="${u}">`), nil},
		cardCase{"another element's data and action", markup(`<p data="${u}" action="${u}">`), nil},
		cardCase{"words in the text", markup(`<p>src=${u}</p>`), nil},
		cardCase{"an attribute after a run-time element", markup(`<p></p><${t} src="${u}">`), bad("src address")},
		cardCase{"markup split by concatenation", `x = '<img src="' + u + '">';`, bad("src address")},
		cardCase{"url( split by concatenation", `s.background = "url(" + u + ")";`, bad("url( address")},
		cardCase{"url( of an empty value", `const s = "blob url() and curl(x:y)";`, nil},
		cardCase{"url( of a fragment", markup(`<path fill="url(#a)"/>`), nil},
		cardCase{"image-set( opening at run time", markup(`a { b: image-set(${s} 1x) }`), bad("image-set( address")},
		cardCase{"image-set( split by concatenation", `s.b = "image-set('/a.png' 1x, " + u;`, bad("image-set( address")},
		cardCase{"@import of url( at run time", markup(`@import url(${u});`), bad("url( address")},
		cardCase{"@import at run time", `s = "@import " + u;`, bad("@import address")},
		cardCase{"a run-time width", markup(`<img srcset="/a.png ${w}w">`), nil},
		cardCase{"a run-time descriptor", markup(`<img srcset="/a.png 1x ${more}">`), bad("${…}")},
	)
	for _, lhs := range []string{"i.src =", "i.srcset =", "i.imageSrcset =", "v.poster =", "a.ping =", "b.formAction =",
		"a.href =", "location.href =", "a.href.baseVal =", "i[\"src\"] =", "i.src ||=", "({src:", "Object.assign(i, {a, href:"} {
		end := ";"
		if strings.Contains(lhs, "{") {
			end = "});"
		}
		cases = append(cases,
			cardCase{lhs + " a run-time value", lhs + " u" + end, bad("not written out")},
			cardCase{lhs + " a same-host path", lhs + " \"/local/a\"" + end, nil},
		)
	}
	for _, call := range []string{`e.setAttribute("src", `, `e.setAttribute("href", `, `e.setAttributeNS(null, "xlink:href", `} {
		cases = append(cases,
			cardCase{call + " a run-time value", call + "u);", bad("not written out")},
			cardCase{call + " a same-host path", call + "\"/local/a\");", nil},
		)
	}
	cases = append(cases,
		cardCase{"a literal with a run-time tail", `i.src = "/" + u;`, bad(`address "/${…}"`)},
		cardCase{"a literal fixed before its tail", `i.src = "/local/" + u;`, nil},
		cardCase{"a tail on the next line", "i.src = \"/\"\n  + u;", bad("src address")},
		cardCase{"no semicolon", "i.src = \"a.png\"\ni.alt = \"\";", nil},
		cardCase{"appending", `i.src += "/a";`, bad("not written out")},
		cardCase{"a srcset that adds a host", `i.srcset = "data:image/png,a 1x, x:y 2x";`, bad(`"x:y"`)},
		cardCase{"comparing", `if (i.src === u || a.href !== v || b.src == w) {}`, nil},
		cardCase{"reading", `const s = i.src, h = a["href"]; e.setAttribute("title", u); e.getAttribute("src");`, nil},
		cardCase{"a form's action and an object's data in code", `f.action = u; o.data = u;`, nil},
	)
	runCardCases(t, cases)
}

// OBL-LOCAL-CORE-001.C2: the check reads the script correctly or fails it, so
// nothing hides behind a misread quote or backtick.
func TestCardOffSiteReadsCorrectlyOrFails(t *testing.T) {
	call := []cardWant{{2, refusedName, "fetch"}}
	unread := func(line int, what string) []cardWant { return []cardWant{{line, unreadableSource, what}} }
	var cases []cardCase
	for _, before := range []string{"return", "typeof", "instanceof", "in", "of", "new", "delete", "void", "throw", "case", "do",
		"else", "yield", "await", "default", "extends", "if (a)", "while (f(a))", "for (;;)", "for await (const a of b)",
		"a = b /", "a = +", "a+++", "=>", "{"} {
		cases = append(cases, cardCase{"a regular expression after " + before, "x " + before + " /[\"`]/.test(s);\nfetch(u);", call})
	}
	for _, before := range []string{"a++", "a--", "a", "a.return", "a.if(b)", "this.#of", "f(a)", "await (a)", "a[0]", "1.", `"s"`, "`t`", "/r/g"} {
		cases = append(cases, cardCase{"a division after " + before, "a;\nx = " + before + " / 2; fetch(u); y = \"`/\";", call})
	}
	cases = append(cases,
		cardCase{"a slash after a closing brace", "const a = 1;\nif (b) {} /\"/.test(s); fetch(u);", unread(2, "a slash after a closing brace")},
		cardCase{"a comment after a closing brace", "if (b) {} // \"\n{} /* ' */\nfetch(u);", []cardWant{{3, refusedName, "fetch"}}},
		cardCase{"an unterminated string", "a;\nb = \"x\nfetch(u);\";", unread(2, "unterminated string")},
		cardCase{"an unterminated string at the end", `b = 'x\`, unread(1, "unterminated string")},
		cardCase{"an unterminated template", "a;\nb = `x\n\n", unread(2, "unterminated template literal")},
		cardCase{"an unterminated template expression", "b = `${a", unread(1, "unterminated template expression")},
		cardCase{"an unterminated regular expression", "a;\nb = /x\ny/;", unread(2, "unterminated regular expression")},
		cardCase{"an unterminated comment", "a;\n/* x", unread(2, "unterminated comment")},
		cardCase{"an unterminated literal inside a template", "b = `\n${\"x}`;", unread(2, "unterminated string")},
	)
	runCardCases(t, cases)
}

// PER-OWNER-001.C5: every script the card directory holds is judged, and a
// directory the check cannot judge fails.
func TestCardOffSiteJudgesEveryScript(t *testing.T) {
	card := filepath.Base(cardPath)
	write := func(t *testing.T, p, s string) {
		t.Helper()
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	dirWith := func(t *testing.T, files map[string]string) string {
		t.Helper()
		dir := filepath.Join(t.TempDir(), "ha-card")
		for name, s := range files {
			write(t, filepath.Join(dir, name), s)
		}
		return dir
	}
	t.Run("a second script", func(t *testing.T) {
		for _, second := range []string{"helper.js", "lib/helper.mjs", "helper.CJS"} {
			dir := dirWith(t, map[string]string{card: "let a;", second: "let a;\nfetch(u);", "notes.md": "fetch"})
			checkCardFindings(t, "ha-card/"+second, judgeCardDir(dir), []cardWant{{2, refusedName, "fetch"}})
		}
	})
	t.Run("no card", func(t *testing.T) {
		checkCardFindings(t, "ha-card", judgeCardDir(dirWith(t, map[string]string{"other.js": "let a;"})), []cardWant{{0, noCard, "no " + card}})
	})
	t.Run("no directory", func(t *testing.T) {
		got := judgeCardDir(filepath.Join(t.TempDir(), "ha-card"))
		checkCardFindings(t, "ha-card", got, []cardWant{{0, unreadableScript, "could not be read"}, {0, noCard, "no " + card}})
	})
	t.Run("a script that cannot be read", func(t *testing.T) {
		dir := dirWith(t, map[string]string{card: "let a;"})
		if err := os.Symlink(filepath.Join(dir, "gone"), filepath.Join(dir, "lost.js")); err != nil {
			t.Fatal(err)
		}
		checkCardFindings(t, "ha-card/lost.js", judgeCardDir(dir), []cardWant{{0, unreadableScript, "could not be read"}})
	})
}

// PER-OWNER-001.C5: the shipped card reaches nothing off site.
func TestShippedCardReachesNothingOffSite(t *testing.T) {
	for _, f := range judgeCardDir(filepath.Dir(cardPath)) {
		t.Error(f)
	}
}

// OBL-LOCAL-CORE-001.C2: a violation put anywhere in the shipped card is found
// on its own line, so the check does not lose its place partway.
func TestShippedCardFailsWithAViolationInserted(t *testing.T) {
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	card := string(b)
	lineOf := func(t *testing.T, mark string) int {
		t.Helper()
		before, _, ok := strings.Cut(card, mark)
		if !ok {
			t.Fatalf("the card no longer has %q: choose another insertion point", mark)
		}
		return 1 + strings.Count(before, "\n")
	}
	const method, style = "${lim.forced ? ", "const STYLE = `"
	for _, c := range []struct {
		name, src string
		want      []cardWant
	}{
		{"near the start", strings.Replace(card, "\n", "\nfetch(u);\n", 1), []cardWant{{2, refusedName, "fetch"}}},
		{"in a template's expression within a method", strings.Replace(card, method, "${fetch(u) && lim.forced ? ", 1),
			[]cardWant{{lineOf(t, method), refusedName, "fetch"}}},
		{"in the style block", strings.Replace(card, style, style+"\n@import \"//example.org/a.css\";", 1),
			[]cardWant{{lineOf(t, style) + 1, otherHost, `"//"`}, {lineOf(t, style) + 1, unfixedAddress, "@import address"}}},
		{"at the end", card + "new WebSocket(u);\n", []cardWant{{strings.Count(card, "\n") + 1, refusedName, "WebSocket"}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			if c.src == card {
				t.Fatal("nothing was inserted")
			}
			checkCardFindings(t, "solcharge-card.js", judgeCard("solcharge-card.js", c.src), c.want)
		})
	}
}
