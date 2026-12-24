package ha_test

// The card's off-site check (PER-OWNER-001.C5, OBL-LOCAL-CORE-001.C2): it reads
// every script in the card directory, never running it, and finds what would
// let the card reach a host other than its own.
//
// The check is a list: it refuses the plain names and shapes it lists, wherever
// code uses them, and infers nothing about what code would do
// (DEC-OFFSITE-GATES-REFUSE-UNLISTED): location.href is refused because
// location and href are. What loads, sends, navigates, submits, styles or sets
// markup from a value is refused by name; open after a dot or called;
// innerHTML unless assigned one template literal; an http-equiv attribute in
// markup. History entries and home automation's service calls pass.
//
// What it cannot hold is held by review. A reviewer of a change checks:
//
//   - the address handed to a listed dial or listen, including an option that
//     adds one, is one the configuration names or is loopback;
//   - a run-time part inside the card's markup, or in text given to a style
//     element built in code, is escaped, is markup the card itself wrote, or is
//     a number;
//   - a member reached by a computed name, by a string the check does not
//     refuse, such as window["open"], or under another name (an alias), does
//     not load, send or navigate;
//   - a change to a gate's lists or shapes: what the newly permitted name can
//     send, and to where.
//
// It guards against an unnoticed change, not against disguise: escaped
// characters and names assembled from parts pass it, and what home automation
// itself sends is outside it.
//
// Its reader refuses what it would have to guess, so some valid script fails: a
// slash not directly in parentheses that could be a division or a regular
// expression (DEC-CARD-CHECK-NEVER-GUESSES-A-SLASH), and <!-- or --> in code.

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
	loadingName
	refusedAttribute
	otherHost
	unfixedAddress
	unreadableSource
	unreadableScript
	noCard
	setMarkup
)

// cardAdvice is why each kind of finding is refused and what to do instead.
var cardAdvice = map[cardKind]struct{ why, instead string }{
	refusedName: {
		"the card may not use what can open a connection, load a resource or run code the check cannot read, or navigate, submit, style or set markup from a value",
		`go through Home Assistant (this._hass.callService, callWS or callApi), write it in the card's own markup or styles, use another name, or leave it out; a regular expression that only matches the word goes directly in parentheses`,
	},
	refusedNameString: {
		`a string that is exactly this name can use it indirectly, as window["fetch"] does`,
		"word the string differently, or remove the indirect use",
	},
	loadingName: {
		"what this names is what the card loads from, and no value that code gives it is judged",
		"write the address in the card's markup or styles, or word a string differently; a regular expression that only matches the word goes directly in parentheses",
	},
	refusedAttribute: {
		"an event handler, srcdoc or http-equiv attribute holds code or markup, or instructs the page, which the check does not read",
		"attach the listener in code with addEventListener, write the content in the card's own markup, or leave the attribute out",
	},
	otherHost: {
		`"//" can name another host, protocol-relative addresses included, and no host is allowed`,
		"use a same-host path such as /local/…, and put a link to an outside page in the documentation",
	},
	unfixedAddress: {
		"the card can load from an address here, and the literal text does not fix the host as the card's own; a link or data attribute loads nothing on some elements, but the check does not tell elements apart",
		"write a same-host path, a # fragment or an image or font data: address, with any run-time part after a later slash",
	},
	unreadableSource: {
		"the check cannot read the script correctly past this point, so it cannot say what the script reaches",
		"terminate what is left open; put a regular expression directly in parentheses, break the line after a division, or write the characters of <!-- and --> apart",
	},
	unreadableScript: {
		"a script that was not read was not checked",
		"make it a readable file, not a link to a directory, or remove it from the card directory",
	},
	noCard: {
		"the shipped card was not checked",
		"restore the card, or point the check at where it moved",
	},
	setMarkup: {
		"markup set from a value the check does not read can load, send or run anything",
		"assign one template literal ended by a semicolon, with each run-time part escaped, or set text with textContent",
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
	"FontFace": true, "Notification": true, "webkitRTCPeerConnection": true, "addModule": true,
	"eval": true, "Function": true,
	"location": true, "navigation": true, "submit": true, "requestSubmit": true, "action": true,
	"data": true, "caches": true, "style": true, "background": true, "backgroundImage": true, "cssText": true,
	"attributeStyleMap": true, "CSSStyleSheet": true, "adoptedStyleSheets": true, "insertRule": true, "replaceSync": true,
	"setAttribute": true, "setAttributeNS": true, "httpEquiv": true, "outerHTML": true, "insertAdjacentHTML": true,
	"setHTML": true, "setHTMLUnsafe": true, "parseFromString": true, "createContextualFragment": true,
	"write": true, "writeln": true, "parseHTML": true, "parseHTMLUnsafe": true, "execCommand": true, "addRule": true,
}

// cardLoading is the names, in lower case, of what takes an address or markup to
// load: refused in code and as a string in any letter case. xlink:href, being no
// word, is met only as a string.
var cardLoading = map[string]bool{
	"src": true, "srcset": true, "imagesrcset": true, "poster": true, "ping": true, "formaction": true,
	"srcdoc": true, "href": true, "xlink:href": true,
}

const svgNamespace = "http://www.w3.org/2000/svg"

var (
	cardWord     = regexp.MustCompile(`[$_\p{L}\p{N}]+`)
	cardNSBefore = regexp.MustCompile(`(createElementNS\s*\(|\.\s*xmlns\s*=|[{,]\s*xmlns\s*:)\s*$`)
	cardXMLNS    = regexp.MustCompile(`((?:^|[\s"'\x00])xmlns(?::[\w-]+)?\s*=\s*["']?)` + regexp.QuoteMeta(svgNamespace) + `(["'\s>)]|$)`)
	cardData     = regexp.MustCompile(`(?i)data:(?:image|font)/[\w.+\x00-]*((?:;[\w.+\x00-]+(?:=[\w.+"\x00-]*)?)*),`)
	cardDataKind = regexp.MustCompile(`(?i)^data:(?:image|font)/`)
	cardBase64   = regexp.MustCompile(`^[A-Za-z0-9+/=\x00]*`)
	cardCSS      = regexp.MustCompile(`(?i)url\(|image-set\(|@import`)
	cardRunTimeW = regexp.MustCompile(`^\s*\x00[wx]\s*$`)
	// cardAttribute is a whole name, as markup reads one, and the '=' that
	// gives it a value.
	cardAttribute = regexp.MustCompile(`([^ \t\r\n\f"'<>/=\x00]+)[ \t\r\n\f]*=[ \t\r\n\f]*`)
	// cardDropped is what a browser drops from anywhere in an address.
	cardDropped = strings.NewReplacer("\t", "", "\n", "", "\r", "")
)

// cardJudge is the reading of one script and what it has found so far.
type cardJudge struct {
	file, src string
	read      *jsRead
	code      string
	findings  []cardFinding
}

// judgeCard is what the check refuses in one script's source.
func judgeCard(file, src string) []cardFinding {
	j := &cardJudge{file: file, src: src, read: newJSRead(src)}
	if _, err := jsScan(src, 0, false, j.read); err != nil {
		var at jsError
		errors.As(err, &at)
		j.add(at.at, unreadableSource, at.what)
		return j.findings
	}
	j.code = string(j.read.code)
	j.names()
	for _, l := range j.read.literals {
		j.literal(l)
	}
	slices.SortStableFunc(j.findings, func(a, b cardFinding) int { return a.line - b.line })
	return j.findings
}

func (j *cardJudge) add(at int, kind cardKind, found string) {
	j.findings = append(j.findings, cardFinding{j.file, 1 + strings.Count(j.src[:min(at, len(j.src))], "\n"), kind, found})
}

func (j *cardJudge) names() {
	for _, m := range cardWord.FindAllStringIndex(j.code, -1) {
		switch name := j.code[m[0]:m[1]]; {
		case cardRefused[name]:
			j.add(m[0], refusedName, "a use of "+name+" in code")
		case cardLoading[strings.ToLower(name)]:
			j.add(m[0], loadingName, "a use of "+name+" in code")
		case name == "open" && (strings.HasSuffix(strings.TrimRight(j.code[:m[0]], cardSpace), ".") ||
			calls(j.code[m[1]:])):
			j.add(m[0], refusedName, "a use of "+name+" in code")
		case name == "innerHTML" && !j.assignsTemplate(m[1]):
			j.add(m[0], setMarkup, "a use of innerHTML other than assigning one template literal")
		}
	}
}

// calls reports that code goes on to call what precedes it, optionally or not.
func calls(rest string) bool {
	rest = strings.TrimLeft(rest, cardSpace)
	if after, ok := strings.CutPrefix(rest, "?."); ok {
		rest = strings.TrimLeft(after, cardSpace)
	}
	return strings.HasPrefix(rest, "(")
}

// assignsTemplate reports that the code at i assigns one template literal, ended
// by a semicolon.
func (j *cardJudge) assignsTemplate(i int) bool {
	rest, ok := strings.CutPrefix(strings.TrimLeft(j.code[i:], cardSpace), "=")
	if !ok {
		return false
	}
	at := len(j.code) - len(strings.TrimLeft(rest, cardSpace))
	return slices.ContainsFunc(j.read.literals, func(l jsQuoted) bool {
		return l.at == at && j.src[at] == '`' && strings.HasPrefix(strings.TrimLeft(j.code[l.end:], cardSpace), ";")
	})
}

// literal judges one literal's text: as a name, for another host, and for what
// its markup and styles load or run.
func (j *cardJudge) literal(l jsQuoted) {
	switch {
	case cardRefused[l.text] || l.text == "innerHTML":
		j.add(l.at, refusedNameString, `the string "`+l.text+`"`)
	case cardLoading[strings.ToLower(l.text)]:
		j.add(l.at, loadingName, `the string "`+l.text+`"`)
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
	loads, refused := markupAttributes(l.text)
	for _, a := range refused {
		j.add(at(a.at), refusedAttribute, "the "+a.name+" attribute in markup")
	}
	if !cardDataAddress(l.text) { // an address holds no styles
		loads = append(loads, styleAddresses(l.text)...)
	}
	for _, a := range loads {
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
// stands for each run-time part. It also places an attribute that is refused.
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

// markupLoads reports an attribute that loads. An href, data or action loads
// nothing on some elements, but is judged on whatever element carries it.
func markupLoads(name string) bool {
	switch name {
	case "src", "srcset", "imagesrcset", "poster", "ping", "formaction", "background", "href", "xlink:href", "data", "action":
		return true
	}
	return false
}

// maskBase64 blanks the ";base64," character run of an image or font data:
// address, whose padding would otherwise make its last segment an attribute.
func maskBase64(text string) string {
	out := []byte(text)
	for _, m := range cardData.FindAllStringSubmatchIndex(text, -1) {
		if !strings.Contains(strings.ToLower(text[m[2]:m[3]]), ";base64") {
			continue
		}
		for i := range len(cardBase64.FindString(text[m[1]:])) {
			out[m[1]+i] = '_'
		}
	}
	return string(out)
}

// markupAttributes is the values of the loading attributes in the text, and its
// event-handler, srcdoc and http-equiv attributes. It keeps no markup state: a name and '='
// are judged wherever they stand, outside a base64 run, so no comment, quote,
// tag or text before them hides them (DEC-CARD-CHECK-NEVER-GUESSES-A-SLASH).
func markupAttributes(s string) (loads, refused []cardAddress) {
	for _, m := range cardAttribute.FindAllStringSubmatchIndex(maskBase64(s), -1) {
		switch name := strings.ToLower(s[m[2]:m[3]]); {
		case name == "srcdoc" || name == "http-equiv" || len(name) > 2 && strings.HasPrefix(name, "on"):
			refused = append(refused, cardAddress{name: name, at: m[0]})
		case markupLoads(name):
			value, _ := quotedOrBare(s, m[1], cardSpace+">")
			loads = append(loads, cardAddress{name, value, m[1]})
		}
	}
	return loads, refused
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
	a := strings.ReplaceAll(cardDropped.Replace(strings.Trim(address, cardSpace)), `\`, "/")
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
		if d.Type()&fs.ModeSymlink != 0 {
			// The walk does not follow it, so what it holds would go unread.
			if to, err := os.Stat(p); err == nil && to.IsDir() {
				out = append(out, cardFinding{file: name, kind: unreadableScript, found: "a symbolic link to a directory"})
				return nil
			}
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
var cardAdviceWant = map[cardKind][]string{
	refusedName:       {"open a connection, load a resource or run code", "go through Home Assistant", "goes directly in parentheses"},
	refusedNameString: {"use it indirectly", "word the string differently"},
	loadingName:       {"no value that code gives it is judged", "write the address in the card's markup or styles", "goes directly in parentheses"},
	refusedAttribute:  {"holds code or markup", "attach the listener in code"},
	setMarkup:         {"markup set from a value", "assign one template literal ended by a semicolon"},
	otherHost:         {"can name another host", "use a same-host path"},
	unfixedAddress:    {"does not fix the host as the card's own", "write a same-host path"},
	unreadableSource:  {"cannot read the script correctly", "terminate what is left open", "a regular expression directly in parentheses"},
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
		unsaid := func(words string) bool { return !strings.Contains(msg, words) }
		if got[i].kind != w.kind || !strings.HasPrefix(msg, at+"found ") || !strings.Contains(got[i].found, w.found) ||
			!strings.Contains(msg, got[i].found) || slices.ContainsFunc(cardAdviceWant[w.kind], unsaid) {
			t.Errorf("finding %d is %q (kind %d), want line %d, kind %d, finding %q, advice %q",
				i, msg, got[i].kind, w.line, w.kind, w.found, cardAdviceWant[w.kind])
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
		"RTCPeerConnection sendBeacon fetchLater import importScripts Worker SharedWorker Image Audio FontFace Notification " +
		"webkitRTCPeerConnection addModule eval Function " +
		"location navigation submit requestSubmit action data caches style background backgroundImage cssText " +
		"attributeStyleMap CSSStyleSheet adoptedStyleSheets insertRule replaceSync setAttribute setAttributeNS httpEquiv " +
		"outerHTML insertAdjacentHTML setHTML setHTMLUnsafe parseFromString createContextualFragment write writeln " +
		"parseHTML parseHTMLUnsafe execCommand addRule") {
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
		cardCase{"a name in a regular expression", `f(/fetch|eval/g);`, nil},
		cardCase{"a name in a regular expression outside parentheses", `const r = /fetch/;`, []cardWant{{1, refusedName, "fetch"}}},
		cardCase{"a cache's add and addAll", `c.add(u); c.addAll(list);`, nil},
		cardCase{"an event handler set as an attribute", `e.setAttribute("onclick", h); e.onerror = f;`,
			[]cardWant{{1, refusedName, "a use of setAttribute"}}},
		cardCase{"adding to a cache by address", `caches.open(n).then((c) => c.add(u));`,
			[]cardWant{{1, refusedName, "a use of caches"}, {1, refusedName, "a use of open"}}},
	)
	runCardCases(t, cases)
}

// OBL-LOCAL-CORE-001.C2: "//" in a literal is refused whatever the host, and
// home automation's calls and the card's own resources pass.
func TestCardOffSiteOtherHosts(t *testing.T) {
	host := func(line int) []cardWant { return []cardWant{{line, otherHost, `"//"`}} }
	both := []cardWant{{1, otherHost, `"//"`}, {1, unfixedAddress, "example.org"}}
	cases := []cardCase{
		{"an absolute address", `const u = "https://example.org/x";`, host(1)},
		{"a protocol-relative address", `const u = "//example.org/x";`, host(1)},
		{"a host the repository allows", `const u = "https://github.com/x";`, host(1)},
		{"a socket's address built at run time", `const u = "wss:" + "//" + h;`, host(1)},
		{"a plain link to an outside page", "x = `<a href=\"https://example.org\">docs</a>`;", both},
		{"an address on a template's later line", "x = `<p>\n</p>\n<i>//example.org</i>`;", host(3)},
		{"an address in a style block", "const STYLE = `<style>\n  a { background: url(//example.org/a.png); }\n</style>`;",
			[]cardWant{{2, otherHost, `"//"`}, {2, unfixedAddress, "//example.org/a.png"}}},
		{"an outside address navigated to", `window.open("https://example.org");`,
			[]cardWant{{1, refusedName, "a use of open"}, {1, otherHost, `"//"`}}},
		{"a protocol-relative image", `x = '<img src="//example.org/a.png">';`, both},
		{"service calls", `this._hass.callService("text", "set_value", {entity_id: id, value: v}); this._hass.callWS({type: "x"}); this._hass.callApi("GET", "states");`, nil},
		{"navigating without an address", `window.open(u, "_blank"); location.assign(u);`,
			[]cardWant{{1, refusedName, "a use of open"}, {1, refusedName, "a use of location"}}},
		{"an inline style and SVG", "x = `<div style=\"width: ${w}%\"><svg xmlns=\"http://www.w3.org/2000/svg\"><path d=\"M0/0\"/></svg></div>`;", nil},
		{"the namespace unquoted", `x = "<svg xmlns=http://www.w3.org/2000/svg>";`, nil},
		{"the namespace to createElementNS", `document.createElementNS("http://www.w3.org/2000/svg", "path");`, nil},
		{"the namespace set as xmlns", `e.setAttribute("xmlns", "http://www.w3.org/2000/svg");`,
			[]cardWant{{1, refusedName, "a use of setAttribute"}}},
		{"the namespace as a src", `i.src = "http://www.w3.org/2000/svg";`,
			[]cardWant{{1, loadingName, "src"}, {1, otherHost, `"//"`}}},
		{"the namespace in a src attribute", `x = '<img src="http://www.w3.org/2000/svg">';`,
			[]cardWant{{1, otherHost, `"//"`}, {1, unfixedAddress, "www.w3.org"}}},
		{"the namespace on its own", `const ns = "http://www.w3.org/2000/svg";`, host(1)},
		{"the namespace as a second argument", `f(a, "http://www.w3.org/2000/svg");`, host(1)},
		{"a longer namespace", `x = '<svg xmlns="http://www.w3.org/2000/svg.example.org">';`, host(1)},
		{"an image data: payload", `x = '<img src="data:image/png;base64,iVBO////">';`, nil},
		{"run-time parts of an image data: address", "x = `<img src=\"data:image/${ext};base64,${head}////\">`;", nil},
		{"an image data: payload in code", `const u = "data:image/svg+xml,<svg xmlns='x'>//</svg>";`, nil},
		{"a font data: payload", "x = `@font-face { src: url(data:font/woff2;base64,d09G//8) }`;", nil},
		{"a quoted data: payload", "x = `a { background: url(\"data:image/svg+xml;utf8,<svg a='//'/>\") }`;", nil},
		{"after a data: payload", `x = '<img src="data:image/png;base64,AA" alt="//example.org">';`, host(1)},
		{"another data: kind", `const u = "data:text/html,<a href=//example.org>";`, both},
		{"a same-host image path", "x = `<img src=\"/local/a.png\">`;", nil},
		{"a continued same-host path", "const u = \"/local\\\n/a.png\";", nil},
		{"a continued template's address", "x = `/\\\n/example.org`;", host(1)},
	}
	// A backslash before a line break adds nothing to a string's text.
	for name, end := range map[string]string{"LF": "\n", "CRLF": "\r\n", "CR": "\r", "U+2028": "\u2028", "U+2029": "\u2029"} {
		cases = append(cases, cardCase{"an address continued over " + name, "const u = \"/\\" + end + "/example.org\";", host(1)})
	}
	runCardCases(t, cases)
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
		{"a base's href", `<base href="`, `">`},
		{"a feImage's href", `<feImage href="`, `"/>`},
		{"the href of an element named in part at run time", `<a${x} href="`, `">`},
		{"a background", `<body background="`, `">`},
		{"an anchor's href", `<a href="`, `">x</a>`},
		{"a use's href", `<use xlink:href="`, `"/>`},
		{"an href with no element shown", ` href="`, `"`},
		{"an object's data", `<object data="`, `">`},
		{"a form's action", `<form action="`, `">`},
		{"the data of an element named at run time", `<${t} data="`, `">`},
		{"the action of an element named at run time", `<${t} action="`, `">`},
		{"a data with no element shown", ` data="`, `"`},
		{"an action with no element shown", ` action="`, `"`},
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
		{"/\t/example.org", false}, {"/\n/example.org", false}, {"/\r/example.org", false}, {`/\t/example.org`, false},
		{`/\n/example.org`, false}, {`/\r/example.org`, false}, {"/\t${n}", false}, {"/a\t${n}", true}, {`/local/\ta.png`, true},
	} {
		want := bad("src address")
		if c.ok {
			want = nil
		}
		cases = append(cases, cardCase{"the address " + c.address, markup(`<img src="` + c.address + `">`), want})
	}
	cases = append(cases,
		cardCase{"an anchor's href set at run time", markup(`<a title="a>b" href="${u}">x</a>`), bad("href address")},
		cardCase{"a fixed anchor path", markup(`<a href="/x">x</a>`), nil},
		cardCase{"an anchor's fragment", markup(`<a href="#y">x</a>`), nil},
		cardCase{"an href after a '<a' and a quoted double quote", markup(`<link title="<a" data-q='"' href="${u}">`), bad("href address")},
		cardCase{"an href after a '<a' and an apostrophe", markup(`<link title='<a' alt="it's" href="${u}">`), bad("href address")},
		cardCase{"a link's href after a '<' in a double-quoted value", markup(`<link title="<a" href="${u}">`), bad("href address")},
		cardCase{"a link's href after a '<' in a single-quoted value", markup(`<link title='<a' href="${u}">`), bad("href address")},
		cardCase{"an object's data after a '<' in a quoted value", markup(`<object title="<p" data="${u}">`), bad("data address")},
		cardCase{"a data- attribute", markup(`<img data-src="${u}">`), nil},
		cardCase{"another element's data and action", markup(`<p data="${u}" action="${u}">`),
			[]cardWant{{1, unfixedAddress, "data address"}, {1, unfixedAddress, "action address"}}},
		cardCase{"a padded image in code", `x = "data:image/png;base64,AA/onQ=";`, nil},
		cardCase{"a padded image as a src", markup(`<img src="data:image/png;base64,AA/onQ=">`), nil},
		cardCase{"a handler after a padded image", markup(`<img src="data:image/png;base64,AA/onQ=" onerror="f()">`), []cardWant{{1, refusedAttribute, "the onerror attribute"}}},
		cardCase{"the same characters outside a base64 run", markup(`<p title="AA/onQ=">`), []cardWant{{1, refusedAttribute, "the onq attribute"}}},
		cardCase{"the same characters in another data: kind", `x = "data:text/html;base64,AA/onQ=";`, []cardWant{{1, refusedAttribute, "the onq attribute"}}},
		cardCase{"a loading attribute in words in the text", markup(`<p>src=${u}</p>`), bad("src address")},
		cardCase{"spaces around the equals sign", markup("<img src \t=\n\"${u}\">"), []cardWant{{2, unfixedAddress, "src address"}}},
		cardCase{"the tail of a longer name", markup(`<img _src="${u}" x?src="${u}" foo:href="${u}">`), nil},
		cardCase{"after a value holding '>' in a name set partly at run time", markup(`<img data-${k}="a>b" src="${u}">`), bad("src address")},
		cardCase{"after a value holding '>' in a name set at run time", markup(`<img ${k}=">" src="${u}">`), bad("src address")},
		cardCase{"after a value holding '>' in another name", markup(`<img _x=">" src="${u}" onerror="f()">`),
			[]cardWant{{1, refusedAttribute, "the onerror attribute"}, {1, unfixedAddress, "src address"}}},
		cardCase{"in a literal that starts inside a value", `x = '<img alt="' + a + ' >" src="' + u + '">';`, bad("src address")},
		cardCase{"after an image data: address", markup(`data:image/png,AA"><img src="${u}">`), bad("src address")},
		cardCase{"an attribute after a run-time element", markup(`<p></p><${t} src="${u}">`), bad("src address")},
		cardCase{"markup split by concatenation", `x = '<img src="' + u + '">';`, bad("src address")},
		cardCase{"an action split by concatenation", `x = ' action="' + u;`, bad("action address")},
		cardCase{"url( split by concatenation", `s.background = "url(" + u + ")";`,
			[]cardWant{{1, refusedName, "a use of background"}, {1, unfixedAddress, "url( address"}}},
		cardCase{"url( of an empty value", `const s = "blob url() and curl(x:y)";`, nil},
		cardCase{"url( of a fragment", markup(`<path fill="url(#a)"/>`), nil},
		cardCase{"image-set( opening at run time", markup(`a { b: image-set(${s} 1x) }`), bad("image-set( address")},
		cardCase{"image-set( split by concatenation", `s.b = "image-set('/a.png' 1x, " + u;`, bad("image-set( address")},
		cardCase{"@import of url( at run time", markup(`@import url(${u});`), bad("url( address")},
		cardCase{"@import at run time", `s = "@import " + u;`, bad("@import address")},
		cardCase{"a run-time width", markup(`<img srcset="/a.png ${w}w">`), nil},
		cardCase{"a run-time descriptor", markup(`<img srcset="/a.png 1x ${more}">`), bad("${…}")},
	)
	refused := func(name string) []cardWant {
		return []cardWant{{1, refusedAttribute, "the " + name + " attribute"}}
	}
	for _, escape := range []string{`\n`, `\t`, `\r`, `\f`} {
		cases = append(cases,
			cardCase{"an attribute after the escape " + escape, "x = `<img" + escape + "src=\"${u}\">`;", bad("src address")},
			cardCase{"a quoted attribute after the escape " + escape, "x = '<img" + escape + "src=\"' + u + '\">';", bad("src address")},
		)
	}
	cases = append(cases,
		cardCase{"an event handler", markup(`<img src="/a.png" onerror="f()">`), refused("onerror")},
		cardCase{"an event handler set at run time", markup(`<button onclick=${h}>x</button>`), refused("onclick")},
		cardCase{"an event handler in capitals", markup(`<svg/OnLoad='f()'>`), refused("onload")},
		cardCase{"an event handler split by concatenation", `x = ' onclick="' + h + '"';`, refused("onclick")},
		cardCase{"a srcdoc", markup(`<iframe srcdoc="<p>x</p>">`), refused("srcdoc")},
		cardCase{"a srcdoc set at run time", markup(`<iframe srcdoc="${d}">`), refused("srcdoc")},
		cardCase{"the shortest event handler name", markup(`<p onx="1">`), refused("onx")},
		cardCase{"attributes that only hold on", markup(`<p on="x" data-onclick="y" data-srcdoc="z" title="onclick">on=1</p>`), nil},
		cardCase{"a handler's name and '=' inside a value", markup(`<p title="onclick=">x</p>`), refused("onclick")},
		cardCase{"an href of an element shown before a run-time attribute", markup(`<a ${x} href="${u}">x</a>`), bad("href address")},
		cardCase{"an object's data after a run-time part", markup(`<object${x} data="${u}">`), bad("data address")},
		cardCase{"a form's action after a run-time part", markup(`<form${x} action="${u}">`), bad("action address")},
	)
	// Nothing before a tag hides it (DEC-CARD-CHECK-NEVER-GUESSES-A-SLASH).
	for _, before := range []struct{ name, text string }{
		{"a comment's double quote", `<!-- a=" -->`},
		{"a comment's single quote", `<!-- title=' -->`},
		{"prose with a quote", `Mode=" `},
	} {
		cases = append(cases,
			cardCase{"an image after " + before.name, markup(before.text + `<img src="${u}">`), bad("src address")},
			cardCase{"a link after " + before.name, markup(before.text + `<link href="${u}">`), bad("href address")},
			cardCase{"a handler after " + before.name, markup(before.text + `<img src="${u}" onerror="f()">`),
				[]cardWant{{1, refusedAttribute, "the onerror attribute"}, {1, unfixedAddress, "src address"}}},
			cardCase{"another scheme after " + before.name, markup(before.text + `<img src="https:x">`), bad("https:x")},
		)
	}
	cases = append(cases, cardCase{"an image after a closed comment", markup(`<!-- a --><img src="/a/b.png">`), nil})
	runCardCases(t, cases)
}

// PER-OWNER-001.C5: the names of what loads are refused wherever code uses them,
// read or written, and as exact strings, in any letter case; no value is judged.
func TestCardOffSiteLoadingNamesInCode(t *testing.T) {
	code := func(name string) []cardWant { return []cardWant{{1, loadingName, "a use of " + name}} }
	str := func(name string) []cardWant { return []cardWant{{1, loadingName, `the string "` + name + `"`}} }
	set := func(method, name string) []cardWant {
		return append([]cardWant{{1, refusedName, "a use of " + method}}, str(name)...)
	}
	var cases []cardCase
	for _, name := range strings.Fields("src srcset imageSrcset poster ping formAction srcdoc href SRC SrcSet Href formaction") {
		cases = append(cases,
			cardCase{name + " written", "i." + name + " = \"/local/a\";", code(name)},
			cardCase{name + " read", "const s = i." + name + ";", code(name)},
			cardCase{name + " as a string", `e.setAttribute("` + name + `", u);`, set("setAttribute", name)},
		)
	}
	for _, name := range []string{"xlink:href", "XLink:HREF"} {
		cases = append(cases, cardCase{name + " as a string", `e.setAttributeNS(ns, "` + name + `", u);`, set("setAttributeNS", name)})
	}
	for _, c := range []struct{ src, name string }{
		{`Object.assign(i, {src});`, "src"},
		{`[i.src] = [u];`, "src"},
		{`({a: i.href} = o);`, "href"},
		{`i.attributes.src.value = u;`, "src"},
		{`a.href.baseVal = u;`, "href"},
		{`i.src ||= u;`, "src"},
	} {
		cases = append(cases, cardCase{c.src, c.src, code(c.name)})
	}
	for _, c := range []struct{ src, name string }{
		{`Object.assign(i, {"src": u});`, "src"},
		{`Object.assign(i, {["src"]: u});`, "src"},
		{`Reflect.set(i, "src", u);`, "src"},
	} {
		cases = append(cases, cardCase{c.src, c.src, str(c.name)})
	}
	cases = append(cases,
		cardCase{"e.setAttribute(`srcdoc`, u);", "e.setAttribute(`srcdoc`, u);", set("setAttribute", "srcdoc")},
		cardCase{`location.href = "/x";`, `location.href = "/x";`,
			[]cardWant{{1, refusedName, "a use of location"}, {1, loadingName, "a use of href"}}},
	)
	cases = append(cases,
		cardCase{"in a template's expression", "x = `<p>${i.src}</p>`;", code("src")},
		cardCase{"longer names", `i.srcs = hrefs + _href + $src + pinged + i.source; f("src ", " href", "xlink:href2", "data-src", "a ping");`, nil},
		cardCase{"names in a comment and a regular expression", "// i.src = u\nf(/href/);", nil},
		cardCase{"a name in a regular expression outside parentheses", `const r = /href/;`, code("href")},
		cardCase{"a form's action and an object's data in code", `f.action = u; o.data = u;`,
			[]cardWant{{1, refusedName, "a use of action"}, {1, refusedName, "a use of data"}}},
		cardCase{"navigating by the location's method", `location.assign(u); history.pushState(null, "", u);`,
			[]cardWant{{1, refusedName, "a use of location"}}},
	)
	runCardCases(t, cases)
}

// OBL-LOCAL-CORE-001.C2: the ordinary ways of sending from the card are
// refused: submitting, navigating, loading from a value set in code and setting
// markup from one. open is refused after a dot or called, innerHTML passes
// only assigned one template literal, and an http-equiv attribute is refused;
// history entries, service calls, a variable named open and longer names pass.
func TestCardOffSiteSendingShapes(t *testing.T) {
	open := []cardWant{{1, refusedName, "a use of open"}}
	markup := []cardWant{{1, setMarkup, "innerHTML"}}
	meta := []cardWant{{1, refusedAttribute, "the http-equiv attribute"}}
	runCardCases(t, []cardCase{
		{"a form submitted", `f.action = u; f.submit();`, []cardWant{{1, refusedName, "action"}, {1, refusedName, "submit"}}},
		{"a background image from configuration", `e.style.backgroundImage = v;`,
			[]cardWant{{1, refusedName, "style"}, {1, refusedName, "backgroundImage"}}},
		{"open after a dot, not called", `const o = window.open; o(u);`, open},
		{"open after an optional dot", `window?.open;`, open},
		{"open after a dot on another line", "window.\n  open;", []cardWant{{2, refusedName, "a use of open"}}},
		{"open before a parenthesis, no dot", `open(u);`, open},
		{"open before a spaced parenthesis", `open (u);`, open},
		{"open before a parenthesis past a comment", `open /* x */ (u);`, open},
		{"open called optionally", `open?.(u);`, open},
		{"open called optionally, spaced", "open /* x */ ?.\n (u);", []cardWant{{1, refusedName, "a use of open"}}},
		{"open before an optional member, not a call", `open?.x; open?.[0]; x = open ?.5 : 1;`, nil},
		{"a variable named open", "const open = a; x = `<b aria-expanded=\"${open}\">${open ? 1 : 2}</b>`; f(open, \"open\"); s({ mode: \"open\" });", nil},
		{"longer names than open", `this._open(u); reopen(u); a.opened; opens(u);`, nil},
		{"longer names than the refused ones", `relocation; locations; dataset.x; el.dataset; _data; datas; styles; backgroundColor; actions; submitted; writes(u); overwrite(u); Data; Location; STYLE; innerHTMLs;`, nil},
		{"history entries", `history.pushState(null, "", u); history.replaceState(null, "", u);`, nil},
		{"markup from one template", "r.innerHTML = `<b>${esc(a)}</b>`;", nil},
		{"markup from one template over lines", "r.innerHTML\n  =\n  `<b>\n</b>` /* c */\n  ;", nil},
		{"markup from a value", `e.innerHTML = c.h;`, markup},
		{"markup from a string", `e.innerHTML = "<b></b>";`, markup},
		{"markup from a template and more", "e.innerHTML = `<b>` + h;", markup},
		{"markup from a tagged template", "e.innerHTML = h`<b></b>`;", markup},
		{"markup from one of two templates", "e.innerHTML = a ? `x` : `y`;", markup},
		{"markup from a template with no semicolon", "e.innerHTML = `<b></b>`\n}", markup},
		{"markup added to", "e.innerHTML += `<b></b>`;", markup},
		{"markup compared", "if (e.innerHTML === `x`) f();", markup},
		{"markup read", `const h = e.innerHTML;`, markup},
		{"markup named by a string", `e["innerHTML"] = h;`, []cardWant{{1, refusedNameString, `"innerHTML"`}}},
		{"a refresh in markup", `x = '<meta http-equiv="refresh" content="0">';`, meta},
		{"a refresh in markup in capitals", `x = '<meta HTTP-EQUIV = refresh>';`, meta},
		{"a longer attribute than http-equiv", `x = '<p data-http-equiv="x">http-equiv</p>';`, nil},
	})
}

// OBL-LOCAL-CORE-001.C2: the check reads the script correctly or fails it, so
// nothing hides behind a misread quote or backtick. It never guesses what a
// slash is (DEC-CARD-CHECK-NEVER-GUESSES-A-SLASH).
func TestCardOffSiteReadsCorrectlyOrFails(t *testing.T) {
	found := func(line int) []cardWant { return []cardWant{{line, refusedName, "fetch"}} }
	unread := func(line int, what string) []cardWant { return []cardWant{{line, unreadableSource, what}} }
	twoWays := func(line int) []cardWant { return unread(line, "read two ways") }
	var cases []cardCase
	for _, before := range []string{"f(", "f( ", "f(\n", "f( // '\n", "f(/* ' */ ", "if (a) g("} {
		cases = append(cases, cardCase{"a regular expression directly after " + before,
			before + "/[\"`]/.test(s)); fetch(u);", found(1 + strings.Count(before, "\n"))})
	}
	for _, before := range []string{"return", "typeof", "typeof\u2028", "instanceof", "in", "of", "yield", "await", "new",
		"delete", "void", "throw", "case", "do", "else", "default", "extends", "break", "continue", "debugger", "break out",
		"continue out", "if (a)", "if\u00a0(a)", "while (f(a))", "for (;;)", "for await (const a of b)", "with (a)", "f(...",
		"[...", "// c\u2028return", "let a\n", "a = b /", "a = +", "a+++", "=>", "{", "if (b) {}", "f(a,"} {
		cases = append(cases, cardCase{"a regular expression after " + before, before + " /[\"`]/.test(s);\nfetch(u);",
			twoWays(1 + strings.Count(before, "\n"))})
	}
	for _, before := range []string{"a++", "a--", "a", "a.return", "a.if(b)", "this.#of", "a.await", "f(a)", "await (a)", "(of)",
		"a.with(0, 1)", "a[0]", "1.", `"s"`, "`t`", "f(/r/g)", "break\nfoo"} {
		cases = append(cases, cardCase{"a division after " + before, "a;\nx = " + before + " / 2; fetch(u);\ny = \"`/\";",
			found(2 + strings.Count(before, "\n"))})
	}
	for _, c := range []struct{ name, src string }{
		// What a regular expression would hold, or close against.
		{"a double quote", `x = /"/g; fetch(u); y = /"/g;`},
		{"a single quote", `x = /'/g; fetch(u); y = /'/g;`},
		{"a backtick", "x = /`/g; fetch(u); y = /`/g;"},
		{"a slash", `x = /[//]/; fetch(u);`},
		{"an opening brace", "x = `${ /{/.source }`; fetch(u);\ny = `}`; // `"},
		{"a closing brace", "x = `${ [/}/, fetch(u)] }`;"},
		{"a slash closing against a slash", `x = /a//2, fetch(u);`},
		{"a slash closing against an asterisk", `x = /a/*2, fetch(u); /* */`},
		{"a spread of a quote", `x = [.../"/.source]; fetch(u);`},
		{"a division by a regular expression", `x = a / /"/.source; fetch(u);`},
		{"a word that is also a name", "const of = 4;\nx = of / 2 + \"/\"; fetch(u); y = \"\\\"\";"},
	} {
		cases = append(cases, cardCase{"two readings around " + c.name, c.src, twoWays(1 + strings.Count(c.src, "of = 4;\n"))})
	}
	for name, end := range map[string]string{"CR": "\r", "U+2028": "\u2028", "U+2029": "\u2029"} {
		cases = append(cases, cardCase{"a comment ending at " + name, "// c" + end + "fetch(u);", found(1)})
	}
	for _, mark := range []string{"<!--", "-->"} {
		cases = append(cases, cardCase{"the HTML comment mark " + mark, "a;\n" + mark + " `\nfetch(u);\n//`",
			unread(2, "an HTML comment mark")})
	}
	cases = append(cases,
		cardCase{"a division of a regular expression in parentheses", `f(/a/ / 2); fetch(u); b = 1 / 2;`, found(1)},
		cardCase{"a division of a string in parentheses", `f("a" / 2); fetch(u); b = 1 / 2;`, found(1)},
		cardCase{"a call between two divisions", `x = a / fetch(u) / 2;`, found(1)},
		cardCase{"divisions by a word that is also a name", `const of = 4; a = of / 2; fetch(u); b = c / 1;`, found(1)},
		cardCase{"an escaped parenthesis in parentheses", `s.split(/\(/); fetch(u); a = b / 2;`, found(1)},
		cardCase{"an escaped parenthesis and a space in parentheses", `s.split(/\( /); fetch(u); a = b / 2;`, found(1)},
		cardCase{"an escaped parenthesis elsewhere", `x = /\(/; fetch(u); a = b / 2;`, found(1)},
		cardCase{"an escaped parenthesis and a space elsewhere", `x = /\( /; fetch(u); a = b / 2;`, found(1)},
		cardCase{"HTML comment marks in a literal and in comments", "x = `<!-- a -->`; // <!-- -->\n/* --> */ fetch(u);", found(2)},
		cardCase{"a first line for the shell", "#!/usr/bin/env node `\nfetch(u);\n//`", found(2)},
		cardCase{"a first line for the shell behind a byte-order mark", "\ufeff#! /*\nfetch(u);\n// */\n", found(2)},
		cardCase{"a comment among a statement's words", "for (a of // \"\n/* ' */ b) {}\nfetch(u);", found(3)},
		cardCase{"a comment after a closing brace", "if (b) {} // \"\n{} /* ' */\nfetch(u);", found(3)},
		cardCase{"an unterminated string", "a;\nb = \"x\nfetch(u);\";", unread(2, "unterminated string")},
		cardCase{"an unterminated string at the end", `b = 'x\`, unread(1, "unterminated string")},
		cardCase{"an unterminated template", "a;\nb = `x\n\n", unread(2, "unterminated template literal")},
		cardCase{"an unterminated template expression", "b = `${a", unread(1, "unterminated template expression")},
		cardCase{"an unterminated regular expression", "a;\nb = (/x\"\nfetch(u);", unread(2, "unterminated regular expression")},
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
	t.Run("a link to a directory", func(t *testing.T) {
		dir := dirWith(t, map[string]string{card: "let a;"})
		elsewhere := dirWith(t, map[string]string{"helper.js": "fetch(u);"})
		if err := os.Symlink(elsewhere, filepath.Join(dir, "lib")); err != nil {
			t.Fatal(err)
		}
		checkCardFindings(t, "ha-card/lib", judgeCardDir(dir), []cardWant{{0, unreadableScript, "a symbolic link to a directory"}})
	})
	t.Run("a link to a script", func(t *testing.T) {
		dir := dirWith(t, map[string]string{card: "let a;"})
		elsewhere := dirWith(t, map[string]string{"helper.js": "fetch(u);"})
		if err := os.Symlink(filepath.Join(elsewhere, "helper.js"), filepath.Join(dir, "linked.js")); err != nil {
			t.Fatal(err)
		}
		checkCardFindings(t, "ha-card/linked.js", judgeCardDir(dir), []cardWant{{1, refusedName, "fetch"}})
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
	const method, style = "${lim.forced || forcedHeld ? ", "const STYLE = `"
	for _, c := range []struct {
		name, src string
		want      []cardWant
	}{
		{"near the start", strings.Replace(card, "\n", "\nfetch(u);\n", 1), []cardWant{{2, refusedName, "fetch"}}},
		{"in a template's expression within a method", strings.Replace(card, method, "${fetch(u) && lim.forced || forcedHeld ? ", 1),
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
