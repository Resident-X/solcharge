package reqscenario

import (
	"io"
	"math"
	"os"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// This file is the harness's adapter: the one file that maps the harness's
// vocabulary to the decision core, the command gate, the loop, the
// configuration and the simulated site (DEC-REQUIREMENT-SCENARIO-HARNESS).

const installation = `broker:
  url: tcp://broker.invalid:1883
site:
  zone: UTC
  hard_limit_a: 40
  import_limit_w: 0
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    unit: W
    freshness: 50s
    plausible: {min_w: -20000, max_w: 20000}
ocpp:
  listen: ":8887"
loads:
  - name: car
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-1
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

// start is the virtual time every rig begins at.
var start = time.Date(2027, 3, 1, 12, 0, 0, 0, time.UTC)

// Rig is one load on the one simulated site, driven in virtual time through
// the loop, the command gate and the independent safety check.
type Rig struct {
	t         *testing.T
	tb        testing.TB // what the safety check reports to: the test, but for the harness's own wiring test
	st        *step
	savedCh   chan struct{} // closed on the first completed state write
	savedOnce sync.Once
	setup     Setup
	inst      *config.Installation
	clk       *simsite.Virtual
	sim       *simsite.Site
	car       *loadtest.Simulated
	lp        *loop.Loop
	every     time.Duration
	solar     atomic.Uint64
	silent    atomic.Bool
	skew      atomic.Int64
	tick      func()

	mu      sync.Mutex
	binding string
	bound   []Decided
	conds   []string
}

// step is the decision step: the core through the safety check, judging the
// command the gate passed, with the decision's binding recorded.
type step struct {
	r     *Rig
	check *safetycheck.Check
}

func (s *step) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	d, next := s.check.Decide(cfg, in, prev, now)
	s.r.mu.Lock()
	s.r.binding = string(d.Binding)
	s.r.bound = append(s.r.bound, Decided{At: now, Binding: string(d.Binding)})
	s.r.mu.Unlock()
	return d, next
}

func (s *step) Passed(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool) {
	s.check.Passed(cfg, in, now, cmd, resume)
}

func (s *step) Dropped() { s.check.Dropped() }

// New is a rig built from the setup, started: the load is plugged in unless
// the setup says not, the surplus is none, and the site meter delivers on its
// cadence from the first interval on.
func New(t *testing.T, s Setup) *Rig { t.Helper(); return newRig(t, t, s) }

// newRig is New with the safety check reporting to tb.
func newRig(t *testing.T, tb testing.TB, s Setup) *Rig {
	t.Helper()
	text := installation
	if len(s.Tuning) > 0 {
		keys := make([]string, 0, len(s.Tuning))
		for k := range s.Tuning {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		text += "tuning:\n"
		for _, k := range keys {
			if strings.ContainsFunc(k+s.Tuning[k], unicode.IsControl) {
				t.Fatalf("tuning value %q: control characters are not allowed", k)
			}
			text += "  " + k + ": " + s.Tuning[k] + "\n"
		}
	}
	// The installation always declares a state directory (the configuration
	// requires one); the loop is given what the installation says. Whether a
	// restart keeps what is in it is the setup's: see Restart.
	text += "state_dir: " + strconv.Quote(t.TempDir()) + "\n"
	r := &Rig{t: t, tb: tb, setup: s, every: s.MeterEvery, savedCh: make(chan struct{})}
	if r.every == 0 {
		r.every = 10 * time.Second
	}
	inst, rep := config.Parse([]byte(text), device.Compiled())
	if len(rep) > 0 {
		t.Fatalf("the synthetic installation: %s", rep.Error())
	}
	r.inst = inst
	r.clk = simsite.NewVirtual(start)
	r.sim = simsite.New(r.clk)
	r.sim.SetSolar(func(time.Time) float64 { return math.Float64frombits(r.solar.Load()) })
	r.car = loadtest.NewSimulated(r.clk.Now, start, loadtest.Behaviour{FollowLag: s.Load.FollowLag,
		MeterEvery: s.Load.MeterEvery, MeterOffset: s.Load.MeterOffset, SelfW: s.Load.SelfW, Unavailable: s.Unplugged})
	r.sim.Register(r.car)
	r.build()
	return r
}

// build makes the load interface and a loop over it and starts both.
func (r *Rig) build() {
	ps, err := load.New(r.inst, r.clk, r.sim, map[string]load.Driver{"car": r.car})
	if err != nil {
		r.t.Fatal(err)
	}
	check := safetycheck.New(r.tb)
	check.Gated()
	st := &step{r: r, check: check}
	r.st = st
	r.lp = loop.New(loop.Options{Clock: r.clk, Loads: ps.Control, Log: io.Discard, Passes: load.Passes{"car": true},
		Steps: func(string) loop.Step { return st }, StateDir: r.inst.StateDir(), WriteInterval: time.Minute,
		OnWrite: func(err error) {
			if err == nil {
				r.savedOnce.Do(func() { close(r.savedCh) })
			}
		}})
	r.t.Cleanup(r.lp.Stop)
	r.lp.Start()
	r.schedule()
}

// schedule starts the site meter's cadence.
func (r *Rig) schedule() {
	var tick func()
	var stopped atomic.Bool
	tick = func() {
		if stopped.Load() {
			return
		}
		if !r.silent.Load() {
			if off := time.Duration(r.skew.Load()); off != 0 {
				r.sim.MeasureSourced(r.clk.Now().Add(off))
			} else {
				r.sim.Measure()
			}
			r.lp.Measured()
		}
		r.clk.AfterFunc(r.every, tick)
	}
	r.clk.AfterFunc(r.every, tick)
	r.tick = func() { stopped.Store(true) }
}

// Params are the thresholds read from the rig's configuration.
func (r *Rig) Params() Params {
	c := r.inst.CoreConfig(0, site.Reading{}, start)
	// The longest gap a run of surplus survives is the core's own rule,
	// gap > MaxGap || gap >= Grid.MaxAge (internal/core/site Config.gapBreaks).
	gap := c.Site.MaxGap
	if c.Site.Grid.MaxAge < gap {
		gap = c.Site.Grid.MaxAge
	}
	k := c.Control
	return Params{LoadFreshness: c.Load.Draw.MaxAge, EvidenceMin: k.EvidenceMin, FloorW: c.Load.FloorW, MaxW: k.MaxW, StepW: k.StepW, StartTime: k.StartTime,
		SiteFreshness: c.Site.Grid.MaxAge, GapBound: gap, ResponseTime: k.ResponseTime,
		ExportMarginW: k.ExportMarginW, HysteresisW: k.HysteresisW, ToleranceW: k.ToleranceW,
		HeadroomW: k.HeadroomW, UnderdrawTime: k.UnderdrawTime,
		RiseEvidence: func(riseW float64) time.Duration {
			d := time.Duration(math.Round(riseW*float64(k.EvidencePerW)/float64(time.Millisecond))) * time.Millisecond
			return min(max(d, k.EvidenceMin), max(k.EvidenceFull, k.EvidenceMin))
		}}
}

// SetSurplus sets the surplus the site would have with the load off.
func (r *Rig) SetSurplus(w float64) { r.solar.Store(math.Float64bits(w)) }

// Run advances virtual time by d, the site meter delivering on its cadence.
func (r *Rig) Run(d time.Duration) { r.clk.Advance(d) }

// Elapsed is the virtual time since the rig began.
func (r *Rig) Elapsed() time.Duration { return r.clk.Now().Sub(start) }

// Plug makes the load available or not.
func (r *Rig) Plug(available bool) { r.car.Plug(available) }

// SiteSilent makes the site meter report itself available and send nothing.
func (r *Rig) SiteSilent(silent bool) { r.silent.Store(silent) }

// SourceClockOffset makes the site meter's own clock wrong by d.
func (r *Rig) SourceClockOffset(d time.Duration) { r.skew.Store(int64(d)) }

// Cap makes the load draw no more than w whatever it is offered; zero lifts it.
func (r *Rig) Cap(w float64) { r.car.Cap(w) }

// Ignore makes the load draw w whatever its command; zero lifts it.
func (r *Rig) Ignore(w float64) { r.car.Ignore(w) }

// Refuse makes the load refuse each command from now on.
func (r *Rig) Refuse(refuse bool) { r.car.Refuse(refuse) }

// StopByItself makes the load stop with no command from the system.
func (r *Rig) StopByItself() { r.car.StopByItself() }

// SilenceLoadMeter stops the load's own meter reading.
func (r *Rig) SilenceLoadMeter() { r.car.Silence() }

// Restart restarts the system: the loop and the load interface are built
// again over the same site and load, the first command after it passing
// through the same gate and safety check. Its state is lost or persisted as
// the setup declares: with Setup.Persist the record written before the
// restart is read back from the installation's declared state directory;
// without, that directory is lost with the restart and nothing survives.
func (r *Rig) Restart() {
	r.lp.Stop()
	r.tick()
	if !r.setup.Persist {
		// The declared directory does not survive this restart.
		dir := r.inst.StateDir()
		if err := os.RemoveAll(dir); err != nil {
			r.t.Fatal(err)
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			r.t.Fatal(err)
		}
	}
	r.car = r.car.Restarted()
	r.build()
}

// StateSaved reports whether a state record has been written to the
// installation's declared state directory. It waits for the
// writer's own report of a completed write, not for the clock.
func (r *Rig) StateSaved() bool {
	select {
	case <-r.savedCh:
		return true
	case <-time.After(5 * time.Second): // only bounds a write that never comes
		return false
	}
}

// EnergyWh is the energy the system has accounted to its loads in total: it
// carries on from the record read back after a restart that kept its state,
// and counts again from zero after one that lost it.
func (r *Rig) EnergyWh() float64 {
	sum := 0.0
	for _, tot := range r.lp.Ledger().Loads {
		sum += tot.Total.Sum()
	}
	return sum
}

// Delivered is every command the load received after the command gate.
func (r *Rig) Delivered() []Delivery {
	var out []Delivery
	for _, d := range r.car.Sent() {
		out = append(out, Delivery{At: d.At, W: d.Cmd.W, Kept: d.Cmd.Kind == load.Keep})
	}
	return out
}

// LevelW is the level the load is commanded at now: the latest level it
// received, zero for off or none yet.
func (r *Rig) LevelW() float64 {
	w := 0.0
	for _, d := range r.Delivered() {
		if !d.Kept {
			w = d.W
		}
	}
	return w
}

// DrawW is what the load draws now.
func (r *Rig) DrawW() float64 { return r.car.DrawW(r.clk.Now()) }

// Binding is the constraint that set the latest decision.
func (r *Rig) Binding() string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.binding
}

// Conditions are the conditions the load reports.
func (r *Rig) Conditions() []string {
	var out []string
	for _, c := range r.car.Report().Conditions {
		out = append(out, string(c.Kind))
	}
	return out
}

// Play applies a seeded sequence: each step after its dwell, the surplus,
// availability and site meter as the input says.
func (r *Rig) Play(seq []Input) {
	for _, in := range seq {
		r.SetSurplus(in.SurplusW)
		r.Plug(in.Plugged)
		r.SiteSilent(in.Silent)
		r.Run(in.Dwell)
	}
}

// Decisions is every decision taken, with the binding that set it.
func (r *Rig) Decisions() []Decided {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Decided(nil), r.bound...)
}

// Changes is the commands the load received that changed what it was
// commanded at, in order: repeats of the level in force are left out.
func (r *Rig) Changes() []Delivery {
	var out []Delivery
	w := 0.0
	for _, d := range r.Delivered() {
		if d.Kept || d.W == w {
			continue
		}
		w = d.W
		out = append(out, d)
	}
	return out
}

// Epoch is the virtual time the rig began at; every elapsed time a scenario
// reads is counted from it.
func (r *Rig) Epoch() time.Time { return start }
