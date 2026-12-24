package ha_test

import (
	"encoding/json"
	"go/ast"
	"go/parser"
	"go/token"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/config"
)

const cardPath = "../../ha-card/solcharge-card.js"

// cardBlock is the body of one of the card's constant objects or lists.
func cardBlock(t *testing.T, card, name string) string {
	t.Helper()
	m := regexp.MustCompile(`(?s)const ` + name + ` = [{\[](.*?)[}\]];`).FindStringSubmatch(card)
	if m == nil {
		t.Fatalf("the card has no %s", name)
	}
	return m[1]
}

// cardMap is one of the card's constant objects, by key.
func cardMap(t *testing.T, card, name string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, m := range regexp.MustCompile(`(\w+): "([^"]+)"`).FindAllStringSubmatch(cardBlock(t, card, name), -1) {
		out[m[1]] = m[2]
	}
	if len(out) == 0 {
		t.Fatalf("the card's %s is empty", name)
	}
	return out
}

// cardList is one of the card's constant lists of words.
func cardList(t *testing.T, card, name string) []string {
	t.Helper()
	var out []string
	for _, m := range regexp.MustCompile(`"([^"]+)"`).FindAllStringSubmatch(cardBlock(t, card, name), -1) {
		out = append(out, m[1])
	}
	return out
}

// announced is the name of every entity the system announces, by the node of
// its device, for a simulated run with requests and the standing policy.
func announced(t *testing.T) map[string]map[string]bool {
	t.Helper()
	return announcedBy(t, true, true)
}

// announcedBy is announced for a simulated run or a live one, on a site that
// reads solar generation or one that does not.
func announcedBy(t *testing.T, sim, solar bool) map[string]map[string]bool {
	t.Helper()
	r := newAnswerRigSolar(t, brokertest.Start(t), sim, solar)
	r.observe(up("car"), up("heater"))
	r.w.expect(t, answersState, "none")
	eventually(t, "the loads' controls are announced", func() bool {
		return r.w.get("homeassistant/switch/solcharge_heater/stop/config") != "" &&
			(!sim || r.w.get("homeassistant/sensor/solcharge/run_mode/config") != "")
	})
	out := map[string]map[string]bool{}
	for _, m := range r.w.seen() {
		if !strings.HasPrefix(m.topic, "homeassistant/") || !strings.HasSuffix(m.topic, "/config") {
			continue
		}
		var body struct {
			Name   string `json:"name"`
			Device struct {
				Identifiers []string `json:"identifiers"`
			} `json:"device"`
		}
		if json.Unmarshal([]byte(m.payload), &body) != nil || len(body.Device.Identifiers) == 0 {
			continue
		}
		node := body.Device.Identifiers[0]
		if out[node] == nil {
			out[node] = map[string]bool{}
		}
		out[node][body.Name] = true
	}
	return out
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS: the card acts only by the system's
// commands and reads only what the system announces. Every command topic, command
// and payload field the card's module names is one docs/MQTT.md defines, it
// sends a load's command only by setting that load's request command entity
// and the standing policy only through the MQTT publish action, both from one
// checked path, it names no other command topic, and every entity it reads or
// sets, by the name the system announces it with, is announced on the site's
// device or a load's.
// Its base topic and node default to the contract's defaults.
func TestCardNamesOnlyDocumentedCommandsAndAnnouncedEntities(t *testing.T) {
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	card := string(b)
	d, err := os.ReadFile("../../docs/MQTT.md")
	if err != nil {
		t.Fatal(err)
	}
	doc := string(d)
	commands := doc[strings.Index(doc, "## One-off requests"):strings.Index(doc, "## Alerts")]

	topics := cardMap(t, card, "TOPICS")
	for k, v := range topics {
		if !strings.Contains(commands, "`<base>"+strings.ReplaceAll(v, "{load}", "<load>")+"`") {
			t.Errorf("the card's %s topic <base>%s is not a command topic docs/MQTT.md defines", k, v)
		}
	}
	if n := strings.Count(card, "/command"); n != len(topics) {
		t.Errorf("the card names a command topic %d times, want only its %d documented ones", n, len(topics))
	}
	if strings.Contains(card, "/set\"") || strings.Contains(card, "/set`") {
		t.Error("the card names a plain control's topic; it acts only by commands")
	}
	for _, f := range cardList(t, card, "FIELDS") {
		if !strings.Contains(commands, "`"+f+"`") && !strings.Contains(commands, `"`+f+`"`) {
			t.Errorf("the card's payload field %q is not one docs/MQTT.md defines", f)
		}
	}
	for _, c := range cardList(t, card, "COMMANDS") {
		if !strings.Contains(commands, "| `"+c+"` |") {
			t.Errorf("the card's command %q is not one docs/MQTT.md defines", c)
		}
	}
	// It acts by exactly two actions, both from the one sending path and both
	// carrying the one checked command: a load's command written into the
	// load's request command entity, and the standing policy published.
	calls := regexp.MustCompile(`callService\(([^)]*)\)`).FindAllStringSubmatch(card, -1)
	want := []string{`"mqtt", "publish", { topic, payload }`, `"text", "set_value", { entity_id: cmd.entity_id, value: payload }`}
	if len(calls) != len(want) || calls[0][1] != want[0] || calls[1][1] != want[1] {
		t.Errorf("the card calls %v, want only %v", calls, want)
	}
	send := card[strings.Index(card, "\n  _send("):]
	send = send[:strings.Index(send, "\n  }\n")]
	// Near-miss guard: the card refuses, rather than sends, a field or command
	// outside its documented lists, before it makes the one payload both
	// actions carry.
	checks := []string{"if (!FIELDS.includes(k)) throw", "if (body.command && !COMMANDS.includes(body.command)) throw", "const payload = JSON.stringify(body);"}
	at := -1
	for _, c := range checks {
		i := strings.Index(send, c)
		if i < 0 || i < at {
			t.Errorf("the card's sending path does not check its payload before making it: %q", c)
		}
		at = i
	}
	for _, c := range want {
		if i := strings.Index(send, "callService("+c+")"); i < 0 || i < at {
			t.Errorf("the action %s is not on the one checked sending path", c)
		}
	}
	if !strings.Contains(card, `base_topic: "`+config.DefaultBaseTopic+`"`) || !strings.Contains(card, `node_id: "`+config.DefaultNodeID+`"`) {
		t.Error("the card's base topic and node do not default to the contract's defaults")
	}

	seen := announced(t)
	for k, name := range cardMap(t, card, "SITE") {
		if !seen["solcharge"][name] {
			t.Errorf("the card reads the site entity %s, %q, which the site device does not announce", k, name)
		}
	}
	// A site entity some sites do not announce (a site with no solar
	// measurement, a live run) is one the card lists as optional, and leaves
	// out when it is missing; every optional one is a site entity the card reads.
	site := cardMap(t, card, "SITE")
	optional := map[string]bool{}
	for _, k := range cardList(t, card, "OPTIONAL") {
		if site[k] == "" {
			t.Errorf("the card's optional entity %q is not one of its site entities", k)
		}
		optional[k] = true
	}
	bare := announcedBy(t, false, false)["solcharge"]
	for k, name := range site {
		if !bare[name] && !optional[k] {
			t.Errorf("a live site with no solar measurement does not announce %s, %q, and the card does not list it as optional", k, name)
		}
	}
	if bare[site["solar"]] {
		t.Error("a site with no solar measurement announces solar generation")
	}
	loads := map[string]bool{}
	for node, ns := range seen {
		if strings.HasPrefix(node, "solcharge_") {
			for n := range ns {
				loads[n] = true
			}
		}
	}
	if len(loads) == 0 {
		t.Fatal("no load device was announced")
	}
	for k, name := range cardMap(t, card, "LOAD") {
		if !loads[name] {
			t.Errorf("the card reads the load entity %s, %q, which no load's device announces", k, name)
		}
	}
}

// oneName is each thing a person reads of, by the one name every surface uses
// for it (from DEF-DEMAND, DEF-FORCED-RUN, DEF-SESSION, DEF-SURPLUS and the
// alerts of REQ-HA-ALERTS-001, the share group of
// DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS and DEF-STANDING-POLICY),
// with the names it is never called instead: among them the wordings the card
// once showed in their place.
var oneName = []struct {
	term string
	not  []string
}{
	{"demand", []string{"standing request", "energy request", "charging need"}},
	{"share group", []string{"sharing group", "share-group", "priority group", "split group", "share surplus", "sharing surplus", "shares surplus"}},
	{"standing policy", []string{"priorities", "site policy", "house policy", "household policy"}},
	{"forced run", []string{"boost", "manual run", "forced charge", "force charge", "override run"}},
	{"session", []string{"charging session", "plug-in session"}},
	{"target", []string{"goal"}},
	{"surplus", []string{"spare solar", "excess solar", "solar excess", "spare power", "excess power"}},
	{"alert", []string{"warning", "notification", "alarm"}},
}

// goStrings is every string literal of the non-test Go source under dir: the
// words the program shows, its refusal reasons and the reasons a load shows
// among them.
func goStrings(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		f, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
		if err != nil {
			return err
		}
		var sb strings.Builder
		ast.Inspect(f, func(n ast.Node) bool {
			if l, ok := n.(*ast.BasicLit); ok && l.Kind == token.STRING {
				if s, err := strconv.Unquote(l.Value); err == nil {
					sb.WriteString(s + "\n")
				}
			}
			return true
		})
		out[path] = sb.String()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// OBL-USABILITY-001.C2: the card, the discovered entities' names, the MQTT
// contract document, the setup documentation, the README, and the program's
// own words (its refusal reasons and the reasons a load shows) use one name
// for each thing and never another. The card itself shows each name in its
// visible text.
func TestEveryUserFacingStringUsesOneNameForEachThing(t *testing.T) {
	surfaces := map[string]string{}
	for _, f := range []string{cardPath, "../../docs/MQTT.md", "../../docs/SETUP.md", "../../README.md"} {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		surfaces[f] = string(b)
	}
	// The card's styles name the home-automation theme's own variables, which
	// no person reads.
	surfaces[cardPath] = surfaces[cardPath][:strings.Index(surfaces[cardPath], "const STYLE")]
	// Its comments cite graph nodes by ID, which no person reads either
	// (DEC-CODE-CITES-LIVING-NODES).
	surfaces[cardPath] = regexp.MustCompile(`\b(DEC|DEF|JRN|OBL|PER|REQ)-[A-Z0-9-]+`).ReplaceAllString(surfaces[cardPath], "")
	// The card must show each name in its visible text, not merely in a comment.
	visible := cardVisible(t, surfaces[cardPath]+"const STYLE")
	var names strings.Builder
	for _, ns := range announced(t) {
		for n := range ns {
			names.WriteString(n + "\n")
		}
	}
	surfaces["the announced entity names"] = names.String()
	for _, dir := range []string{"../../internal", "../../cmd"} {
		for p, s := range goStrings(t, dir) {
			if strings.Contains(p, "/internal/tools/") || strings.Contains(p, "/internal/oracle/") || strings.Contains(p, "scenario/") {
				continue // repository tooling, the predecessor's copy and the test scenarios show nothing to a person
			}
			surfaces[p] = s
		}
	}
	// The standing policy is never shortened to a bare "policy" in the two phrases
	// that once were: each text is read with every full "standing policy" taken out.
	full := regexp.MustCompile(`(?i)standing policy`)
	bare := regexp.MustCompile(`(?i)\b(policy and today's plan|under this policy)\b`)
	for where, text := range surfaces {
		if got := bare.FindString(full.ReplaceAllString(text, "")); got != "" {
			t.Errorf("%s shortens the standing policy to a bare policy: %q", where, got)
		}
	}
	for _, n := range oneName {
		for _, alt := range n.not {
			re := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(alt) + `\b`)
			for where, text := range surfaces {
				if loc := re.FindStringIndex(text); loc != nil {
					t.Errorf("%s calls a %s %q: %q", where, n.term, alt, text[max(0, loc[0]-40):min(len(text), loc[1]+40)])
				}
			}
		}
		if !regexp.MustCompile(`(?i)\b` + n.term).MatchString(visible) {
			t.Errorf("the card never names a %s", n.term)
		}
	}
}

// cardEntityRules are the ways the card's _entity might pick a device's entity
// for an announced name, by the condition the card's module writes: the exact
// name, which the card uses, and the bare entity-id suffix it once used, kept
// as the near-miss whose ambiguity this test proves it would catch.
var cardEntityRules = map[string]func(node, entity, want string) bool{
	`e.device_id === dev.id && e.name === name`: func(_, entity, want string) bool { return entity == want },
	`e.name === name || e.entity_id.split(".")[1].endsWith("_" + want)`: func(node, entity, want string) bool {
		return entity == want || strings.HasSuffix(haSlug(node+"_"+entity), "_"+haSlug(want))
	},
}

// haSlug is the object id the home-automation system derives from a name.
func haSlug(s string) string {
	return strings.Trim(regexp.MustCompile(`[^a-z0-9]+`).ReplaceAllString(strings.ToLower(s), "_"), "_")
}

// cardResolves is every entity of one device that a rule picks for a name.
func cardResolves(rule func(node, entity, want string) bool, node string, names map[string]bool, want string) []string {
	var out []string
	for n := range names {
		if rule(node, n, want) {
			out = append(out, n)
		}
	}
	return out
}

// DEC-HA-CARD-AND-ANSWERED-COMMANDS: every name the card
// reads resolves to exactly the one entity announced with that name on each
// device that announces it, and to none, shown as missing, where it is not
// announced. A load without a target announces no Target sensor but still its
// Session target control: the card shows the target missing and offers no
// Clear, never the control's value as the target.
func TestCardResolvesEachNameToExactlyOneAnnouncedEntity(t *testing.T) {
	b, err := os.ReadFile(cardPath)
	if err != nil {
		t.Fatal(err)
	}
	card := string(b)
	m := regexp.MustCompile(`(?s)_entity\(dev, name\) \{.*?if \(([^\n]*)\) return this\._hass\.states`).FindStringSubmatch(card)
	if m == nil {
		m = regexp.MustCompile(`(?s)_entity\(dev, name\) \{.*?if \((e\.name === [^\n]*)\) \{`).FindStringSubmatch(card)
	}
	if m == nil {
		t.Fatal("the card has no _entity match this test reads")
	}
	rule, ok := cardEntityRules[m[1]]
	if !ok {
		t.Fatalf("the card picks an entity by %q, a rule this test does not model", m[1])
	}
	if !strings.Contains(card, "const target = v(LOAD.target);\n    const targetHeld = target && !GONE.has(target.state);") ||
		!strings.Contains(card, `${targetHeld ? `+"`"+`<button class="link small" data-act="clear-target"`) {
		t.Error("the card's Clear is not offered only while the Target sensor shows a target")
	}

	seen := announced(t)
	site, loads := cardMap(t, card, "SITE"), cardMap(t, card, "LOAD")
	check := func(node string, names map[string]bool, want string) {
		got := cardResolves(rule, node, names, want)
		switch {
		case names[want] && (len(got) != 1 || got[0] != want):
			t.Errorf("on %s the card reads %q from %v, want only the entity announced with that name", node, want, got)
		case !names[want] && len(got) != 0:
			t.Errorf("on %s, which announces no %q, the card reads it from %v instead of showing it missing", node, want, got)
		}
	}
	held := 0
	for node, names := range seen {
		reads := loads
		if node == "solcharge" {
			reads = site
		} else if names["Session target"] && names[loads["target"]] {
			held++
		}
		for _, want := range reads {
			check(node, names, want)
		}
	}
	if held == 0 {
		t.Fatal("no load announced both its Target sensor and its Session target control")
	}
	// The same loads without a target: the system announces no Target sensor
	// nor the readings that follow from one, but keeps the Session target
	// control, and the card must show the target missing.
	for node, names := range seen {
		if node == "solcharge" || !names["Session target"] {
			continue
		}
		none := map[string]bool{}
		for n := range names {
			none[n] = true
		}
		for _, n := range []string{"Target", "Delivered toward target", "Progress", "Expected completion", "Expectation"} {
			delete(none, n)
		}
		for _, want := range loads {
			check(node, none, want)
		}
	}
}
