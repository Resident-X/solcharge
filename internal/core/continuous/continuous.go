// Package continuous is the controller for one continuous controlled load:
// the layer above the site layer and below the decision step. It holds the
// load's upward path: when the load may start, how far and on what evidence
// it may rise, when its last change counts as confirmed, and how far above
// its draw a load that takes less than it is offered may be offered. It holds
// its downward and limiting paths too: the cut on real import, the hold
// through a cycling house load, the headroom under the import caps and the
// reductions when import stays above one, and the bounded hold at the floor.
//
// It is pure: configuration, the injected inputs, its previous state and the
// current time go in; the command and the limit that set it come out. It
// reads no clock and performs no input or output. [Command], the start and
// rise, is called only on fresh measurements; what to do while they are
// stale is the decision step's. The cut, the cap reductions and the floor
// hold are told which measurements are fresh and act on those alone.
package continuous

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
)

// Config is the controller's part of the installation configuration, in
// watts. Every time, margin and tolerance is configuration.
type Config struct {
	// Site is the site layer's configuration, whose gap rule bounds how long
	// a stretch of sustained surplus survives missing site measurements only:
	// a site measurement taken mid-change ends the stretch. The decision step
	// sets it, and
	// FloorW, from the one place each is configured.
	Site site.Config
	// FloorW and MaxW bound the load's command when it runs; StepW is the
	// resolution it is commanded in. Every level is a whole number of steps.
	FloorW, MaxW, StepW float64
	// AppliedStepW is a coarser resolution the load has been seen to apply
	// its commands at, zero for none (REQ-OBSERVED-ONLY-TIGHTENS-001.C1). It
	// only ever lowers a command: levels rounded down round at it, and a
	// level rounded up (a guaranteed draw, the excess a reduction removes)
	// rounds at StepW and is then brought down to it ([Config.Applied]).
	AppliedStepW float64
	// ResponseTime is the device type's declared response time: how long
	// after a change the load's draw may take to follow it.
	ResponseTime time.Duration
	// ExportMarginW is the surplus left unused below every level.
	ExportMarginW float64
	// HysteresisW is how far above a new level every sample a rise rests on,
	// and the recent mean a start rests on, must be.
	HysteresisW float64
	// StartTime is how long surplus must have sustained the floor before the
	// load starts.
	StartTime time.Duration
	// EvidencePerW is the time of sustained surplus a rise needs per watt of
	// rise, between EvidenceMin and EvidenceFull; surplus sustained for
	// EvidenceFull supports a rise of any size.
	EvidencePerW              time.Duration
	EvidenceMin, EvidenceFull time.Duration
	// ToleranceW is how far below or above its command a running load may
	// draw and still count as following it.
	ToleranceW float64
	// UnderdrawTime is how long the load must draw less than its command,
	// beyond the tolerance, before its offer is capped at HeadroomW above its
	// measured draw, or at its floor where that is higher.
	UnderdrawTime time.Duration
	HeadroomW     float64

	// CycleCuts is how many import-prompted cuts, each within CycleInterval
	// of the one before and within CycleTolerance of its size (a share of
	// the larger of the two), mark the house load as cycling; zero never
	// does. While it cycles, the load is held below its level before the
	// step, by the step's size, until the swing of surplus over CycleWindow
	// falls below CycleSwingShare of the step's size.
	CycleCuts       int
	CycleInterval   time.Duration
	CycleTolerance  float64
	CycleWindow     time.Duration
	CycleSwingShare float64

	// CapTime is how long measured import may stay above an import cap
	// before the first reduction, and CapInterval how long each further
	// reduction for it waits after the last.
	CapTime, CapInterval time.Duration

	// FloorHoldImportWh and FloorHoldTime bound a spell at the floor that
	// surplus with the entitled grid draw does not sustain: the load is
	// stopped once the spell's unintended import reaches FloorHoldImportWh
	// (zero: no bound on import) or the spell lasts FloorHoldTime.
	FloorHoldImportWh float64
	FloorHoldTime     time.Duration
}

// Keep is how far back the site window must reach for these rules.
func (c Config) Keep() time.Duration {
	k := max(c.StartTime, c.EvidenceFull, c.EvidenceMin, c.Site.Smooth)
	if c.CycleCuts > 0 {
		k = max(k, c.CycleWindow)
	}
	return k
}

// GuaranteedLevel is the level a guaranteed draw of g holds the load at: the
// larger of the floor and g, rounded up to a whole step, at most the
// maximum. It is the floor when g is below it, none included.
func (c Config) GuaranteedLevel(g float64) float64 {
	l := c.FloorW
	if g > l {
		l = c.stepUp(g)
	}
	return c.Applied(math.Min(l, math.Max(c.MaxW, c.FloorW)))
}

// Applied brings a running level w down to a whole number of the coarser
// resolution the load has been seen to apply (AppliedStepW), never below the
// floor; off, or any level where none is coarser than StepW, is unchanged.
func (c Config) Applied(w float64) float64 {
	if st := c.AppliedStepW; w > 0 && st > c.StepW {
		return math.Max(c.FloorW, roundStep(w, st, false))
	}
	return w
}

// Responded reports whether a measurement received at the given time was
// taken once a change made at change has had its response time: strictly more
// than the declared response time after it. A measurement taken at or before
// then can still show the draw from before the change, so it never shows the
// load's response to it (REQ-CHANGE-CONFIRMATION-001.C1). It is the one test
// of the response-time boundary every rule reads.
func (c Config) Responded(change, at time.Time) bool {
	return at.After(change.Add(c.ResponseTime))
}

// Band places a draw of w against the configured tolerance around target,
// through the one test of the tolerance boundary, [site.Band]: -1 below the
// band, 0 within it, edges included, and +1 above it. Whether the load is
// drawing reads it too ([Config.Drawing]).
func (c Config) Band(w, target float64) int { return site.Band(w, target, c.ToleranceW) }

// Drawing reports whether a draw of w shows the load drawing: strictly above
// the configured tolerance. A draw within it, the edge included, is no draw.
func (c Config) Drawing(w float64) bool { return c.Band(w, 0) > 0 }

// Limit names what set a decision of the controller. The decision step
// documents each as a binding constraint.
type Limit int

// The controller's limits.
const (
	// NotSustained: surplus has not been sustained long enough for a start,
	// or for any rise the latest measurement would support.
	NotSustained Limit = iota + 1
	// Latest: the newest measurement, less the export margin, supports no
	// higher level.
	Latest
	// Hysteresis: surplus supports a higher level only without the
	// hysteresis.
	Hysteresis
	// Maximum: the load is at its maximum.
	Maximum
	// Unconfirmed: the load's last change is not confirmed by a measurement
	// of its own draw taken after the response time and within the tolerance
	// of its command, or the newest sample was taken mid-change.
	Unconfirmed
	// Headroom: the load has drawn less than offered for long enough that its
	// offer is capped at the higher of its floor and its measured draw plus
	// the headroom.
	Headroom
	// Awaiting: a site measurement newer than the evidence waits for the
	// load's next measurement of its own draw, and holds the start or rise
	// below what it could at most give once paired: counted at the most it
	// could show, it would start or raise the load further.
	Awaiting
	// Cycling: the house load is cycling, and the hold below the level before
	// its step holds the start or rise.
	Cycling
	// ImportCap: the headroom between the latest measured import and the
	// lowest import cap in force holds the start or rise.
	ImportCap
	// limitEnd is one past the last limit: a limit is added before it, so
	// [Limits] holds it without being listed again.
	limitEnd
)

// Limits are every limit the controller can report, so a caller can check
// each has its binding (DEC-CORE-PER-KIND-CONTROLLER).
func Limits() []Limit {
	out := make([]Limit, 0, limitEnd-1)
	for l := NotSustained; l < limitEnd; l++ {
		out = append(out, l)
	}
	return out
}

// Inputs are what the controller decides on for one tick, for a load that is
// available.
type Inputs struct {
	// AllowanceW is the load's guaranteed draw (DEF-GUARANTEED-DRAW): the
	// draw its demand entitles it to whatever the surplus, which a start
	// counts beside surplus; zero for a demand served from surplus only. At
	// or above the floor, the load runs at least at it.
	AllowanceW float64
	// Draw is the load's own measured draw, and DrawFresh whether it is
	// fresh.
	Draw      site.Reading
	DrawFresh bool
	// Satisfied is whether a continuous load reports itself satisfied.
	Satisfied bool
	// Grid is the site's latest grid measurement, positive for import, and
	// GridFresh whether it is fresh.
	Grid      site.Reading
	GridFresh bool
	// SurplusStale is set while a site measurement surplus rests on other
	// than the grid's is stale: a declared battery's power
	// (REQ-BATTERY-SURPLUS-001.C3). The import caps judge the grid alone
	// (DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT), so it holds none of them
	// back; the floor hold judges and counts nothing while it is set.
	SurplusStale bool
	// CapW is the lowest import cap in force; zero for none.
	CapW float64
	// Window is the site window, this tick's measurements included. A start
	// or rise reads its evidence (site.Window.Evidence), and a floor-hold
	// spell's start and end read one span of it, the awaiting site
	// measurements included (Config.floorJudge); the cut, the cap
	// headroom and reductions and the floor hold's import tally read the
	// whole of it.
	Window site.Window
	// Shed is the other loads' part in the reading's excess, and ImportLimit
	// that the cap in force is the site's import limit.
	Shed        Share
	ImportLimit bool
}

// Commanded is one command in a load's command record: W, in force from At
// until the next command's At. At is zero for a command in force since
// before the record began.
type Commanded struct {
	At time.Time
	W  float64
}

// State is the controller's memory between ticks. The zero value is a load
// that has never been commanded.
type State struct {
	// Commands is the record of the load's commands, oldest first: the
	// command in force, whose At is when the command last changed, and each
	// earlier one the load can still have been drawing at a site measurement
	// since, back one declared response time. Empty for a load never
	// commanded. Changed keeps it; MidChange and Commanded read it, and it is
	// the one memory of the load's changes.
	Commands []Commanded
	// Judged is the receive time of the site measurement the last start or
	// rise was judged on, and Judgement the limit that held it: one is judged
	// per site measurement, so time passing adds no evidence.
	Judged    time.Time
	Judgement Limit
	// UnderSince is when the load was first seen drawing less than its
	// command, beyond the tolerance; Capped is set once that has lasted the
	// configured time.
	UnderSince time.Time
	Capped     bool

	// CutFor is the receive time of the site measurement the last
	// import-prompted cut was made for; a cut is known by that site
	// measurement, whose grid reading the site window holds with it. CutFromW is the level the cut
	// started from, CutToW the level it set, last at CutMadeAt. While the
	// command stays where the cut set it, the cut follows that site
	// measurement's count of the load as it stands: a narrower count, once
	// the load's next measurement arrives, deepens it, as the same cut.
	CutFor           time.Time
	CutFromW, CutToW float64
	// CutShed is the other loads' part as the last cut read it, which a
	// deeper cut for the same site measurement reads again.
	CutShed   Share
	CutMadeAt time.Time
	// beforeCut is the run of similar cuts as it stood before the last cut,
	// so a cut deepened for the same site measurement is counted once.
	beforeCut cutRun
	// CutAt and CutW are when the last import-prompted cut was made and its
	// size; Similar counts the cuts in its run of similar ones, PreStepW is
	// the level before the step, and Cycling is set while the house load is
	// treated as cycling.
	CutAt    time.Time
	CutW     float64
	Similar  int
	PreStepW float64
	Cycling  bool
	// SpellSince is when the spell at the floor that surplus does not
	// sustain began, zero with none, and SpellImportWh its unintended import.
	SpellSince    time.Time
	SpellImportWh float64
	// Yields is [Share.YieldW] as it stood at each site measurement still in
	// the smoothing span, so that a measurement is judged with what could
	// give way when it was taken (Config.FloorHold). It is evidence, not part
	// of a spell.
	Yields []Yield
	// LastTick is the previous tick, and LastFresh whether its site and load
	// measurements were both fresh: import accrues only between fresh ticks.
	LastTick  time.Time
	LastFresh bool
	// Cap is the timing of the reductions for the lowest import cap in force.
	Cap CapStretch
	// ExcessW is the load's usual excess over its command: how much it drew
	// above its command at its latest measurement outside any change while it
	// followed a command to run, never less than nothing. ExcessKnown is false
	// until the load has been so measured since it was last started or
	// stopped or its link was last lost; until
	// then a measurement taken before a change's response time passed is
	// counted as it is (site.Commands.Settled).
	ExcessW     float64
	ExcessKnown bool
}

// CapStretch is the timing of the reductions for one import cap: OverSince is
// the receive time of the first measurement of the current stretch above the
// cap, zero while under it, and CutAt when the last reduction for it was made.
type CapStretch struct {
	OverSince, CutAt time.Time
}

// cutRun is the run of similar import-prompted cuts: the last cut's time and
// size, the cuts in the run, the level before the step and whether the
// house load is treated as cycling.
type cutRun struct {
	At       time.Time
	W        float64
	Similar  int
	PreStepW float64
	Cycling  bool
}

// Observe updates the state with this tick's measurement of the load's draw,
// before a decision. cmdW is the command in force. fresh reports whether the
// measurement is fresh: a stale one tells nothing. holds reports whether a
// command to run of the caller's holds at the load: not one its device's
// fail-safe gave while its link was lost, nor a kept command. A fresh
// measurement taken more than the response time after the last change, under
// a command to run that holds, sets the load's usual excess over its command
// only if it shows the load following that command: drawing at least the
// command less the tolerance. That is judged from the measurement alone,
// never from a run state or a floor, so a load that has stopped, is held back
// or draws under its command never sets it, whatever run state it reports and
// wherever its command sits against its floor; the excess learned before
// stays as it was. A fresh measurement showing the load drawing no more than
// the tolerance is a stop, whether the core commanded it or the load stopped
// by itself, and forgets the excess whatever run state is reported, so a load
// that restarts by itself learns it afresh. No other measurement sets it. Leaving it not known only
// leaves the cap off ([State.Commanded]), which never takes a cut deeper. The
// excess is also forgotten in [State.Changed], on every start and every
// stop, and on a lost link ([State.LinkLost]).
func (s State) Observe(cfg Config, cmdW float64, draw site.Reading, fresh, holds bool, now time.Time) State {
	change := s.changedAt()
	after := fresh && cfg.Responded(change, draw.Received)
	switch {
	case fresh && !cfg.Drawing(draw.Value):
		s.ExcessW, s.ExcessKnown = 0, false
	case holds && cmdW > 0 && after && cfg.Band(draw.Value, cmdW) >= 0:
		s.ExcessW, s.ExcessKnown = math.Max(draw.Value-cmdW, 0), true
	}
	switch {
	case !(cmdW > 0):
		s.UnderSince, s.Capped = time.Time{}, false
	case !after: // no measurement since the change took effect: keep
	case cfg.Band(draw.Value, cmdW) >= 0:
		s.UnderSince, s.Capped = time.Time{}, false
	default:
		if s.UnderSince.IsZero() {
			s.UnderSince = now
		}
		since := s.UnderSince
		if t := change.Add(cfg.ResponseTime); t.After(since) {
			since = t
		}
		if now.Sub(since) >= cfg.UnderdrawTime {
			s.Capped = true
		}
	}
	return s
}

// SeenNotFollowing reports whether the load is measured not to follow its
// last command cmdW: a measurement taken after the response time of the last
// change shows it drawing below cmdW less the tolerance. With none since that
// change, it is what the measurements last showed: seen drawing under its
// command and not since seen following. A wait for a measurement alone is no
// evidence (DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME).
func (s State) SeenNotFollowing(cfg Config, cmdW float64, draw site.Reading) bool {
	if !draw.Received.IsZero() && cfg.Responded(s.changedAt(), draw.Received) {
		return cfg.Band(draw.Value, cmdW) < 0
	}
	return !s.UnderSince.IsZero()
}

// MidChange reports whether a site measurement received at the given time is
// taken mid-change: after the last change in the command record and no later
// than the first
// measurement of the load's draw showing its response, or the end of the
// response time if that comes first. Only a measurement taken more than the
// response time after the change can show the response (following), so the
// span always ends at the end of the response time. It is the one rule for
// the span. A load that has not responded by then is not following: what
// holds its starts and rises is following, not this span, so site
// measurements after it count as evidence, with the load's draw at the
// lowest its measurements allow, and a load that comes back, such as a car
// plugged in again, can start on them.
func (s State) MidChange(cfg Config, at time.Time) bool {
	change := s.changedAt()
	if change.IsZero() || !at.After(change) {
		return false
	}
	return !cfg.Responded(change, at)
}

// ChangedSince reports whether the command last changed at or after the given
// time: a site measurement received then predates the change, and a load's
// draw measured after it would be paired with it
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
func (s State) ChangedSince(at time.Time) bool {
	change := s.changedAt()
	return !change.IsZero() && !change.Before(at)
}

// changedAt is when the command last changed, from the command record; zero
// if it never has.
func (s State) changedAt() time.Time {
	if n := len(s.Commands); n > 0 {
		return s.Commands[n-1].At
	}
	return time.Time{}
}

// Commanded is what the command record says about the load's draw at a site
// measurement received at the given time, for the site window's pairing:
// whether it was taken mid-change, and the highest command in force over the
// declared response time before it. A command given at or after the site
// measurement was not yet in force when it was taken; one that stopped being
// in force more than the response time before it is forgotten, as the load
// can no longer have been drawing it. A load never commanded was off. The
// commands given at or after the site measurement, with the tolerance, let
// the pairing tell a measurement that shows a later reduction from one that
// shows the load's draw (site.Commands.FollowedBy).
//
// Where the response time of some change given before the site measurement
// had passed when it was taken, and the load's usual excess over its command
// is known, Settled is when the response time of the latest such change
// ended and CapW the highest command in force over the response time before
// the site measurement raised by that excess: a measurement of the load
// taken no later than Settled, before the response time of a change that had
// passed by the site measurement, counts at no more than CapW at the high
// end (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). That
// change need not be the last one given before the site measurement: with
// two cuts in quick succession, a site measurement taken once the first
// cut's response time has passed but inside the second's caps a reading
// taken during the first, which can still show the draw from before it. The
// changes are those given before the site measurement, not the newest in the
// record, so a cut made on the site measurement leaves its cap as it was
// when the measurement is read again.
func (s State) Commanded(cfg Config, at time.Time) site.Commands {
	c := site.Commands{MidChange: s.MidChange(cfg, at), ToleranceW: cfg.ToleranceW}
	var settled time.Time // the latest end of a change's response time before the site measurement
	for i, e := range s.Commands {
		if !e.At.IsZero() && !e.At.Before(at) {
			c.Later = append(c.Later, site.Command{At: e.At, W: e.W})
			continue
		}
		if !e.At.IsZero() && cfg.Responded(e.At, at) {
			settled = e.At.Add(cfg.ResponseTime)
		}
		if !s.inForce(cfg, i, at) {
			continue
		}
		c.HighW = math.Max(c.HighW, e.W)
	}
	if !settled.IsZero() && s.ExcessKnown {
		c.Settled, c.CapW = settled, c.HighW+s.ExcessW
	}
	return c
}

// Changed records a change of the command at now from fromW to toW in the
// command record. A command that stopped being in force more than the
// response time before now is dropped: no site measurement first seen from
// now on can have been taken while the load could still be drawing it, so
// the record holds only the command in force and those that stopped within
// the response time of the last change. fromW is the command to run in force
// before the change, zero where the load was not running by one; it starts
// the record of a load never commanded, and otherwise the command in force is
// the record's.
//
// It forgets the load's usual excess over its command on every start or stop
// the core commands (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY):
// a change from no command to run (fromW zero) or to off (toW zero) leaves it
// not known until the load is measured again outside any change while it
// follows a command to run ([State.Observe]). A resume, a start from a kept
// command and a return after a lost link are each a change from zero.
func (s State) Changed(cfg Config, now time.Time, fromW, toW float64) State {
	if !(fromW > 0) || !(toW > 0) {
		s.ExcessW, s.ExcessKnown = 0, false
	}
	rec := make([]Commanded, 0, len(s.Commands)+2)
	if len(s.Commands) == 0 {
		rec = append(rec, Commanded{W: fromW})
	}
	for i, e := range s.Commands {
		if s.inForce(cfg, i, now) {
			rec = append(rec, e)
		}
	}
	s.Commands = append(rec, Commanded{At: now, W: toW})
	return s
}

// inForce reports whether the record's command i can still be drawn at t:
// it is the command in force, or the one after it was given no more than the
// response time before t, so the load may not yet have followed that
// ([Config.Responded]). One that stopped being in force earlier is forgotten
// at t. It is the one rule both the pruning of the record ([State.Changed])
// and the pairing's reading of it ([State.Commanded]) apply.
func (s State) inForce(cfg Config, i int, t time.Time) bool {
	return i+1 >= len(s.Commands) || !cfg.Responded(s.Commands[i+1].At, t)
}

// Stopped ends any spell at the floor: the load has stopped.
func (s State) Stopped() State {
	s.SpellSince, s.SpellImportWh = time.Time{}, 0
	return s
}

// Yield is the power that gave way before a load at one site measurement.
type Yield struct {
	At time.Time
	W  float64
}

// yieldAt is the power recorded as giving way at the measurement taken at.
func (s State) yieldAt(at time.Time) float64 {
	for _, y := range s.Yields {
		if y.At.Equal(at) {
			return y.W
		}
	}
	return 0
}

// noteYield records w against the newest measurement of the window, replacing
// what an earlier tick recorded for it, and drops what has left the span. The
// record is a new one: the state it came from is not written to.
func (s State) noteYield(at time.Time, w float64, span time.Duration) State {
	var out []Yield
	for _, y := range s.Yields {
		if !y.At.Equal(at) && !y.At.Before(at.Add(-span)) {
			out = append(out, y)
		}
	}
	if w > 0 {
		out = append(out, Yield{at, w})
	}
	s.Yields = out
	return s
}

// LinkLost forgets the load's usual excess over its command: its link is
// lost, so it is not known again until the load is measured outside any
// change while it follows a command to run. A lost link is no change of the
// command, so [State.Changed] does not see it. The excess is forgotten here,
// in [State.Changed] and, on a reading of no draw, in [State.Observe].
func (s State) LinkLost() State {
	s.ExcessW, s.ExcessKnown = 0, false
	return s
}

// following reports whether the load's latest draw measurement confirms its
// last change, and so whether a start or rise may rest on it: it was taken
// more than the response time after the change and shows the load drawing
// within the tolerance of its command. For a running load that holds on both
// sides: a load drawing above its command beyond the tolerance, such as one
// that ignored a reduction, has not followed it either. A load commanded off
// need only not read below zero beyond the tolerance: what it draws on its
// own is counted by the site window's pairing, not here. A load never
// commanded, including any load after a restart, has no response time to
// wait out. Which site measurements a start or rise may rest on is the site
// window's pairing.
func (s State) following(cfg Config, cmdW float64, draw site.Reading) bool {
	if change := s.changedAt(); !change.IsZero() && !cfg.Responded(change, draw.Received) {
		return false
	}
	if cmdW > 0 && cfg.Band(draw.Value, cmdW) > 0 {
		return false
	}
	return cfg.Band(draw.Value, cmdW) >= 0
}

// Command decides the start or rise of an available load for one tick, from
// the command in force, cmdW, on fresh measurements. It lowers a command
// only to cap a load that draws less than it is offered: the cut on import,
// the cap reductions and the floor hold are [Config.Cut], [Config.ReduceFor]
// and [Config.FloorHold]. It takes no current time: a start or rise rests
// only on measurements, so time passing with no new one adds no evidence.
//
// A start or rise rests only on the window's evidence (site.Window.Evidence):
// samples of the current run of fresh site measurements, each paired with
// the load's own draw measured after it. The headroom under an import cap is
// an estimate of the newest site measurement and reads the whole window. A
// site measurement
// still awaiting that measurement is no evidence and can only lower a start
// or rise: either goes no higher than it shows with the load counted at its
// measurement just before (site.Window.Ceiling). Whenever that bound holds
// the start or rise below what the window would give once the awaiting
// measurements are paired, counted at the most they could show, the decision
// names the wait (Awaiting); it ends at the load's next measurement.
//
// A guaranteed draw at or above the floor is taken whatever the surplus: a
// load below its level is started or raised to it at once, once it follows
// its command, and rises above it on the evidence as any rise does.
//
// No start or rise goes above the hold through a cycling house load, nor
// raises the load by more than the headroom between the latest measured
// import and the lowest import cap in force; no start goes ahead while that
// headroom is below the floor. Whichever holds a start or rise back is
// named: the cycling hold where both hold it equally.
func Command(cfg Config, in Inputs, cmdW float64, s State) (float64, Limit, State) {
	if s.Capped && cmdW > 0 {
		return math.Min(cmdW, cfg.CapW(in.Draw.Value)), Headroom, s
	}
	if !s.following(cfg, math.Max(cmdW, 0), in.Draw) {
		return cmdW, Unconfirmed, s
	}
	ceil, ceilWhy := cfg.ceiling(in, cmdW, s)
	in.Window = in.Window.Evidence()
	if g := cfg.guaranteed(in.AllowanceW); g > cmdW {
		next, why := g, NotSustained
		if latest, ok := in.Window.Latest(); ok && !latest.MidChange {
			next, why = cfg.rise(in.Window, latest, g)
			s.Judged, s.Judgement = latest.At, why
		}
		if b := cfg.bound(next, cmdW, ceil); b < next {
			next, why = b, ceilWhy
			s.Judgement = why
		}
		return next, why, s
	}
	next, why, judged := cfg.judge(in, in.Window, cmdW, s)
	if b := cfg.bound(next, cmdW, ceil); b < next {
		next, why = b, ceilWhy
		if judged.Judged != s.Judged {
			judged.Judgement = why
		}
	}
	if why != Maximum && why != ceilWhy && len(in.Window.Awaiting) > 0 {
		if alt, _, _ := cfg.judge(in, in.Window.Provisional(), cmdW, State{}); cfg.bound(alt, cmdW, ceil) > next {
			why = Awaiting
		}
	}
	return next, why, judged
}

// guaranteed is the level a guaranteed draw of g starts or raises the load
// to on its own: its level when g is at or above the floor, else none.
func (cfg Config) guaranteed(g float64) float64 {
	if !(g >= cfg.FloorW) || !(g > 0) {
		return 0
	}
	return cfg.GuaranteedLevel(g)
}

// ceiling is the highest level a start or rise from cmdW may reach under the
// hold through a cycling house load and the headroom under the lowest import
// cap in force, and the limit that sets it: the cycling hold where both set
// the same level. It is +Inf when neither is in force. Under a cap with no
// measurement of the load's draw to pair the site's with, it is the command
// in force: no capped start or rise.
func (cfg Config) ceiling(in Inputs, cmdW float64, s State) (float64, Limit) {
	cyc, capW := math.Inf(1), math.Inf(1)
	if s.Cycling {
		cyc = math.Max(cfg.GuaranteedLevel(in.AllowanceW), cfg.step(s.PreStepW-s.CutW))
	}
	if in.CapW > 0 && in.GridFresh {
		capW = math.Max(cmdW, 0)
		if w, ok := cfg.capLevel(in, cmdW); ok {
			capW = w
		}
	}
	if capW < cyc {
		return capW, ImportCap
	}
	return cyc, Cycling
}

// capLevel is the most the load may draw under the lowest import cap in
// force, on the latest fresh site measurement: the cap plus the surplus that
// measurement shows with the load counted at the low end of the range the
// window holds for it (site.Sample.Draw, as surplus the sample's W: the
// newest sample, or a site measurement awaiting the load's next measurement,
// counted at its measurement just before). It also projects what the load
// will draw at a new command: a load drawing above its command, cmdW, is
// taken to draw above the new command by as much, so the surplus is never
// counted as more than the command against the grid reading leaves. A site
// measurement taken while the load was changing, or a load drawing below or
// above its command within the tolerance, so never makes the level higher
// than the cap allows: it errs low, under-estimating the
// headroom a start or rise may take and over-estimating the excess a
// reduction must remove
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). Its callers
// ask it only under a cap in force on a fresh site measurement. ok is false
// with no measurement of the load's draw paired or awaiting: then there is
// no level to take.
//
// The surplus it reads is the grid reading's alone (site.Sample.GridSurplusW):
// a declared battery's charging never widens the headroom, nor its discharge
// narrows it (DEC-IMPORT-CAPS-JUDGE-METERED-GRID-IMPORT).
func (cfg Config) capLevel(in Inputs, cmdW float64) (float64, bool) {
	newestW, ok := in.Window.GridCeiling()
	if latest, has := in.Window.Latest(); has {
		if x := latest.GridSurplusW(); !ok || x < newestW {
			newestW = x
		}
		ok = true
	}
	if !ok {
		return 0, false
	}
	return cfg.CapHeadroom(in.CapW, in.Grid.Value, cmdW, newestW), true
}

// CapHeadroom is the one headroom rule under an import cap: the most the load
// may draw under capW on a site reading of gridW, with surplusW the surplus
// that reading shows with the load counted at the low end of its draw. A load
// whose command in force, cmdW, is below what it draws, for example one still
// moving toward a lower command, is counted at no more than that command, so
// the headroom is never counted as more than the command against the grid
// reading leaves (REQ-RAISE-UNDER-CAP-001). It is in whole steps, rounded
// down.
func (cfg Config) CapHeadroom(capW, gridW, cmdW, surplusW float64) float64 {
	// REQ-RAISE-UNDER-CAP-001: the range's low end, and the projection of
	// an overdraw onto the new command (the command against the grid reading).
	return cfg.step(capW + math.Min(math.Max(cmdW, 0)-gridW, surplusW))
}

// bound is next held to the ceiling: a start or rise never above it, never
// below the command in force, and no start below the floor.
func (cfg Config) bound(next, cmdW, ceil float64) float64 {
	if next <= cmdW || next <= ceil {
		return next
	}
	if !(cmdW > 0) && ceil < cfg.FloorW {
		return 0
	}
	return math.Max(cmdW, ceil)
}

// Cut is the cut on real import. It is worked out on every tick, only on a
// fresh site measurement, from the newest site measurement and the count of
// the load the site window holds for it as it stands, against the command:
// worked out again with nothing new, it changes nothing. It counts the load
// at the high end of the range the window holds for that site measurement
// (site.Sample.Draw), the other way from a start or rise
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY): no less
// than its measurements just before and after it, except that one taken
// before the response time of a change given before the site measurement
// had passed counts, for a site measurement taken once it has passed, at no
// more than the commands then in force plus its usual excess over its
// command, so a reading of its draw
// from before the change never holds the cut back to a later site
// measurement; and, only where no fresh measurement follows it or it was
// taken mid-change, no less than any command in force over the response
// time before it, which stands in for a measurement missing after it, so
// the cut goes ahead while the draw is uncertain or stale. A load measured
// either side outside any change is counted at what it draws, so one steadily
// under its command is cut once, to the margin level of its measured draw. So
// timing errs towards import until the next measurement, which cuts it, never
// towards a cut below the export margin; a load reduced earlier is not reduced
// again for the import that reduction met, only for import beyond it, and a
// command that stopped being in force more than the response time before the
// site measurement no longer holds a cut back. It works out the load's draw no
// other way: a site measurement the window holds no range for, which a fresh
// one never is, is judged without a cut.
//
// A site measurement first seen before the load's next measurement counts
// the load at its command, so the cut it prompts can stop short. While the
// command stays where that cut set it, the cut follows the count the window
// holds for that site measurement too, even once newer ones arrive: when the
// load's next measurement narrows it, the deeper cut it implies is made on
// that tick, and it is the same cut, for recognising a cycling house load.
//
// A measurement shows import beyond entitlement when it shows import and the
// load draws more than its guaranteed draw: export, and import within the
// guaranteed draw, cut nothing. The cut brings the balance the measurement
// shows to the export margin, or to the import the guaranteed draw
// entitles, at the lower whole step, and never takes the load below the
// larger of its floor and its guaranteed draw: below that, the floor hold
// bounds the import. It returns the level it cuts to and whether it cuts,
// and the state with the cut recorded and counted towards recognising a
// cycling house load; the caller keeps that state only where the cut sets
// the command, so a cut that a lower command overrides is never counted.
func (cfg Config) Cut(in Inputs, cmdW float64, s State, now time.Time) (float64, bool, State) {
	g := in.Grid
	if !(cmdW > 0) || !in.GridFresh {
		return cmdW, false, s
	}
	at := g.Received
	target, ok := cfg.cutTo(in, at, in.Shed)
	shed := in.Shed
	if s.cutStands(cmdW) && s.CutFor.Before(at) {
		if w, k := cfg.cutTo(in, s.CutFor, s.CutShed); k && (!ok || w < target) {
			at, target, ok, shed = s.CutFor, w, true, s.CutShed
		}
	}
	if !ok || target >= cmdW {
		return cmdW, false, s
	}
	s = s.noteCut(cfg, at, cmdW, target, now)
	s.CutShed = shed
	return target, true, s
}

// cutTo is the level the site measurement received at the given time cuts
// the load to, from its grid reading and with the load counted at the high
// end of the range the window now holds for it; ok is false where it shows
// no import beyond entitlement or the window holds no range for it.
func (cfg Config) cutTo(in Inputs, at time.Time, shed Share) (float64, bool) {
	x, ok := in.Window.At(at)
	if !ok {
		return 0, false
	}
	// REQ-IMPORT-CUT-001: the load at the most it can have drawn.
	// REQ-BATTERY-SURPLUS-001.C2: a declared battery's discharge is cut as
	// the same grid import would be (site.Sample.ImportW).
	drawW, gridW := x.Draw.HighW, x.ImportW()
	guaranteedW := math.Max(in.AllowanceW, 0)
	if !(gridW > 0) || !(drawW > guaranteedW) {
		return 0, false
	}
	leftW := drawW - gridW - cfg.ExportMarginW
	if shed.Set {
		owedW := shed.owed(gridW+cfg.ExportMarginW, pathCut)
		if !(owedW > 0) {
			return 0, false
		}
		leftW = drawW - owedW
	}
	return math.Max(cfg.GuaranteedLevel(guaranteedW), cfg.step(leftW)), true
}

// cutStands reports whether the command cmdW is still where the last cut set
// it, with no change since.
func (s State) cutStands(cmdW float64) bool {
	return !s.CutFor.IsZero() && cmdW == s.CutToW && !s.changedAt().After(s.CutMadeAt)
}

// noteCut records an import-prompted cut from fromW to toW for the site
// measurement received at forAt, and counts it
// towards recognising a cycling house load. A cut for the site measurement
// the last cut was made for deepens that cut: it is counted as the one cut,
// from the level it started from, at the time it was first made. A cut
// within the cycle interval of the one before and within the size tolerance
// of it extends the run of similar cuts, any other starts a new one, and a
// run of the configured number marks the house load as cycling. The level
// before the step is kept through a cycle: the cut that completes the run
// keeps the level before the one it follows (DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD;
// a deepened cut is one reduction for the one measurement, REQ-IMPORT-CUT-001.C3).
func (s State) noteCut(cfg Config, forAt time.Time, fromW, toW float64, now time.Time) State {
	at := now
	if !s.CutFor.IsZero() && s.CutFor.Equal(forAt) {
		fromW, at = s.CutFromW, s.CutAt
		b := s.beforeCut
		s.CutAt, s.CutW, s.Similar, s.PreStepW, s.Cycling = b.At, b.W, b.Similar, b.PreStepW, b.Cycling
	} else {
		s.beforeCut = cutRun{At: s.CutAt, W: s.CutW, Similar: s.Similar, PreStepW: s.PreStepW, Cycling: s.Cycling}
	}
	s.CutFor, s.CutFromW, s.CutToW, s.CutMadeAt = forAt, fromW, toW, now
	if cfg.CycleCuts <= 0 {
		return s
	}
	sizeW := fromW - toW
	similar := !s.CutAt.IsZero() && at.Sub(s.CutAt) < cfg.CycleInterval &&
		math.Abs(sizeW-s.CutW) <= cfg.CycleTolerance*math.Max(sizeW, s.CutW)
	if similar {
		s.Similar++
	} else {
		s.Similar = 1
	}
	cycling := s.Similar >= cfg.CycleCuts
	if !cycling {
		s.PreStepW = fromW
	}
	s.Cycling, s.CutAt, s.CutW = cycling, at, sizeW
	return s
}

// Settle ends the hold through a cycling house load only on positive
// evidence that the swing has subsided, at least a cycle window after the
// last cut: trusted samples of the window's evidence cover the whole cycle
// window, unbroken by a mid-change sample or a gap a run does not survive,
// the oldest of them received at or before the window's start
// (site.Window.Covers), and the swing of surplus over them is below the
// configured share of the step's size. Without that evidence (no samples, or
// samples covering only part of the window) the hold is kept.
func (s State) Settle(cfg Config, w site.Window, now time.Time) State {
	if !s.Cycling || now.Sub(s.CutAt) < cfg.CycleWindow {
		return s
	}
	// DEC-HOLD-THROUGH-CYCLING-HOUSE-LOAD: the hold ends only on evidence covering
	// the whole window.
	if swingW, ok := w.Covers(cfg.Site, now.Add(-cfg.CycleWindow)); ok && swingW < cfg.CycleSwingShare*s.CutW {
		s.Cycling, s.Similar = false, 0
	}
	return s
}

// CapStretchStep is the start and end of one cap's over-cap stretch, judged
// from the grid's own readings alone and so on every decision whatever state
// the load is in (REQ-CAP-REDUCTION-001.C1): a stale reading neither starts
// nor ends it, a fresh reading at or below the cap (or no cap) ends it, and a
// fresh reading above it starts it at the reading's receive time. It is
// idempotent for one reading.
func CapStretchStep(in Inputs, s CapStretch) CapStretch {
	g := in.Grid
	switch {
	case !in.GridFresh && in.CapW > 0:
		return s
	case !(in.CapW > 0) || !(g.Value > in.CapW):
		// The stretch ends; the next one's first reduction waits the
		// configured time, not the interval.
		return CapStretch{}
	}
	if s.OverSince.IsZero() {
		s.OverSince = g.Received
	}
	return s
}

// ReduceFor is the reduction when measured import stays above the lowest
// import cap in force. The configured time runs from the first fresh
// measurement above the cap and starts again whenever one shows import back
// under it; stale measurements neither start nor stop it. Once it has run,
// a fresh measurement above the cap reduces the command by at least the
// excess it shows, rounded up to whole steps, and while the load's draw is
// fresh to no more than the level that brings that measurement's import
// under the cap with the load counted as a start or rise counts it, at the
// low end of its range ([Config.capLevel]), so a load drawing below its
// command is reduced by what it really draws; to off where that leaves less
// than the floor. With the draw stale the window counts the load at nothing,
// so only the excess bounds the reduction. A further reduction within one
// stretch above the cap waits the configured interval after the last, for a
// measurement taken after it, except that a load still gives inside it, on a
// reading that shows the last cut, where a load still to give holds
// guaranteed draw ([Share.beforeGuaranteed]); the interval spaces reductions within a
// stretch only, so once import falls back under the cap the next stretch's
// first reduction is due the configured time after it begins. It returns the
// level it reduces to and whether it reduces.
// It is judged for the one cap in.CapW, timed by its own stretch, so a caller can
// tell the reduction one cap of several needs.
func (cfg Config) ReduceFor(in Inputs, cmdW float64, s CapStretch, now time.Time) (float64, bool, CapStretch) {
	g := in.Grid
	s = CapStretchStep(in, s)
	if !in.GridFresh || s.OverSince.IsZero() {
		return cmdW, false, s // a stale reading reduces nothing; none over the cap
	}
	if !(cmdW > 0) || now.Sub(s.OverSince) < cfg.CapTime ||
		!s.CutAt.IsZero() && (now.Sub(s.CutAt) < cfg.CapInterval || !g.Received.After(s.CutAt)) &&
			!(in.Shed.beforeGuaranteed() && !s.CutAt.IsZero() && cfg.Responded(s.CutAt, g.Received)) {
		return cmdW, false, s
	}
	excessW := g.Value - in.CapW
	p := pathCap
	if in.ImportLimit {
		p = pathLimit
	}
	owedW := in.Shed.owed(excessW, p)
	if !(owedW > 0) {
		return cmdW, false, s // a load asked for nothing keeps its turn
	}
	w := cmdW - cfg.stepUp(owedW)
	if capW, ok := cfg.capLevel(in, cmdW); ok && in.DrawFresh {
		// The others' part leaves that much more headroom.
		w = math.Min(w, cfg.step(capW+excessW-owedW))
	}
	if w < cfg.FloorW {
		w = 0
	}
	s.CutAt = now
	return cfg.Applied(w), true, s
}

// FloorHold bounds a spell at the floor that surplus, with the grid draw the
// load's guaranteed draw entitles, does not sustain. Surplus counts, beside
// what the load itself draws and what is exported, the power other loads give
// up before this one is stopped ([Share.YieldW]): while that sustains the
// floor there is no spell, no ceiling and no bound running. That one
// judgement starts and ends a spell; once one runs, its bounds wait on no
// other load. Each direction takes the
// end of the load's range that keeps it from its own failure
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). A spell
// begins when the mean surplus of the current run over the smoothing span up
// to its newest site measurement, each counting the load at the high end of
// its range (Config.floorJudge), with the guaranteed draw and less the export
// margin, falls short of the floor: so no load is held on surplus counted
// smaller than it can have been, and a load with no measurement of its own
// draw before a site measurement is never held at its floor on the lowest
// plausible count alone. Site measurements still awaiting the load's next
// measurement count there, at their range as it stands, and so do those
// taken mid-change, at the commands in force. A spell ends, a release like a
// rise, only when, over the same site measurements, the mean of those
// already paired with the load's measurement after them, each counting the
// load at the lower of its range's two ends, sustains the floor, and no
// awaiting one, counted the same way, falls short (floorFigures); with none
// paired it does not end. The end never counts the load higher than the
// start does at any site measurement, so evidence that ends a spell never
// starts one on a later tick with nothing new measured, nor the reverse, and
// neither a command nor a reading from before a reduction, the hold's own
// included, ends a spell and restarts its bounds.
// Site measurements from before a gap or stale data that ended the run never
// start or extend a spell, and a tick whose run holds no site measurement
// makes no judgement. It applies to a running load
// whose guaranteed draw is below its floor, none included. Through the spell
// the load is held at most at its floor, and it is stopped once the spell's
// unintended import reaches the configured amount or the spell the
// configured time. The spell
// begins and ends only on fresh measurements: stale ones neither end nor
// restart it, and its time runs on through them, but import accrues only
// between ticks whose site and load measurements are both fresh. The import
// counts the load at the high end of the range the site window holds for the
// latest site measurement (site.Sample.Draw), as the cut does: its
// measurements either side, the one before capped at the commands then in
// force plus its usual excess where it was taken before the response time
// of its last change had passed and the site measurement after, raised to
// the commands in force only where no fresh measurement follows the site
// measurement or it was taken mid-change, so a load whose draw moved
// between its own measurement and the site's never makes the spell's import
// look smaller than it was, and the hold ends no later than its bound
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY); a site
// measurement the window holds no range for accrues nothing. It ends when
// surplus with the entitled draw sustains the floor again as above, or the
// load stops. While a satisfied load is not drawing, the spell keeps its time
// and import and adds to neither.
// It returns the most it lets the load draw and whether it is in force.
func (cfg Config) FloorHold(in Inputs, cmdW float64, s State, now time.Time) (float64, bool, State) {
	fresh := in.GridFresh && !in.SurplusStale && in.DrawFresh
	prevTick, prevFresh := s.LastTick, s.LastFresh
	s.LastTick, s.LastFresh = now, fresh
	g := math.Max(in.AllowanceW, 0)
	// A satisfied load measured not drawing needs no surplus, so its offer
	// starts no spell, is not stopped, and adds no time or import to a spell
	// already running, which it keeps
	// (DEC-SATISFIED-LOAD-HOLDS-MINIMUM-OFFER-AND-PASSES-SPARE-DOWN).
	idle := in.Satisfied && in.DrawFresh && !cfg.Drawing(in.Draw.Value)
	if in.GridFresh {
		s = s.noteYield(in.Grid.Received, in.Shed.YieldW, cfg.Site.Smooth)
	}
	if !(cmdW > 0) || g >= cfg.FloorW {
		return cmdW, false, s.Stopped()
	}
	if idle && !s.SpellSince.IsZero() && now.After(prevTick) {
		s.SpellSince = s.SpellSince.Add(now.Sub(prevTick))
	}
	if fresh {
		covers := func(surplusW float64) bool { return cfg.step(surplusW+g-cfg.ExportMarginW) >= cfg.FloorW }
		if starts, ends, ok := cfg.floorJudge(in.Window, s.yieldAt, covers); ok {
			switch {
			case !s.SpellSince.IsZero() && ends:
				s = s.Stopped()
			case s.SpellSince.IsZero() && starts && !idle:
				s.SpellSince, s.SpellImportWh = now, 0
			}
		}
		if !idle && !s.SpellSince.IsZero() && prevFresh && prevTick.After(s.SpellSince.Add(-time.Nanosecond)) && now.After(prevTick) {
			// REQ-FLOOR-HOLD-BOUND-001: the load at the most it can have
			// drawn when the grid was read. DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED:
			// draw a battery covers is import (site.Sample.ImportW).
			if x, ok := in.Window.At(in.Grid.Received); ok {
				_, u := site.LoadCausedImport(in.Shed.holdImport(x.ImportW()), x.Draw.HighW, g, now.Sub(prevTick))
				s.SpellImportWh += u
			}
		}
	}
	if s.SpellSince.IsZero() {
		return cmdW, false, s
	}
	// REQ-FLOOR-HOLD-BOUND-001 states no exception: the bounds of a spell
	// always apply, and until them the load is held at most at its floor.
	if cfg.FloorHoldImportWh > 0 && s.SpellImportWh >= cfg.FloorHoldImportWh || now.Sub(s.SpellSince) >= cfg.FloorHoldTime {
		return 0, true, s
	}
	return math.Min(cmdW, cfg.FloorW), true, s
}

// judge decides a start or rise on the samples of w, for a load that follows
// its command. A rise is judged once per sample: with nothing new since the
// last judgement, the command and its limit are held.
func (cfg Config) judge(in Inputs, w site.Window, cmdW float64, s State) (float64, Limit, State) {
	latest, ok := w.Latest()
	switch {
	case !ok:
		return cmdW, NotSustained, s
	case latest.MidChange:
		return cmdW, Unconfirmed, s
	case !(cmdW > 0):
		return cfg.start(in, w, latest, s)
	case !latest.At.After(s.Judged):
		return cmdW, s.Judgement, s
	}
	next, why := cfg.rise(w, latest, cmdW)
	s.Judged, s.Judgement = latest.At, why
	return next, why, s
}

// startFloorW is the floor as the start test judges it: the floor rounded up to
// a whole number of the resolution the load applies, the coarser of StepW and
// AppliedStepW. The start test and the need the allocator reserves read this one
// threshold (OBL-OBJECTIVE-001.C5).
func (cfg Config) startFloorW() float64 {
	return roundStep(cfg.FloorW, math.Max(cfg.StepW, cfg.AppliedStepW), true)
}

// StartNeedW is the surplus a load that is off needs, beyond the guaranteed
// draw allowanceW, before it starts: its start floor, the export margin and the
// hysteresis, the most the start test asks of a sample, less the allowance. It
// is the threshold [Config.start] tests, so a surplus below it starts nothing
// and a lower-ranked load is never lowered for it. The allocator reserves it
// ahead of lower-ranked loads (OBL-OBJECTIVE-001.C5).
func (cfg Config) StartNeedW(allowanceW float64) float64 {
	return cfg.startFloorW() + cfg.ExportMarginW + cfg.HysteresisW - allowanceW
}

// start decides for a load that is off: it starts once surplus, with its
// demand's grid allowance, has sustained its floor for the start time, at
// the level the evidence supports above the floor. Over the start time,
// every sample of an unbroken stretch, less the export margin, and each
// one's recent mean (the configured smoothing span), less the margin and the
// hysteresis, each with the allowance, must cover the floor, as the
// predecessor compares its smoothed surplus with the floor before a start.
// A mid-change sample ends the stretch (see site.Window.SustainedFor); a
// sample taken while the load's draw was unmeasured counts it at its lowest
// plausible value, so surplus seen before the load became available counts.
// A start is judged on every tick, not once per site measurement, so a load
// that becomes available after surplus has persisted starts at once;
// persistence is still measured only over the samples, never to the current
// time. A site measurement awaiting the load's next measurement bounds the
// start as it bounds a rise, with the load counted at its measurement just
// before it: no start goes ahead while, so counted, it would fail the test
// every sample of the stretch passes, and none goes above the level it
// supports. Counting the load lower there would hold an off load that draws
// on its own from ever starting near the threshold whenever its meter
// reports just before the site's; the cost, a start on a load's own drop
// that house load filled, is bounded and attributed
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY).
func (cfg Config) start(in Inputs, w site.Window, latest site.Sample, s State) (float64, Limit, State) {
	startW := cfg.startFloorW()
	floorOK := func(x site.Sample) bool {
		return x.W+in.AllowanceW-cfg.ExportMarginW >= startW &&
			x.Mean+in.AllowanceW-cfg.ExportMarginW-cfg.HysteresisW >= startW
	}
	// The newest sample must cover the floor whatever the configured start
	// time: with a start time of zero, the stretch's length alone would let a
	// load start on a measurement showing import.
	if !floorOK(latest) || w.SustainedFor(cfg.Site, floorOK) < cfg.StartTime {
		return 0, NotSustained, s
	}
	for _, a := range w.Awaiting {
		if !floorOK(a.Sample) {
			if a.W+in.AllowanceW-cfg.ExportMarginW < startW {
				return 0, Latest, s
			}
			return 0, Hysteresis, s
		}
	}
	next, why := cfg.rise(w, latest, cfg.FloorW)
	s.Judged, s.Judgement = latest.At, why
	return next, why, s
}

// rise is the evidence-proportional rise from base on the latest sample: the
// highest level L, at or below the maximum and the level the newest site
// measurement supports less the export margin, whose support has lasted long
// enough: every fresh measurement of a stretch spanning at least
// need(L − base), the latest included, shows surplus of at least L plus the
// margin and the hysteresis. While site measurements await the load's next
// measurement, the lowest of them, counted at the load's measurement just
// before it, must support L with the margin and the hysteresis too, as it
// would once paired and part of the stretch. It reads no recent mean: the
// stretch's minimum already bounds it. The levels tried are those the
// samples support. It never returns less than base, and names the limit that
// kept it from going higher: the newest site measurement (the latest sample
// or that awaiting measurement, whichever is lower) when it supports no
// higher level less the margin, else the hysteresis when it does only
// without it.
func (cfg Config) rise(w site.Window, latest site.Sample, base float64) (float64, Limit) {
	newestW := latest.W
	top := cfg.MaxW
	if ceilW, ok := w.Ceiling(); ok {
		newestW = math.Min(newestW, ceilW)
		top = math.Min(top, cfg.step(ceilW-cfg.ExportMarginW-cfg.HysteresisW))
	}
	latestW := cfg.step(newestW - cfg.ExportMarginW)
	hystW := cfg.step(newestW - cfg.ExportMarginW - cfg.HysteresisW)
	top = math.Min(top, latestW)
	best := base
	for _, x := range w.Samples {
		if x.MidChange {
			continue
		}
		l := math.Min(cfg.step(x.W-cfg.ExportMarginW-cfg.HysteresisW), top)
		if l <= best {
			continue
		}
		held := w.SustainedFor(cfg.Site, func(y site.Sample) bool {
			return cfg.step(y.W-cfg.ExportMarginW-cfg.HysteresisW) >= l
		})
		if held >= cfg.need(l-base) {
			best = l
		}
	}
	switch {
	case best >= cfg.MaxW:
		return best, Maximum
	case latestW <= best:
		return best, Latest
	case hystW <= best:
		return best, Hysteresis
	}
	return best, NotSustained
}

// need is how long surplus must have been sustained for a rise of riseW:
// proportional to the rise, between the minimum and the full period.
func (cfg Config) need(riseW float64) time.Duration {
	d := time.Duration(math.Round(riseW*float64(cfg.EvidencePerW)/float64(time.Millisecond))) * time.Millisecond
	return min(max(d, cfg.EvidenceMin), max(cfg.EvidenceFull, cfg.EvidenceMin))
}

// floorFigures is the surplus one site measurement shows for the floor hold:
// startW with the load at the high end of its range, for a start, and endW
// with the load at the lower of its range's two ends, for an end. The ends
// of a site measurement still awaiting the load's next measurement can cross
// (site.Range), so endW takes the lower of them rather than the low end
// alone: endW is never above startW, and the end never counts the load
// higher than the start does at any site measurement
// (DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY). Both read
// the import a declared battery adds to the grid reading (site.Sample.ImportW),
// as the cut does, never the surplus W, whose discharge clamp serves starts
// and rises alone: a battery discharging less than the grid exports leaves
// surplus as the same grid export would (REQ-BATTERY-SURPLUS-001.C2).
// REQ-FLOOR-HOLD-BOUND-001.C3
func floorFigures(x site.Sample) (startW, endW float64) {
	off := x.ImportW()
	return x.Draw.HighW - off, math.Min(x.Draw.LowW, x.Draw.HighW) - off
}

// floorJudge judges the floor hold's start and end over one span: the site
// measurements of the window's current run (its evidence), those still
// awaiting the load's next measurement included, received no more than the
// smoothing span before the newest of them. starts is whether the mean of
// their startW falls short of the floor; mid-change ones count, at the
// commands in force their range holds, and awaiting ones at their range as
// it stands. ends, judged as a rise is since an end releases a restriction,
// is whether the mean endW of the paired ones among them, at least one,
// covers the floor and no awaiting one's endW falls short: an awaiting site
// measurement may block an end but never justify one. As both read the same
// span and endW is never above startW, evidence that ends a spell never
// starts one, nor evidence that starts one ends it. ok is false when the run
// holds no site measurement: no judgement is made. covers tells whether a
// surplus sustains the floor.
// REQ-FLOOR-HOLD-BOUND-001.C3
func (cfg Config) floorJudge(w site.Window, yield func(at time.Time) float64, covers func(surplusW float64) bool) (starts, ends, ok bool) {
	e := w.Evidence()
	var newest time.Time
	switch {
	case len(e.Awaiting) > 0:
		newest = e.Awaiting[len(e.Awaiting)-1].At
	case len(e.Samples) > 0:
		newest = e.Samples[len(e.Samples)-1].At
	default:
		return false, false, false
	}
	from := newest.Add(-cfg.Site.Smooth)
	startSum, n := 0.0, 0
	endSum, paired := 0.0, 0
	waitingCover := true
	for _, x := range e.Samples {
		if x.At.Before(from) {
			continue
		}
		startW, endW := floorFigures(x)
		y := yield(x.At)
		startSum, n = startSum+startW+y, n+1
		endSum, paired = endSum+endW+y, paired+1
	}
	for _, a := range e.Awaiting {
		if a.At.Before(from) {
			continue
		}
		startW, endW := floorFigures(a.Sample)
		y := yield(a.At)
		startSum, n = startSum+startW+y, n+1
		waitingCover = waitingCover && covers(endW+y)
	}
	starts = !covers(startSum / float64(n))
	ends = paired > 0 && waitingCover && covers(endSum/float64(paired))
	return starts, ends, true
}

// CapW is the most a load that has drawn less than its command, beyond the
// tolerance, for the underdraw time may be offered: the higher of its floor and
// its measured draw plus the configured headroom, in whole steps rounded down
// and never above its maximum (REQ-UNDERDRAW-HEADROOM-001.C1). The allocator
// reserves it no more than this in the surplus shares once the cap is in force
// (REQ-UNCOMMANDED-DRAW-001.C2, REQ-SURPLUS-PASSES-ON-001.C2).
func (cfg Config) CapW(drawW float64) float64 {
	return math.Max(cfg.FloorW, math.Min(cfg.MaxW, cfg.step(drawW+cfg.HeadroomW)))
}

// step rounds w down to a whole number of steps, of the coarser of StepW
// and AppliedStepW.
func (cfg Config) step(w float64) float64 {
	return roundStep(w, math.Max(cfg.StepW, cfg.AppliedStepW), false)
}

// stepUp rounds w up to a whole number of the configured steps, StepW: an
// observed coarser resolution never rounds anything up.
func (cfg Config) stepUp(w float64) float64 {
	return roundStep(w, cfg.StepW, true)
}

// stepTolerance is how far, in steps, a level may sit from a whole number of
// steps and still count as that whole number: it absorbs the error of
// floating-point division, so a level already a whole number of steps rounds
// to itself either way.
const stepTolerance = 1e-9

// roundStep is the one rounding of a power w to a whole number of steps of
// st: down, or up where up is set. A step that is not positive rounds at one
// watt; refusing such a step is the configuration's to do.
func roundStep(w, st float64, up bool) float64 {
	if !(st > 0) {
		st = 1
	}
	if up {
		return math.Ceil(w/st-stepTolerance) * st
	}
	return math.Floor(w/st+stepTolerance) * st
}
