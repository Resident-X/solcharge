// Package site is the bottom layer of the decision core. It judges whether
// each measurement is fresh, tracks the unbroken run of fresh site
// measurements that sustained surplus rests on, and keeps a bounded window of
// surplus samples, each a site measurement net of the controlled load's own
// measured draw, paired so that measurements taken at different moments never
// overstate surplus. Each sample holds the load's draw when the site
// measurement was taken once, as the range every rule reads it from. The
// window holds that range for every fresh site measurement, whatever the run;
// the run decides only which samples count as evidence for a start or rise
// (see [Window.Evidence]). The window answers how long surplus has been
// sustained at a level.
//
// It depends on nothing above it, performs no input or output and reads no
// clock: the current time is always passed in, and it is the same clock that
// stamped each reading's receive time.
package site

import (
	"math"
	"time"
)

// Reading is the latest value received from one measurement source.
type Reading struct {
	Value float64
	// Received is when the reading reached the system, by the clock the
	// decision step is given. Zero means no reading has been received.
	Received time.Time
	// SourceTime is the time the source stamped on the reading. Freshness
	// never reads it, so a source whose clock is wrong is judged exactly like
	// one whose clock is right.
	SourceTime time.Time
	// Replayed is set when the source or the transport marks the reading as
	// buffered, retained or replayed. Such a reading is never fresh.
	Replayed bool
	// SourceAvailable is what the source reports about itself. It never makes
	// a reading fresh: a source that says it is available but sends nothing
	// goes stale like any other.
	SourceAvailable bool
}

// Bounds are one source's freshness bound and plausible range, from the
// installation configuration.
type Bounds struct {
	MaxAge   time.Duration // a reading this old or older is stale
	Min, Max float64       // a value outside [Min, Max] is stale
}

// Fresh reports whether r is a fresh measurement at now. A reading is stale
// when it is missing, replayed, non-numeric, outside the plausible range, or
// received MaxAge or more before now. A reading received after now has not
// been received as of this tick and is not fresh either. Staleness ends at the
// first reading that passes every test.
func (b Bounds) Fresh(r Reading, now time.Time) bool {
	if r.Received.IsZero() || r.Replayed {
		return false
	}
	if math.IsNaN(r.Value) || math.IsInf(r.Value, 0) || r.Value < b.Min || r.Value > b.Max {
		return false
	}
	age := now.Sub(r.Received)
	return age >= 0 && age < b.MaxAge
}

// Config is the site layer's part of the installation configuration.
type Config struct {
	// Grid bounds the site's grid measurement, which every site requires.
	Grid Bounds
	// MaxGap is the longest gap between consecutive fresh site measurements
	// that a run of sustained surplus survives. A run never survives a gap
	// of Grid.MaxAge or longer, whatever MaxGap says: at that age the last
	// measurement is stale.
	MaxGap time.Duration
	// Smooth is the span of the recent mean of surplus: each sample's mean
	// covers the samples received no more than Smooth before it.
	Smooth time.Duration
	// BatteryDeclared is set where the site declares a battery
	// (DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED): its power measurement is
	// then required, bounded by Battery, and SoC bounds its optional state of
	// charge, in percent.
	BatteryDeclared bool
	// ImportValue and ExportValue are the site's configured value of a
	// kilowatt-hour imported and of one exported or forgone, in the site's
	// currency, which cost is reported at (REQ-COST-COMPONENTS-001.C1,
	// DEC-ASSUME-FLAT-TARIFF).
	ImportValue, ExportValue float64
	Battery, SoC             Bounds
	// DischargingW is the configured discharging threshold in watts
	// (DEF-BATTERY-DISCHARGING): a declared battery discharges only while its
	// fresh measured power into the site exceeds it.
	DischargingW float64
}

// Threshold is the battery's own entry in the standing policy's priority list
// (DEC-BATTERY-THRESHOLD-ON-LIST-ENTRY): its place (Rank, 1 the highest, with
// the share Group it sits in and its Weight there) and a flat threshold, a
// state of charge in percent. Set is false while the entry sets no threshold
// or there is no entry, and the battery then claims no surplus
// (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
type Threshold struct {
	Set     bool
	Percent float64
	Rank    int
	Group   string
	Weight  float64
}

// Below reports whether the battery is below its threshold at now and so
// claims its place: a threshold is set and the state of charge is not fresh
// and at or above it. A state of charge that is stale or missing is unknown,
// and an unknown one is below every threshold (REQ-BATTERY-PRIORITY-001.C3).
func (c Config) Below(th Threshold, soc Reading, now time.Time) bool {
	return th.Set && !(c.SoC.Fresh(soc, now) && soc.Value >= th.Percent)
}

// Offered reports whether the standing policy offers a declared battery's
// charging to surplus-drawn power of a demand ranked rank (zero: unlisted,
// below every listed one) at now: always where it sets no threshold or the
// demand is urgent, ranked above the battery or sharing its rank (the
// allocator bounds it to its weighted share, which leaves the battery its own,
// REQ-BATTERY-PRIORITY-001.C5), and otherwise only while the
// battery is not below its threshold ([Config.Below]). It never makes surplus
// stale.
func (c Config) Offered(th Threshold, soc Reading, now time.Time, rank int, urgent bool) bool {
	return !c.Below(th, soc, now) || urgent || rank > 0 && th.Rank > 0 && rank <= th.Rank
}

// Discharging reports whether a declared battery discharges at now
// (DEF-BATTERY-DISCHARGING): its measurement is fresh and its power into the
// site exceeds the discharging threshold; a reading exactly at it is not
// discharging, and a stale one never is.
func (c Config) Discharging(in Inputs, now time.Time) bool {
	return c.BatteryDeclared && c.Battery.Fresh(in.Battery, now) && in.Battery.Value > c.DischargingW
}

// Offer is what the decision step tells the window about a declared battery's
// charging for one tick: whether the standing policy offers it to
// surplus-drawn power ([Config.Offered]), and the load's guaranteed draw
// (DEF-GUARANTEED-DRAW), the import it entitles.
type Offer struct {
	Charging    bool
	GuaranteedW float64
}

// Inputs are the site measurements injected for one tick.
type Inputs struct {
	// Grid is grid power in watts, positive for import and negative for export.
	Grid Reading
	// PV is solar generation in watts. It is optional: surplus and site
	// freshness never depend on it, so a stale or absent PV reading changes
	// nothing.
	PV Reading
	// Battery is a declared site battery's power in watts, positive while it
	// discharges and negative while it charges, and SoC its state of charge
	// in percent, which is optional. Both are ignored where the site declares
	// no battery.
	Battery, SoC Reading
	// Offer is the decision step's word on the battery's charging for this
	// tick; it is no measurement.
	Offer Offer
}

// Fresh reports whether the site's required measurements are fresh at now,
// judged for the site as a whole: the grid's, and a declared battery's power,
// so a stale battery measurement makes surplus stale
// (REQ-BATTERY-SURPLUS-001.C3). The battery's state of charge is not
// required.
func (c Config) Fresh(in Inputs, now time.Time) bool {
	return c.Grid.Fresh(in.Grid, now) && (!c.BatteryDeclared || c.Battery.Fresh(in.Battery, now))
}

// Run is the unbroken run of fresh site measurements that sustained surplus
// rests on. The zero value is no run.
type Run struct {
	// Start is the receive time of the run's first fresh site measurement;
	// zero while there is no run.
	Start time.Time
	// Last is the receive time of the latest fresh site measurement seen, kept
	// after a run ends so the same measurement never starts a new one.
	Last time.Time
}

// Active reports whether a run is in progress.
func (r Run) Active() bool { return !r.Start.IsZero() }

// Duration is how long the run's fresh measurements span; zero with no run.
func (r Run) Duration() time.Duration {
	if !r.Active() {
		return 0
	}
	return r.Last.Sub(r.Start)
}

// NextRun advances the run by one tick. Stale site measurements end the run,
// so surplus seen before they went stale never counts after fresh ones return.
// A gap between consecutive fresh site measurements longer than the gap bound
// also ends it: as soon as the gap since the last one exceeds the bound, and a
// new run starts at the next fresh measurement. See gapBreaks for the bound.
func NextRun(cfg Config, prev Run, in Inputs, now time.Time) Run {
	if !cfg.Fresh(in, now) {
		return Run{Last: prev.Last}
	}
	latest := in.Grid.Received
	if !latest.After(prev.Last) { // no new fresh measurement this tick
		if prev.Active() && cfg.gapBreaks(now.Sub(prev.Last)) {
			return Run{Last: prev.Last}
		}
		return prev
	}
	if prev.Active() && !cfg.gapBreaks(latest.Sub(prev.Last)) {
		return Run{Start: prev.Start, Last: latest}
	}
	return Run{Start: latest, Last: latest}
}

// gapBreaks reports whether a gap since the run's last fresh measurement ends
// the run. MaxGap is inclusive: a gap of exactly MaxGap is survived. The
// grid's freshness bound keeps Fresh's own boundary: a gap of Grid.MaxAge or
// more is a window in which the last measurement went stale, even when no
// tick saw it stale, so it ends the run whatever MaxGap says.
func (c Config) gapBreaks(gap time.Duration) bool {
	return gap > c.MaxGap || gap >= c.Grid.MaxAge
}

// Sample is one surplus value: a fresh site measurement net of the load's own
// draw, paired as [NextWindow] pairs them.
type Sample struct {
	// At is the receive time of the site measurement, and GridW its grid
	// reading.
	At    time.Time
	GridW float64
	// W is the surplus in watts: the load's draw at the low end of Draw less
	// the grid reading, positive when the site would export with the load
	// off.
	W float64
	// Mean is the recent mean of surplus as of this sample: the mean of this
	// sample and the window's samples before it received no more than
	// Config.Smooth before it, back to the newest mid-change sample, which
	// ends a stretch of evidence and so ends the mean too. A mid-change
	// sample's own mean is its value; nothing reads it.
	Mean float64
	// MidChange marks a sample taken while a commanded change of the load was
	// in progress: before the load showed its response, or the end of its
	// declared response time if that came first. Such a sample
	// justifies holding or reducing draw and never raising it: it ends any
	// stretch the sustained query measures, and the mean leaves it out.
	MidChange bool
	// Draw is the load's draw when the site measurement was taken, held once
	// as a range: every rule reads the load's draw at a site measurement from
	// it alone (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
	Draw Range
	// BatteryW is a declared battery's power when the site measurement was
	// taken, positive while it discharges: the higher of its measurements
	// just before and after it, so its charging is counted at the lowest and
	// its discharge at the highest they allow
	// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). CountW is
	// what the battery adds to the grid reading as import ([Sample.ImportW]),
	// which the cut and the floor hold's import read, and OffW what it takes
	// off surplus (W). All three are zero where no battery is declared. See
	// [Config.count].
	BatteryW, CountW, OffW float64
}

// ImportW is the import the site measurement shows for control: its grid
// reading, with a declared battery's discharge counted as import and the
// charging that counts as surplus taken off (Sample.CountW). The import caps
// never read it: they judge the grid reading alone
// (DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT).
func (x Sample) ImportW() float64 { return x.GridW + x.CountW }

// GridSurplusW is the surplus the grid reading alone shows, with the load
// counted as W counts it: what the headroom under an import cap reads
// (DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT).
func (x Sample) GridSurplusW() float64 { return x.W + x.OffW }

// entitledW is the grid import the load's guaranteed draw entitles at the
// site measurement under offer o: the lower of the load's draw and its
// guaranteed draw, never below zero. The draw is the lowest its range allows
// (the lower end, as the ends can cross while the measurement awaits the
// load's next reading), so the entitlement is never counted larger than it
// can have been (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
// It is the one condition on which a declared battery's charging counts as
// surplus ([Config.count], DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED).
func (x Sample) entitledW(o Offer) float64 {
	return math.Max(math.Min(math.Min(x.Draw.LowW, x.Draw.HighW), o.GuaranteedW), 0)
}

// count is x with what a declared battery adds to its import and takes off
// its surplus, from the battery's power at the measurement (BatteryW) and the
// offer, and its surplus W from them: the load's draw at the low end of its
// range less the grid reading and what the battery takes off. It is the one
// rule for counting the battery
// (DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED, REQ-BATTERY-SURPLUS-001):
//
//   - Discharge counts as import (CountW), and never as surplus: surplus is
//     at most the load's draw less the discharge, whatever the grid
//     exports, so no surplus-drawn power is raised while the battery
//     discharges, and a cut reduces it as for the same grid import
//     (REQ-BATTERY-SURPLUS-001.C2, DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT).
//   - Charging counts as surplus only where the standing policy offers it
//     (Offer.Charging) and the grid shows no import beyond entitlement: its
//     import is no more than the import the load's guaranteed draw entitles,
//     the lower of the load's draw and its guaranteed draw, never below
//     zero ([Sample.entitledW]). With no guaranteed draw any import means the
//     charging does not count, so a battery that keeps charging from the
//     grid never makes surplus for a start or a rise
//     (REQ-BATTERY-SURPLUS-001.C1, REQ-BATTERY-PRIORITY-001.C3). Charging not offered is left to the
//     battery: it restrains only surplus-drawn power, since the guaranteed
//     draw is taken whatever the surplus (REQ-BATTERY-PRIORITY-001.C4).
//
// With no battery declared nothing is counted, so W is the load's draw less
// the grid reading, as before.
func (c Config) count(x Sample, o Offer) Sample {
	x.CountW, x.OffW = 0, 0
	if c.BatteryDeclared {
		switch b := x.BatteryW; {
		case b > 0:
			x.CountW, x.OffW = b, b+math.Max(-x.GridW, 0)
		case b < 0 && o.Charging && x.GridW <= x.entitledW(o):
			x.CountW, x.OffW = b, b
		}
	}
	x.W = x.Draw.LowW - x.GridW - x.OffW
	return x
}

// Range is the load's draw at a site measurement: the lowest and the highest
// it can have drawn at that moment. The lowest comes from its measurements
// alone. The highest is the higher of its measurements just before and after
// the site measurement, except that a measurement taken before the response
// time of a change of the load's had passed counts, for a site measurement
// taken once it has passed, at no more than the commands then in force plus
// the load's usual excess over its command (see Commands.Settled); where no
// fresh measurement follows it, or it was taken mid-change, it is also no
// less than every command in force over the declared response time before
// it. A measurement after it that follows a
// reduction made after it counts as following it only where it is below the
// reduced command by more than the tolerance: a load draws at most its
// command, so a reduction can only have pulled down a load that was above
// the reduced command. Measurements either side outside any
// change are taken as they are, so a load that steadily draws less than its
// command is counted at what it draws. A start, a rise, the headroom under an
// import cap and a reduction for a cap take the lowest (as surplus, a
// sample's W), and the end of a floor-hold spell the lower of the two ends;
// a cut, the start of a floor-hold spell and the import the load causes
// during one take the highest. So a
// start, a rise or a spell's end never rests on surplus larger than it was,
// a cut never goes below the export margin, a floor hold never begins on
// surplus counted smaller than it can have been, and ends no later than its
// bound. While a site measurement still waits for the load's next
// reading (see Awaiting) the ends can cross, the lowest being the uncapped
// reading and the highest the capped one, so no reader may take their width
// or midpoint; each end is read alone.
type Range struct {
	LowW, HighW float64
}

// Commands is what the load's own commands say about its draw at a site
// measurement, as its controller's record of them gives it: whether the site
// measurement was taken mid-change, and HighW, the highest command in force
// over the declared response time before it. Where no fresh measurement of
// the load's draw follows the site measurement, or it was taken mid-change,
// the load may still be drawing any command it has not yet finished
// following, so the range's high end is no less than HighW there. Elsewhere,
// with the load measured either side outside any change, HighW bounds
// nothing: the measurements are taken as they are. A command never bounds
// the low end. A command that stopped being in force more than the response
// time before the site measurement does not count towards HighW.
//
// Later is the record's commands given at or after the site measurement,
// oldest first, and ToleranceW how far below its command a load may draw and
// still count as following it. A load draws at most its command, so a
// reduction made after the site measurement (a later command below HighW)
// can only have pulled down a load that was above the reduced command: a
// measurement of the load's draw taken after such a reduction counts as
// following the site measurement only where it is below the reduced command
// by more than ToleranceW (see FollowedBy). A raise after the site
// measurement needs no such guard: a measurement after it can only count
// the load higher, the safe side for a cut.
//
// Settled, where it is set, is the latest end of a change's response time
// that had passed when the site measurement was taken: the change given
// before it need not be the last, as a second cut can still be taking
// effect. CapW is then the highest command in force raised by the
// load's usual excess over its command, as much as it drew above its command
// at its latest measurement outside any change. By Settled the load has had
// its response time to follow the change, so a measurement of its draw taken
// no later than Settled (while the change took effect, or before it was
// made) counts at the high end at no more than CapW: a reading of the draw
// it had before a cut never hides import from a cut, while a load that
// steadily draws above its command is still counted at that excess. Settled
// is zero where the excess is not known (the load has not been measured
// outside any change since it was last started or its link was lost) or the
// site measurement was taken within the response time of every change
// before it: measurements then count as they are. The cap bounds only the high end.
//
// OthersMidChange marks the site measurement as taken while another
// controlled load's change was in progress (REQ-NO-OVERSTATED-SURPLUS-001.C2).
// It marks the sample only: it never enters this load's own range of draw
// ([drawn]), so this load's cuts are unchanged.
type Commands struct {
	MidChange       bool
	OthersMidChange bool
	HighW           float64
	Later           []Command
	ToleranceW      float64
	Settled         time.Time
	CapW            float64
}

// highOf is a measurement drawW of the load's draw taken at the given time,
// just before the site measurement, as the high end of the range counts it:
// at no more than CapW where it was taken no later than Settled, and as it
// is otherwise.
func (c Commands) highOf(taken time.Time, drawW float64) float64 {
	if c.Settled.IsZero() || taken.After(c.Settled) {
		return drawW
	}
	return math.Min(drawW, c.CapW)
}

// Band places a draw of w against a tolerance of tolW around target: -1
// below the band, 0 within it, edges included, so at the target, and +1
// above it. A draw that is no number is below every band. It is the one test
// of the tolerance boundary: every rule that asks whether a load follows,
// falls short of or exceeds its command, or draws at all, reads it
// (REQ-CHANGE-CONFIRMATION-001.C1, OBL-SAFETY-001.C2).
func Band(w, target, tolW float64) int {
	switch {
	case !(w >= target-tolW):
		return -1
	case w > target+tolW:
		return 1
	}
	return 0
}

// Command is one command in the load's command record: W, given at At.
type Command struct {
	At time.Time
	W  float64
}

// FollowedBy reports whether a measurement drawW of the load's draw, taken at
// the given time at or after the site measurement, narrows the high end of
// its range as a measurement after it: true unless a reduction made after
// the site measurement, at or before that time, leaves the measurement no
// more than ToleranceW below the reduced command. Where it is false, the
// high end keeps the commands, as if no measurement followed.
func (c Commands) FollowedBy(taken time.Time, drawW float64) bool {
	for _, e := range c.Later {
		if e.At.After(taken) {
			break
		}
		if e.W < c.HighW && Band(drawW, e.W, c.ToleranceW) >= 0 {
			return false
		}
	}
	return true
}

// Awaiting is a fresh site measurement, with a fresh measurement of the
// load's draw just before it, whose load draw has not yet been measured after
// it, so it is no evidence yet. While it waits the ends of its range can
// cross (the low end the uncapped reading, the high end the capped one), so
// no reader takes their width or midpoint. Once paired it shows the grid reading net of
// the load's draw counted at the lower of its measurements either side. Its
// Sample is the most it can show: the load's draw counted at its measurement
// just before, the low end of its range while it waits. That is the bound it
// puts on a start or rise while it waits: counting the load lower would
// refuse every start or rise near the threshold whenever the load's meter
// reports just before the site's
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). Its range's
// high end is the greater of that measurement, capped where it was taken
// before a change's response time passed (Commands.Settled), and the
// commands, which stand in for the measurement missing after it. Its
// Mean is taken over the samples and the awaiting measurements before it.
// Commands is what the load's commands said about it when it was first seen,
// which a later change cannot alter: a command given after a site
// measurement was not in force when it was taken. Only whether it is
// mid-change and the commands given after it are read again when it is
// paired, so a cut made on it never lifts its cap. BeforeAt is when the
// measurement just before it, BeforeW, was taken.
//
// Where the site declares a battery, a site measurement also waits for the
// battery's next measurement after it, so its battery power is counted from
// its measurements either side (Sample.BatteryW): Drawn is set once the
// load's draw is paired (or found unmeasured) and its Sample.Draw final, and
// BatteryPaired once the battery's is. Until then BatteryW is the battery's
// measurement just before it (BatteryBeforeW, where BatteryBefore is set),
// the most surplus it can show. It becomes a sample once both are paired.
type Awaiting struct {
	Sample
	BeforeW  float64
	BeforeAt time.Time
	Commands Commands

	Drawn, BatteryPaired bool
	BatteryBefore        bool
	BatteryBeforeW       float64
}

// Window is the bounded window of surplus samples since the site's
// measurement was last stale, oldest first, with the site measurements that
// await the load's next measurement after them. It holds the load's draw for
// every fresh site measurement, whatever the run: estimating what the load
// drew at a site measurement never depends on the run. Which of its samples
// count as evidence for a start or rise is the run's, and EvidenceSince marks
// it ([Window.Evidence]). The zero value is empty.
type Window struct {
	// Samples are the site measurements paired with the load's draw; those
	// of the current run are the evidence a start or rise rests on.
	Samples []Sample
	// Awaiting are the site measurements newer than every sample, oldest
	// first, that wait for a measurement of the load's own draw taken after
	// them before they become samples.
	Awaiting []Awaiting
	// Draw is the newest fresh measurement of the load's draw seen at an
	// earlier tick, the draw just before a site measurement that arrives
	// after it; zero once a tick sees the draw stale. Battery is the same for
	// a declared battery's power.
	Draw, Battery Reading
	// EvidenceSince is the receive time of the oldest site measurement that
	// counts as evidence for a start or rise: the current run's start, or,
	// with no run in progress, a time later than every site measurement the
	// window holds, so none does. Entries received before it are kept for
	// estimation only. Zero: every entry counts.
	EvidenceSince time.Time
	// Offer is the offer a declared battery's entries are counted under, and
	// OfferSince the tick at which it last changed how they count; no entry
	// received before OfferSince counts as evidence (see [NextWindow]).
	Offer      Offer
	OfferSince time.Time
}

// Evidence is the window as evidence for a start or rise, for the swing of a
// cycling house load, and for the floor hold's start and end: its samples and
// awaiting site measurements of the current unbroken run of fresh site
// measurements only, so surplus seen
// before stale data or a gap the run does not survive never counts after it.
// Every rule that estimates the load's draw at a site measurement reads the
// whole window instead ([Window.At]).
func (w Window) Evidence() Window {
	if w.EvidenceSince.IsZero() {
		return w
	}
	e := Window{Draw: w.Draw, Battery: w.Battery, EvidenceSince: w.EvidenceSince}
	for _, x := range w.Samples {
		if !x.At.Before(w.EvidenceSince) {
			e.Samples = append(e.Samples, x)
		}
	}
	for _, a := range w.Awaiting {
		if !a.At.Before(w.EvidenceSince) {
			e.Awaiting = append(e.Awaiting, a)
		}
	}
	return e
}

// Covers reports whether the window's evidence covers the span from the
// given time to its newest sample with trusted samples, and the swing of
// surplus over them: the newest unbroken stretch of samples, none
// mid-change and none further from the one after it than a run survives
// (see gapBreaks), reaches back to a sample received at or before from. The
// swing is the difference between the highest and the lowest surplus of the
// stretch, back to that sample. ok is false where the stretch does not reach
// back that far: there is then no evidence of the swing over the span.
func (w Window) Covers(cfg Config, from time.Time) (swingW float64, ok bool) {
	e := w.Evidence()
	lo, hi := math.Inf(1), math.Inf(-1)
	var later time.Time
	for i := len(e.Samples) - 1; i >= 0; i-- {
		x := e.Samples[i]
		if x.MidChange || !later.IsZero() && cfg.gapBreaks(later.Sub(x.At)) {
			return 0, false
		}
		lo, hi, later = math.Min(lo, x.W), math.Max(hi, x.W), x.At
		if !x.At.After(from) {
			return hi - lo, true
		}
	}
	return 0, false
}

// Latest is the newest sample; ok is false when the window is empty.
func (w Window) Latest() (s Sample, ok bool) {
	if len(w.Samples) == 0 {
		return Sample{}, false
	}
	return w.Samples[len(w.Samples)-1], true
}

// Ceiling is the surplus that the site measurements newer than every sample
// allow a start or rise: the lowest W of the awaiting measurements, each
// counted at the most it can show once paired. A waiting measurement can
// only lower a start or rise, never justify one. ok is false when none
// awaits.
func (w Window) Ceiling() (ceilW float64, ok bool) {
	return w.lowestAwaiting(func(x Sample) float64 { return x.W })
}

// GridCeiling is [Window.Ceiling] over the surplus the grid reading alone
// shows ([Sample.GridSurplusW]): what the headroom under an import cap reads
// of the awaiting site measurements
// (DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT). ok is false when none awaits.
func (w Window) GridCeiling() (ceilW float64, ok bool) {
	return w.lowestAwaiting(Sample.GridSurplusW)
}

// lowestAwaiting is the lowest of the awaiting site measurements' surplus as
// of reads it, each counted at the most it can show once paired: the one
// pairing rule both ceilings read. ok is false when none awaits.
func (w Window) lowestAwaiting(of func(Sample) float64) (lowW float64, ok bool) {
	for i, a := range w.Awaiting {
		if x := of(a.Sample); i == 0 || x < lowW {
			lowW = x
		}
	}
	return lowW, len(w.Awaiting) > 0
}

// At is the entry for the site measurement received at the given time: its
// sample, or, while it awaits the load's next measurement, its awaiting
// entry's sample, which carries no measurement after it. It finds the entry
// for every fresh site measurement, whether or not it counts as evidence. ok
// is false when the window holds no such site measurement.
func (w Window) At(at time.Time) (s Sample, ok bool) {
	for i := len(w.Awaiting) - 1; i >= 0; i-- {
		if w.Awaiting[i].At.Equal(at) {
			return w.Awaiting[i].Sample, true
		}
	}
	for i := len(w.Samples) - 1; i >= 0; i-- {
		if w.Samples[i].At.Equal(at) {
			return w.Samples[i], true
		}
	}
	return Sample{}, false
}

// Provisional is the window with every awaiting site measurement counted as
// a sample at the most it can show once paired. It is never
// evidence: it tells what the load's next measurement could at most make of
// the window.
func (w Window) Provisional() Window {
	p := Window{Samples: append([]Sample(nil), w.Samples...), Draw: w.Draw, Battery: w.Battery, EvidenceSince: w.EvidenceSince}
	for _, a := range w.Awaiting {
		p.Samples = append(p.Samples, a.Sample)
	}
	return p
}

// NextWindow advances the window by one tick, after the run has been
// advanced to run, given the load's latest draw measurement and its bounds.
// commands tells what the load's own commands say about its draw at a site
// measurement received at a given time (see Commands). The window is empty
// while the site's measurement is stale, so nothing seen before stale data
// is held after it. Otherwise it holds an entry for every fresh site
// measurement, whatever the run: a gap that ends the run ends only what
// counts as evidence (EvidenceSince, see [Window.Evidence]), never the
// load's draw estimated at a site measurement, which the cut and the floor
// hold read.
//
// It is the one place a site measurement is combined with a measurement of
// the load's draw (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY),
// and the one place the load's draw at a site measurement is worked out: each
// sample holds it once, as a range (Sample.Draw). The low end is the lowest
// the load's measurements allow, so a load that starts or stops drawing on its
// own, or whose meter is silent, never makes surplus look larger than it was:
//
//   - With a fresh measurement of the load's draw just before the site
//     measurement, the site measurement becomes a sample once the load's draw
//     has been measured after it (or at the same instant), counting the draw
//     at the lower of the two. Until then it awaits that measurement, counted
//     at its measurement just before (see Awaiting); the wait ends at the
//     load's next measurement, which pairs every awaiting site measurement
//     received at or before it.
//   - With no fresh measurement of the draw before it (none, none newer than
//     the draw's freshness bound, or the draw not freshly measured when the
//     site measurement is first seen), it is a sample at once, counting the
//     load's draw at the lowest it can plausibly be: the lower bound of its
//     plausible range, or zero if that bound is not below zero. A meter that
//     reads slightly negative (a standby load, a calibration offset) can be
//     paired as low as that bound, so an unmeasured draw never counts higher.
//   - A site measurement still awaiting when the draw goes stale has no
//     measurement after it to pair with, so it becomes a sample counting the
//     draw at that lowest too.
//
// The high end is the highest the load can have drawn: the greater of its
// measurements just before and after the site measurement, as far as each
// exists, except that one just before it taken no later than the end of the
// response time of a change of the load's counts, for a site measurement
// taken after that end, at no more than the commands then in force plus the
// load's usual excess over its command (see Commands.Settled): by then the
// load has had its response time to follow the change, so a reading of its
// draw from before a cut never holds the cut back by a site measurement,
// while one that steadily draws above its command is still counted at that
// excess. Where no fresh measurement follows the site measurement, or it was
// taken mid-change, also every command in force over the declared response
// time before it (see Commands), the commands standing in for a measurement
// missing after it or for a command the load may not have finished
// following. A load measured either side outside any change is taken as
// measured, so one that steadily draws less than its command is counted at
// what it draws. A measurement after the site measurement that follows a
// reduction made after it, and is not below the reduced command by more
// than the tolerance, may show only that reduction, so the commands still
// raise the high end, as if no measurement followed (see
// Commands.FollowedBy): a cut's own reduction never narrows the count it
// was made on. So a cut on a site measurement taken while the load's draw
// moved never goes below the export margin, a cut on a load steadily under
// its command is not held short by the command, and a floor hold never
// counts less import than the load can have caused.
//
// So an unmeasured draw never ends a stretch: it only understates surplus
// over it. A gap between consecutive site measurements, or since the latest
// one, that ends the run leaves every sample and awaiting measurement before
// it out of the evidence; only a span with no site measurement at all is
// bridged, within that bound. A sample's recent mean covers the samples of
// the run it was paired in only.
//
// It is also the one place a site measurement is combined with a declared
// battery's: each counts the battery's power at the higher of its
// measurements just before and after it (Sample.BatteryW), so a start or
// rise counts its charging at the lowest and a cut its discharge at the
// highest they allow, and waits as an awaiting measurement until the
// battery's next measurement arrives, counted meanwhile at the one before. The
// battery is then counted by the one rule, [Config.count], as the tick's offer
// says; while it is declared every sample is counted again on each tick, so
// none rests on charging the offer no longer makes. Where the offer changes
// how the battery counts (charging becomes offered or stops being offered,
// as the threshold is crossed or the state of charge becomes known or
// unknown, or the entitlement changes the count of an entry held), only site
// measurements received from that tick on count as evidence: a start or rise
// never rests on a measurement taken under a different offer, so it waits
// the configured sustain time from the change. A stale battery
// measurement makes the site's measurements stale ([Config.Fresh]), so the
// window is empty.
//
// A sample is mid-change when its site measurement was mid-change when first
// seen or is when paired: a later change can leave its site measurement
// before that change.
//
// Samples older than keep before the newest sample are dropped, except the
// newest of them, so a duration of keep is always represented however long
// the newest sample waited to be paired.
// The result never shares storage with prev.
func NextWindow(cfg Config, prev Window, run Run, in Inputs, draw Reading, drawB Bounds, commands func(time.Time) Commands, keep time.Duration, now time.Time) Window {
	if !cfg.Fresh(in, now) {
		return Window{}
	}
	drawFresh := drawB.Fresh(draw, now)
	ss := append([]Sample(nil), prev.Samples...)
	aw := append([]Awaiting(nil), prev.Awaiting...)
	since := runSince(run)
	offerSince := prev.OfferSince
	if cfg.BatteryDeclared {
		// The offer can change between ticks (the threshold, the state of
		// charge, the guaranteed draw). Where it changes how any entry held
		// counts, evidence restarts at this tick, so no start or rise rests
		// on a measurement taken under a different offer.
		if cfg.offerChanged(ss, aw, prev.Offer, in.Offer) {
			offerSince = now
		}
		if offerSince.After(since) {
			since = offerSince
		}
		// Every sample counts the battery as it is offered now: none rests
		// on charging no longer offered.
		for i := range ss {
			ss[i] = cfg.withMean(ss[:i], cfg.count(ss[i], in.Offer), since)
		}
	}
	at := in.Grid.Received
	unmeasuredW := unmeasured(drawB)
	pairDraw(aw, draw, drawFresh, unmeasuredW, commands)
	bat := in.Battery
	cfg.pairBattery(aw, bat)
	if firstSeen(run, at, ss, aw) {
		e := newAwaiting(at, in.Grid.Value, prev.Draw, draw, drawFresh, drawB, unmeasuredW, commands(at))
		e.BatteryPaired = !cfg.BatteryDeclared
		if cfg.BatteryDeclared {
			cfg.batteryAround(&e, prev.Battery, bat)
		}
		aw = append(aw, e)
	}
	ss, aw = cfg.settle(ss, aw, in.Offer, since)
	if !drawFresh {
		draw = Reading{}
	}
	w := trim(ss, aw, draw, keep)
	if cfg.BatteryDeclared {
		w.Battery = bat
	}
	w.EvidenceSince = since
	if cfg.BatteryDeclared {
		w.Offer, w.OfferSince = in.Offer, offerSince
	}
	return w
}

// runSince is the oldest site measurement that counts as evidence, the run's
// start; with no run, none does.
func runSince(run Run) time.Time {
	if run.Active() {
		return run.Start
	}
	return run.Last.Add(time.Nanosecond)
}

// offerChanged tells whether the offer changing from was to now changes how
// any entry held counts: the one rule by which evidence restarts on an offer
// change.
func (c Config) offerChanged(ss []Sample, aw []Awaiting, was, now Offer) bool {
	changed := len(ss)+len(aw) > 0 && was.Charging != now.Charging
	for _, x := range ss {
		changed = changed || c.count(x, was).CountW != c.count(x, now).CountW
	}
	for _, a := range aw {
		changed = changed || c.count(a.Sample, was).CountW != c.count(a.Sample, now).CountW
	}
	return changed
}

// firstSeen tells whether the site measurement received at at is one of the
// run seen for the first time.
func firstSeen(run Run, at time.Time, ss []Sample, aw []Awaiting) bool {
	first := run.Active() && !at.Before(run.Start)
	if n := len(aw); n > 0 {
		first = first && at.After(aw[n-1].At)
	} else if n := len(ss); n > 0 {
		first = first && at.After(ss[n-1].At)
	}
	return first
}

// unmeasured is the load's draw counted where no measurement bounds it: the
// lower bound of its plausible range, or zero if that bound is not below zero.
func unmeasured(drawB Bounds) float64 {
	if drawB.Min < 0 {
		return drawB.Min
	}
	return 0
}

// drawn is the range of the load's draw at a site measurement, counted at
// lowW at the low end and at the greatest of measured, the measurements of
// its draw either side (the one before as Commands.highOf counts it), at the
// high end. followed tells whether measured holds one taken at or after the
// site measurement that follows it (see Commands.FollowedBy); where none
// does, or the site measurement was taken mid-change, the commands raise the
// high end too.
func drawn(c Commands, lowW float64, followed bool, measured ...float64) Range {
	r := Range{LowW: lowW}
	if !followed || c.MidChange {
		r.HighW = c.HighW
	}
	for _, m := range measured {
		r.HighW = math.Max(r.HighW, m)
	}
	return r
}

// pairDraw pairs the awaiting site measurements with the load's draw: its
// measurement at or after an awaiting site measurement pairs it at the lower
// of before and after; with the draw stale, none will, so each counts the
// draw at its lowest.
func pairDraw(aw []Awaiting, draw Reading, drawFresh bool, unmeasuredW float64, commands func(time.Time) Commands) {
	for k := range aw {
		a := &aw[k]
		if a.Drawn {
			continue
		}
		c, cur := a.Commands, commands(a.At)
		// The load's own mid-change is read from its own commands, never from
		// the sample's flag, which also carries another load's.
		others := a.Commands.OthersMidChange || cur.OthersMidChange
		c.MidChange, c.Later = a.Commands.MidChange || cur.MidChange, cur.Later
		beforeHighW := c.highOf(a.BeforeAt, a.BeforeW)
		if !drawFresh {
			a.Draw = drawn(c, unmeasuredW, false, beforeHighW)
		} else if !draw.Received.Before(a.At) {
			a.Draw = drawn(c, math.Min(a.BeforeW, draw.Value), c.FollowedBy(draw.Received, draw.Value), beforeHighW, draw.Value)
		} else {
			break
		}
		a.MidChange, a.Drawn = c.MidChange || others, true
	}
}

// pairBattery pairs the awaiting site measurements with a declared battery's
// measurement at or after each. The battery is fresh here: a stale one
// empties the window.
func (c Config) pairBattery(aw []Awaiting, bat Reading) {
	for k := range aw {
		a := &aw[k]
		if a.BatteryPaired || !c.BatteryDeclared {
			a.BatteryPaired = true
			continue
		}
		if bat.Received.Before(a.At) {
			break
		}
		a.pairBatteryWith(bat.Value)
	}
}

// pairBatteryWith pairs a with the battery's measurement after it, counting
// the battery's power at the higher of its measurements just before and after
// the site measurement: the one battery pairing rule.
func (a *Awaiting) pairBatteryWith(afterW float64) {
	a.BatteryW, a.BatteryPaired = afterW, true
	if a.BatteryBefore {
		a.BatteryW = math.Max(a.BatteryBeforeW, afterW)
	}
}

// newAwaiting is the entry for a site measurement of gridW received at at,
// seen for the first time, with the load's draw paired as far as this tick's
// measurement draw (and prevDraw, the one an earlier tick saw) allow; c is
// what the load's commands say about its draw then.
func newAwaiting(at time.Time, gridW float64, prevDraw, draw Reading, drawFresh bool, drawB Bounds, unmeasuredW float64, c Commands) Awaiting {
	e := Awaiting{Sample: Sample{At: at, GridW: gridW, MidChange: c.MidChange || c.OthersMidChange}}
	// The load's draw just before the site measurement: this tick's
	// reading when it is no newer, else the one an earlier tick saw.
	before := draw
	if draw.Received.After(at) {
		before = prevDraw
	}
	// after: the load's draw measured at or after the site measurement,
	// where this tick has one.
	after := drawFresh && !draw.Received.Before(at)
	switch {
	case !drawFresh || before.Received.IsZero() || before.Received.After(at) || at.Sub(before.Received) >= drawB.MaxAge:
		if after {
			e.Draw = drawn(c, unmeasuredW, c.FollowedBy(draw.Received, draw.Value), draw.Value)
		} else {
			e.Draw = drawn(c, unmeasuredW, false)
		}
		e.Drawn = true
	case after:
		e.Draw = drawn(c, math.Min(before.Value, draw.Value), c.FollowedBy(draw.Received, draw.Value),
			c.highOf(before.Received, before.Value), draw.Value)
		e.Drawn = true
	default:
		e.Draw = Range{LowW: before.Value, HighW: math.Max(c.highOf(before.Received, before.Value), c.HighW)}
		e.BeforeW, e.BeforeAt, e.Commands = before.Value, before.Received, c
	}
	return e
}

// batteryAround records on e, a site measurement seen for the first time, a
// declared battery's measurement just before it, as for the load's draw (this
// tick's bat when no newer, else prevBat, the one an earlier tick saw), and
// pairs it with bat where bat is at or after it.
func (c Config) batteryAround(e *Awaiting, prevBat, bat Reading) {
	bb := bat
	if bat.Received.After(e.At) {
		bb = prevBat
	}
	if !bb.Received.IsZero() && !bb.Received.After(e.At) && e.At.Sub(bb.Received) < c.Battery.MaxAge {
		e.BatteryBefore, e.BatteryBeforeW, e.BatteryW = true, bb.Value, bb.Value
	}
	if !bat.Received.Before(e.At) {
		e.pairBatteryWith(bat.Value)
	}
}

// settle makes a sample of each site measurement, oldest first, once every
// measurement it waits for is paired, and counts each awaiting one under the
// offer with its mean taken over the samples and the awaiting measurements
// before it.
func (c Config) settle(ss []Sample, aw []Awaiting, offer Offer, since time.Time) ([]Sample, []Awaiting) {
	k := 0
	for ; k < len(aw) && aw[k].Drawn && aw[k].BatteryPaired; k++ {
		ss = append(ss, c.withMean(ss, c.count(aw[k].Sample, offer), since))
	}
	aw = append([]Awaiting(nil), aw[k:]...)
	prior := append([]Sample(nil), ss...)
	for i := range aw {
		aw[i].Sample = c.withMean(prior, c.count(aw[i].Sample, offer), since)
		prior = append(prior, aw[i].Sample)
	}
	return ss, aw
}

// withMean returns s with its recent mean over the samples before it,
// received no earlier than since: those of its own run.
func (c Config) withMean(before []Sample, s Sample, since time.Time) Sample {
	s.Mean = s.W
	if s.MidChange {
		return s
	}
	sum, k := s.W, 1
	for j := len(before) - 1; j >= 0 && !before[j].MidChange && !before[j].At.Before(s.At.Add(-c.Smooth)) &&
		!before[j].At.Before(since); j-- {
		sum += before[j].W
		k++
	}
	s.Mean = sum / float64(k)
	return s
}

// trim builds the window, dropping samples older than keep before the newest
// sample except the newest of them.
func trim(ss []Sample, aw []Awaiting, draw Reading, keep time.Duration) Window {
	w := Window{Draw: draw}
	if n := len(ss); n > 0 {
		i := 0
		for i < n-1 && !ss[i+1].At.After(ss[n-1].At.Add(-keep)) {
			i++
		}
		w.Samples = append([]Sample(nil), ss[i:]...)
	}
	if len(aw) > 0 {
		w.Awaiting = append([]Awaiting(nil), aw...)
	}
	return w
}

// SustainedFor is how long surplus has been sustained as ok judges it: the
// span from the oldest to the newest sample of the newest unbroken stretch
// of trusted samples that ok accepts. It measures to the newest trusted
// sample, not to the current time: evidence covers only the span it was
// measured over, so time passing with no new measurement adds none.
//
// A mid-change sample ends the stretch, whatever its value: its surplus is
// the grid reading net of the load's old measured draw, wrong in either
// direction while the load moves to its new command, so the surplus over it
// is unknown and evidence restarts at the first trusted sample after it. So
// a dip seen only mid-change is never bridged by samples from before it. A
// sample taken while the load's draw was unmeasured counts the draw at its
// lowest plausible value, so it neither ends the stretch nor overstates
// surplus over it; a site measurement still awaiting the load's next
// measurement is not a sample, so it neither ends nor extends the stretch. Only a span with no site
// measurement is bridged, as a run survives it (see gapBreaks): a gap between
// consecutive samples that would end a run ends the stretch.
//
// It is zero when the newest sample is mid-change or fails ok, when there is
// none, or when the stretch holds one sample. It reads the window's evidence
// alone ([Window.Evidence]), one unbroken run of fresh measurements, so the
// stretch never reaches across stale data or a gap either.
//
// The mid-change flag is the controlled load's; once several loads are
// controlled, a sample is mid-change while a commanded change of any of
// them is in progress (REQ-NO-OVERSTATED-SURPLUS-001.C2).
func (w Window) SustainedFor(cfg Config, ok func(Sample) bool) time.Duration {
	var newest, oldest time.Time
	w = w.Evidence()
	for i := len(w.Samples) - 1; i >= 0; i-- {
		s := w.Samples[i]
		if s.MidChange || !ok(s) || !oldest.IsZero() && cfg.gapBreaks(oldest.Sub(s.At)) {
			break
		}
		if newest.IsZero() {
			newest = s.At
		}
		oldest = s.At
	}
	if oldest.IsZero() {
		return 0
	}
	return newest.Sub(oldest)
}

// LoadCausedImport is the grid import the controlled load caused over a span
// in which the grid reading was gridW and the load drew drawW, split into its
// intended and unintended parts, in watt-hours (DEF-LOAD-CAUSED-IMPORT). The
// load caused the import it would not have occurred had it drawn nothing: the
// import, up to its draw. The part its guaranteed draw needed beyond the
// surplus is intended: guaranteed draw takes surplus first
// (DEC-GUARANTEED-DRAW-TAKES-SURPLUS-FIRST), so only what surplus did not
// cover of the guaranteed draw it drew is intended. The rest is unintended.
// Non-numeric values and a non-positive span cause no import.
func LoadCausedImport(gridW, drawW, guaranteedW float64, span time.Duration) (intendedWh, unintendedWh float64) {
	if !(span > 0) || !finite(gridW) || !finite(drawW) || !finite(guaranteedW) {
		return 0, 0
	}
	caused := math.Min(math.Max(drawW, 0), math.Max(gridW, 0))
	surplus := math.Max(drawW-gridW, 0)
	uncovered := math.Max(math.Min(math.Max(guaranteedW, 0), math.Max(drawW, 0))-surplus, 0)
	intended := math.Min(caused, uncovered)
	h := span.Hours()
	return intended * h, (caused - intended) * h
}

func finite(x float64) bool { return !math.IsNaN(x) && !math.IsInf(x, 0) }

// LoadDraw is one controlled load's own draw reading with the bounds it is
// judged by.
type LoadDraw struct {
	Reading Reading
	Bounds  Bounds
}

// Surplus is the site's surplus at now (DEF-SURPLUS): the solar generation
// left after the house load, with the power a declared battery is charging
// from counted in and its discharge taken off, as the grid reading and the
// controlled loads' own draw show it: the loads' draw less the grid reading,
// less the battery's discharge or plus its charging. Only a load whose draw is
// fresh counts, so a load that has gone quiet never makes surplus look larger
// than it was (REQ-NO-OVERSTATED-SURPLUS-001.C1). ok is false, and there is no
// figure, while the site's required measurements are stale
// ([Config.Fresh]): the grid reading, or a declared battery's power.
func (c Config) Surplus(in Inputs, loads []LoadDraw, now time.Time) (w float64, ok bool) {
	if !c.Fresh(in, now) {
		return 0, false
	}
	for _, l := range loads {
		if l.Bounds.Fresh(l.Reading, now) {
			w += l.Reading.Value
		}
	}
	w -= in.Grid.Value
	if c.BatteryDeclared {
		w -= in.Battery.Value
	}
	return w, true
}

// PairedDraw is one load's part of [Config.PairedSurplus]: the window it held
// before this tick, its latest measurement of its own draw and the bounds that
// judge it.
type PairedDraw struct {
	Window  Window
	Reading Reading
	Bounds  Bounds
}

// drawAt is the load's draw at the site measurement received at at, counted
// as [NextWindow] counts it for that site measurement: at the lower of its
// measurements just before and just after, or at the lowest it can plausibly
// be where it has no fresh measurement before it. paired is false while the
// site measurement still waits for the load's next measurement, which a start
// or raise waits for (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
func (d PairedDraw) drawAt(at, now time.Time) (lowW float64, paired bool) {
	fresh := d.Bounds.Fresh(d.Reading, now)
	lowest := unmeasured(d.Bounds)
	for _, a := range d.Window.Awaiting {
		if !a.At.Equal(at) {
			continue
		}
		switch {
		case a.Drawn:
			return a.Draw.LowW, true
		case !fresh:
			return lowest, true
		case !d.Reading.Received.Before(at):
			return math.Min(a.BeforeW, d.Reading.Value), true
		default:
			return a.BeforeW, false
		}
	}
	if x, ok := d.Window.At(at); ok {
		return x.Draw.LowW, true
	}
	// First seen on this tick: the load's draw just before it is this tick's
	// reading when no newer, else the one the last tick saw.
	before := d.Reading
	if d.Reading.Received.After(at) {
		before = d.Window.Draw
	}
	after := fresh && !d.Reading.Received.Before(at)
	switch {
	case !fresh || before.Received.IsZero() || before.Received.After(at) || at.Sub(before.Received) >= d.Bounds.MaxAge:
		return lowest, true
	case after:
		return math.Min(before.Value, d.Reading.Value), true
	default:
		return before.Value, false
	}
}

// PairedSurplus is the surplus the loads share, as [Config.Surplus] works it
// out but with each load's draw counted as it was when the newest site
// measurement was taken, not as it is now: at the lower of its measurements
// just before and just after that site measurement, so a load that has only
// just started drawing never makes surplus look larger than the site
// measurement shows (REQ-NO-OVERSTATED-SURPLUS-001.C4,
// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). paired is
// false while any load's draw has not been measured at or after that site
// measurement, and ok is false, with no figure, while the site's required
// measurements are stale.
func (c Config) PairedSurplus(in Inputs, loads []PairedDraw, now time.Time) (w float64, paired, ok bool) {
	if !c.Fresh(in, now) {
		return 0, false, false
	}
	paired = true
	for _, l := range loads {
		low, p := l.drawAt(in.Grid.Received, now)
		w += low
		paired = paired && p
	}
	w -= in.Grid.Value
	if c.BatteryDeclared {
		w -= in.Battery.Value
	}
	return w, paired, true
}
