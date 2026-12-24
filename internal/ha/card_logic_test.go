package ha_test

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
)

// cardVisible is the text the card can show a person: its string literals and
// template text from the card's class onward (the entity names it reads, above
// the class, are not shown) up to its styles, with markup tags removed. Code
// comments and identifiers are not in it, so a name only a comment uses does
// not count as one the card shows.
func cardVisible(t *testing.T, card string) string {
	t.Helper()
	from, to := strings.Index(card, "class SolchargeCard"), strings.Index(card, "const STYLE")
	if from < 0 || to < from {
		t.Fatal("the card has no class before its styles")
	}
	read := newJSRead(card[from:to])
	if _, err := jsScan(card[from:to], 0, false, read); err != nil {
		t.Fatalf("reading the card's strings: %v", err)
	}
	tag := regexp.MustCompile(`<[^>]*>`)
	texts := make([]string, len(read.literals))
	for i, l := range read.literals {
		texts[i] = tag.ReplaceAllString(l.text, " ")
	}
	return strings.Join(texts, "\n")
}

// jsRead is what jsScan reads out of a script: every literal, and the code with
// comments, the regular expressions written in parentheses and the text of
// literals blanked to spaces, so that offsets and lines stay the source's own.
type jsRead struct {
	code     []byte
	literals []jsQuoted // in the order they end, so a nested one comes first
}

// jsQuoted is one string or template literal.
type jsQuoted struct {
	at, end int    // the offsets of its opening quote and just past its closing one
	text    string // its text, a NUL where a template's expression stands
	offs    []int  // the source offset of each byte of text
}

// jsError is why source cannot be read correctly, and where.
type jsError struct {
	at   int
	what string
}

func (e jsError) Error() string { return fmt.Sprintf("%s at %d", e.what, e.at) }

func newJSRead(src string) *jsRead { return &jsRead{code: []byte(src)} }

func (r *jsRead) blank(from, to int) {
	for i := from; i < to && i < len(r.code); i++ {
		if r.code[i] != '\n' {
			r.code[i] = ' '
		}
	}
}

func isJSWord(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '$' || c >= 0x80
}

// jsEscapes is the escapes that stand for a line break or a tab.
var jsEscapes = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', 'f': '\f'}

// jsLineBreak is the length of the line terminator s starts with, or 0.
func jsLineBreak(s string) int {
	for _, end := range []string{"\r\n", "\n", "\r", "\u2028", "\u2029"} {
		if strings.HasPrefix(s, end) {
			return len(end)
		}
	}
	return 0
}

// jsScan walks JavaScript source from i, reading into out every string literal
// and template literal and the code around them. With inExpr it stops at the
// brace that closes a template's expression. It never guesses what a slash is
// (DEC-CARD-CHECK-NEVER-GUESSES-A-SLASH): one that opens a comment opens a
// comment; one directly after a parenthesis no backslash precedes opens a
// regular expression; any other is read as code, and fails where a regular
// expression there could leave the reader in another state. It fails too on an
// HTML comment mark in code and on an unterminated literal, expression or
// comment.
func jsScan(src string, i int, inExpr bool, out *jsRead) (int, error) {
	depth, open := 0, false // open: the last code was a parenthesis that opens a regular expression
	for i < len(src) {
		c := src[i]
		switch {
		case strings.HasPrefix(src[i:], "//") || strings.HasPrefix(src[i:], "#!") && (i == 0 || src[:i] == "\ufeff"): // decoding strips a leading mark
			n := strings.IndexAny(src[i:], "\n\r\u2028\u2029") // where a line ends
			if n < 0 {
				n = len(src) - i
			}
			out.blank(i, i+n)
			i += n
			continue
		case strings.HasPrefix(src[i:], "/*"):
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return i, jsError{i, "an unterminated comment"}
			}
			out.blank(i, i+end+4)
			i += end + 4
			continue
		case strings.HasPrefix(src[i:], "<!--") || strings.HasPrefix(src[i:], "-->"):
			return i, jsError{i, "an HTML comment mark, which opens a comment in some scripts only"}
		case c == '/' && open:
			end := jsRegexp(src, i)
			if end < 0 {
				return i, jsError{i, "an unterminated regular expression"}
			}
			out.blank(i, end+1)
			i, open = end+1, false
			continue
		case c == '/':
			// Read on as code only where a regular expression would end in the same state.
			if end := jsRegexp(src, i); end >= 0 && (strings.ContainsAny(src[i+1:end], "\"'`/{}") ||
				end+1 < len(src) && (src[end+1] == '/' || src[end+1] == '*')) {
				return i, jsError{i, "a slash that could be read two ways, as a division or a regular expression"}
			}
		case c == '"' || c == '\'' || c == '`':
			end, err := jsQuotedAt(src, i, out)
			if err != nil {
				return end, err
			}
			i, open = end, false
			continue
		case c == '{':
			depth++
		case c == '}':
			if inExpr && depth == 0 {
				return i, nil
			}
			depth--
		}
		if strings.IndexByte(cardSpace, c) < 0 {
			open = c == '(' && (i == 0 || src[i-1] != '\\')
		}
		i++
	}
	if inExpr {
		return i, jsError{i, "an unterminated template expression"}
	}
	return i, nil
}

// jsRegexp is the offset of the slash that would close, on its line, a regular
// expression opening at i, or -1 where none would.
func jsRegexp(src string, i int) int {
	inClass := false
	for j := i + 1; j < len(src) && src[j] != '\n'; j++ {
		switch {
		case src[j] == '\\':
			j++
		case src[j] == '[':
			inClass = true
		case src[j] == ']':
			inClass = false
		case src[j] == '/' && !inClass:
			return j
		}
	}
	return -1
}

// jsQuotedAt reads the literal that opens at i into out, a template's
// expressions included, and is the offset just past it.
func jsQuotedAt(src string, i int, out *jsRead) (int, error) {
	quote, from := src[i], i
	lit := jsQuoted{at: from}
	var sb strings.Builder
	add := func(c byte, at int) {
		sb.WriteByte(c)
		lit.offs = append(lit.offs, at)
	}
	what := "an unterminated string"
	if quote == '`' {
		what = "an unterminated template literal"
	}
	for i++; i < len(src) && src[i] != quote; i++ {
		switch {
		case src[i] == '\\' && i+1 < len(src):
			out.blank(i, i+2)
			i++
			if n := jsLineBreak(src[i:]); n > 0 { // a continued line adds nothing
				out.blank(i, i+n)
				i += n - 1
				continue
			}
			c, ok := jsEscapes[src[i]]
			if !ok {
				c = src[i]
			}
			add(c, i)
		case quote == '`' && src[i] == '$' && i+1 < len(src) && src[i+1] == '{':
			add(0, i)
			out.blank(i, i+1)
			j, err := jsScan(src, i+2, true, out)
			if err != nil {
				return j, err
			}
			i = j
		case quote != '`' && src[i] == '\n':
			return from, jsError{from, what}
		default:
			out.blank(i, i+1)
			add(src[i], i)
		}
	}
	if i >= len(src) {
		return from, jsError{from, what}
	}
	lit.end, lit.text = i+1, sb.String()
	out.literals = append(out.literals, lit)
	return i + 1, nil
}

// OBL-USABILITY-001.C2: the reader of the card's visible text keeps what is
// shown and drops what is not, so the one-name test cannot be satisfied by a
// comment.
func TestCardVisibleTextIsWhatTheCardShows(t *testing.T) {
	src := "class SolchargeCard {\n" +
		"  // a share group in a comment\n" +
		"  /* standing policy in a block comment */\n" +
		"  f(d) { const r = d.replace(/[\"'`]/g, \"\"); const n = a / b / c;\n" +
		"    return `<div class=\"x ${d ? \"on\" : \"\"}\">Seen ${d ? `nested ${\"inner\"}` : 'single'}</div>`; }\n" +
		"}\nconst STYLE = `hidden`;"
	got := cardVisible(t, src)
	for _, want := range []string{"Seen", "nested", "inner", "single"} {
		if !strings.Contains(got, want) {
			t.Errorf("the visible text %q lacks %q", got, want)
		}
	}
	for _, not := range []string{"share group", "standing policy", "hidden", "class=", "div"} {
		if strings.Contains(got, not) {
			t.Errorf("the visible text %q has %q, which the card does not show", got, not)
		}
	}
}

// apportionSpec is the card's apportion as this test states it: total split in
// whole numbers in proportion to ws by largest remainder (a tie to the earlier),
// summing to exactly total, with no member below 1 (one that would takes it from
// the biggest).
func apportionSpec(ws []float64, total int) []int {
	sum := 0.0
	for _, w := range ws {
		sum += w
	}
	raw := make([]float64, len(ws))
	out := make([]int, len(ws))
	left := total
	for i, w := range ws {
		raw[i] = float64(total) / float64(len(ws))
		if sum > 0 {
			raw[i] = float64(total) * w / sum
		}
		out[i] = int(math.Floor(raw[i]))
		left -= out[i]
	}
	idx := make([]int, len(ws))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool {
		return raw[idx[a]]-float64(out[idx[a]]) > raw[idx[b]]-float64(out[idx[b]])
	})
	for _, i := range idx[:max(0, min(left, len(idx)))] {
		out[i]++
	}
	for i := range out {
		if out[i] < 1 {
			big := 0
			for k := range out {
				if out[k] > out[big] {
					big = k
				}
			}
			out[big] -= 1 - out[i]
			out[i] = 1
		}
	}
	return out
}

var apportionCases = []struct {
	ws   []float64
	want []int
}{
	{[]float64{1, 1, 1}, []int{34, 33, 33}},
	{[]float64{1, 2}, []int{33, 67}},
	{[]float64{1, 1000}, []int{1, 99}},
	{[]float64{25, 25, 50}, []int{25, 25, 50}},
	{[]float64{1, 1, 1, 1, 1, 1, 1}, []int{15, 15, 14, 14, 14, 14, 14}},
	{[]float64{1, 1000, 1000}, []int{1, 49, 50}},
}

// nextAtCases are ready-by times typed against the site's clock: the zone, the
// instant now, what is typed and the deadline sent.
var nextAtCases = []struct{ zone, now, hhmm, want string }{
	{"Europe/London", "2026-12-19T10:00:00Z", "10:00", "2026-12-20T10:00:00+00:00"}, // exactly now: tomorrow
	{"Europe/London", "2026-12-19T10:00:30Z", "10:00", "2026-12-20T10:00:00+00:00"}, // the minute under way
	{"Europe/London", "2026-12-19T10:00:30Z", "10:01", "2026-12-19T10:01:00+00:00"},
	{"Europe/London", "2026-12-19T10:00:30Z", "09:59", "2026-12-20T09:59:00+00:00"},
	{"Europe/London", "2026-12-31T23:59:59Z", "00:00", "2027-01-01T00:00:00+00:00"},
	{"Australia/Sydney", "2026-12-19T23:30:00Z", "11:00", "2026-12-20T11:00:00+11:00"}, // already tomorrow there
	{"Australia/Sydney", "2026-12-19T23:30:00Z", "10:00", "2026-12-21T10:00:00+11:00"},
	{"Asia/Kolkata", "2026-12-19T00:00:00Z", "07:00", "2026-12-19T07:00:00+05:30"},
	{"America/New_York", "2026-12-19T12:00:00Z", "08:00", "2026-12-19T08:00:00-05:00"},
	// The clock shows 01:00 to 01:59 twice on 25 October: the last is meant.
	{"Europe/London", "2026-10-24T22:00:00Z", "00:59", "2026-10-25T00:59:00+01:00"},
	{"Europe/London", "2026-10-24T22:00:00Z", "01:00", "2026-10-25T01:00:00+00:00"},
	{"Europe/London", "2026-10-24T22:00:00Z", "01:30", "2026-10-25T01:30:00+00:00"},
	{"Europe/London", "2026-10-25T00:45:00Z", "01:30", "2026-10-25T01:30:00+00:00"},
	{"Europe/London", "2026-10-25T01:30:00Z", "01:30", "2026-10-26T01:30:00+00:00"},
	{"Europe/London", "2026-10-24T22:00:00Z", "02:00", "2026-10-25T02:00:00+00:00"},
	// It skips 01:00 to 01:59 on 29 March: the first instant after is meant.
	{"Europe/London", "2026-03-28T23:00:00Z", "00:59", "2026-03-29T00:59:00+00:00"},
	{"Europe/London", "2026-03-28T23:00:00Z", "01:00", "2026-03-29T02:00:00+01:00"},
	{"Europe/London", "2026-03-28T23:00:00Z", "01:59", "2026-03-29T02:00:00+01:00"},
	{"Europe/London", "2026-03-28T23:00:00Z", "02:00", "2026-03-29T02:00:00+01:00"},
	{"Europe/London", "2026-03-29T01:00:00Z", "01:30", "2026-03-30T01:30:00+01:00"},
}

// DEC-WINDOW-EDGE-IN-CHANGED-HOUR: the cases' deadlines are the ones the
// program's own reading of a deadline gives.
func TestCardReadyByCasesAreTheProgramsOwn(t *testing.T) {
	for _, c := range nextAtCases {
		loc, err := time.LoadLocation(c.zone)
		if err != nil {
			t.Fatal(err)
		}
		now, err := time.Parse(time.RFC3339, c.now)
		if err != nil {
			t.Fatal(err)
		}
		clock, err := demand.ParseClock(c.hhmm)
		if err != nil {
			t.Fatal(err)
		}
		y, m, d := now.In(loc).Date()
		got := clock.At(loc, y, m, d, calendar.EndEdge)
		if !got.After(now) {
			got = clock.At(loc, y, m, d+1, calendar.EndEdge)
		}
		if g := got.In(loc).Format("2006-01-02T15:04:05-07:00"); g != c.want {
			t.Errorf("%s: ready by %s at %s is %s in the program, the case says %s", c.zone, c.hhmm, c.now, g, c.want)
		}
	}
}

// OBL-USABILITY-001.C2: a share group shows each member's share of the surplus
// in whole percent that sum to 100 with no member at 0.
func TestCardPercentArithmetic(t *testing.T) {
	for _, c := range apportionCases {
		got := apportionSpec(c.ws, 100)
		if !reflect.DeepEqual(got, c.want) {
			t.Errorf("apportion %v = %v, want %v", c.ws, got, c.want)
		}
	}
	for n := 2; n <= 50; n++ {
		for _, big := range []float64{1, 7, 1000, 1e6} {
			ws := make([]float64, n)
			for i := range ws {
				ws[i] = 1
			}
			ws[n-1] = big
			sum := 0
			for i, p := range apportionSpec(ws, 100) {
				if p < 1 {
					t.Errorf("apportion %v gives member %d nothing", ws, i)
				}
				sum += p
			}
			if sum != 100 {
				t.Errorf("apportion of %d members, the last %v, sums to %d", n, big, sum)
			}
		}
	}
}

// cardFuncs is the source of the card's named top-level functions.
func cardFuncs(t *testing.T, card string, names ...string) string {
	t.Helper()
	var sb strings.Builder
	for _, n := range names {
		m := regexp.MustCompile(`(?s)\nfunction ` + n + `\(.*?\n}\n`).FindString(card)
		if m == "" {
			t.Fatalf("the card has no function %s", n)
		}
		sb.WriteString(m)
	}
	return sb.String()
}

// OBL-USABILITY-001.C2:
// TestCardFunctionsRunAsStated runs the card's own functions, where the
// machine has a JavaScript runtime with no install (macOS's osascript), against
// the cases above, and the policy editor's round trip: a share group left as it
// was goes out exactly as it was, and one edited or reshaped goes out in
// percent. Elsewhere it is skipped; the stated arithmetic above still runs.
func TestCardFunctionsRunAsStated(t *testing.T) {
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	src := cardFuncs(t, string(b), "apportion", "wallAt", "timeAt", "nextAt", "shareOf", "setShare", "runs", "editorOf", "priorityOf")
	var ws [][]float64
	for _, c := range apportionCases {
		ws = append(ws, c.ws)
	}
	var nows []map[string]string
	for _, c := range nextAtCases {
		nows = append(nows, map[string]string{"zone": c.zone, "now": c.now, "hhmm": c.hhmm})
	}
	in, _ := json.Marshal(map[string]any{"ws": ws, "nows": nows})
	script := src + `
const IN = ` + string(in) + `;
const a = (x) => ({ load: "l" + x, demand: "d" });
const w = (x, n) => ({ ...a(x), weight: n });
const trip = (p, edit) => { const e = editorOf(p); if (edit) edit(e); return priorityOf(e.items, e.joins, e.opened); };
JSON.stringify({
  apportion: IN.ws.map((x) => apportion(x, 100)),
  nextAt: IN.nows.map((c) => nextAt(c.hhmm, new Date(c.now), c.zone)),
  untouched: trip([{ group: [w(1, 1), w(2, 1), w(3, 1)] }, a(4)]),
  unweighted: trip([{ group: [a(1), a(2)] }, w(3, 5)]),
  reordered: trip([a(0), { group: [w(1, 1), w(2, 1), w(3, 1)] }, a(4)], (e) => { [e.items[0], e.items[4]] = [e.items[4], e.items[0]]; }),
  edited: trip([{ group: [w(1, 1), w(2, 1), w(3, 1)] }], (e) => { setShare(e.items[0], 50); setShare(e.items[1], 25); setShare(e.items[2], 25); }),
  left: trip([{ group: [w(1, 1), w(2, 1), w(3, 1)] }], (e) => { e.joins[1] = false; }),
  joined: trip([{ group: [w(1, 1), w(2, 2)] }, a(3)], (e) => { e.joins[1] = true; for (const [i, p] of [[0, 34], [1, 33], [2, 33]]) setShare(e.items[i], p); }),
});`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card's functions: %v\n%s", err, out)
	}
	var got struct {
		Apportion  [][]int         `json:"apportion"`
		NextAt     []string        `json:"nextAt"`
		Untouched  json.RawMessage `json:"untouched"`
		Unweighted json.RawMessage `json:"unweighted"`
		Reordered  json.RawMessage `json:"reordered"`
		Edited     json.RawMessage `json:"edited"`
		Left       json.RawMessage `json:"left"`
		Joined     json.RawMessage `json:"joined"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	for i, c := range apportionCases {
		if !reflect.DeepEqual(got.Apportion[i], c.want) {
			t.Errorf("the card apportions %v as %v, want %v", c.ws, got.Apportion[i], c.want)
		}
	}
	for i, c := range nextAtCases {
		if got.NextAt[i] != c.want {
			t.Errorf("%s: the card's ready by %s at %s is %s, want %s", c.zone, c.hhmm, c.now, got.NextAt[i], c.want)
		}
	}
	for name, c := range map[string]struct{ got, want string }{
		// Left as it was: sent as it was, 1:1:1 and no weights alike, never normalised to percent.
		"untouched":  {string(got.Untouched), `[{"group":[{"load":"l1","demand":"d","weight":1},{"load":"l2","demand":"d","weight":1},{"load":"l3","demand":"d","weight":1}]},{"load":"l4","demand":"d"}]`},
		"unweighted": {string(got.Unweighted), `[{"group":[{"load":"l1","demand":"d"},{"load":"l2","demand":"d"}]},{"load":"l3","demand":"d"}]`},
		// Moving other entries around a group leaves the group as it was.
		"reordered": {string(got.Reordered), `[{"load":"l4","demand":"d"},{"group":[{"load":"l1","demand":"d","weight":1},{"load":"l2","demand":"d","weight":1},{"load":"l3","demand":"d","weight":1}]},{"load":"l0","demand":"d"}]`},
		// Edited percents, a member leaving, a member joining: sent as the percents shown.
		"edited": {string(got.Edited), `[{"group":[{"load":"l1","demand":"d","weight":50},{"load":"l2","demand":"d","weight":25},{"load":"l3","demand":"d","weight":25}]}]`},
		"left":   {string(got.Left), `[{"group":[{"load":"l1","demand":"d","weight":34},{"load":"l2","demand":"d","weight":33}]},{"load":"l3","demand":"d"}]`},
		"joined": {string(got.Joined), `[{"group":[{"load":"l1","demand":"d","weight":34},{"load":"l2","demand":"d","weight":33},{"load":"l3","demand":"d","weight":33}]}]`},
	} {
		if c.got != c.want {
			t.Errorf("%s: the editor sends %s, want %s", name, c.got, c.want)
		}
	}
}

// cardScene is a script that loads the whole card, with the browser stubbed
// out, and a fake home-automation system: the site, one load "car" with its
// request command entity (when cmdState is not "") whose max is cmdMax, and
// the person's administrator flag. calls holds every action the card calls.
const cardScene = `
class HTMLElement {}
var customElements = { define() {} };
var window = {};
globalThis.setTimeout = () => 0;
Date.now = () => 0;
Math.random = () => 0.5;
` + "%s" + `
var calls = [];
function scene(admin, cmdState, cmdMax) {
  const devices = { s: { id: "s", identifiers: [["mqtt", "solcharge"]], name: "solcharge" },
    c: { id: "c", identifiers: [["mqtt", "solcharge_car"]], via_device_id: "s", name: "car" } };
  const entities = { "sensor.p": { entity_id: "sensor.p", device_id: "s", name: "Standing policy" } };
  const states = { "sensor.p": { state: "configuration", attributes: { policy: { priority: [{ load: "car", demand: "d" }] } } } };
  entities["sensor.z"] = { entity_id: "sensor.z", device_id: "s", name: "Time zone" };
  states["sensor.z"] = { state: "Europe/London", attributes: {} };
  if (cmdState) {
    entities["text.c"] = { entity_id: "text.car_request_command", device_id: "c", name: "Request command" };
    states["text.car_request_command"] = { entity_id: "text.car_request_command", state: cmdState, attributes: cmdMax ? { max: cmdMax } : {} };
  }
  const c = new SolchargeCard();
  c.shadowRoot = { innerHTML: "", querySelectorAll: () => [], activeElement: null };
  c.setConfig({});
  c._open = "car";
  c.hass = { user: { is_admin: admin }, devices, entities, states, callService: (d, s, data) => calls.push([d, s, data]) };
  return c;
}
// target sends a target command whose payload is exactly n characters long.
function target(c, n) {
  const pad = (k) => JSON.stringify({ id: "card-0-i", command: "target", kwh: 1, by: "x".repeat(k), preview: true }).length;
  calls = [];
  c._send("car", "load", { command: "target", kwh: 1, by: "x".repeat(n - pad(0)) }, true);
  return { calls, step: c._acts["load:car"] && c._acts["load:car"].step, html: c.shadowRoot.innerHTML };
}
`

// DEC-HA-CARD-AND-ANSWERED-COMMANDS, PER-HOUSEHOLD-001.C1,
// REQ-HA-REQUEST-ANSWER-001.C4: run as a home-automation system would run it
// (on macOS's osascript; skipped elsewhere), the card writes a load's command
// into that load's request command entity, which any user may set, and
// publishes a standing-policy change through the MQTT publish action. A load
// command of exactly the entity's 255 characters is sent; one of 256 is not,
// and the card says so in a plain sentence. A person who is not an
// administrator sees, in place of the standing-policy button, the one plain
// line saying who can change it, and the editor does not open; an
// administrator sees the button and not the line. A load whose request command
// entity is missing or unavailable shows its requests as such, with no button
// to fail; one never yet written to (state unknown) is usable.
func TestCardSendsEachCommandByTheActionItsSenderMayUse(t *testing.T) {
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(cardScene, "%s", string(b), 1) + `
const admin = scene(true, "unknown", 255);
const member = scene(false, "unknown", 255);
const r = {};
r.at255 = target(member, 255);
r.at256 = target(member, 256);
r.noMax = [target(scene(false, "unknown", 0), 255).calls.length, target(scene(false, "unknown", 0), 256).calls.length];
calls = [];
admin._send(null, "policy", { policy: { priority: [] } }, true);
r.policy = calls;
calls = [];
member._send("car", "load", { command: "stop" }, true);
r.stop = calls;
r.adminHtml = admin.shadowRoot.innerHTML;
r.memberHtml = scene(false, "unknown", 255).shadowRoot.innerHTML;
const m = scene(false, "unknown", 255);
m._openEditor();
r.memberEditor = !!m._dialog;
r.missing = scene(false, "", 0).shadowRoot.innerHTML;
r.unavailable = scene(false, "unavailable", 255).shadowRoot.innerHTML;
JSON.stringify(r);`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card: %v\n%s", err, out)
	}
	type call struct {
		Domain, Service string
		Data            map[string]any
	}
	type sent struct {
		Calls [][3]json.RawMessage `json:"calls"`
		Step  string               `json:"step"`
		HTML  string               `json:"html"`
	}
	var got struct {
		At255, At256          sent
		NoMax                 []int
		Policy, Stop          [][3]json.RawMessage
		AdminHTML, MemberHTML string
		MemberEditor          bool
		Missing, Unavailable  string
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	read := func(c [3]json.RawMessage) (out call) {
		_ = json.Unmarshal(c[0], &out.Domain)
		_ = json.Unmarshal(c[1], &out.Service)
		_ = json.Unmarshal(c[2], &out.Data)
		return out
	}
	const tooLong = "This request is too long for Home Assistant to send, so it was not sent."
	if len(got.At255.Calls) != 1 {
		t.Fatalf("a load command of 255 characters made the calls %v, want one", got.At255.Calls)
	}
	c := read(got.At255.Calls[0])
	v, _ := c.Data["value"].(string)
	if c.Domain != "text" || c.Service != "set_value" || c.Data["entity_id"] != "text.car_request_command" || len([]rune(v)) != 255 ||
		!strings.Contains(v, `"command":"target"`) || got.At255.Step != "preview" {
		t.Errorf("a load command of 255 characters is sent as %+v (step %q), want it set into the load's request command", c, got.At255.Step)
	}
	if len(got.At256.Calls) != 0 || got.At256.Step != "long" || !strings.Contains(got.At256.HTML, tooLong) {
		t.Errorf("a load command of 256 characters made the calls %v (step %q), want none and the card saying why", got.At256.Calls, got.At256.Step)
	}
	if !reflect.DeepEqual(got.NoMax, []int{1, 0}) {
		t.Errorf("with no max on the entity, 255 and 256 characters made %v calls, want [1 0]", got.NoMax)
	}
	if len(got.Stop) != 1 || read(got.Stop[0]).Domain != "text" {
		t.Errorf("a stop is sent as %v, want through the request command", got.Stop)
	}
	if len(got.Policy) != 1 {
		t.Fatalf("a standing-policy change made the calls %v, want one", got.Policy)
	}
	if p := read(got.Policy[0]); p.Domain != "mqtt" || p.Service != "publish" || p.Data["topic"] != "solcharge/site/policy/command" ||
		!strings.Contains(p.Data["payload"].(string), `"policy":{"priority":[]}`) {
		t.Errorf("a standing-policy change is sent as %+v, want published on the policy command topic", p)
	}
	const onlyAdmin = "Only a Home Assistant administrator can change the standing policy."
	if !strings.Contains(got.AdminHTML, `data-act="edit"`) || strings.Contains(got.AdminHTML, onlyAdmin) {
		t.Error("an administrator does not see the standing-policy button alone")
	}
	if strings.Contains(got.MemberHTML, `data-act="edit"`) || !strings.Contains(got.MemberHTML, onlyAdmin) || got.MemberEditor {
		t.Error("a person who is not an administrator is offered the standing-policy editor, or is not told who can change it")
	}
	if !strings.Contains(got.MemberHTML, `data-act="plan"`) || !strings.Contains(got.MemberHTML, `data-act="target"`) {
		t.Error("a person who is not an administrator does not see today's plan and the load's requests")
	}
	for name, html := range map[string]string{"missing": got.Missing, "unavailable": got.Unavailable} {
		if !strings.Contains(html, "Requests "+name) || strings.Contains(html, `data-act="target"`) || strings.Contains(html, `data-act="stop"`) {
			t.Errorf("with its request command %s, a load does not show its requests as %s, or still offers them", name, name)
		}
	}
}

// proseCases are sentences the program writes, from docs/MQTT.md and the live
// walk, with the short lines the card shows each as: broken at sentence ends,
// and a sentence longer than 60 characters also at each "; " and at each ": "
// after three words or more, each line capitalised and ending in a full stop,
// every word and figure as written.
var proseCases = []struct {
	in   string
	want []string
}{
	{"Will miss the 07:00 deadline on Sun 20 Dec. 40 kWh expected by 19:20 on Sun 20 Dec. Needs grid import now.",
		[]string{"Will miss the 07:00 deadline on Sun 20 Dec.", "40 kWh expected by 19:20 on Sun 20 Dec.", "Needs grid import now."}},
	// A load's name keeps its spelling in the program's words; the card
	// capitalises the line it opens.
	{"charger will miss its 18:00 deadline today.", []string{"Charger will miss its 18:00 deadline today."}},
	{`priority[2]: "overnight" of "Charger" is listed twice; each is listed once`,
		[]string{`Priority[2]: "overnight" of "Charger" is listed twice.`, "Each is listed once."}},
	{`The load "car" is being checked for commissioning. The check alone commands it. Ask again once the check has ended.`,
		[]string{`The load "car" is being checked for commissioning.`, "The check alone commands it.", "Ask again once the check has ended."}},
	{"Runs at 7.4 kW for 45 min, until 11:40.", []string{"Runs at 7.4 kW for 45 min, until 11:40."}},
	{"Runs on surplus 09:00 to 16:00. Whether it is met depends on surplus.",
		[]string{"Runs on surplus 09:00 to 16:00.", "Whether it is met depends on surplus."}},
	// Short: a label's colon and a short sentence keep their line.
	{"Held off: the daily heat demand's window starts at 11:00.", []string{"Held off: the daily heat demand's window starts at 11:00."}},
	{"The grid reading is stale: no fresh reading for 52 s.", []string{"The grid reading is stale: no fresh reading for 52 s."}},
	// Boundary: 60 characters keep their line, 61 break.
	{strings.Repeat("x", 27) + "; " + strings.Repeat("y", 31), []string{"X" + strings.Repeat("x", 26) + "; " + strings.Repeat("y", 31) + "."}},
	{strings.Repeat("x", 27) + "; " + strings.Repeat("y", 32), []string{"X" + strings.Repeat("x", 26) + ".", strings.Repeat("Y", 1) + strings.Repeat("y", 31) + "."}},
	{"", []string{}},
}

// OBL-USABILITY-001.C1: the card shows the program's own words
// (previews, refusals' reasons, alerts, load reasons, today's plan) only
// through its one prose function, never escaped straight into the page; run
// (on macOS's osascript; skipped elsewhere), that function turns each example
// sentence into the short lines above and changes nothing else.
func TestCardBreaksProgramProseIntoShortLines(t *testing.T) {
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	card := string(b)
	for _, re := range []string{`esc\([^)]*\.words`, `esc\([^)]*\.reason\b`, `esc\([^)]*\.today`, `reasons \|\| \[\]\)\.map\(\(x\) => ` + "`" + `<li>\$\{esc`} {
		if m := regexp.MustCompile(re).FindString(card); m != "" {
			t.Errorf("the card shows the program's words without its prose function: %s", m)
		}
	}
	if n := strings.Count(card, "${prose("); n < 7 {
		t.Errorf("the card shows the program's words through its prose function in %d places, want every one of its 7", n)
	}
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	src := "const LONG = 60;\n" + cardFuncs(t, card, "esc", "sentences", "clauses", "prose")
	var ins []string
	for _, c := range proseCases {
		ins = append(ins, c.in)
	}
	in, _ := json.Marshal(ins)
	script := src + `JSON.stringify({ lines: ` + string(in) + `.map(sentences), html: prose('a <b> & c; ` + strings.Repeat("d", 60) + `') });`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card's prose function: %v\n%s", err, out)
	}
	var got struct {
		Lines [][]string `json:"lines"`
		HTML  string     `json:"html"`
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	for i, c := range proseCases {
		if !reflect.DeepEqual(got.Lines[i], c.want) {
			t.Errorf("the card shows %q as %q, want %q", c.in, got.Lines[i], c.want)
		}
	}
	if want := `<span class="ln">A &lt;b&gt; &amp; c.</span><span class="ln">` + strings.Repeat("D", 1) + strings.Repeat("d", 59) + `.</span>`; got.HTML != want {
		t.Errorf("the card's prose is %s, want each line escaped in its own line: %s", got.HTML, want)
	}
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS, OBL-USABILITY-001.C2: run as a home-automation system would
// run it (on macOS's osascript; skipped elsewhere), the card shows no Solar
// tile for a site that announces no solar generation, shows one reading
// unavailable for a site whose solar reading is unavailable, and shows the
// reading when it is current.
func TestCardShowsSolarOnlyForASiteThatReadsIt(t *testing.T) {
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(cardScene, "%s", string(b), 1) + `
function solar(state) {
  const c = scene(true, "unknown", 255);
  const h = c._hass;
  if (state !== null) {
    h.entities["sensor.solar"] = { entity_id: "sensor.solar", device_id: "s", name: "Solar generation" };
    h.states["sensor.solar"] = { entity_id: "sensor.solar", state, attributes: {} };
  }
  c.hass = h;
  return c.shadowRoot.innerHTML.slice(0, c.shadowRoot.innerHTML.indexOf('class="loads"'));
}
JSON.stringify({ none: solar(null), unavailable: solar("unavailable"), current: solar("5230") });`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card: %v\n%s", err, out)
	}
	var got struct{ None, Unavailable, Current string }
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	tile := regexp.MustCompile(`<span class="k">Solar</span><span class="v">(.*?)</span></div>`)
	if tile.MatchString(got.None) || strings.Contains(got.None, ">Solar<") {
		t.Errorf("a site with no solar generation shows a Solar tile: %s", got.None)
	}
	if m := tile.FindStringSubmatch(got.Unavailable); m == nil || !strings.Contains(m[1], "unavailable") {
		t.Errorf("a site whose solar reading is unavailable does not show it as unavailable: %s", got.Unavailable)
	}
	if m := tile.FindStringSubmatch(got.Current); m == nil || m[1] != "5.2 kW" {
		t.Errorf("a site with a current solar reading does not show it: %s", got.Current)
	}
}

// JRN-REVIEW-ENERGY-001.C2, REQ-DEADLINE-OUTCOME-001.C1: run as a
// home-automation system would run it (on macOS's osascript; skipped
// elsewhere), a load opened on the card shows its energy in total beside
// today's, each as the sum of its solar, intended import and other import with
// the share from solar, and its latest deadline outcome: met, or missed with
// how far short it fell. Near-miss: one of the three totals unavailable shows
// the total as unavailable, never a figure from the other two, and leaves
// today's figure standing; an unavailable outcome shows as unavailable. A load
// with no deadline outcome yet shows none.
func TestCardShowsEachLoadsEnergyTotalAndLatestDeadlineOutcome(t *testing.T) {
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(cardScene, "%s", string(b), 1) + `
function detail(over, short) {
  const c = scene(false, "unknown", 255);
  const h = c._hass;
  const set = (name, state, attributes) => {
    const id = "sensor.car_" + name.toLowerCase().replace(/[^a-z0-9]+/g, "_");
    h.entities[id] = { entity_id: id, device_id: "c", name };
    h.states[id] = { entity_id: id, state, attributes: attributes || {} };
  };
  const base = {
    "Solar today": "3000", "Intended import today": "1000", "Other load-caused import today": "0",
    "Solar total": "40000", "Intended import total": "8000", "Other load-caused import total": "2000",
    "Latest deadline outcome": "missed",
  };
  const outcomes = { outcomes: [
    { demand: "overnight", deadline: "2026-12-18T07:00:00+10:00", met: true, shortfall_wh: 0 },
    { demand: "overnight", deadline: "2026-12-19T07:00:00+10:00", met: false, shortfall_wh: short === undefined ? 2400 : short },
  ] };
  for (const [n, s] of Object.entries({ ...base, ...over })) if (s !== null) set(n, s, n === "Latest deadline outcome" ? outcomes : {});
  c.hass = h;
  const html = c.shadowRoot.innerHTML;
  return html.slice(html.indexOf('class="facts"'), html.indexOf('class="acts"'));
}
JSON.stringify({
  missed: detail({}),
  met: detail({ "Latest deadline outcome": "met" }),
  none: detail({ "Latest deadline outcome": "none" }),
  outcomeGone: detail({ "Latest deadline outcome": "unavailable" }),
  totalGone: detail({ "Intended import total": "unavailable" }),
  totalMissing: detail({ "Other load-caused import total": null }),
  shortNear: detail({}, 49),
  shortAt: detail({}, 50),
  stopped: detail({ "Latest deadline outcome": "stopped" }, 1200),
});`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card: %v\n%s", err, out)
	}
	var got struct{ Missed, Met, None, OutcomeGone, TotalGone, TotalMissing, ShortNear, ShortAt, Stopped string }
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	fact := func(html, label string) (string, bool) {
		m := regexp.MustCompile(`<span class="k">` + label + `</span><span[^>]*>(.*?)</span></div>`).FindStringSubmatch(html)
		if m == nil {
			return "", false
		}
		return m[1], true
	}
	const today, total = "4.0 kWh, 75% from solar", "50.0 kWh, 80% from solar"
	for name, c := range map[string]struct {
		html, today, total, outcome string
	}{
		"missed":       {got.Missed, today, total, "Missed, 2.4 kWh short"},
		"met":          {got.Met, today, total, "Met"},
		"none":         {got.None, today, total, ""},
		"outcomeGone":  {got.OutcomeGone, today, total, `<span class="muted">unavailable</span>`},
		"totalGone":    {got.TotalGone, today, `<span class="muted">unavailable</span>`, "Missed, 2.4 kWh short"},
		"totalMissing": {got.TotalMissing, today, `<span class="muted">unavailable</span>`, "Missed, 2.4 kWh short"},
		// A shortfall under 0.05 kWh would print as "0.0 kWh short": the line says only Missed.
		"shortNear": {got.ShortNear, today, total, "Missed"},
		"shortAt":   {got.ShortAt, today, total, "Missed, 0.1 kWh short"},
		// REQ-DEADLINE-OUTCOME-001.C1: a household stop reads Stopped, with its shortfall, never Missed.
		"stopped": {got.Stopped, today, total, "Stopped, 1.2 kWh short"},
	} {
		if v, ok := fact(c.html, "Used today"); !ok || v != c.today {
			t.Errorf("%s: today's energy shows %q, want %q in %s", name, v, c.today, c.html)
		}
		if v, ok := fact(c.html, "Used in total"); !ok || v != c.total {
			t.Errorf("%s: the energy in total shows %q, want %q in %s", name, v, c.total, c.html)
		}
		v, ok := fact(c.html, "Last deadline")
		switch {
		case c.outcome == "" && ok:
			t.Errorf("%s: a load with no deadline outcome yet shows one: %q", name, v)
		case c.outcome != "" && (!ok || v != c.outcome):
			t.Errorf("%s: the latest deadline outcome shows %q, want %q in %s", name, v, c.outcome, c.html)
		}
	}
	if !strings.Contains(got.Missed, `<span class="bad">Missed`) || strings.Contains(got.Met, `class="bad"`) || strings.Contains(got.Stopped, `class="bad"`) {
		t.Error("a missed deadline is not marked as bad, or a met one is")
	}
}

// JRN-SESSION-TARGET-001.C5, OBL-USABILITY-001.C1: run as a home-automation
// system would run it (on macOS's osascript; skipped elsewhere), a load's
// progress line says "grid now" while its Grid import needed entity is on, on
// time, late or overdue alike. Near-miss: the entity off, unavailable or not
// announced says nothing of grid.
func TestCardProgressLineSaysWhenGridIsNeededNow(t *testing.T) {
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(cardScene, "%s", string(b), 1) + `
function line(over) {
  const states = { "Target": "8000", "Expectation": "expected by its deadline", "Overdue": "off", ...over };
  const v = (name) => (name in states && states[name] !== null ? { state: states[name], attributes: {} } : undefined);
  return progressLine(v, 50).text;
}
JSON.stringify({
  onTime: line({ "Grid import needed": "on" }),
  late: line({ "Grid import needed": "on", "Expectation": "will miss its deadline" }),
  overdue: line({ "Grid import needed": "on", "Overdue": "on" }),
  off: line({ "Grid import needed": "off" }),
  gone: line({ "Grid import needed": "unavailable" }),
  missing: line({}),
  notExpectedGrid: line({ "Expectation": "not expected", "Grid import needed": "on" }),
  notExpected: line({ "Expectation": "not expected", "Grid import needed": "off" }),
});`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card: %v\n%s", err, out)
	}
	var got map[string]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	for name, want := range map[string]string{
		"onTime":          "50% of 8.0 kWh · on time, grid now",
		"late":            "50% of 8.0 kWh · late, grid now",
		"overdue":         "50% of 8.0 kWh · overdue, grid now",
		"off":             "50% of 8.0 kWh · on time",
		"gone":            "50% of 8.0 kWh · on time",
		"missing":         "50% of 8.0 kWh · on time",
		"notExpectedGrid": "50% of 8.0 kWh · not expected to finish, grid now",
		"notExpected":     "50% of 8.0 kWh · not expected to finish",
	} {
		if got[name] != want {
			t.Errorf("%s: the progress line reads %q, want %q", name, got[name], want)
		}
	}
}

// JRN-OVERRIDE-001.C6, OBL-USABILITY-001.C6, REQ-HA-REQUEST-ANSWER-001.C1: run
// as a home-automation system would run it (on macOS's osascript; skipped
// elsewhere), the load's own view offers the forced run's end as one field
// with its unit, minutes or kWh, chosen beside it, between the session target
// and Stop. Its Start sends the forced run with the one end chosen: a
// duration exactly as before (60 minutes when none is typed), or an amount of
// energy in kWh with no duration, whatever was typed in the other unit. An
// amount that is missing, zero, negative or not a number is refused on the
// card in plain words and nothing is sent; the smallest amount the field
// steps to, 0.1 kWh, is sent, and so are amounts at and above the standing
// policy's most, which the program judges.
func TestCardStartsAForcedRunForADurationOrAnAmountOfEnergy(t *testing.T) {
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(cardScene, "%s", string(b), 1) + `
// start types the form into a fresh card, presses the forced run's Start and
// returns what the card called, the step it shows and its page.
function start(form) {
  const c = scene(false, "unknown", 255);
  for (const k of Object.keys(form)) c._form["car." + k] = form[k];
  c._render();
  calls = [];
  c._act({ act: "forced", load: "car" }, { stopPropagation() {} });
  return { calls: calls.map((x) => x[2].value), step: (c._acts["load:car"] || {}).step || "", html: c.shadowRoot.innerHTML };
}
const r = {};
r.durationDefault = start({});
r.duration = start({ minutes: "45", kw: "7" });
r.durationBesideEnergy = start({ end: "minutes", minutes: "30", energy: "5", kw: "7" });
r.smallest = start({ end: "energy", energy: "0.1", kw: "7" });
r.belowStep = start({ end: "energy", energy: "0.05", kw: "7" });
r.energyBesideMinutes = start({ end: "energy", energy: "12.5", minutes: "45" });
r.atMost = start({ end: "energy", energy: "100", kw: "7" });
r.aboveMost = start({ end: "energy", energy: "100.1", kw: "7" });
r.missing = start({ end: "energy", kw: "7" });
r.blank = start({ end: "energy", energy: "", kw: "7" });
r.zero = start({ end: "energy", energy: "0", kw: "7" });
r.negative = start({ end: "energy", energy: "-1", kw: "7" });
r.notNumber = start({ end: "energy", energy: "abc", kw: "7" });
r.viewMinutes = start({}).html;
const e = scene(false, "unknown", 255);
e._form["car.end"] = "energy";
e._render();
r.viewEnergy = e.shadowRoot.innerHTML;
JSON.stringify(r);`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card: %v\n%s", err, out)
	}
	type pressed struct {
		Calls []string `json:"calls"`
		Step  string   `json:"step"`
		HTML  string   `json:"html"`
	}
	var got map[string]json.RawMessage
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	press := func(name string) (p pressed) {
		if err := json.Unmarshal(got[name], &p); err != nil {
			t.Fatalf("reading %s: %v", name, err)
		}
		return p
	}
	// What is sent, each exactly: the duration as the card sent it before the
	// energy choice, and the energy with no duration.
	for name, want := range map[string]string{
		"durationDefault":      `{"id":"card-0-i","command":"forced_run","minutes":60,"preview":true}`,
		"duration":             `{"id":"card-0-i","command":"forced_run","minutes":45,"power_w":7000,"preview":true}`,
		"durationBesideEnergy": `{"id":"card-0-i","command":"forced_run","minutes":30,"power_w":7000,"preview":true}`,
		"smallest":             `{"id":"card-0-i","command":"forced_run","energy_kwh":0.1,"power_w":7000,"preview":true}`,
		"belowStep":            `{"id":"card-0-i","command":"forced_run","energy_kwh":0.05,"power_w":7000,"preview":true}`,
		"energyBesideMinutes":  `{"id":"card-0-i","command":"forced_run","energy_kwh":12.5,"preview":true}`,
		"atMost":               `{"id":"card-0-i","command":"forced_run","energy_kwh":100,"power_w":7000,"preview":true}`,
		"aboveMost":            `{"id":"card-0-i","command":"forced_run","energy_kwh":100.1,"power_w":7000,"preview":true}`,
	} {
		p := press(name)
		if !reflect.DeepEqual(p.Calls, []string{want}) || p.Step != "preview" {
			t.Errorf("%s: Start sent %q (step %q), want exactly %s, previewed", name, p.Calls, p.Step, want)
		}
	}
	const refused = "A forced run for energy needs an amount above 0 kWh, so it was not sent."
	for _, name := range []string{"missing", "blank", "zero", "negative", "notNumber"} {
		p := press(name)
		if len(p.Calls) != 0 || p.Step != "no-energy" || !strings.Contains(p.HTML, refused) {
			t.Errorf("%s: Start sent %q (step %q), want nothing sent and the card saying %q", name, p.Calls, p.Step, refused)
		}
	}
	if strings.Contains(press("smallest").HTML, refused) {
		t.Error("the smallest amount is sent but the card also says it was not")
	}
	// The view: one end field with its unit chosen beside it, on the load's
	// own view, between the session target and Stop.
	var minutes, energy string
	_ = json.Unmarshal(got["viewMinutes"], &minutes)
	_ = json.Unmarshal(got["viewEnergy"], &energy)
	sel := regexp.MustCompile(`<select class="unit" data-field="car\.end"[^>]*>\s*<option value="minutes" (selected)?>min</option><option value="energy" (selected)?>kWh</option></select>`)
	for name, c := range map[string]struct {
		html, field, chosen string
	}{"minutes": {minutes, `data-field="car.minutes" value="60"`, "min"}, "energy": {energy, `data-field="car.energy" value=""`, "kWh"}} {
		m := sel.FindStringSubmatch(c.html)
		if m == nil {
			t.Errorf("with %s chosen, the load's view has no choice of min or kWh beside the forced run's end", name)
			continue
		}
		if (c.chosen == "min") != (m[1] == "selected") || (c.chosen == "kWh") != (m[2] == "selected") {
			t.Errorf("with %s chosen, the choice shows %q", name, m[0])
		}
		if !strings.Contains(c.html, c.field) || strings.Count(c.html, "<select") != 1 || strings.Count(c.html, `data-act="forced"`) != 1 {
			t.Errorf("with %s chosen, the forced run is not one field in %s with one choice and one Start", name, c.chosen)
		}
		at := func(s string) int { return strings.Index(c.html, s) }
		if !(at(`data-act="target"`) < at(`data-field="car.end"`) && at(`data-field="car.end"`) < at(`data-act="forced"`) && at(`data-act="forced"`) < at(`data-act="stop"`)) {
			t.Errorf("with %s chosen, the actions are not session target, forced run, Stop in that order", name)
		}
	}
}

// OBL-USABILITY-001.C3: run as shipped (on macOS's osascript; skipped elsewhere),
// the card sends each action first as a preview and shows the answer it is
// given with a Confirm button, sends the real command only when Confirm is
// pressed, and sends nothing further for an action left unconfirmed, whether it
// is left alone or cancelled. The actions are a target and its withdrawal, a
// forced run and its withdrawal, a stop and its withdrawal and a policy change.
func TestCardSendsEachActionAsAPreviewFirstAndTheRealCommandOnlyOnConfirm(t *testing.T) {
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(cardScene, "%s", string(b), 1) + `
const ev = { stopPropagation() {} };
const sent = () => calls.map((x) => JSON.parse(x[1] === "publish" ? x[2].payload : x[2].value));
function answered(c, id, words) {
  c._hass.entities["sensor.a"] = { entity_id: "sensor.a", device_id: "s", name: "Latest answers" };
  c._hass.states["sensor.a"] = { entity_id: "sensor.a", state: "1", attributes: { answers: [{ id, accepted: true, preview: true, words }] } };
  c.hass = c._hass;
}
const actions = [
  ["target", "load:car", (c) => { c._form["car.kwh"] = 1.5; }],
  ["clear-target", "load:car"],
  ["forced", "load:car", (c) => { c._form["car.minutes"] = 30; }],
  ["end-forced", "load:car"],
  ["stop", "load:car"],
  ["end-stop", "load:car"],
  ["save", "site", (c) => { c._openEditor(); }],
];
const out = {};
for (const [name, place, setup] of actions) {
  const r = {};
  for (const confirm of [true, false]) {
    const c = scene(true, "unknown", 255);
    if (setup) setup(c);
    calls = [];
    c._act({ act: name, load: "car" }, ev);
    const first = sent();
    answered(c, first[0] && first[0].id, "Expect words for " + name + ".");
    const shown = c.shadowRoot.innerHTML;
    const beforeChoice = calls.length;
    c._render();
    const idle = calls.length;
    let after = idle;
    if (confirm) { c._act({ act: "confirm", place }, ev); after = calls.length; }
    else { c._act({ act: "cancel", place }, ev); c._render(); after = calls.length; }
    r[confirm ? "confirmed" : "left"] = { first, shown, beforeChoice, idle, after, all: sent() };
  }
  out[name] = r;
}
JSON.stringify(out);`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	res, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card: %v\n%s", err, res)
	}
	type run struct {
		First        []map[string]any
		Shown        string
		BeforeChoice int
		Idle, After  int
		All          []map[string]any
	}
	var got map[string]struct{ Confirmed, Left run }
	if err := json.Unmarshal(res, &got); err != nil {
		t.Fatalf("reading %s: %v", res, err)
	}
	if len(got) != 7 {
		t.Fatalf("the card ran %d of the 7 actions: %s", len(got), res)
	}
	for name, g := range got {
		for _, v := range []struct {
			what string
			r    run
		}{{"confirmed", g.Confirmed}, {"left", g.Left}} {
			r := v.r
			if len(r.First) != 1 || r.First[0]["preview"] != true {
				t.Errorf("%s (%s): the action first sent %v, want one command carrying the preview flag", name, v.what, r.First)
				continue
			}
			if !strings.Contains(r.Shown, "Expect words for "+name+".") || !strings.Contains(r.Shown, `data-act="confirm"`) {
				t.Errorf("%s (%s): once answered the card shows no answer with Confirm: %s", name, v.what, r.Shown)
			}
			if r.BeforeChoice != 1 || r.Idle != 1 {
				t.Errorf("%s (%s): the card sent %d then %d calls before Confirm was pressed, want 1", name, v.what, r.BeforeChoice, r.Idle)
			}
		}
		c, l := g.Confirmed, g.Left
		if c.After != 2 || len(c.All) != 2 || c.All[1]["preview"] != nil || c.All[1]["command"] != c.All[0]["command"] {
			t.Errorf("%s: Confirm made the calls %v, want the same command again with no preview flag", name, c.All)
		}
		if l.After != 1 {
			t.Errorf("%s: an action left unconfirmed made %d calls, want only its preview", name, l.After)
		}
	}
}

// DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED, REQ-HA-LOAD-PROGRESS-001.C2,
// OBL-USABILITY-001.C1: run as a home-automation system would run it (on
// macOS's osascript; skipped elsewhere), a load whose finish is not yet known
// says it is working out the finish time, calls itself neither late nor on
// time, and is not shown as bad; "grid now" still shows while grid is needed.
// Near-miss: on time and late read as before. Today's plan counts a demand
// whose finish is not yet known neither off track nor on track: it is never
// called on track while one is not yet known, a demand expected to miss still
// shows off track, and its row is not shown as bad.
func TestCardSaysAFinishNotYetKnownIsBeingWorkedOut(t *testing.T) {
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(cardScene, "%s", string(b), 1) + `
function line(over) {
  const states = { "Target": "8000", "Overdue": "off", ...over };
  const v = (name) => (name in states && states[name] !== null ? { state: states[name], attributes: {} } : undefined);
  return progressLine(v, 50);
}
const plan = { state: "ok", attributes: {} };
const d = (verdict, extra) => ({ load: "car", demand: "overnight", verdict, today: "x", ...extra });
function planRows(demands) {
  const c = scene(false, "unknown", 255);
  const h = c._hass;
  h.entities["sensor.plan"] = { entity_id: "sensor.plan", device_id: "s", name: "Standing policy and today's plan" };
  h.states["sensor.plan"] = { entity_id: "sensor.plan", state: "summary", attributes: { demands } };
  c._plan = true;
  c.hass = h;
  const html = c.shadowRoot.innerHTML;
  return html.slice(html.indexOf('class="plan"'));
}
JSON.stringify({
  unknown: line({ "Expectation": "finish not yet known", "Expected completion": "unavailable" }),
  unknownGrid: line({ "Expectation": "finish not yet known", "Expected completion": "unavailable", "Grid import needed": "on" }),
  onTime: line({ "Expectation": "expected by its deadline" }),
  late: line({ "Expectation": "will miss its deadline" }),
  linkUnknown: planLink(plan, [d("met"), d("finish not yet known")]),
  linkMissAndUnknown: planLink(plan, [d("expected to miss"), d("finish not yet known")]),
  linkMet: planLink(plan, [d("met"), d("met")]),
  linkUnknownEnded: planLink(plan, [d("met"), d("met", { outcome: "Met at 07:00." })]),
  rows: planRows([d("finish not yet known"), d("expected to miss")]),
});`
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card: %v\n%s", err, out)
	}
	type progress struct {
		Text string `json:"text"`
		Bad  bool   `json:"bad"`
	}
	var got struct {
		Unknown, UnknownGrid, OnTime, Late                         progress
		LinkUnknown, LinkMissAndUnknown, LinkMet, LinkUnknownEnded string
		Rows                                                       string
	}
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	for name, c := range map[string]struct {
		got  progress
		want progress
	}{
		"unknown":     {got.Unknown, progress{"50% of 8.0 kWh · working out finish time", false}},
		"unknownGrid": {got.UnknownGrid, progress{"50% of 8.0 kWh · working out finish time, grid now", false}},
		"onTime":      {got.OnTime, progress{"50% of 8.0 kWh · on time", false}},
		"late":        {got.Late, progress{"50% of 8.0 kWh · late", true}},
	} {
		if c.got != c.want {
			t.Errorf("%s: the progress line is %+v, want %+v", name, c.got, c.want)
		}
	}
	for name, c := range map[string]struct{ got, want string }{
		"linkUnknown":        {got.LinkUnknown, `<button class="link" data-act="plan">Today's plan: finish of 1 not yet known</button>`},
		"linkMissAndUnknown": {got.LinkMissAndUnknown, `<button class="link" data-act="plan">Today's plan: <span class="bad">1 off track</span></button>`},
		"linkMet":            {got.LinkMet, `<button class="link" data-act="plan">Today's plan: on track</button>`},
		"linkUnknownEnded":   {got.LinkUnknownEnded, `<button class="link" data-act="plan">Today's plan: on track</button>`},
	} {
		if c.got != c.want {
			t.Errorf("%s: the plan link is %s, want %s", name, c.got, c.want)
		}
	}
	if n := strings.Count(got.Rows, `class="pt bad"`); n != 1 {
		t.Errorf("today's plan marks %d rows as bad, want only the one expected to miss: %s", n, got.Rows)
	}
}

// cardPage is the shipped card (%s) on a stand-in page: the card's own markup
// is parsed into elements that carry its listeners, and a person's input
// reaches them as the events a browser gives, in its order. A press makes its
// click only if what was pressed is still on the page, focus is lost with a
// field that is replaced, timers run only as time passes, and every request
// gets its own identifier. The site has two loads, "car" and "pool", and a
// policy of four demands, the last two in a share group.
const cardPage = `
var now = 0, timers = [], seq = 0;
Date.now = () => now;
Math.random = () => (++seq + 0.5) / 1000;
globalThis.setTimeout = (f, ms) => { timers.push({ f, at: now + (ms || 0), n: ++seq }); return seq; };
globalThis.clearTimeout = (n) => { timers = timers.filter((t) => t.n !== n); };
function pass(ms) {
  const to = now + ms;
  for (;;) {
    const t = timers.filter((x) => x.at <= to).sort((a, b) => a.at - b.at || a.n - b.n)[0];
    if (!t) break;
    timers = timers.filter((x) => x !== t);
    now = t.at;
    t.f();
  }
  now = to;
}
class Target {
  constructor() { this.on = []; }
  addEventListener(t, f, capture) { this.on.push({ t, f, capture: !!capture }); }
  removeEventListener(t, f, capture) { this.on = this.on.filter((l) => !(l.t === t && l.f === f && l.capture === !!capture)); }
  hear(ev, capture) { for (const l of [...this.on]) if (l.t === ev.type && (capture === null || l.capture === capture)) l.f(ev); }
}
var window = new Target();
const unesc = (s) => s.replace(/&lt;/g, "<").replace(/&gt;/g, ">").replace(/&quot;/g, '"').replace(/&#39;/g, "'").replace(/&amp;/g, "&");
class El extends Target {
  constructor(tag, attrs, parent) {
    super();
    Object.assign(this, { tagName: tag.toUpperCase(), attrs, parent, kids: [], text: "", dataset: {}, style: {}, validity: { badInput: false }, value: attrs.value || "" });
    for (const k of Object.keys(attrs)) if (k.startsWith("data-")) this.dataset[k.slice(5)] = attrs[k];
  }
  get all() { return this.kids.flatMap((k) => [k, ...k.all]); }
  get shown() { return this.text + this.kids.map((k) => k.shown).join(" "); }
  get live() { let e = this; while (e.parent) e = e.parent; return e instanceof Root; }
  set innerHTML(html) {
    this.kids.forEach((k) => (k.parent = null));
    this.kids = [];
    this.text = "";
    let at = this;
    for (const m of html.replace(/<style>[^]*?<\/style>/g, "").matchAll(/<(\/?)([a-z-]+)((?:\s+[a-z-]+(?:="[^"]*")?)*)\s*>|([^<]+)/g)) {
      if (m[4]) at.text += unesc(m[4]);
      else if (m[1]) {
        if (at.tagName !== m[2].toUpperCase()) throw new Error("unbalanced " + m[0]);
        if (at.tagName === "SELECT") at.value = (at.kids.find((k) => "selected" in k.attrs) || at.kids[0]).attrs.value;
        at = at.parent;
      } else {
        const attrs = {};
        for (const a of m[3].matchAll(/([a-z-]+)(?:="([^"]*)")?/g)) attrs[a[1]] = unesc(a[2] || "");
        const el = new El(m[2], attrs, at);
        at.kids.push(el);
        if (el.tagName !== "INPUT") at = el;
      }
    }
    if (at !== this) throw new Error("unclosed " + at.tagName);
  }
  querySelectorAll(sel) {
    const ways = sel.split(",").map((s) => {
      const m = s.match(/^([a-z]*)\[([a-z-]+)(?:="([^"]*)")?\]$/);
      if (!m) throw new Error("the stand-in page cannot select " + s);
      return (e) => (!m[1] || e.tagName === m[1].toUpperCase()) && m[2] in e.attrs && (m[3] === undefined || e.attrs[m[2]] === m[3]);
    });
    return this.all.filter((e) => ways.some((w) => w(e)));
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
  focus() { focusOn(this); }
  // More to read is taller: enough to tell one block's height from another's.
  getBoundingClientRect() { return { height: this.shown.length }; }
}
class Root extends El {
  constructor() { super("root", {}, null); this.focused = null; }
  get activeElement() { return this.focused && this.focused.live ? this.focused : null; }
}
var page;
class HTMLElement { attachShadow() { return (this.shadowRoot = page = new Root()); } }
var customElements = { define() {} };
function fire(el, type) {
  const ev = { type, target: el, stopPropagation() { this.stopped = true; } };
  window.hear(ev, true);
  if (!el) return window.hear(ev, false);
  const path = [];
  for (let e = el; e; e = e.parent) path.push(e);
  for (const e of [...path].reverse()) if (e !== el) e.hear(ev, true);
  el.hear(ev, null);
  const bubbles = type !== "focus" && type !== "blur";
  for (const e of path.slice(1)) if (bubbles && !ev.stopped) e.hear(ev, false);
  if (bubbles && !ev.stopped) window.hear(ev, false);
}
const isField = (e) => !!e && (e.tagName === "INPUT" || e.tagName === "SELECT");
function focusOn(el) {
  const old = page.activeElement;
  if (old === el) return;
  if (old && old.dirty) { old.dirty = false; fire(old, "change"); }
  page.focused = null;
  if (old) fire(old, "blur");
  page.focused = el;
  if (el) fire(el, "focus");
}
` + "%s" + `
var calls = [];
const sent = () => calls.map((x) => JSON.parse(x[1] === "publish" ? x[2].payload : x[2].value));
const last = () => sent()[calls.length - 1];
let world, card;
const answersList = () => world.states["sensor.a"].attributes.answers;
// update is home automation giving the card its state again.
function update() { card.hass = { ...world, callService: (d, s, data) => calls.push([d, s, data]) }; }
function start() {
  now = 0; timers = []; calls = []; window.on = [];
  const dev = (id, i, name) => ({ id, identifiers: [["mqtt", i]], name, via_device_id: id === "s" ? undefined : "s" });
  world = { user: { is_admin: true }, devices: { s: dev("s", "solcharge", "solcharge"), c: dev("c", "solcharge_car", "car"), p: dev("p", "solcharge_pool", "pool") }, entities: {}, states: {} };
  const add = (id, d, name, state, attributes) => {
    world.entities[id] = { entity_id: id, device_id: d, name };
    world.states[id] = { entity_id: id, state, attributes };
  };
  const d = (load, weight) => ({ load, demand: "d", ...(weight ? { weight } : {}) });
  add("sensor.p", "s", "Standing policy", "configuration", { policy: { priority: [d("a"), d("b"), { group: [d("x", 60), d("y", 40)] }],
    one_off_requests: [{ load: "car", forced_run_max_w: 7000 }] } });
  add("sensor.a", "s", "Latest answers", "0", { answers: [] });
  add("sensor.z", "s", "Time zone", "Europe/London", {});
  for (const l of ["c", "p"]) {
    add("text." + l, l, "Request command", "unknown", { max: 255 });
    add("sensor.t" + l, l, "Target", "none", {});
  }
  card = new SolchargeCard();
  card.setConfig({});
  update();
  click(q('[data-load="car"]'));
}
function q(sel) { const e = page.querySelector(sel); if (!e) throw new Error("not on the card: " + sel); return e; }
const btn = (act) => q('[data-act="' + act + '"]');
const nth = (act, i) => page.querySelectorAll('[data-act="' + act + '"]').find((e) => e.dataset.i === String(i));
const field = (n) => q('[data-field="' + n + '"]');
const share = (i) => q('[data-share="' + i + '"]');
const offers = (act) => page.querySelectorAll('[data-act="' + act + '"]').length > 0;
const confirmable = () => offers("confirm");
// down and up are a mouse button's; the page's own work runs between them.
function down(el) { fire(el, "pointerdown"); fire(el, "mousedown"); focusOn(isField(el) || el.tagName === "BUTTON" ? el : null); pass(1); }
function up(el) { fire(el, "pointerup"); fire(el, "mouseup"); if (el.live) fire(el, "click"); pass(1); }
function click(el) { down(el); pass(80); up(el); }
// tap is a touch: the finger lifts before any field is left, and the click comes later still. mid runs in each gap.
function tap(el, mid) {
  fire(el, "pointerdown"); mid(); pass(80);
  fire(el, "pointerup"); mid(); pass(200);
  if (el.live) { fire(el, "mousedown"); focusOn(isField(el) || el.tagName === "BUTTON" ? el : null); }
  mid(); pass(20);
  if (el.live) { fire(el, "mouseup"); fire(el, "click"); }
  pass(1);
}
// type puts a value in the field that has focus; choose picks a list's option in its popup, as a keyboard can too.
function type(el, v) { if (page.activeElement !== el) throw new Error("typing in a field without focus"); el.value = v; el.dirty = true; fire(el, "input"); pass(1); }
function choose(el, v) { el.value = v; fire(el, "input"); fire(el, "change"); pass(1); }
function enter(el, v) { click(el); type(el, v); }
// part types some of a time: its value stays empty, so the browser makes no input event. up is where the key is released.
function part(el, up) { if (page.activeElement !== el) throw new Error("typing in a field without focus"); fire(el, "keydown"); el.validity.badInput = true; up(); pass(1); }
function leave() { focusOn(null); pass(1); }
function answer(id, a) { answersList().push({ id, accepted: true, preview: true, words: "Expected.", ...a }); update(); pass(1); }
const accept = () => answer(last().id);
const sorted = (v) => Array.isArray(v) ? v.map(sorted) : v && typeof v === "object" ? Object.fromEntries(Object.keys(v).sort().map((k) => [k, sorted(v[k])])) : v;
const body = (c) => { const { id, preview, ...rest } = c; return JSON.stringify(sorted(rest)); };
const on = (id, name, d) => { world.entities[id] = { entity_id: id, device_id: d, name }; world.states[id] = { entity_id: id, state: "on", attributes: {} }; update(); };
let bad;
const want = (ok, what) => { if (!ok) bad.push(what); };
const results = {};
function check(name, f) { bad = []; try { start(); f(); } catch (e) { bad.push("" + e); } results[name] = bad; }
// The requests the card can preview, each with how a person asks for it. from is the form it is built from.
const requests = {
  target: { from: "target", ask() { enter(field("car.kwh"), "5"); click(btn("target")); } },
  "target by": { from: "target", ask() { enter(field("car.by"), "07:00"); click(btn("target")); } },
  "clear target": { ask() { world.states["sensor.tc"].state = "9000"; update(); click(btn("clear-target")); } },
  "forced run": { from: "forced", ask() { click(btn("forced")); } },
  "forced run for energy": { from: "forced", ask() { choose(field("car.end"), "energy"); type(field("car.energy"), "3"); click(btn("forced")); } },
  "cancel forced run": { ask() { on("switch.f", "Forced run", "c"); click(btn("end-forced")); } },
  stop: { ask() { click(btn("stop")); } },
  resume: { ask() { on("switch.s", "Stop", "c"); click(btn("end-stop")); } },
  policy: { ask() { click(btn("edit")); click(nth("down", 0)); click(btn("save")); } },
};
`

// runCardPage runs the checks a script makes on cardPage and reports each one
// that did not hold; names is every check it must have run.
func runCardPage(t *testing.T, checks string, names ...string) {
	t.Helper()
	osa, err := exec.LookPath("osascript")
	if err != nil {
		t.Skip("no osascript: the card's own functions are checked on macOS only")
	}
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	script := strings.Replace(cardPage, "%s", string(b), 1) + checks + "\nJSON.stringify(results);"
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, osa, "-l", "JavaScript", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("running the card: %v\n%s", err, out)
	}
	var got map[string][]string
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("reading %s: %v", out, err)
	}
	if len(got) != len(names) {
		t.Errorf("%d checks ran, want %d", len(got), len(names))
	}
	for _, n := range names {
		bad, ran := got[n]
		if !ran {
			t.Errorf("%s: not run", n)
		}
		for _, b := range bad {
			t.Errorf("%s: %s", n, b)
		}
	}
}

var cardRequests = []string{"target", "target by", "clear target", "forced run", "forced run for energy", "cancel forced run", "stop", "resume", "policy"}

// OBL-USABILITY-001.C3: Confirm is offered only on the accepted answer to the
// preview it sends, never before an answer, on another request's answer or on
// a refusal, and it sends the previewed command whole, changed only in its
// identifier and preview mark. The command confirmed keeps its answer through
// a later edit.
func TestCardConfirmsOnlyTheAcceptedAnswerToThePreviewItSends(t *testing.T) {
	runCardPage(t, `
for (const [name, r] of Object.entries(requests)) check(name, () => {
  r.ask();
  want(calls.length === 1 && last().preview === true, "asking sent " + JSON.stringify(sent()));
  const asked = last();
  want(!confirmable(), "Confirm is offered before an answer");
  answer("card-other");
  want(!confirmable(), "Confirm is offered on another request's answer");
  answer(asked.id, { accepted: false, preview: undefined, words: undefined, reasons: ["No."] });
  want(!confirmable() && page.shown.includes("Refused:"), "a refusal offers Confirm or is not shown");
  start();
  r.ask();
  const again = last();
  accept();
  want(confirmable(), "the accepted preview offers no Confirm");
  click(btn("confirm"));
  want(calls.length === 2 && !("preview" in last()) && last().id !== again.id, "Confirm sent " + JSON.stringify(sent()));
  want(body(last()) === body(again), "Confirm sent " + body(last()) + ", previewed " + body(again));
  want(!confirmable(), "Confirm is offered again once pressed");
  answer(last().id, { preview: undefined });
  const done = page.querySelectorAll('[data-act="cancel"]').length;
  if (name === "policy") click(nth("down", 0));
  else enter(field("car.kwh"), "8");
  leave();
  want(done === 1 && offers("cancel"), "the confirmed command's answer went with an edit");
});
`, cardRequests...)
}

// OBL-USABILITY-001.C3: an edit to the load form a previewed request came from
// withdraws the preview and its Confirm at once, a field left empty at preview
// included, while the field keeps its focus and is not replaced; an answer
// that comes later brings nothing back, and previewing again sends what is on
// screen. Near-miss: an edit to another form or another load leaves the
// Confirm, and so does any edit while the request was built from no field. A
// time typed in part is an edit too, though its value is still empty.
func TestCardLoadFormEditWithdrawsItsOwnPreviewOnly(t *testing.T) {
	names := append([]string{}, cardRequests[:len(cardRequests)-1]...)
	runCardPage(t, `
const edits = [["car.kwh", "12", "target"], ["car.by", "08:30", "target"], ["car.minutes", "45", "forced"], ["car.energy", "4", "forced"], ["car.kw", "3", "forced"], ["car.end", "", "forced"], ["pool.kwh", "2", ""]];
for (const [name, r] of Object.entries(requests)) if (name !== "policy") check(name, () => {
  let done = 0;
  for (const state of ["accepted", "refused", "unanswered"]) for (const [f, v, form] of edits) {
    start();
    r.ask();
    const asked = last();
    if (state === "accepted") accept();
    if (state === "refused") answer(asked.id, { accepted: false, reasons: ["No."] });
    if (f.startsWith("pool.")) {
      // Another load's form, with the first load's preview still pending.
      click(q('[data-load="pool"]'));
      enter(field(f), v);
      click(q('[data-load="car"]'));
    } else {
      if (!page.querySelector('[data-field="' + f + '"]')) continue;
      const el = field(f);
      click(el);
      if (f === "car.end") { el.value = el.value === "energy" ? "minutes" : "energy"; fire(el, "input"); }
      else type(el, v);
      want(el.live && page.activeElement === el, state + ": typing in " + f + " lost the field");
    }
    done++;
    const pending = q('[data-answer="load:car"]').shown.trim() !== "";
    want(pending === (form !== r.from), state + ": after an edit to " + f + " the preview is " + (pending ? "still shown" : "gone"));
    want(confirmable() === (state === "accepted" && form !== r.from), state + ": after an edit to " + f + " Confirm is " + (confirmable() ? "offered" : "not offered"));
    if (state === "unanswered") {
      leave();
      accept();
      want(confirmable() === (form !== r.from), "a late answer after an edit to " + f + (confirmable() ? " offers Confirm" : " offers none"));
    }
  }
  want(done >= 9, "only " + done + " edits were made");
});
check("previewed again", () => {
  requests.target.ask();
  accept();
  enter(field("car.kwh"), "12");
  click(btn("target"));
  want(calls.length === 2 && last().preview === true && last().kwh === 12, "Set sent " + JSON.stringify(last()));
  accept();
  click(btn("confirm"));
  want(calls.length === 3 && last().kwh === 12, "Confirm sent " + JSON.stringify(last()));
});
// A time typed in part shows on screen while its value is still empty.
const partly = (ask, up) => { ask(); accept(); const el = field("car.by"); click(el); fire(el, "keyup"); want(confirmable(), "a key that changed nothing withdrew the preview"); part(el, () => up(el)); return el; };
check("a time typed in part", () => {
  for (const state of ["accepted", "unanswered"]) {
    start();
    requests.target.ask();
    if (state === "accepted") accept();
    const el = field("car.by");
    click(el);
    part(el, () => fire(el, "keyup"));
    want(!confirmable() && q('[data-answer="load:car"]').shown.trim() === "", state + ": the preview stays with a time typed in part");
    want(el.live && page.activeElement === el, state + ": the time being typed lost its field");
    if (state === "unanswered") accept();
    want(!confirmable(), state + ": Confirm is offered with a time typed in part");
  }
});
check("a time typed in part, its key released elsewhere", () => {
  partly(requests.target.ask, () => { focusOn(field("car.kwh")); fire(field("car.kwh"), "keyup"); });
  want(!confirmable(), "Confirm is offered with a time typed in part");
});
check("a time typed in part beside another request", () => {
  partly(requests["forced run"].ask, (el) => fire(el, "keyup"));
  want(confirmable(), "a time the previewed request does not use withdrew it");
});
// The power field, left untouched, shows the policy's limit.
check("a new power limit", () => {
  const limit = (w) => { world.states["sensor.p"] = { ...world.states["sensor.p"], attributes: { policy: { ...world.states["sensor.p"].attributes.policy, one_off_requests: [{ load: "car", forced_run_max_w: w }] } } }; update(); };
  requests["forced run"].ask();
  accept();
  update();
  want(confirmable() && field("car.kw").value === "7", "the same limit withdrew the preview");
  limit(6000);
  want(!confirmable() && field("car.kw").value === "6", "the power shown changed and the earlier preview can be confirmed");
  enter(field("car.kw"), "3");
  click(btn("forced"));
  accept();
  limit(5000);
  want(confirmable() && field("car.kw").value === "3", "a limit that is not shown withdrew the preview");
});
`, append(names, "previewed again", "a time typed in part", "a time typed in part, its key released elsewhere",
		"a time typed in part beside another request", "a new power limit")...)
}

// OBL-USABILITY-001.C3: a forced run is sent with the power its field shows,
// for a duration and for an amount of energy alike: the standing policy's limit
// while untouched, a typed power as typed, above the limit too, and no power
// once the field is cleared, with or without typing first, or holds a value
// typed in part, which the browser reports as empty; the field stays blank and
// a new limit fills nothing in. A pending preview is withdrawn when the power
// shown changes, by an edit or by a new limit while untouched; a new limit
// leaves the preview of a typed or cleared field.
func TestCardForcedRunSendsThePowerItsFieldShows(t *testing.T) {
	runCardPage(t, `
const limit = (w) => { world.states["sensor.p"] = { ...world.states["sensor.p"], attributes: { policy: { ...world.states["sensor.p"].attributes.policy, one_off_requests: [{ load: "car", forced_run_max_w: w }] } } }; update(); };
const power = () => field("car.kw").value;
// refuse is the program's reply to a request with no power.
const refuse = () => answer(last().id, { accepted: false, preview: undefined, words: undefined, reasons: ["No power."] });
// ends are the two ways a forced run is bounded, each with what the request then carries.
const ends = {
  duration: [() => {}, "minutes", 60],
  energy: [() => { choose(field("car.end"), "energy"); type(field("car.energy"), "3"); leave(); }, "energy_kwh", 3],
};
const edits = {
  "typed then cleared": () => { enter(field("car.kw"), "3"); type(field("car.kw"), ""); },
  "cleared without typing": () => enter(field("car.kw"), ""),
  "typed in part": () => { const el = field("car.kw"); click(el); el.validity.badInput = true; type(el, ""); },
};
// begin opens a fresh card with the run bounded that way; asked checks what Start then sends.
function begin(end) { start(); ends[end][0](); }
function asked(end, w, what) {
  click(btn("forced"));
  const c = last(), [, key, v] = ends[end];
  want(c.command === "forced_run" && c.preview === true && c[key] === v && c.power_w === w && ("power_w" in c) === (w !== undefined), end + ", " + what + ": Start sent " + JSON.stringify(c));
}
for (const end of Object.keys(ends)) {
  check(end + ": untouched", () => {
    begin(end);
    want(power() === "7", "the field shows " + JSON.stringify(power()));
    asked(end, 7000, "untouched");
    accept();
    click(btn("confirm"));
    want(last().power_w === 7000 && !("preview" in last()), "Confirm sent " + JSON.stringify(last()));
  });
  check(end + ": typed", () => {
    for (const [v, w] of [["2.2", 2200], ["9", 9000]]) {
      begin(end);
      enter(field("car.kw"), v);
      asked(end, w, "typed " + v);
      accept();
      limit(5000);
      want(confirmable() && power() === v, "a new limit withdrew the preview of " + v + " kW, or changed the field to " + JSON.stringify(power()));
      click(btn("confirm"));
      want(last().power_w === w, "Confirm sent " + JSON.stringify(last()));
    }
  });
  for (const [name, edit] of Object.entries(edits)) check(end + ": " + name, () => {
    begin(end);
    edit();
    want(power() === "", "the field shows " + JSON.stringify(power()));
    asked(end, undefined, name);
    want(power() === "", "after Start the field shows " + JSON.stringify(power()));
    refuse();
    want(!confirmable() && page.shown.includes("No power."), "the refusal offers Confirm or is not shown");
    limit(6000);
    want(power() === "" && page.shown.includes("No power."), "a new limit filled the field with " + JSON.stringify(power()) + " or withdrew the preview");
    asked(end, undefined, name + ", after a new limit");
    limit(5000);
    accept();
    want(confirmable() && power() === "", "a new limit withdrew the preview awaiting its reply");
  });
  check(end + ": a limit changed under a cleared field still in focus", () => {
    begin(end);
    enter(field("car.kw"), "");
    limit(6000);
    asked(end, undefined, "cleared");
    want(power() === "", "the field shows " + JSON.stringify(power()));
  });
  check(end + ": clearing withdraws the preview", () => {
    for (const first of [undefined, "3"]) {
      begin(end);
      if (first) enter(field("car.kw"), first);
      click(btn("forced"));
      accept();
      enter(field("car.kw"), "");
      want(!confirmable() && q('[data-answer="load:car"]').shown.trim() === "", "the preview of " + (first || "the limit") + " stayed");
    }
  });
  check(end + ": a new limit under an untouched field", () => {
    for (const [from, to, shown] of [[7000, 6000, "6"], [7000, undefined, ""], [undefined, 6000, "6"]]) {
      begin(end);
      limit(from);
      asked(end, from, "limit " + from);
      accept();
      update();
      want(confirmable(), "the same limit " + from + " withdrew the preview");
      limit(to);
      want(!confirmable() && power() === shown, "limit " + from + " to " + to + ": the preview stayed, or the field shows " + JSON.stringify(power()));
      asked(end, to, "limit " + from + " to " + to);
    }
  });
}
`, "duration: untouched", "duration: typed", "duration: typed then cleared", "duration: cleared without typing", "duration: typed in part",
		"duration: a limit changed under a cleared field still in focus", "duration: clearing withdraws the preview", "duration: a new limit under an untouched field",
		"energy: untouched", "energy: typed", "energy: typed then cleared", "energy: cleared without typing", "energy: typed in part",
		"energy: a limit changed under a cleared field still in focus", "energy: clearing withdraws the preview", "energy: a new limit under an untouched field")
}

// cardLoad is a load as the publisher announces it: the identifier its device
// carries after the node's, and the device's name.
type cardLoad struct {
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	Announced string `json:"announced"`
}

// cardAnnounced is what the publisher announces for a simulated or live site
// with these loads, in this order, and these one-off limits: each load's
// device, the standing policy entity's attributes and whether the site has a
// run mode.
func cardAnnounced(t *testing.T, sim bool, names []string, oneOff map[string]config.OneOffLimits) string {
	t.Helper()
	r := newAnswerRigPolicy(t, brokertest.Start(t), sim, true, config.Policy{OneOff: oneOff})
	var views []loop.LoadView
	for _, n := range names {
		views = append(views, up(n))
	}
	r.observe(views...)
	r.w.expect(t, answersState, "none")
	devices := func() map[string]string {
		out := map[string]string{}
		for _, m := range r.w.seen() {
			var body struct {
				Device struct {
					Identifiers []string `json:"identifiers"`
					Name        string   `json:"name"`
				} `json:"device"`
			}
			if strings.HasSuffix(m.topic, "/config") && json.Unmarshal([]byte(m.payload), &body) == nil && len(body.Device.Identifiers) > 0 {
				if slug, ok := strings.CutPrefix(body.Device.Identifiers[0], "solcharge_"); ok {
					out[body.Device.Name] = slug
				}
			}
		}
		return out
	}
	eventually(t, "the loads and the standing policy are announced", func() bool {
		return len(devices()) == len(names) && r.w.get("solcharge/site/policy") != "" &&
			(!sim || r.w.get("homeassistant/sensor/solcharge/run_mode/config") != "")
	})
	seen := devices()
	var loads []cardLoad
	for _, n := range names {
		announced := n
		if sim {
			announced += " (simulated)"
		}
		if seen[announced] == "" {
			t.Fatalf("no device is announced as %q: %v", announced, seen)
		}
		loads = append(loads, cardLoad{Name: n, Slug: seen[announced], Announced: announced})
	}
	b, err := json.Marshal(map[string]any{
		"loads":  loads,
		"policy": json.RawMessage(r.w.get("solcharge/site/policy")),
		"mode":   r.w.get("homeassistant/sensor/solcharge/run_mode/config") != "",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// JRN-OVERRIDE-001.C1, JRN-OVERRIDE-001.C4, OBL-USABILITY-001.C3: each load's
// forced-run field, Start, Stop and pending preview follow that load's own
// one-off limits, by the name it is configured with, on a simulated site and a
// live one. The load's device may carry a hyphen, a collision number in its
// identifier, a person's rename (here another load's name) or a configured name
// ending " (simulated)". Near-miss: a load whose name differs only in
// punctuation and has no limit of its own shows a blank field and sends no
// power, and keeps its own Start and Stop.
func TestCardReadsEachLoadsOwnOneOffLimits(t *testing.T) {
	// "car 1" and "car/1" share an identifier, so "car/1" is numbered.
	names := []string{"car 1", "car-1", "car/1", "hot-water", "boiler", "fan (simulated)", "fan", "pool-pump", "pool pump"}
	limit := func(w float64) config.OneOffLimits { return config.OneOffLimits{MaxForcedRunW: w} }
	oneOff := map[string]config.OneOffLimits{
		"car-1": limit(7000), "car/1": limit(2000), "hot-water": limit(3000), "boiler": limit(2500),
		"fan (simulated)": limit(1500), "fan": limit(4000),
		"pool-pump": {ForcedRunsSet: true, StopsSet: true},
	}
	for _, sim := range []bool{false, true} {
		t.Run(fmt.Sprintf("simulated=%v", sim), func(t *testing.T) {
			runCardPage(t, `
const announcedSite = `+cardAnnounced(t, sim, names, oneOff)+`;
const id = (name) => announcedSite.loads.find((l) => l.name === name).slug;
let policy;
function scene() {
  calls = [];
  policy = JSON.parse(JSON.stringify(announcedSite.policy));
  world = { user: { is_admin: true }, devices: { s: { id: "s", identifiers: [["mqtt", "solcharge"]], name: "solcharge" } }, entities: {}, states: {} };
  const add = (eid, d, name, state, attributes) => {
    world.entities[eid] = { entity_id: eid, device_id: d, name };
    world.states[eid] = { entity_id: eid, state, attributes };
  };
  add("sensor.p", "s", "Standing policy", "configuration", policy);
  add("sensor.a", "s", "Latest answers", "0", { answers: [] });
  if (announcedSite.mode) add("sensor.m", "s", "Run mode", "simulated", {});
  for (const l of announcedSite.loads) {
    world.devices[l.slug] = { id: l.slug, identifiers: [["mqtt", "solcharge_" + l.slug]], name: l.announced, via_device_id: "s",
      name_by_user: l.name === "boiler" ? "car-1" : null };
    add("text." + l.slug, l.slug, "Request command", "unknown", { max: 255 });
  }
  card = new SolchargeCard();
  card.setConfig({});
  update();
}
function open(name) { if (card._open !== id(name)) click(q('button[data-load="' + id(name) + '"]')); }
function power(name) { return field(id(name) + ".kw").value; }
function start_(name) {
  open(name);
  click(btn("forced"));
  want(calls[calls.length - 1][2].entity_id === "text." + id(name), name + ": Start was sent to " + calls[calls.length - 1][2].entity_id);
  return last();
}
function limit(name, w) {
  const doc = JSON.parse(JSON.stringify(world.states["sensor.p"].attributes.policy));
  doc.one_off_requests.find((o) => o.load === name).forced_run_max_w = w;
  world.states["sensor.p"] = { ...world.states["sensor.p"], attributes: { policy: doc } };
  update();
}
check("an untouched field sends the power it shows", () => {
  scene();
  for (const [name, w] of [["car-1", 7000], ["car/1", 2000], ["hot-water", 3000], ["boiler", 2500], ["fan (simulated)", 1500], ["fan", 4000], ["car 1", undefined], ["pool pump", undefined]]) {
    open(name);
    want(power(name) === (w === undefined ? "" : String(w / 1000)), name + ": the field shows " + JSON.stringify(power(name)));
    const c = start_(name);
    want(c.command === "forced_run" && c.power_w === w && ("power_w" in c) === (w !== undefined), name + ": Start sent " + JSON.stringify(c));
  }
});
check("a typed power is sent as typed", () => {
  scene();
  open("hot-water");
  enter(field(id("hot-water") + ".kw"), "2.2");
  const c = start_("hot-water");
  want(c.power_w === 2200, "Start sent " + JSON.stringify(c));
});
check("Start and Stop follow the load's own flags", () => {
  scene();
  open("pool-pump");
  want(!offers("forced") && !offers("stop"), "pool-pump, which allows neither, offers " + (offers("forced") ? "Start " : "") + (offers("stop") ? "Stop" : ""));
  open("pool pump");
  want(offers("forced") && offers("stop"), "pool pump lacks Start or Stop");
});
check("a changed limit withdraws its own load's preview only", () => {
  scene();
  start_("hot-water");
  accept();
  limit("car-1", 6000);
  want(confirmable() && power("hot-water") === "3", "another load's limit withdrew the preview");
  limit("hot-water", 3500);
  want(!confirmable() && power("hot-water") === "3.5", "the load's own new limit left the earlier preview to confirm");
  scene();
  start_("car 1");
  accept();
  limit("car-1", 6000);
  want(confirmable() && power("car 1") === "", "another load's limit withdrew the preview of a load with none");
});
`, "an untouched field sends the power it shows", "a typed power is sent as typed", "Start and Stop follow the load's own flags", "a changed limit withdraws its own load's preview only")
		})
	}
}

// JRN-OVERRIDE-001.C5, DEF-STANDING-POLICY: a forced run or a stop in force can
// be ended from the card after the standing policy stops allowing it: only the
// control that ends it shows, and pressing it sends the withdrawal. Near-miss:
// with none in force (off, unknown, unavailable or no such entity) a request
// the policy does not allow shows nothing, and one request in force brings back
// no control of the other. Where the policy allows the request, the card offers
// a new one while none is in force and its end while one is.
func TestCardAlwaysOffersTheEndOfARequestInForce(t *testing.T) {
	runCardPage(t, `
const kinds = {
  "forced run": { entity: "Forced run", id: "switch.f", flag: "forced_runs_allowed", start: "forced", end: "end-forced", request: "forced_run", label: "Cancel forced run" },
  stop: { entity: "Stop", id: "switch.s", flag: "stops_allowed", start: "stop", end: "end-stop", request: "stop", label: "Resume" },
};
const fields = ["car.minutes", "car.energy", "car.end", "car.kw"];
const drawn = (n) => page.querySelector('[data-field="' + n + '"]') !== null;
function allow(flags) {
  const p = world.states["sensor.p"];
  world.states["sensor.p"] = { ...p, attributes: { policy: { ...p.attributes.policy, one_off_requests: [{ load: "car", forced_run_max_w: 7000, ...flags }] } } };
  update();
}
const none = { forced_runs_allowed: false, stops_allowed: false };
function force(k, state) { on(k.id, k.entity, "c"); world.states[k.id].state = state; update(); }
for (const [name, k] of Object.entries(kinds)) {
  const other = Object.values(kinds).find((x) => x !== k);
  check(name + ": not allowed, in force", () => {
    force(k, "on");
    allow(none);
    want(offers(k.end) && btn(k.end).shown.trim() === k.label, "the control that ends it is missing or misnamed");
    want(!offers(k.start), "a new one is offered");
    want(!fields.some(drawn), "a new forced run's fields are shown");
    want(!offers(other.start) && !offers(other.end), "a control of the other request is shown");
    click(btn(k.end));
    want(calls.length === 1 && calls[0][2].entity_id === "text.c" && body(last()) === JSON.stringify({ command: "withdraw", request: k.request }) && last().preview === true, "pressing it sent " + JSON.stringify(calls));
    accept();
    click(btn("confirm"));
    want(calls.length === 2 && body(last()) === JSON.stringify({ command: "withdraw", request: k.request }) && !("preview" in last()), "Confirm sent " + JSON.stringify(last()));
    force(k, "off");
    want(!offers(k.end) && !offers(k.start), "a control is left once it has ended");
  });
  check(name + ": not allowed, none in force", () => {
    allow(none);
    for (const state of [undefined, "off", "unknown", "unavailable"]) {
      if (state) force(k, state);
      want(!offers(k.start) && !offers(k.end) && !page.shown.includes(k.label), (state || "no entity") + ": a control is shown");
      want(!fields.some(drawn), (state || "no entity") + ": a new forced run's fields are shown");
    }
  });
  check(name + ": allowed", () => {
    for (const flags of [{}, { [k.flag]: true }]) {
      start();
      allow(flags);
      want(offers(k.start) && !offers(k.end), "none in force: a new one is not offered, or an end is");
      force(k, "on");
      want(!offers(k.start) && offers(k.end), "in force: its end is not offered, or a new one is");
    }
  });
}
`, "forced run: not allowed, in force", "forced run: not allowed, none in force", "forced run: allowed",
		"stop: not allowed, in force", "stop: not allowed, none in force", "stop: allowed")
}

// OBL-USABILITY-001.C3: every edit in the standing-policy editor (an order, a
// share group joined or left, a share typed, cleared or not a number)
// withdraws the preview and its Confirm at once, whether it is unanswered,
// accepted or refused, and offers Cancel and Save again; the first press of
// Save previews the policy as edited, and an edit undone needs a new preview
// too. A share being typed keeps its field, and the field keeps its place.
func TestCardPolicyEditWithdrawsThePreviewAndOffersSave(t *testing.T) {
	runCardPage(t, `
const order = (c) => JSON.stringify(c.policy.priority.map((e) => (e.group ? e.group.map((m) => m.load + m.weight) : e.load)));
const edits = {
  "move down": [() => click(nth("down", 0)), '["b","a",["x60","y40"]]'],
  "move up": [() => click(nth("up", 1)), '["b","a",["x60","y40"]]'],
  "move and back": [() => { click(nth("down", 0)); click(nth("up", 1)); }, '["a","b",["x60","y40"]]'],
  "join a share group": [() => click(nth("join", 0)), '[["a50","b50"],["x60","y40"]]'],
  "leave a share group": [() => click(nth("join", 2)), '["a","b","x","y"]'],
  "type a share": [() => enter(share(2), "70"), '["a","b",["x70","y30"]]'],
  "clear a share": [() => enter(share(2), ""), '["a","b",["x60","y40"]]'],
  "a share not a number": [() => enter(share(2), "-"), '["a","b",["x60","y40"]]'],
};
for (const [name, [edit, wanted]] of Object.entries(edits)) check(name, () => {
  for (const state of ["accepted", "refused", "unanswered"]) {
    start();
    click(btn("edit"));
    click(btn("save"));
    const asked = last();
    if (state === "accepted") accept();
    if (state === "refused") answer(asked.id, { accepted: false, reasons: ["No."] });
    want(!offers("save") && confirmable() === (state === "accepted"), state + ": the preview is not shown as pending");
    edit();
    want(!confirmable() && offers("save") && page.querySelectorAll('[data-act="close-dialog"]').length === 3, state + ": after the edit Confirm is still offered, or Cancel and Save are not");
    if (name.includes("share") && !name.includes("group")) want(page.activeElement === share(2), state + ": the share being typed lost its field");
    if (state === "unanswered") {
      answer(asked.id);
      want(!confirmable() && offers("save"), "a late answer to the withdrawn preview offers Confirm");
    }
    update();
    click(btn("save"));
    want(calls.length === 2 && last().preview === true && order(last()) === wanted, state + ": Save sent " + (calls.length > 1 ? order(last()) : "nothing"));
    accept();
    want(confirmable(), state + ": the new preview offers no Confirm");
    click(btn("confirm"));
    want(calls.length === 3 && !last().preview && order(last()) === wanted, state + ": Confirm sent " + order(last()));
  }
});
check("cancel after typing", () => {
  click(btn("edit"));
  click(btn("save"));
  accept();
  enter(share(2), "70");
  click(page.querySelectorAll('[data-act="close-dialog"]')[2]);
  want(!offers("save") && calls.length === 1, "Cancel did not close the editor");
});
// The editor is centred and scrolls, so a foot that shrank would move the share being typed.
check("the share typed in does not move", () => {
  const foot = () => q('[data-answer="site"]');
  click(btn("edit"));
  click(btn("save"));
  accept();
  const tall = foot().getBoundingClientRect().height;
  enter(share(2), "7");
  want(foot().getBoundingClientRect().height !== tall, "the check cannot tell the two feet apart");
  const kept = () => foot().kids[0].attrs.style;
  want(kept() === "min-height:" + tall + "px", "the foot was " + tall + "px and now keeps " + kept());
  type(share(2), "70");
  want(kept() === "min-height:" + tall + "px", "the next key let the foot go to " + kept());
  leave();
  update();
  want(kept() === undefined, "a full redraw kept the old height");
});
`, "move down", "move up", "move and back", "join a share group", "leave a share group", "type a share", "clear a share", "a share not a number", "cancel after typing", "the share typed in does not move")
}

// OBL-USABILITY-001.C3: a redraw the person did not cause (a home-automation
// update, the reply timer of a sent command, one released by leaving a field)
// waits while a field has focus or a press is under way, so it takes away
// neither the field being typed in, nor the next one, nor the button being
// pressed; it is drawn once both are over, however the press ended.
func TestCardRedrawNeverTakesAControlFromUnderThePerson(t *testing.T) {
	runCardPage(t, `
let ticks = 0;
// news is an update that shows on the card once it is drawn; drawn is whether it has been.
const news = () => { world.states["sensor.r"] = { entity_id: "sensor.r", state: "on", attributes: { reason: "News " + ++ticks + "." } }; world.entities["sensor.r"] = { entity_id: "sensor.r", device_id: "c", name: "Reason" }; update(); };
const drawn = () => page.shown.includes("News " + ticks + ".");
check("an update while typing", () => {
  const el = field("car.kwh");
  enter(el, "5");
  news();
  pass(1000);
  want(el.live && page.activeElement === el && !drawn(), "the field was redrawn");
  leave();
  want(drawn() && field("car.kwh").value === "5", "the waiting redraw was not drawn on leaving the field");
});
check("the reply timer", () => {
  click(btn("stop"));
  const el = field("car.kwh");
  enter(el, "5");
  pass(16000);
  want(el.live && !page.shown.includes("No reply"), "the reply timer redrew the field");
  leave();
  want(page.shown.includes("No reply"), "the missing reply was never shown");
  click(btn("stop"));
  pass(14900);
  const b = btn("stop");
  down(b);
  pass(1000);
  want(b.live, "the reply timer took the button being pressed");
  up(b);
  want(calls.length === 3, "the press did nothing");
});
check("on to the next field", () => {
  const next = field("car.by");
  enter(field("car.kwh"), "5");
  news();
  focusOn(next); // the Tab key
  pass(1);
  want(next.live && page.activeElement === next && !drawn(), "the next field was redrawn");
  enter(field("car.kw"), "3");
  want(!drawn(), "the next field pressed was redrawn");
  const end = field("car.end");
  focusOn(end); // a list reached with the Tab key, no press on it
  pass(1);
  want(end.live && page.activeElement === end && !drawn(), "the list moved to was redrawn");
  leave();
  want(drawn(), "the waiting redraw was not drawn on leaving the last field");
});
check("first press after typing", () => {
  enter(field("car.kwh"), "5");
  news();
  click(btn("target"));
  want(calls.length === 1 && last().kwh === 5, "Set sent " + JSON.stringify(sent()));
  want(drawn(), "the press's own redraw was not drawn");
});
check("first press of Save after a share", () => {
  click(btn("edit"));
  click(btn("save"));
  accept();
  enter(share(2), "70");
  news();
  const b = btn("save");
  down(b);
  news();
  pass(700); // held longer than a release waits for its click
  want(b.live, "Save was redrawn under the press");
  up(b);
  want(calls.length === 2 && last().preview === true && last().policy.priority[2].group[0].weight === 70, "Save sent " + JSON.stringify(last()));
});
check("a touch", () => {
  enter(field("car.kwh"), "5");
  tap(btn("target"), news);
  want(calls.length === 1 && last().kwh === 5, "Set sent " + JSON.stringify(sent()));
  const next = field("car.by");
  tap(next, news);
  want(next.live && page.activeElement === next, "the field touched was redrawn");
  leave();
  pass(500);
  want(drawn(), "redraws stopped after a touch");
});
const waits = (name, begin, end, ms) => check(name, () => {
  const b = btn("stop");
  begin(b);
  news();
  want(b.live && !drawn(), "the button being pressed was redrawn");
  end(b);
  pass(ms);
  want(drawn(), "the waiting redraw was not drawn once the press ended");
  news();
  want(drawn(), "redraws stopped after the press");
  want(calls.length === 0, "a press that made no click sent a command");
  want(window.on.length === 0, "the press left listeners behind");
});
waits("released outside the card", down, () => { fire(null, "pointerup"); fire(null, "mouseup"); }, 600);
waits("released outside the card with a click there", down, () => { fire(null, "pointerup"); fire(null, "click"); }, 1);
waits("cancelled", (b) => fire(b, "pointerdown"), () => fire(null, "pointercancel"), 1);
waits("a menu opened on it", down, (b) => fire(b, "contextmenu"), 1);
check("released on what does nothing", () => {
  const el = q('[data-answer="load:car"]').parent;
  down(el);
  news();
  want(!drawn(), "redrawn during the press");
  up(el);
  want(drawn(), "not drawn once the click was handled");
});
// The end's list opens over the page and keeps the release of the press that opened it.
check("the forced run's end chosen", () => {
  const el = field("car.end");
  down(el);
  news();
  want(el.live, "the list was redrawn while open");
  choose(el, "energy");
  want(drawn(), "choosing the end did not redraw at once");
  const amount = field("car.energy");
  want(page.activeElement === amount, "the amount is not ready to type in");
  type(amount, "3");
  news();
  want(amount.live && !drawn(), "the amount was redrawn");
  leave();
  want(drawn(), "redraws stopped after choosing the end");
});
check("the forced run's end left as it was", () => {
  const el = field("car.end");
  down(el);
  news();
  pass(5000);
  want(el.live && !drawn(), "the list was redrawn while open");
  leave();
  want(drawn(), "redraws stopped after the list was closed");
  news();
  want(drawn(), "a later update was not drawn");
});
`, "an update while typing", "the reply timer", "on to the next field", "first press after typing", "first press of Save after a share",
		"a touch", "released outside the card", "released outside the card with a click there", "cancelled", "a menu opened on it",
		"released on what does nothing", "the forced run's end chosen", "the forced run's end left as it was")
}

// JRN-OVERRIDE-001.C6, OBL-USABILITY-001.C3: the duration a forced run is sent
// with is the one its field shows: the 60 it shows untouched, or what is typed;
// a field cleared, or half typed, stays blank and no duration is sent.
func TestCardForcedRunSendsTheDurationItsFieldShows(t *testing.T) {
	runCardPage(t, `
const minutes = () => String(field("car.minutes").value);
const press = () => { click(btn("forced")); return last(); };
check("untouched", () => {
  want(minutes() === "60", "the field shows " + minutes());
  const c = press();
  want(c.command === "forced_run" && c.preview === true && c.minutes === 60, "Start sent " + JSON.stringify(c));
  accept();
  click(btn("confirm"));
  want(last().minutes === 60 && !("preview" in last()), "Confirm sent " + JSON.stringify(last()));
});
check("typed", () => {
  enter(field("car.minutes"), "45");
  want(press().minutes === 45, "Start sent " + JSON.stringify(last()));
});
const cleared = {
  "typed then cleared": () => { enter(field("car.minutes"), "45"); type(field("car.minutes"), ""); },
  "cleared without typing": () => enter(field("car.minutes"), ""),
  "typed in part": () => { const el = field("car.minutes"); click(el); el.validity.badInput = true; type(el, ""); },
};
for (const [name, edit] of Object.entries(cleared)) check(name, () => {
  edit();
  const c = press();
  want(minutes() === "", "the field shows " + minutes());
  want(c.command === "forced_run" && !("minutes" in c) && !("energy_kwh" in c), "Start sent " + JSON.stringify(c));
  answer(c.id, { accepted: false, preview: undefined, words: undefined, reasons: ["A forced run needs an end."] });
  want(!confirmable() && page.shown.includes("A forced run needs an end."), "the refusal offers Confirm or is not shown");
  update();
  want(minutes() === "", "after a redraw the field shows " + minutes());
});
`, "untouched", "typed", "typed then cleared", "cleared without typing", "typed in part")
}

// OBL-USABILITY-001.C1, DEC-WINDOW-EDGE-IN-CHANGED-HOUR: in a browser set to
// another zone the card shows and takes times in the site's: a time today there
// with no day, one tomorrow there with its day, and a ready-by time sent as the
// site's clock reads it. With the site's zone missing, unavailable or unknown
// to the browser no time is shown, and a target with a ready-by time is not
// sent and says why, while one without is.
func TestCardShowsAndTakesTimesInTheSiteZone(t *testing.T) {
	t.Setenv("TZ", "America/New_York")
	runCardPage(t, `
const zone = (state) => { world.states["sensor.z"] = { ...world.states["sensor.z"], state }; update(); };
const HHMM = { hour: "2-digit", minute: "2-digit" };
const inSite = (t, more) => new Date(t).toLocaleString([], { timeZone: "Asia/Kolkata", ...HHMM, ...more });
// at is the instant the site's clock shows hh:mm, days from its today.
const at = (days, h, m) => { const d = new Date(wallAt(new Date(), "Asia/Kolkata")); return new Date(timeAt(Date.UTC(d.getUTCFullYear(), d.getUTCMonth(), d.getUTCDate() + days, h, m), "Asia/Kolkata")).toISOString(); };
function show(deadline, expected, cleared) {
  zone("Asia/Kolkata");
  const add = (id, d, name, state, attributes) => { world.entities[id] = { entity_id: id, device_id: d, name }; world.states[id] = { entity_id: id, state, attributes: attributes || {} }; };
  add("sensor.pr", "c", "Progress", "50");
  add("sensor.tg", "c", "Target", "9000");
  add("sensor.dl", "c", "Deadline", deadline);
  add("sensor.ex", "c", "Expected completion", expected);
  add("sensor.h", "s", "Alert history", "1", { alerts: [{ words: "Old.", cleared }] });
  update();
  if (!page.shown.includes("cleared")) click(btn("history"));
  return page.shown;
}
check("browser zone", () => want(new Date(Date.UTC(2026, 0, 1, 12)).getHours() === 7, "the browser is not set to another zone"));
check("site zone", () => {
  const d = at(0, 23, 59), e = at(1, 0, 0), x = at(0, 0, 0);
  const s = show(d, e, x);
  want(s.includes("by " + inSite(d)), "the deadline today is not " + inSite(d) + ": " + s);
  want(s.includes("done about " + inSite(e, { weekday: "short" })), "the time tomorrow is not " + inSite(e, { weekday: "short" }) + ": " + s);
  want(s.includes("cleared " + inSite(x)), "the cleared time is not " + inSite(x) + ": " + s);
});
for (const [name, state] of [["unavailable", "unavailable"], ["unknown", "unknown"], ["not a zone", "Nowhere/Town"], ["missing", null]]) {
  const lose = () => { if (state === null) { delete world.entities["sensor.z"]; update(); } else zone(state); };
  check("no times: " + name, () => {
    const d = at(0, 23, 59);
    show(d, d, d);
    lose();
    const s = page.shown;
    want(!/done about|\d\d:\d\d|T\d\d|\bby \d/.test(s) && s.includes("cleared"), "a time is shown: " + s);
  });
  check("no ready-by: " + name, () => {
    lose();
    enter(field("car.kwh"), "5"); enter(field("car.by"), "07:00"); click(btn("target"));
    want(calls.length === 0, "sent " + JSON.stringify(calls));
    want(page.shown.includes("The site's time zone is not available"), "the card does not say why");
    click(btn("cancel"));
    enter(field("car.by"), ""); click(btn("target"));
    want(calls.length === 1 && last().kwh === 5 && !("by" in last()), "a target with no ready-by time sent " + JSON.stringify(calls));
  });
}
for (const [name, state] of [["unavailable", "unavailable"], ["unknown", "unknown"], ["not a zone", "Nowhere/Town"], ["missing", null]]) {
  check("no confirm: " + name, () => {
    enter(field("car.kwh"), "5"); enter(field("car.by"), "07:00"); click(btn("target"));
    answer(last().id, {});
    if (state === null) { delete world.entities["sensor.z"]; update(); } else zone(state);
    click(btn("confirm"));
    want(calls.length === 1, "sent on Confirm " + JSON.stringify(calls.slice(1)));
    want(page.shown.includes("The site's time zone is not available"), "the card does not say why");
  });
}
check("ready by", () => {
  zone("Asia/Kolkata");
  enter(field("car.kwh"), "5"); enter(field("car.by"), "07:00"); click(btn("target"));
  want(/^\d{4}-\d\d-\d\dT07:00:00\+05:30$/.test(last().by), "sent " + last().by);
});
`, "browser zone", "site zone", "no times: unavailable", "no times: unknown", "no times: not a zone", "no times: missing",
		"no ready-by: unavailable", "no ready-by: unknown", "no ready-by: not a zone", "no ready-by: missing",
		"no confirm: unavailable", "no confirm: unknown", "no confirm: not a zone", "no confirm: missing", "ready by")
}

// OBL-USABILITY-001.C3: before Confirm, a policy change shows the program's
// sentence and then a row for each entry of the priority list it sends, in
// that order: a demand with its share of its group and what it is expected to
// do today, in red when that is a miss, and the battery at its own place with
// the charge level it holds that place up to. So changes with the same miss
// count read differently when their plans do: another order, another share, the
// battery moved past a demand, another battery split, or a demand that now does
// something else. Near-miss: the same policy reads the same. The answer is the
// program's own.
func TestCardPolicyPreviewShowsWhatEachDemandIsExpectedToDoToday(t *testing.T) {
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	dl := func(load, name string, met bool, expected time.Duration) loop.TodayDemand {
		return loop.TodayDemand{Load: load, Entry: demand.Entry{Name: name, HasDeadline: true, TargetWh: 8000}, Applies: true, State: loop.TodayActive,
			HasVerdict: true, Met: met, Deadline: now.Add(7 * time.Hour), RunFrom: now, Expected: now.Add(expected), NeedsGrid: true}
	}
	ended := loop.TodayDemand{Load: "pool", Entry: demand.Entry{Name: "morning", HasDeadline: true}, Applies: true, State: loop.TodayEnded,
		HasOutcome: true, OutcomeWords: "Missed its 09:00 deadline.", End: now.Add(-2 * time.Hour)}
	answers := map[string]any{}
	for name, met := range map[string]time.Duration{"plan": 5 * time.Hour, "later": 6 * time.Hour} {
		words, expected := ha.PolicyPreview([]loop.TodayDemand{dl("car", "night", false, 9*time.Hour), dl("tank", "showers", true, met), ended}, now)
		answers[name] = map[string]any{"words": words, "expected": expected}
	}
	b, err := json.Marshal(answers)
	if err != nil {
		t.Fatal(err)
	}
	runCardPage(t, `
const ANSWERS = `+string(b)+`;
const car = (w) => ({ load: "car", demand: "night", ...(w ? { weight: w } : {}) });
const tank = (w) => ({ load: "tank", demand: "showers", ...(w ? { weight: w } : {}) });
const pool = { load: "pool", demand: "morning" };
const battery = (w) => ({ battery: { threshold: [{ state_of_charge: 80 }], ...(w ? { weight: w } : {}) } });
const CAR = "Will miss its 18:00 deadline. 8 kWh expected by 20:00. Needs grid from 11:00.";
const TANK = "Runs from 11:00. 8 kWh expected by 16:00. In time for its 18:00 deadline. Needs grid from 11:00.";
const POOL = "Missed its 09:00 deadline.";
const HEAD = "With this standing policy, 1 of 2 expected to miss today.";
const tidy = (e) => e.shown.replace(/\s+/g, " ").trim();
const rows = () => q('[data-answer="site"]').all.filter((e) => e.attrs.class === "pd");
// preview is what a person reads between Save and Confirm, after the edit, when the standing policy has the priority.
function preview(priority, edit, plan) {
  start();
  world.states["sensor.p"].attributes.policy.priority = priority;
  update();
  click(btn("edit"));
  if (edit) edit();
  leave();
  click(btn("save"));
  want(rows().length === 0, "rows are shown before the answer");
  answer(last().id, ANSWERS[plan || "plan"]);
  want(confirmable(), "no Confirm");
  return tidy(q('[data-answer="site"]'));
}
const base = () => [car(), battery(), tank(), pool];
const said = (...rows) => [HEAD, ...rows, "Cancel Confirm"].join(" ");
const reads = (got, ...rows) => want(got === said(...rows), "reads " + got + ", want " + said(...rows));
const BAT = "Home battery · charging to 80%";
check("rows", () => {
  reads(preview(base()), "car · night " + CAR, BAT, "tank · showers " + TANK, "pool · morning " + POOL);
  const red = rows().map((r) => r.all.some((e) => e.attrs.class === "pt bad"));
  want(JSON.stringify(red) === "[true,false,false,true]", "red rows are " + red);
});
check("same policy", () => want(preview(base()) === preview(base()), "the same policy reads differently"));
check("reorder", () => reads(preview(base(), () => click(nth("down", 2))), "car · night " + CAR, BAT, "pool · morning " + POOL, "tank · showers " + TANK));
check("battery moved past a demand", () => reads(preview(base(), () => click(nth("up", 1))), BAT, "car · night " + CAR, "tank · showers " + TANK, "pool · morning " + POOL));
check("changed demand", () => {
  const got = preview(base(), null, "later");
  reads(got, "car · night " + CAR, BAT, "tank · showers " + TANK.replace("16:00", "17:00"), "pool · morning " + POOL);
});
check("share change", () => {
  const shared = () => [{ group: [car(60), tank(40)] }, battery(), pool];
  reads(preview(shared()), "car · night share group 60% " + CAR, "tank · showers share group 40% " + TANK, BAT, "pool · morning " + POOL);
  reads(preview(shared(), () => enter(share(0), "70")), "car · night share group 70% " + CAR, "tank · showers share group 30% " + TANK, BAT, "pool · morning " + POOL);
});
check("battery split", () => {
  const split = () => [{ group: [car(2), battery(1), tank()] }, pool];
  reads(preview(split()), "car · night share group 50% " + CAR, BAT + " share group 25%", "tank · showers share group 25% " + TANK, "pool · morning " + POOL);
  reads(preview(split(), () => enter(share(1), "40")), "car · night share group 40% " + CAR, BAT + " share group 40%", "tank · showers share group 20% " + TANK, "pool · morning " + POOL);
});
`, "rows", "same policy", "reorder", "battery moved past a demand", "changed demand", "share change", "battery split")
}
