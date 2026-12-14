package oracle

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/parity"
	"github.com/Resident-X/solcharge/internal/realdays"
)

// daemonParams are the engine parameters of the predecessor's daemon defaults
// at the provenance commit (config.Default, through Config.EngineParams), as
// its standing benchmark ran: the engine parameters only, no site settings.
// Its adjust interval resolves to the minimum change interval, as the
// proportional evidence rule is on and no adjust interval is set.
func daemonParams() Params {
	return Params{
		Location:           sydney,
		HardMaxCurrent:     32,
		StepA:              0.5,
		PauseMethod:        PauseZeroLimit,
		StaleAfter:         60 * time.Second,
		MeterInterval:      10 * time.Second,
		ExportMarginW:      100,
		SmoothWindow:       30 * time.Second,
		AdjustInterval:     8 * time.Second,
		RampUpA:            2,
		StartDelay:         120 * time.Second,
		StopDelay:          600 * time.Second,
		StopImportWh:       20,
		MinOn:              300 * time.Second,
		MinOff:             300 * time.Second,
		StaleGrace:         120 * time.Second,
		MaxPausesPerHour:   4,
		MaxPausesPerDay:    20,
		ProvenWindow:       120 * time.Second,
		EvidenceSPerA:      2,
		EvidenceMin:        10 * time.Second,
		LoadAware:          true,
		LoadAwareCycleOnly: true,
		MinChangeInterval:  8 * time.Second,
		MaxProfilesPerHour: 240,
		UpHysteresisA:      0.4,
	}
}

// recordedDay is the stream of one recorded day, observed by the replay's
// harness.
type recordedDay string

func (recordedDay) harness() *parity.Harness { return recordedDays }

// replayTick is how often the replay steps the predecessor, as its daemon did.
const replayTick = 5 * time.Second

// plant is the minimal site a recorded day is replayed through: a charger with
// a car plugged in all day that is never full, so it draws what the
// predecessor last offered it, one declared response time after the offer,
// metered at the meter interval; the grid meter reads the recorded grid plus
// that draw. A reading the recording does not hold is missing: the reading
// before it stands, ageing.
type plant struct {
	p       Params
	samples []realdays.Sample
	next    int // the first sample not yet read

	gridW, pvW, voltageV    float64
	gridAt, pvAt, voltageAt time.Time
	offers                  []offer // the predecessor's offers, oldest first
	powerW                  float64
	meterAt                 time.Time
	start                   time.Time
}

// offer is a current the predecessor offered the charger from a time on.
type offer struct {
	at   time.Time
	amps float64
}

func newPlant(p Params, samples []realdays.Sample) *plant {
	return &plant{p: p, samples: samples, start: samples[0].At}
}

// offered is the current the charger was offered at t.
func (pl *plant) offered(t time.Time) float64 {
	a := 0.0
	for _, o := range pl.offers {
		if o.at.After(t) {
			break
		}
		a = o.amps
	}
	return a
}

// volts is the grid voltage the plant draws at: the latest recorded, or the
// predecessor's 230 V before there is one.
func (pl *plant) volts() float64 {
	if pl.voltageAt.IsZero() {
		return 230
	}
	return pl.voltageV
}

// drawW is the car's draw at t: the current offered one declared response
// time before.
func (pl *plant) drawW(t time.Time) float64 {
	return pl.offered(t.Add(-pl.p.allowance())) * pl.volts()
}

// inputs reads the samples up to now and gives the predecessor's inputs.
func (pl *plant) inputs(now time.Time) Inputs {
	for ; pl.next < len(pl.samples) && !pl.samples[pl.next].At.After(now); pl.next++ {
		s := pl.samples[pl.next]
		if !math.IsNaN(s.VoltageV) {
			pl.voltageV, pl.voltageAt = s.VoltageV, s.At
		}
		if !math.IsNaN(s.GridW) {
			pl.gridW, pl.gridAt = s.GridW+pl.drawW(s.At), s.At
		}
		if !math.IsNaN(s.SolarW) {
			pl.pvW, pl.pvAt = s.SolarW, s.At
		}
	}
	if pl.meterAt.IsZero() || now.Sub(pl.meterAt) >= pl.p.MeterInterval {
		pl.powerW, pl.meterAt = pl.drawW(now), now
	}
	v := 0.0 // unknown, or not fresh
	if !pl.voltageAt.IsZero() && now.Sub(pl.voltageAt) < pl.p.StaleAfter {
		v = pl.voltageV
	}
	offered := pl.offered(now)
	status := StatusCharging
	switch {
	case offered < MinSafeCurrent:
		status = StatusSuspendedEVSE
	case pl.drawW(now) < 0.5*pl.volts():
		status = StatusSuspendedEV
	}
	profiles := 0
	for _, o := range pl.offers {
		if now.Sub(o.at) < time.Hour {
			profiles++
		}
	}
	return Inputs{
		Charger: ChargerState{
			Connected: true, LastSeen: now, Status: status,
			TxActive: true, TxID: 1, TxStart: pl.start, TxSeenStart: true,
			PowerW: pl.powerW, CurrentA: pl.powerW / pl.volts(), VoltageV: pl.volts(), OfferedA: offered, MeterAt: pl.meterAt,
			MeterInterval: pl.p.MeterInterval, FailsafeInstalled: true, Connection: 1, ConnectedSince: pl.start,
			ProfilesLastHour: profiles,
		},
		Solar: SolarInput{GridW: pl.gridW, GridAt: pl.gridAt, PVW: pl.pvW, PVAt: pl.pvAt, VoltageV: v},
	}
}

// command applies the predecessor's action: an offer of its current, or of
// none for a pause or a stop; sending nothing changes nothing.
func (pl *plant) command(now time.Time, a Action) {
	amps := 0.0
	switch a.Kind {
	case ActNone:
		return
	case ActCharge:
		amps = a.Amps
	}
	if amps != pl.offered(now) {
		pl.offers = append(pl.offers, offer{at: now, amps: amps})
	}
}

// DEC-PREDECESSOR-DIVERGENCES, OBL-SAFETY-001: every recorded day is replayed tick by
// tick through the predecessor engine and the new core, fed the same inputs,
// with the predecessor in its solar mode on its daemon defaults, a car plugged
// in all day and never full, stepped every five seconds; the plant follows
// the predecessor, and the core is re-anchored at every tick to the command
// it follows (recordedDays). Every tick passes the core's safety
// check, and every tick whose commands differ must be attributed to a listed
// divergence by the attribution map, by the core's binding constraint, the
// direction of the difference, the predecessor's hold reason and whether the
// predecessor's run of surplus evidence spans its own latest change; each tick
// it does not attribute is reported with the day, its time, both commands and
// all five parts of its key. A location that is set but holds no feed file, or
// a feed file the reader does not read, fails.
// PER-MAINTAINER-001.C2, DEC-PREDECESSOR-DIVERGENCES
// (DEC-PREDECESSOR-DIVERGENCES): once every day the location holds
// has been replayed in the run, each attribution entry that matched no
// differing tick fails the test by name; a filtered or partial run reports
// nothing on unused entries.
// Slow: it replays whole days.
func TestRecordedDayParity(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: replays every recorded day; run on demand with " + realdays.Env + " set")
	}
	days, err := realdays.Days(realdays.Dir(t))
	if err != nil {
		t.Fatal(err)
	}
	replayDays(t, recordedDays, t, days, replayRecordedDay)
}

// replayRecordedDay replays one recorded day tick by tick through the
// predecessor and the core, the plant following the predecessor.
func replayRecordedDay(t *testing.T, d realdays.Day) {
	p := daemonParams()
	s := DefaultSettings(p.HardMaxCurrent)
	s.Mode = ModeSolar
	samples, err := d.Samples()
	if err != nil {
		t.Fatal(err)
	}
	pl := newPlant(p, samples)
	var st State
	ticks := 0
	for now := samples[0].At.In(sydney); !now.After(samples[len(samples)-1].At); now = now.Add(replayTick) {
		r, next := parityStep(t, recordedDay(d.Name), p, s, pl.inputs(now), st, now)
		st = next
		pl.command(now, r.Action)
		ticks++
	}
	t.Logf("%s: %d samples, %d ticks replayed", d.Name, len(samples), ticks)
}

// replayDays replays each day as a subtest of t with replay and, only once
// every day has been replayed to its end in this run, reports through report
// each attribution entry of h that matched no differing tick. A day filtered
// out by -run, skipped or stopped by a fatal failure leaves the run partial,
// and a partial run reports nothing on unused entries: an entry may be used by a day it did not
// replay (PER-MAINTAINER-001.C2, DEC-PREDECESSOR-DIVERGENCES).
func replayDays(t *testing.T, h *parity.Harness, report testing.TB, days []realdays.Day, replay func(*testing.T, realdays.Day)) {
	t.Helper()
	replayed := 0 // days replayed to their end in this run
	for _, d := range days {
		t.Run(d.Name, func(t *testing.T) {
			replay(t, d)
			replayed++
		})
	}
	if replayed == len(days) {
		h.CheckAttributionUsed(report)
	}
}

// errorRecorder records the failures a check reports instead of failing the
// test that runs it.
type errorRecorder struct {
	testing.TB
	errs []string
}

func (r *errorRecorder) Helper()           {}
func (r *errorRecorder) Error(args ...any) { r.errs = append(r.errs, fmt.Sprint(args...)) }

// syntheticReplay is a harness whose one attribution entry no replay matches,
// and two synthetic days (no recorded data, REQ-RECORDED-DATA-PRIVATE-001.C1).
func syntheticReplay() (*parity.Harness, []realdays.Day) {
	h := &parity.Harness{Attribution: map[parity.Difference]string{
		{Binding: core.BindingCycling, Direction: parity.Above, Hold: string(HoldStart), Measured: parity.RunAny}: paired,
	}}
	at := time.Date(2026, 12, 8, 10, 0, 0, 0, sydney)
	days := []realdays.Day{
		realdays.NewDay("2026-12-07/feed.csv", []realdays.Sample{{At: at, GridW: 100, SolarW: 0, VoltageV: 230}}),
		realdays.NewDay("2026-12-08/feed.csv", []realdays.Sample{{At: at.Add(24 * time.Hour), GridW: 100, SolarW: 0, VoltageV: 230}}),
	}
	return h, days
}

// PER-MAINTAINER-001.C2, DEC-PREDECESSOR-DIVERGENCES
// DEC-PREDECESSOR-DIVERGENCES: once a replay has run every day it
// was given to its end, an attribution entry that matched no differing tick
// fails the replay, naming the entry and the divergence it cites; checked
// with synthetic days, so it runs without recorded data.
func TestFullReplayFailsAnUnusedAttributionEntry(t *testing.T) {
	h, days := syntheticReplay()
	var ran []string
	report := &errorRecorder{}
	replayDays(t, h, report, days, func(_ *testing.T, d realdays.Day) { ran = append(ran, d.Name) })
	if len(ran) != len(days) {
		t.Fatalf("replayed %v, want every day of %d", ran, len(days))
	}
	if len(report.errs) != 1 {
		t.Fatalf("one unused entry after a full replay: want one failure, got %v", report.errs)
	}
	want := "binding constraint " + string(core.BindingCycling) + "; core above the predecessor; predecessor's hold reason " +
		string(HoldStart)
	if !strings.Contains(report.errs[0], want) || !strings.Contains(report.errs[0], `"`+paired+`"`) {
		t.Errorf("the failure does not name the unused entry (%q, divergence %q):\n%s", want, paired, report.errs[0])
	}
}

// PER-MAINTAINER-001.C2, DEC-PREDECESSOR-DIVERGENCES
// DEC-PREDECESSOR-DIVERGENCES: a replay that leaves a day out
// reports nothing on unused attribution entries, though an entry is unused:
// the day left out might have used it.
func TestPartialReplayReportsNoUnusedAttributionEntry(t *testing.T) {
	h, days := syntheticReplay()
	report := &errorRecorder{}
	replayDays(t, h, report, days, func(t *testing.T, d realdays.Day) {
		if d.Name == days[1].Name {
			t.Skip("left out of this run, as a -run filter leaves a day out")
		}
	})
	if len(report.errs) != 0 {
		t.Errorf("a partial replay reported unused entries: %v", report.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the predecessor's run of surplus evidence
// spans its own latest change where its measured samples supporting a level
// above its current reach back past that change, the samples it set aside
// while the change took effect bridged over; a run that starts after the
// change, or no change at all, spans nothing.
func TestEvidenceSpansChange(t *testing.T) {
	p := daemonParams()
	r := Result{VoltageV: 230, EffectiveMax: 32}
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, sydney)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	// Surplus 3000 W supports 12.5 A, above the 10 A offered; 1000 W does not.
	samples := func(before float64) []sample {
		return []sample{
			{At: at(0), W: -before}, {At: at(6), W: -before},
			{At: at(12), W: -3000, Bridged: true}, // taken while the change took effect
			{At: at(18), W: -3000}, {At: at(24), W: -3000},
		}
	}
	for _, c := range []struct {
		name   string
		before float64
		change time.Time
		want   bool
	}{
		{"surplus before the change counts across it", 3000, at(10), true},
		{"surplus only since the change", 1000, at(10), false},
		{"the run starts after the change", 3000, at(-1), false},
		{"no change", 3000, time.Time{}, false},
	} {
		st := State{LimitA: 10, LastChange: c.change}
		next := State{LimitA: 12.5, Proven: samples(c.before)}
		if got := evidenceSpansChange(p, st, next, r, r.EffectiveMax, at(26)); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the predecessor's measured run met its
// need where, from its first to its latest measured site sample, it already
// lasted clamp(Δ × EvidenceSPerA, EvidenceMin, ProvenWindow) for the level it
// rose to, without time counted on to the decision; a shorter run, a run
// whose time is counted on to the decision, and a decision that did not rise
// do not.
func TestMeasuredRunMetNeed(t *testing.T) {
	p := daemonParams()
	r := Result{VoltageV: 230, EffectiveMax: 32}
	t0 := time.Date(2026, 12, 8, 10, 0, 0, 0, sydney)
	at := func(s int) time.Time { return t0.Add(time.Duration(s) * time.Second) }
	// 3000 W supports 12 A, 2 A above the 10 A offered: 4 s at
	// EvidenceSPerA 2 is clamped up to EvidenceMin.
	run := func(first, last int) []sample {
		var ss []sample
		for s := first; s <= last; s += 6 {
			ss = append(ss, sample{At: at(s), W: -3000})
		}
		return ss
	}
	need := int(max(2*p.EvidenceSPerA, p.EvidenceMin.Seconds()))
	for _, c := range []struct {
		name   string
		proven []sample
		limit  float64
		charge bool
		want   parity.MeasuredRun
	}{
		{"measured run lasts the need", run(0, need+6), 12, true, parity.RunMetNeed},
		{"measured run short, the rest counted on to the decision", run(0, need-6), 12, true, parity.RunFellShort},
		{"no rise", run(0, need+6), 10, true, parity.RunDidNotRise},
		{"not charging", run(0, need+6), 12, false, parity.RunDidNotRise},
		{"a rise with no run", nil, 12, true, parity.RunFellShort},
	} {
		st := State{LimitA: 10}
		next := State{LimitA: c.limit, Charging: c.charge, Proven: c.proven}
		now := at(need + 8)
		if len(c.proven) > 0 {
			now = c.proven[len(c.proven)-1].At.Add(2 * time.Second)
		}
		if got := measuredRunMetNeed(p, st, next, r, r.EffectiveMax, now); got != c.want {
			t.Errorf("%s: %v, want %v", c.name, got, c.want)
		}
	}
}
