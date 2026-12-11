// Package parity runs the predecessor engine's tests against the new core.
// The oracle's tests route every call of the predecessor's decision step
// through a hook that calls [Observe] with the tick the oracle was fed and the
// command it gave. Observe feeds the same inputs to the new core, for one
// continuous load, through the independent safety check, and records both
// commands at every tick. When the test ends, each difference is reported and
// judged by the test's [Registry] entry.
package parity

import (
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// OracleCommand is the predecessor's command in its own terms.
type OracleCommand struct {
	Kind string  // "charge", "pause", "stop" or "none"
	Amps float64 // the offered current, for "charge"
}

func (c OracleCommand) String() string {
	if c.Kind == "charge" {
		return fmt.Sprintf("charge %g A", c.Amps)
	}
	return c.Kind
}

// Tick is one oracle tick: what the predecessor was fed, in its own terms, and
// the command it gave.
type Tick struct {
	Now time.Time

	GridW    float64   // grid power, positive for import
	GridAt   time.Time // its receive time (zero: none received)
	PVW      float64
	PVAt     time.Time
	VoltageV float64 // grid meter voltage (0: unknown)

	Connected bool      // the charger is connected
	ChargerW  float64   // the charger's measured power
	MeterAt   time.Time // its receive time (zero: none received)

	StaleAfter    time.Duration // the predecessor's grid freshness bound
	MeterInterval time.Duration // the charger's metering interval in force
	FloorA        float64       // the predecessor's effective floor this tick
	StepA         float64       // the predecessor's current resolution

	Oracle OracleCommand
}

// Plausible ranges the shim configures, matching the predecessor's own
// plausibility bounds for a single-phase 32 A charger.
const (
	maxGridW   = 30000.0
	minDrawW   = -50.0
	maxDrawW   = 40 * 270.0
	defaultV   = 230.0
	minV, maxV = 180.0, 270.0
)

func volts(v float64) float64 {
	if v >= minV && v <= maxV {
		return v
	}
	return defaultV
}

// CoreConfig is the installation configuration the shim gives the core for a
// tick: the predecessor's freshness bounds and floor, in watts.
func CoreConfig(k Tick) core.Config {
	return core.Config{
		Site: site.Config{
			Grid:   site.Bounds{MaxAge: k.StaleAfter, Min: -maxGridW, Max: maxGridW},
			MaxGap: k.StaleAfter,
		},
		Load: core.Load{
			FloorW: k.FloorA * volts(k.VoltageV),
			Draw:   site.Bounds{MaxAge: 3 * k.MeterInterval, Min: minDrawW, Max: maxDrawW},
		},
	}
}

// CoreInputs are the core's inputs for a tick. A disconnected charger gives
// no draw measurement.
func CoreInputs(k Tick) core.Inputs {
	in := core.Inputs{Site: site.Inputs{
		Grid: site.Reading{Value: k.GridW, Received: k.GridAt},
		PV:   site.Reading{Value: k.PVW, Received: k.PVAt},
	}}
	if k.Connected {
		in.LoadDraw = site.Reading{Value: k.ChargerW, Received: k.MeterAt}
	}
	return in
}

// InOracleTerms expresses a core command as the predecessor would: off, or a
// charge current at the tick's voltage, rounded down to its resolution.
func InOracleTerms(c core.Command, k Tick) OracleCommand {
	if !(c.W > 0) {
		return OracleCommand{Kind: "off"}
	}
	a := c.W / volts(k.VoltageV)
	if k.StepA > 0 {
		a = math.Floor(a/k.StepA+1e-9) * k.StepA
	}
	return OracleCommand{Kind: "charge", Amps: a}
}

// Same reports whether the oracle's command and the core's, in oracle terms,
// agree. Pause, stop and none all mean the load is not drawing.
func Same(oracle, core OracleCommand) bool {
	if core.Kind != "charge" {
		return oracle.Kind != "charge"
	}
	return oracle.Kind == "charge" && math.Abs(oracle.Amps-core.Amps) < 1e-6
}

// record is one tick as the harness saw it.
type record struct {
	tick Tick
	in   core.Inputs
	core core.Decision
}

type stream struct {
	n     int
	check *safetycheck.Check
	state core.State
	ticks []record
}

type testStreams struct {
	order []*stream
	byKey map[any]*stream
}

// Harness holds the parity registry, the source of listed divergence keys and
// the streams of the tests in progress.
type Harness struct {
	Registry map[string]Entry
	Listed   func() (map[string]bool, error)

	mu    sync.Mutex
	tests map[testing.TB]*testStreams
}

// Default is the harness the oracle's hook uses.
var Default = &Harness{Registry: Registry, Listed: ListedDivergences}

// Observe records one oracle tick for the test tb with the default harness.
// stream identifies one sequence of ticks within the test (each simulated
// site, or each state a test threads through the decision step by hand).
func Observe(tb testing.TB, stream any, k Tick) {
	tb.Helper()
	Default.Observe(tb, stream, k)
}

// Observe feeds the tick to the core through the safety check and records
// both commands. The test's verdict is given when it ends.
func (h *Harness) Observe(tb testing.TB, key any, k Tick) {
	tb.Helper()
	h.mu.Lock()
	if h.tests == nil {
		h.tests = map[testing.TB]*testStreams{}
	}
	ts := h.tests[tb]
	if ts == nil {
		ts = &testStreams{byKey: map[any]*stream{}}
		h.tests[tb] = ts
		tb.Cleanup(func() { h.finish(tb) })
	}
	s := ts.byKey[key]
	if s == nil {
		s = &stream{n: len(ts.order) + 1, check: safetycheck.New(tb)}
		ts.byKey[key] = s
		ts.order = append(ts.order, s)
	}
	h.mu.Unlock()

	in := CoreInputs(k)
	d, next := s.check.Decide(CoreConfig(k), in, s.state, k.Now)
	s.state = next
	s.ticks = append(s.ticks, record{tick: k, in: in, core: d})
}

// finish gives the test's verdict from its registry entry.
func (h *Harness) finish(tb testing.TB) {
	tb.Helper()
	h.mu.Lock()
	ts := h.tests[tb]
	delete(h.tests, tb)
	h.mu.Unlock()

	name, _, _ := strings.Cut(tb.Name(), "/")
	entry, ok := h.Registry[name]
	switch {
	case !ok:
		tb.Errorf("parity: oracle test %s calls the decision step but has no parity registry entry", name)
		return
	case entry.Status == NotCommand:
		tb.Errorf("parity: oracle test %s is registered as not a command test, but it calls the decision step", name)
		return
	case entry.Status == Excluded:
		listed, err := h.Listed()
		if err != nil {
			tb.Errorf("parity: cannot read the listed divergences: %v", err)
			return
		}
		if !listed[entry.Key] {
			tb.Errorf("parity: oracle test %s is excluded citing divergence key %q, which DEC-PREDECESSOR-DIVERGENCES does not list", name, entry.Key)
			return
		}
	}
	for _, s := range ts.order {
		rep := report(name, entry, s)
		switch {
		case rep == "":
		case entry.Status == Compared:
			tb.Error(rep)
		default: // pending, or excluded on a listed key
			tb.Log(rep)
		}
	}
}

// report describes the stream's differences, or returns "" when there are
// none: the first difference in full, then how many later ticks differ.
func report(test string, e Entry, s *stream) string {
	first, n := -1, 0
	for i, r := range s.ticks {
		if !Same(r.tick.Oracle, InOracleTerms(r.core.Command, r.tick)) {
			if first < 0 {
				first = i
			}
			n++
		}
	}
	if first < 0 {
		return ""
	}
	r := s.ticks[first]
	k := r.tick
	t0 := s.ticks[0].tick.Now
	var b strings.Builder
	fmt.Fprintf(&b, "parity difference in oracle test %s (stream %d; %s)\n", test, s.n, e.describe())
	fmt.Fprintf(&b, "  %d of %d ticks differ; the first is tick %d, at %s (%s after the stream's first tick)\n",
		n, len(s.ticks), first+1, k.Now.Format("2006-01-02 15:04:05 MST"), k.Now.Sub(t0))
	fmt.Fprintf(&b, "  predecessor command: %s\n", k.Oracle)
	fmt.Fprintf(&b, "  new core command:    %s in the predecessor's terms (%g W; binding constraint %s)\n",
		InOracleTerms(r.core.Command, k), r.core.Command.W, r.core.Binding)
	fmt.Fprintf(&b, "  inputs: grid %s; PV %s; load draw %s; voltage %g V; floor %g A (%g W); grid bound %s, draw bound %s\n",
		reading(k.GridW, k.GridAt, k.Now), reading(k.PVW, k.PVAt, k.Now), draw(k), volts(k.VoltageV),
		k.FloorA, CoreConfig(k).Load.FloorW, k.StaleAfter, 3*k.MeterInterval)
	if e.Status == Excluded {
		fmt.Fprintf(&b, "  divergence: rests on the listed divergence %q (DEC-PREDECESSOR-DIVERGENCES)", e.Key)
	} else {
		b.WriteString("  divergence: none; this difference rests on no listed divergence")
	}
	return b.String()
}

func reading(w float64, at, now time.Time) string {
	if at.IsZero() {
		return "none received"
	}
	return fmt.Sprintf("%g W received %s ago", w, now.Sub(at))
}

func draw(k Tick) string {
	if !k.Connected {
		return "none (charger not connected)"
	}
	return reading(k.ChargerW, k.MeterAt, k.Now)
}
