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
	"strconv"
	"strings"
	"testing"
	"time"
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
// comments, regular expressions and the text of literals blanked to spaces, so
// that offsets and lines stay the source's own.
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

// The keywords that can only precede an expression, so a slash after one opens a
// regular expression; the words that are a keyword or a name, after which a
// slash cannot be told apart; and those whose parenthesised header is followed
// by a regular expression. jsEscapes is the escapes that stand for a line break
// or a tab.
var (
	jsBeforeExpr = map[string]bool{
		"return": true, "typeof": true, "instanceof": true, "in": true, "new": true, "delete": true, "void": true,
		"throw": true, "case": true, "do": true, "else": true, "default": true, "extends": true,
		"break": true, "continue": true, "debugger": true,
	}
	jsEitherWay   = map[string]bool{"of": true, "yield": true, "await": true}
	jsHeaderWords = map[string]bool{"if": true, "while": true, "for": true, "with": true}
	jsEscapes     = map[byte]byte{'n': '\n', 't': '\t', 'r': '\r', 'f': '\f'}
)

// jsScan walks JavaScript source from i, reading into out every string literal
// and template literal and the code around them. With inExpr it stops at the
// brace that closes a template's expression. It fails on source it cannot read
// correctly: an unterminated literal, regular expression or comment, and a
// slash after a closing brace, of, yield or await, which may divide or open a
// regular expression.
func jsScan(src string, i int, inExpr bool, out *jsRead) (int, error) {
	depth := 0
	prev := byte('(') // the last significant character: a slash after one of "(,=:[!&|?{;+-*/%<>~^" opens a regular expression
	word := ""        // the last significant token when it is a word that is no property name
	var headers []bool
	for i < len(src) {
		c := src[i]
		switch {
		case c == '/' && i+1 < len(src) && src[i+1] == '/':
			n := strings.IndexAny(src[i:], "\n\r\u2028\u2029") // where a line ends
			if n < 0 {
				n = len(src) - i
			}
			out.blank(i, i+n)
			i += n
			continue
		case strings.HasPrefix(src[i:], "\u2028") || strings.HasPrefix(src[i:], "\u2029"):
			i += len("\u2028") // a line's end, no part of a word
			continue
		case c == '/' && i+1 < len(src) && src[i+1] == '*':
			end := strings.Index(src[i+2:], "*/")
			if end < 0 {
				return i, jsError{i, "an unterminated comment"}
			}
			out.blank(i, i+end+4)
			i += end + 4
			continue
		case c == '/' && (prev == '}' || jsEitherWay[word]):
			after := word
			if prev == '}' {
				after = "a closing brace"
			}
			return i, jsError{i, "a slash after " + after + ", which may divide or open a regular expression"}
		case strings.HasPrefix(src[i:], "..."):
			i, prev, word = i+3, '(', "" // a spread opens an expression
			continue
		case c == '/' && (strings.IndexByte("(,=:[!&|?{;+-*/%<>~^", prev) >= 0 || jsBeforeExpr[word]):
			end, err := jsRegexp(src, i)
			if err != nil {
				return i, err
			}
			out.blank(i, end)
			i, prev, word = end, 'x', ""
			continue
		case c == '"' || c == '\'' || c == '`':
			end, err := jsQuotedAt(src, i, out)
			if err != nil {
				return end, err
			}
			i, prev, word = end, 'x', ""
			continue
		case isJSWord(c):
			from := i
			for i < len(src) && isJSWord(src[i]) {
				i++
			}
			switch w := src[from:i]; {
			case prev == '#' || prev == '.':
				word = "" // a property's name, a keyword or not
			case w == "await" && word == "for": // "for await ("
			case (word == "break" || word == "continue") && strings.HasSuffix(strings.TrimRight(src[:from], " \t"), word):
				// a label on the same line: the statement still ends at it
			default:
				word = w
			}
			prev = 'x'
			continue
		case (c == '+' || c == '-') && i+1 < len(src) && src[i+1] == c:
			i, prev, word = i+2, 'x', "" // a slash after ++ or -- divides
			continue
		case c == '(':
			headers = append(headers, jsHeaderWords[word])
		case c == ')':
			header := false
			if n := len(headers); n > 0 {
				header, headers = headers[n-1], headers[:n-1]
			}
			i, prev, word = i+1, 'x', ""
			if header {
				prev = '('
			}
			continue
		case c == '{':
			depth++
		case c == '}':
			if inExpr && depth == 0 {
				return i, nil
			}
			depth--
		}
		if c != ' ' && c != '\n' && c != '\t' && c != '\r' {
			prev, word = c, ""
			if c == ']' {
				prev = 'x'
			}
		}
		i++
	}
	if inExpr {
		return i, jsError{i, "an unterminated template expression"}
	}
	return i, nil
}

// jsRegexp is the offset just past the regular expression that opens at i,
// flags included.
func jsRegexp(src string, i int) (int, error) {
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
			for j++; j < len(src) && isJSWord(src[j]); j++ {
			}
			return j, nil
		}
	}
	return i, jsError{i, "an unterminated regular expression"}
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
		"  f(d) { const r = /[\"'`]/g; const n = a / b / c;\n" +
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

// nextAtSpec is the card's nextAt as this test states it: the next time the
// local clock shows hh:mm strictly after now, written with its offset.
func nextAtSpec(hhmm string, now time.Time) string {
	h, _ := strconv.Atoi(hhmm[:2])
	m, _ := strconv.Atoi(hhmm[3:])
	d := time.Date(now.Year(), now.Month(), now.Day(), h, m, 0, 0, now.Location())
	if !d.After(now) {
		d = d.AddDate(0, 0, 1)
	}
	return fmt.Sprintf("%04d-%02d-%02dT%02d:%02d:00%s", d.Year(), d.Month(), d.Day(), h, m, d.Format("-07:00"))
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

// nextAtCases are ready-by times against a clock at 10:00:30 on 19 December,
// and against 23:59:59: how many days on the answer falls, at the typed time.
var nextAtCases = []struct {
	now  [6]int // y, mo, d, h, mi, s
	hhmm string
	days int
}{
	{[6]int{2026, 12, 19, 10, 0, 0}, "10:00", 1},   // exactly now: tomorrow
	{[6]int{2026, 12, 19, 10, 0, 30}, "10:00", 1},  // the same minute as now: tomorrow
	{[6]int{2026, 12, 19, 10, 0, 30}, "10:01", 0},  // a minute later: today
	{[6]int{2026, 12, 19, 10, 0, 30}, "09:59", 1},  // a minute earlier: tomorrow
	{[6]int{2026, 12, 31, 23, 59, 59}, "00:00", 1}, // the clock rolls over the year
	{[6]int{2026, 12, 19, 23, 59, 59}, "23:59", 1},
}

// nextAtWant is the deadline a ready-by case should give.
func nextAtWant(c struct {
	now  [6]int
	hhmm string
	days int
}) string {
	h, _ := strconv.Atoi(c.hhmm[:2])
	m, _ := strconv.Atoi(c.hhmm[3:])
	d := time.Date(c.now[0], time.Month(c.now[1]), c.now[2]+c.days, h, m, 0, 0, time.Local)
	return d.Format("2006-01-02T15:04:05-07:00")
}

// OBL-USABILITY-001.C2: a share group shows each member's share of the surplus
// in whole percent that sum to 100 with no member at 0, and a ready-by time is
// the next time the clock shows it, never the minute already under way.
func TestCardPercentAndReadyByArithmetic(t *testing.T) {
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
	for _, c := range nextAtCases {
		now := time.Date(c.now[0], time.Month(c.now[1]), c.now[2], c.now[3], c.now[4], c.now[5], 0, time.Local)
		if got := nextAtSpec(c.hhmm, now); got != nextAtWant(c) {
			t.Errorf("ready by %s at %v = %s, want %s", c.hhmm, now, got, nextAtWant(c))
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
	src := cardFuncs(t, string(b), "apportion", "nextAt", "shareOf", "setShare", "runs", "editorOf", "priorityOf")
	type nowCase struct {
		Now  [6]int `json:"now"`
		HHMM string `json:"hhmm"`
	}
	var ws [][]float64
	for _, c := range apportionCases {
		ws = append(ws, c.ws)
	}
	var nows []nowCase
	for _, c := range nextAtCases {
		nows = append(nows, nowCase{c.now, c.hhmm})
	}
	in, _ := json.Marshal(map[string]any{"ws": ws, "nows": nows})
	script := src + `
const IN = ` + string(in) + `;
const a = (x) => ({ load: "l" + x, demand: "d" });
const w = (x, n) => ({ ...a(x), weight: n });
const trip = (p, edit) => { const e = editorOf(p); if (edit) edit(e); return priorityOf(e.items, e.joins, e.opened); };
JSON.stringify({
  apportion: IN.ws.map((x) => apportion(x, 100)),
  nextAt: IN.nows.map((c) => nextAt(c.hhmm, new Date(c.now[0], c.now[1] - 1, c.now[2], c.now[3], c.now[4], c.now[5]))),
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
		if got.NextAt[i] != nextAtWant(c) {
			t.Errorf("the card's ready by %s at %v is %s, want %s", c.hhmm, c.now, got.NextAt[i], nextAtWant(c))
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
