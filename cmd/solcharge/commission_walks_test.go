package main

import (
	"encoding/json"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/state"
)

// The commissioning walks play the installer's commands through the released
// program on the one release rig: a real configuration file, simulated devices
// over their device protocol, a played day in virtual time
// (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY,
// DEC-MULTI-LOAD-DAY-RUNS-IN-CONTROL-MODE-ON-THE-RELEASE-RIG). The test support
// here is a client call inside one control run, an adopt command, a reader of
// the state record as the program keeps it, and the two-load rig of the
// charger and the bridged profile heater.

// twoLoads is the release rig with the charger and the bridged profile heater;
// heater edits the heater's entry of the configuration and sim sets the
// simulated charge point up.
func twoLoads(t *testing.T, heater func(string) string, sim func(*simcp.ChargePoint)) *relRig {
	t.Helper()
	return twoLoadsAt(t, time.Time{}, heater, sim)
}

// twoLoadsAt is the same starting the virtual clock at start, the rig's usual
// Monday 09:00 when it is zero.
func twoLoadsAt(t *testing.T, start time.Time, heater func(string) string, sim func(*simcp.ChargePoint)) *relRig {
	t.Helper()
	return twoLoadsTuned(t, shortDay().tuning, start, heater, sim)
}

// twoLoadsTuned is the same under the given tuning.
func twoLoadsTuned(t *testing.T, tuning string, start time.Time, heater func(string) string, sim func(*simcp.ChargePoint)) *relRig {
	t.Helper()
	r := newRelRig(t, tuning, start, relOpt{profiles: true, sim: sim,
		files: map[string]string{"heater.yaml": dayHeaterProfile},
		cfg: func(cfg string) string {
			entry := dayHeaterLoad
			if heater != nil {
				entry = heater(entry)
			}
			return strings.Replace(cfg, "\nloads:\n", "\nprofiles:\n  heater: heater.yaml\nloads:\n"+entry, 1)
		}})
	r.pubOn = true
	r.step = time.Second
	return r
}

// client runs one of the program's own commands as a client of the system
// running now, inside a control run's script, and gives its exit code and all
// it printed. The check it asks for moves virtual time itself, the system
// controlling the other loads as it does.
func (r *relRig) client(args ...string) (int, string) {
	r.t.Helper()
	var out, errOut safeBuf
	code := run(append(args[:1:1], append([]string{r.path}, args[1:]...)...), &out, &errOut)
	return code, out.String() + errOut.String()
}

// adopt runs the adopt command as a client of a system that control starts for
// it and stops after, and gives its exit code and all it printed.
func (r *relRig) adopt(id string) (int, string) {
	r.t.Helper()
	var code int
	var out string
	runCode, log, _ := r.control(func() { code, out = r.client("adopt", id) })
	if runCode != exitOK {
		r.t.Fatalf("the system exited %d while it adopted:\n%s", runCode, log)
	}
	r.vclk.Advance(time.Second)
	return code, out
}

var adoptLine = regexp.MustCompile(`solcharge adopt \S+ (p-[0-9a-f]{10})`)

// proposalNamed is the proposal identity the report's adopt command names.
func proposalNamed(t *testing.T, out string) string {
	t.Helper()
	m := adoptLine.FindStringSubmatch(out)
	if m == nil {
		t.Fatalf("the report names no adopt command:\n%s", out)
	}
	return m[1]
}

// loadEntry is the one load's entry of the configuration file as the program
// reads it now.
func loadEntry(t *testing.T, r *relRig, name string) config.Load {
	t.Helper()
	var sink safeBuf
	inst, code := read(r.path, &sink, &sink)
	if inst == nil {
		t.Fatalf("the file is refused: %d\n%s", code, sink.String())
	}
	for _, l := range inst.Loads() {
		if l.Name == name {
			return l
		}
	}
	t.Fatalf("the file has no load %s", name)
	return config.Load{}
}

// stateRecord is the state file as the program keeps it, decoded as JSON and
// nothing else.
func stateRecord(t *testing.T, dir string) map[string]any {
	t.Helper()
	b, err := os.ReadFile(state.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatalf("the state file is not JSON: %v", err)
	}
	return m
}

// recordOf is the commissioning record of one load in the state file, as raw
// JSON values, or nil where it holds none.
func recordOf(t *testing.T, dir, name string) map[string]any {
	t.Helper()
	cur := any(stateRecord(t, dir))
	for _, k := range []string{"sections", commission.SectionName, "loads", name} {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil
		}
		if cur, ok = m[k]; !ok {
			return nil
		}
	}
	m, _ := cur.(map[string]any)
	return m
}

// recordPaths are the field paths a load's raw record holds, an array's
// elements as name[], under the documented prefix.
func recordPaths(v any, prefix string, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, e := range x {
			p := prefix + "." + k
			*out = append(*out, p)
			recordPaths(e, p, out)
		}
	case []any:
		for _, e := range x {
			recordPaths(e, prefix+"[]", out)
		}
	}
}

// documentedPaths are the field paths docs/STATE.md describes.
func documentedPaths(t *testing.T) []string {
	t.Helper()
	b, err := os.ReadFile("../../docs/STATE.md")
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, m := range regexp.MustCompile("(?m)^\\| `([^`]+)` \\|").FindAllStringSubmatch(string(b), -1) {
		out = append(out, m[1])
	}
	return out
}

// distinctWatts are the levels, in watts, the sends held, each run of one level
// once.
func distinctWatts(sent []relEvent) []float64 {
	var out []float64
	for _, e := range sent {
		if w := e.p.Command().W; len(out) == 0 || out[len(out)-1] != w {
			out = append(out, w)
		}
	}
	return out
}

// between is the sends that fell from the instant from up to, not including, to.
func between(sent []relEvent, from, to time.Time) []relEvent {
	var out []relEvent
	for _, e := range sent {
		if !e.at.Before(from) && e.at.Before(to) {
			out = append(out, e)
		}
	}
	return out
}
