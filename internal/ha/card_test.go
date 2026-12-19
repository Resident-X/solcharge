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
	r := newAnswerRig(t, brokertest.Start(t), true)
	r.observe(up("car"), up("heater"))
	r.w.expect(t, answersState, "none")
	eventually(t, "the loads' controls are announced", func() bool {
		return r.w.get("homeassistant/switch/solcharge_heater/stop/config") != "" && r.w.get("homeassistant/sensor/solcharge/run_mode/config") != ""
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
// publishes only through the home-automation system's MQTT publish action, it
// names no other command topic, and every entity it reads, by the name the
// system announces it with, is announced on the site's device or a load's.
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
	calls := regexp.MustCompile(`callService\(([^)]*)\)`).FindAllStringSubmatch(card, -1)
	if len(calls) != 1 || calls[0][1] != `"mqtt", "publish", { topic, payload: JSON.stringify(body` {
		t.Errorf("the card calls %v, want only the MQTT publish action with a command", calls)
	}
	// Near-miss guard: the card refuses, rather than sends, a field or command
	// outside its documented lists.
	for _, want := range []string{"if (!FIELDS.includes(k)) throw", "if (body.command && !COMMANDS.includes(body.command)) throw"} {
		if !strings.Contains(card, want) {
			t.Errorf("the card does not check its payload: %q", want)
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
// alerts of REQ-HA-ALERTS-001), with the names it is never called instead.
var oneName = []struct {
	term string
	not  []string
}{
	{"demand", []string{"standing request", "energy request", "charging need"}},
	{"share group", []string{"sharing group", "share-group", "priority group", "split group"}},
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
// for each thing and never another. The card itself uses each name.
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
	for _, n := range oneName {
		for _, alt := range n.not {
			re := regexp.MustCompile(`(?i)\b` + regexp.QuoteMeta(alt) + `\b`)
			for where, text := range surfaces {
				if loc := re.FindStringIndex(text); loc != nil {
					t.Errorf("%s calls a %s %q: %q", where, n.term, alt, text[max(0, loc[0]-40):min(len(text), loc[1]+40)])
				}
			}
		}
		if !regexp.MustCompile(`(?i)\b` + n.term).MatchString(surfaces[cardPath]) {
			t.Errorf("the card never names a %s", n.term)
		}
	}
}
