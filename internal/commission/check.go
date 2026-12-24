package commission

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/plain"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
)

// Env is what one check runs on.
type Env struct {
	// Path is the commissioning check's own handle on the load interface:
	// every command the check gives passes the one gate through it
	// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
	Path *load.Path
	// Load is the load to check.
	Load string
	// Sleep waits d of the interface's clock's time: on the real clock it
	// sleeps, and on a virtual one it moves the clock on.
	Sleep func(d time.Duration)
	// Poll is how often the check reads the load and the site and repeats its
	// command; one second where zero.
	Poll time.Duration
	// Notify, where set, is given one line when the check begins to wait for
	// a device protection to allow a start or a stop.
	Notify func(line string)
}

// RealSleep is a Sleep for the real clock: it waits d on clk.
func RealSleep(clk clock.Clock) func(time.Duration) {
	return func(d time.Duration) {
		done := make(chan struct{})
		clk.AfterFunc(d, func() { close(done) })
		<-done
	}
}

// errEnded is the error a stage gives when the check has ended; the finding
// that says why is already in the record.
var errEnded = errors.New("the check ended")

// eps is the tolerance of a comparison of two levels in watts that are equal.
const eps = 1e-6

// sample is one draw reading, with the energy reading that arrived with it.
type sample struct {
	at          time.Time
	drawW       float64
	energyWh    float64
	energyAt    time.Time
	energyFresh bool
}

type check struct {
	Env
	ctx  context.Context
	clk  clock.Clock
	poll time.Duration
	rec  Record

	cfg      core.Config
	report   time.Duration // how often the load reports its draw
	siteTolW float64
	energyT  float64

	// unit is the unit the load is commanded in, which names the key of its
	// entry that states its resolution.
	unit device.Unit

	link       time.Time
	cur        float64 // the level the check holds the load at, in watts
	refreshing bool
	rep        load.Report
	grid       site.Reading
	samples    []sample
	grids      []site.Reading // the distinct grid measurements seen, in order
	started    bool
	reached    float64 // the highest level the check has commanded, for the record of the range not reached
	energy0    site.Reading

	// guard, where set, is judged on each poll after the load is read and
	// before the held command is repeated, and ends the check where it says so.
	guard func() error
	// cancelled is that the finding saying the caller ended the check is
	// recorded.
	cancelled bool
	// leftRunning and leftStopped are that the caller ended the check while it
	// waited for a protection to allow a stop or a start: the change waited for
	// is then not made.
	leftRunning, leftStopped bool

	// decl is what the load's device type declares it reports, and progMin and
	// progMax the configured plausible rate of its progress per hour.
	decl             device.Declaration
	progMin, progMax float64
}

// Run checks one load and gives the record of the check. However it ends
// (passed, failed, interrupted by link loss, by a stale site measurement or by
// ctx ending) the load is left at no more than its floor
// (REQ-COMMISSIONING-CHECK-001.C3). It never returns an error: what went wrong
// is a finding in the record.
func Run(ctx context.Context, e Env) Record {
	c := &check{Env: e, ctx: ctx, refreshing: true, poll: e.Poll}
	if c.poll <= 0 {
		c.poll = time.Second
	}
	c.clk = e.Path.Clock()
	t := e.Path.Tuning()
	c.report, c.siteTolW, c.energyT = t.ReportInterval, t.CommissionSiteToleranceW, t.CommissionEnergyTolerance
	c.rec = Record{Steps: []Step{}, Findings: []Finding{}}
	if l, ok := e.Path.Entry(e.Load); ok {
		c.rec.DeviceType, c.rec.Entry, c.unit = l.Declaration.Type, EntryOf(l), l.Declaration.Unit
		c.decl, c.progMin, c.progMax = l.Declaration, l.ProgressMinPerHour, l.ProgressMaxPerHour
	}
	err := c.run()
	c.finish()
	c.rec.CheckedAt = c.clk.Now()
	c.rec.Passed = err == nil && len(c.rec.Findings) == 0 && c.rec.FailSafe.Observed
	if l, ok := e.Path.Entry(e.Load); ok && len(c.rec.Findings) > 0 {
		c.rec.Proposal, c.rec.Faults = Propose(e.Load, c.rec, basisOf(e.Path, e.Load, l, c.cfg))
	}
	return c.rec
}

func (c *check) find(kind string, step int, measured float64, format string, a ...any) {
	c.rec.Findings = append(c.rec.Findings, Finding{Kind: kind, Step: step, MeasuredW: measured, Message: fmt.Sprintf(format, a...)})
}

// end records a finding and ends the check.
func (c *check) end(kind string, format string, a ...any) error {
	c.find(kind, 0, 0, format, a...)
	return errEnded
}

func (c *check) run() error {
	if err := c.ready(); err != nil {
		return err
	}
	floor, levels := c.cfg.Load.FloorW, c.levels()
	if len(levels) == 0 {
		return c.end(KindNoStep, "the configured range has no step above the floor of %.0f W, so the load's fail-safe cannot be told from its command", floor)
	}
	if c.reportsEnergy() {
		e0, ok := c.freshEnergy()
		if !ok {
			return c.end(KindNoReading, "the load has reported no cumulative energy, so its energy cannot be checked")
		}
		c.energy0 = e0
	}
	if c.onOff() {
		return c.runOnOff(levels[0])
	}
	if _, err := c.step(floor); err != nil {
		return err
	}
	held, err := c.step(levels[0])
	if err != nil {
		return err
	}
	if c.cur <= floor+eps {
		return c.end(KindNoStep, "the smallest step above the floor was held back by %s, so the load's fail-safe cannot be observed",
			c.rec.Steps[len(c.rec.Steps)-1].HeldBackBy)
	}
	if err := c.failSafe(); err != nil {
		return err
	}
	for _, w := range levels[1:] {
		if held {
			break
		}
		if held, err = c.step(w); err != nil {
			return err
		}
	}
	return c.finishSweep(held, levels[len(levels)-1])
}

// runOnOff sweeps an on/off load: it is commanded off and then on, its device
// fail-safe is observed with the fail-safe level taken as zero (the load
// stopping), and it is started again for the comparisons that need it running
// (REQ-COMMISSIONING-CHECK-001.C1, REQ-COMMISSIONING-CHECK-001.C2).
func (c *check) runOnOff(onW float64) error {
	if err := c.stepOff(); err != nil {
		return err
	}
	if _, err := c.step(onW); err != nil {
		return err
	}
	if c.cur <= eps {
		return c.end(KindNoStep, "the command to run was held back by %s, so the load's fail-safe cannot be observed",
			c.rec.Steps[len(c.rec.Steps)-1].HeldBackBy)
	}
	if err := c.failSafe(); err != nil {
		return err
	}
	held, err := c.step(onW)
	if err != nil {
		return err
	}
	return c.finishSweep(held, onW)
}

// finishSweep ends a sweep: the comparisons that need the load held at the top
// of its range, where no limit held it short of it, and the energy.
func (c *check) finishSweep(held bool, top float64) error {
	if !held {
		if err := c.checkProgress(top); err != nil {
			return err
		}
	}
	if c.reportsEnergy() {
		return c.checkEnergy()
	}
	return nil
}

// onOff is whether the load is commanded on or off.
func (c *check) onOff() bool { return c.cfg.Kind == core.KindOnOff }

// reportsEnergy is whether the load's declaration says it reports cumulative
// energy: a load that does not is never failed for having no reading of it.
func (c *check) reportsEnergy() bool { return c.decl.Reports(device.MeasureEnergy) }

// tolW is how far, in watts, a draw is taken to agree with a level: the
// resolution of a continuous load, the tolerance of an on/off one, whose one
// step is its whole on draw.
func (c *check) tolW() float64 { return stepTolW(c.cfg) }

// stepTolW is how far a draw is taken to agree with a level, for the check and
// for the finisher alike, so they cannot judge a step differently
// (REQ-COMMISSIONING-CHECK-001.C11).
func stepTolW(cfg core.Config) float64 {
	if cfg.Kind == core.KindOnOff {
		return cfg.ToleranceW()
	}
	return cfg.StepW()
}

// levels are the levels the sweep steps through above the floor, in watts: its
// smallest step above the floor, then evenly spread steps to the top of the
// configured range, each a whole step of the load.
func (c *check) levels() []float64 {
	if c.onOff() {
		if w := c.cfg.Load.OnW; w > 0 {
			return []float64{w}
		}
		return nil
	}
	floor, step, top := c.cfg.Load.FloorW, c.cfg.StepW(), c.cfg.CeilingW()
	if !(step > 0) {
		return nil
	}
	n := int(math.Floor((top-floor)/step + eps))
	if n < 1 {
		return nil
	}
	var out []float64
	for _, k := range []int{1, n / 3, 2 * n / 3, n} {
		if k < 1 || (len(out) > 0 && floor+float64(k)*step <= out[len(out)-1]+eps) {
			continue
		}
		out = append(out, floor+float64(k)*step)
	}
	return out
}

// observe reads the load and the site once, keeps what the readings give the
// energy check, and ends the check where the load or the site can no longer be
// relied on.
func (c *check) observe(snap load.Snapshot) error {
	rep, _ := snap.Report(c.Load)
	in := snap.Inputs(c.Load)
	c.cfg, c.rep, c.grid = snap.Config(c.Load), rep, in.Site.Grid
	if d := rep.Draw; !d.Received.IsZero() && (len(c.samples) == 0 || d.Received.After(c.samples[len(c.samples)-1].at)) {
		c.samples = append(c.samples, sample{at: d.Received, drawW: d.Value, energyWh: rep.Energy.Value,
			energyAt: rep.Energy.Received, energyFresh: !rep.Energy.Received.IsZero()})
	}
	if g := in.Site.Grid; !g.Received.IsZero() && (len(c.grids) == 0 || g.Received.After(c.grids[len(c.grids)-1].Received)) {
		c.grids = append(c.grids, g)
	}
	if !c.link.IsZero() {
		switch {
		case !rep.Link.Equal(c.link):
			return c.end(KindInterrupted, "the load's link was lost or established again during the check")
		case len(rep.Conditions) > 0:
			return c.end(KindInterrupted, "the load reported a condition during the check: %s", rep.Conditions[0].Cause)
		case silentRole(c.decl, rep) != "":
			return c.end(KindInterrupted, "the load stopped reporting its %s during the check", silentRole(c.decl, rep))
		case !c.cfg.SiteFresh(in.Site, snap.Time()):
			return c.end(KindInterrupted, "the site measurement went stale during the check")
		case !c.cfg.DrawFresh(rep.Draw, snap.Time()):
			return c.end(KindInterrupted, "the load's own draw reading went stale during the check")
		}
	}
	return nil
}

// tick waits one poll, reads the load and the site, and repeats the command
// the check holds, so the load keeps following it.
func (c *check) tick() error {
	if err := c.ctx.Err(); err != nil {
		return c.cancel(err)
	}
	c.Sleep(c.poll)
	snap := c.Path.Snapshot()
	if err := c.observe(snap); err != nil {
		return err
	}
	if c.guard != nil {
		if err := c.guard(); err != nil {
			return err
		}
	}
	if c.refreshing && c.cur > 0 {
		p := c.send(snap, c.cur)
		if w := p.Command().W; w < c.cur-eps {
			return c.end(KindInterrupted, "the gate lowered the held command from %.0f W to %.0f W (%s)", c.cur, w, p.Reason())
		}
	}
	return nil
}

// cancel records that the caller ended the check.
func (c *check) cancel(err error) error {
	c.cancelled = true
	return c.end(KindInterrupted, "the check was stopped: %v", err)
}

// ended ends the check where its caller has ended it, recording that once. It
// follows every wait that held, before the change waited for is made
// (JRN-CONFIGURE-SITE-001.C9).
func (c *check) ended() error {
	switch err := c.ctx.Err(); {
	case err == nil:
		return nil
	case c.cancelled:
		return errEnded
	default:
		return c.cancel(err)
	}
}

// send passes a level through the gate, on the snapshot given.
func (c *check) send(snap load.Snapshot, w float64) load.Passed {
	kind := load.Level
	if c.onOff() {
		kind = load.OnOff
	}
	return c.Path.Pass([]load.Issued{{Load: c.Load, Command: load.Command{Kind: kind, W: w}}}, snap, nil)[0]
}

// ready waits for the load to be established, readable, plugged in, its
// device fail-safe confirmed and its identity reported, on a fresh site
// measurement, for as long as the load is allowed to confirm its fail-safe.
func (c *check) ready() error {
	var why string
	var limit time.Time
	for {
		snap := c.Path.Snapshot()
		rep, ok := snap.Report(c.Load)
		if !ok {
			return c.end(KindNotReady, "there is no load %s", c.Load)
		}
		cfg, in := snap.Config(c.Load), snap.Inputs(c.Load)
		if limit.IsZero() {
			limit = snap.Time().Add(time.Duration(c.rec.Entry.FailSafeConfirmTime) + 2*c.report)
		}
		why = notReady(rep, c.decl, cfg, in, snap.Time())
		if why == "" {
			c.cfg, c.rep, c.grid, c.link = cfg, rep, in.Site.Grid, rep.Link
			c.rec.Identity = rep.Identity
			c.samples = nil
			return c.observe(snap)
		}
		if snap.Time().After(limit) {
			return c.end(KindNotReady, "the load is not ready to be checked: %s", why)
		}
		if err := c.ctx.Err(); err != nil {
			return c.end(KindInterrupted, "the check was stopped: %v", err)
		}
		c.Sleep(c.poll)
	}
}

// silentRole names a role the load's declaration says it reports that the
// report does not carry, empty where there is none. Control relies on the run
// state, so a load whose run state is unknown is neither ready nor checked on:
// the one place a role the declaration says is reported is required to be
// readable, so that no comparison has to judge a missing reading
// (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES, REQ-COMMISSIONING-CHECK-001.C8).
func silentRole(decl device.Declaration, rep load.Report) string {
	if decl.Reports("run state") && rep.RunState == protect.Unknown {
		return "run state"
	}
	return ""
}

// notReady says what keeps a load from being checked, empty where nothing
// does.
func notReady(rep load.Report, decl device.Declaration, cfg core.Config, in core.Inputs, now time.Time) string {
	var why []string
	for _, cond := range rep.Conditions {
		why = append(why, cond.Cause)
	}
	if role := silentRole(decl, rep); role != "" {
		why = append(why, "its "+role+" is not reported though its declaration says it is")
	}
	switch {
	case rep.Link.IsZero():
		why = append(why, "it has no link")
	case !rep.FailSafeConfirmed():
		why = append(why, "its device fail-safe is not confirmed armed")
	}
	if rep.Identity == "" {
		why = append(why, "its device has not reported its identity")
	}
	if !rep.Available {
		why = append(why, "nothing is connected to draw from it")
	}
	// A device that has all it needs draws nothing however it is commanded, so
	// it is waited on, as a vehicle is, until it is in need
	// (REQ-SELF-STOPPED-LOAD-001.C1, REQ-COMMISSIONING-CHECK-001).
	if rep.Satisfied {
		why = append(why, "its device reports it has all it needs")
	}
	if !cfg.DrawFresh(rep.Draw, now) {
		why = append(why, "its own draw reading is stale or missing")
	}
	if !cfg.SiteFresh(in.Site, now) {
		why = append(why, "the site measurement is stale or missing")
	}
	return strings.Join(why, "; ")
}

// limitName is the name of the limit a gate reason is, empty where it is not
// a limit.
func limitName(r load.Reason) string {
	switch r {
	case load.ReasonHardLimit:
		return "the load's hard limit"
	case load.ReasonSiteHardLimit:
		return "the site's hard limit"
	case load.ReasonHeadroom:
		return "the site's import limit"
	}
	return ""
}

// waitExpired is whether a change held by a device protection has been waited
// for longer than the protection's declared duration and two report
// intervals, the bound on the wait (REQ-COMMISSIONING-CHECK-001.C1,
// DEC-COMMISSIONING-WAITS-OUT-PROTECTIONS).
func waitExpired(waited, declared, report time.Duration) bool {
	return waited > waitBound(declared, report)
}

// waitBound is the longest a change may be waited for: the protection's
// declared duration and two report intervals. A variable only so a test can
// shorten it.
var waitBound = func(declared, report time.Duration) time.Duration { return declared + 2*report }

// wholeStep is w rounded down to a whole number of steps.
func wholeStep(w, step float64) float64 {
	if !(step > 0) {
		return w
	}
	return math.Floor(w/step+eps) * step
}

// waitLeft is the time left of a wait as it is said: rounded up to whole
// minutes from one minute up, and to whole seconds below it.
func waitLeft(d time.Duration) string {
	unit := time.Second
	if d >= time.Minute {
		unit = time.Minute
	}
	return plain.Duration((d + unit - 1).Truncate(unit))
}

// protectionOf is the protection that holds a change and its declared length,
// as they are said.
func protectionOf(h protect.Hold, d protect.Declared) string {
	switch h.What {
	case protect.HoldMinOff:
		return fmt.Sprintf("%s of %s", h.What, plain.Duration(d.MinOff))
	case protect.HoldMaxStops:
		return fmt.Sprintf("%s (%d in %s)", h.What, d.MaxStops, plain.Duration(d.StopPeriod))
	}
	return fmt.Sprintf("%s of %s", h.What, plain.Duration(d.MinOn))
}

// announce gives the one line of a wait: the load, how long is left, the
// protection and its declared length, and what interrupting does. A check its
// caller has ended waits for nothing more, so none is said
// (JRN-CONFIGURE-SITE-001.C9).
func (c *check) announce(h protect.Hold, now time.Time, before, interrupted string) {
	if c.Notify != nil && c.ctx.Err() == nil {
		c.Notify(fmt.Sprintf("load %s: waiting %s for its %s before %s; interrupting the command cancels the check %s",
			c.Load, waitLeft(h.Ends.Sub(now)), protectionOf(h, c.cfg.Load.Protections), before, interrupted))
	}
}

// waitProtection handles a start the gate refused with the load's device
// protection, which is the gate's own judgement that the load is stopped (at
// the first start or after the fail-safe stop): it keeps the load off, lets
// the next report arrive and has the caller offer the level again, until the
// protection allows it, within the bound (REQ-PROTECTION-STATE-UNKNOWN-001.C2,
// REQ-COMMISSIONING-CHECK-001.C1).
func (c *check) waitProtection(waitFrom *time.Time, snap load.Snapshot) error {
	minOff, t0 := c.cfg.Load.Protections.MinOff, snap.Time()
	if waitFrom.IsZero() {
		*waitFrom = t0
		if h, held := c.Path.Hold(c.Load, snap, true); held {
			c.announce(h, t0, "starting it", "without starting the load")
		}
	}
	if waited := t0.Sub(*waitFrom); waitExpired(waited, minOff, c.report) {
		return c.end(KindNotReady, "a device protection did not allow the load to start within %s (its minimum off time of %s and two report intervals)",
			plain.Duration(waited.Round(time.Second)), plain.Duration(minOff))
	}
	return c.tick()
}

// waitStop waits while a device protection holds a stop of the load, polling
// with poll, and reports whether it waited. before says the change that waits,
// and left what becomes of the load where the bound ends the wait. A load
// whose link is lost is passed nothing, so it is not waited for
// (JRN-CONFIGURE-SITE-001.C9, REQ-COMMISSIONING-CHECK-001.C3,
// OBL-SAFETY-001.C6).
func (c *check) waitStop(before, left string, poll func() error) (waited bool, err error) {
	var from time.Time
	for {
		snap := c.Path.Snapshot()
		h, held := c.Path.Hold(c.Load, snap, false)
		if rep, _ := snap.Report(c.Load); !held || rep.Link.IsZero() {
			if from.IsZero() {
				return false, nil
			}
			// A cancel that arrived in the last poll of the wait.
			err := c.ended()
			c.leftRunning = err != nil
			return true, err
		}
		now, d := snap.Time(), c.cfg.Load.Protections
		if from.IsZero() {
			from = now
			c.announce(h, now, before, "and leaves the load running")
		}
		declared := d.MinOn
		if d.MaxStops > 0 {
			declared = max(declared, d.StopPeriod)
		}
		if since := now.Sub(from); waitExpired(since, declared, c.report) {
			return true, c.end(KindNotReady, "a device protection did not allow the load to stop within %s (its %s and two report intervals)%s",
				plain.Duration(since.Round(time.Second)), protectionOf(h, d), left)
		}
		if err := poll(); err != nil {
			c.leftRunning = c.cancelled
			return true, err
		}
	}
}

// step commands one level and compares the load's response with its
// declaration: the draw at the first reading taken once the declared response
// time has passed (the load's stated one, else its device type's declared one)
// is within its resolution (stated or declared) of the commanded level,
// and the change in the load's reported draw agrees with the change at the
// site's grid measurement. It reports whether a limit held the step below the
// level asked for, which ends the sweep (REQ-COMMISSIONING-CHECK-001.C1,
// REQ-COMMISSIONING-CHECK-001.C7, DEC-LIMIT-CUT-SWEEP-STILL-PASSES).
func (c *check) step(w float64) (held bool, err error) {
	var waitFrom time.Time
	var snap load.Snapshot
	var before, gridBefore site.Reading
	var t0, since time.Time
	var p load.Passed
	offered := false // the level was passed, not refused by a protection
	defer func() {
		if c.cancelled && !waitFrom.IsZero() && !offered {
			c.leftStopped = true
		}
	}()
	for {
		snap = c.Path.Snapshot()
		if err := c.observe(snap); err != nil {
			return false, err
		}
		// The baseline the change is judged from: a grid measurement taken
		// since the load's last report, and the load's reports either side of
		// it, which must agree, so neither carries an earlier change nor a
		// draw that began after the earlier report
		// (REQ-COMMISSIONING-CHECK-001.C7).
		if since.IsZero() {
			since = c.rep.Draw.Received
		}
		var err error
		if before, gridBefore, err = c.awaitBaseline(since); err != nil {
			return false, err
		}
		snap = c.Path.Snapshot()
		if err := c.observe(snap); err != nil {
			return false, err
		}
		t0 = snap.Time()
		if !waitFrom.IsZero() {
			// The start was waited for.
			if err := c.ended(); err != nil {
				return false, err
			}
		}
		p = c.send(snap, w)
		if p.Reason() != load.ReasonProtection {
			break
		}
		if err := c.waitProtection(&waitFrom, snap); err != nil {
			return false, err
		}
	}
	offered = true
	n := len(c.rec.Steps) + 1
	resp := c.cfg.ResponseTime()
	st := Step{RequestedW: w, CommandedW: p.Command().W}
	limit := limitName(p.Reason())
	switch {
	case p.Held() || p.Reason() != "" && limit == "" && p.Reason() != load.ReasonHeldAtFloor:
		return false, c.end(KindInterrupted, "step %d was not commanded: the gate gave %s", n, p.Reason())
	case limit != "":
		st.HeldBackBy, held = limit, true
	}
	if cmd := p.Command(); cmd.Kind != load.Level && cmd.Kind != load.OnOff || cmd.W <= c.cur+eps {
		// A limit held the step at the level already held, or off: nothing
		// new was commanded, so there is nothing to compare.
		c.rec.Steps = append(c.rec.Steps, st)
		c.unreached(st.HeldBackBy)
		return true, nil
	}
	c.cur, c.started = st.CommandedW, true
	c.reached = max(c.reached, c.cur)
	st.ExpectedW = wholeStep(st.CommandedW, c.cfg.StepW())
	tol := c.tolW()
	j := stepJudge{n: n, expectedW: st.ExpectedW, tolW: tol, siteTolW: c.siteTolW, resp: resp, resolution: c.resolutionKey(), onOff: c.onOff(), report: c.report}
	after := t0.Add(resp)
	// The first reading taken once the response time has passed.
	got, err := c.await(t0, after, after.Add(2*c.report))
	if err != nil {
		return false, err
	}
	settled := got
	switch {
	case got.Received.IsZero():
		c.rec.Findings = append(c.rec.Findings, j.noDraw())
	case j.follows(got.Value):
		st.Followed, st.MeasuredW = true, got.Value
	default:
		st.MeasuredW = got.Value
		later, err := c.awaitLevel(t0, st.ExpectedW, tol, t0.Add(j.settleBound()))
		if err != nil {
			return false, err
		}
		if later.Received.IsZero() {
			last := c.rep.Draw
			c.rec.Findings = append(c.rec.Findings, j.coarse(got.Value, last.Value))
			settled = last
		} else {
			settled = later
			c.rec.Findings = append(c.rec.Findings, j.slow(got.Value, t0, later.Received))
		}
	}
	if err := c.siteAgrees(j, &st, settled, before, gridBefore); err != nil {
		return false, err
	}
	if err := c.checkRunState(n); err != nil {
		return false, err
	}
	c.rec.Steps = append(c.rec.Steps, st)
	if held {
		c.unreached(st.HeldBackBy)
	}
	return held, nil
}

// stepOff commands an on/off load off and compares its response with its
// declaration: its draw, at the first reading taken once the declared response
// time has passed, is within the tolerance of zero, and the run state it
// reports is stopped (REQ-COMMISSIONING-CHECK-001.C8).
func (c *check) stepOff() error {
	if _, err := c.waitStop("switching it off", "", c.tick); err != nil {
		return err
	}
	snap := c.Path.Snapshot()
	if err := c.observe(snap); err != nil {
		return err
	}
	t0 := snap.Time()
	p := c.send(snap, 0)
	if p.Held() || p.Command().W > eps {
		return c.end(KindInterrupted, "the command to stop the load was not given: the gate gave %s", p.Reason())
	}
	n := len(c.rec.Steps) + 1
	resp, tol := c.cfg.ResponseTime(), c.tolW()
	st := Step{}
	after := t0.Add(resp)
	got, err := c.await(t0, after, after.Add(2*c.report))
	if err != nil {
		return err
	}
	switch {
	case got.Received.IsZero():
		c.find(KindNoReading, n, 0, "step %d: no reading of the load's draw arrived after the response time of %s", n, resp)
	case got.Value <= tol+eps:
		st.Followed, st.MeasuredW = true, got.Value
	default:
		st.MeasuredW = got.Value
		later, err := c.awaitLevel(t0, 0, tol, t0.Add(3*resp+2*c.report))
		if err != nil {
			return err
		}
		if later.Received.IsZero() {
			c.find(KindNotStopped, n, c.rep.Draw.Value, "step %d: the load was commanded off but still drew %.0f W, more than the tolerance of %.0f W", n, c.rep.Draw.Value, tol)
		} else {
			c.find(KindSlowResponse, n, got.Value, "step %d: the load drew %.0f W when the response time of %s had passed after it was commanded off; it stopped only later; if the device responds this slowly, state a longer response_time in the load's entry of the installation configuration",
				n, got.Value, resp)
		}
	}
	if err := c.checkRunState(n); err != nil {
		return err
	}
	c.rec.Steps = append(c.rec.Steps, st)
	return nil
}

// drawSays is what a measured draw says of whether the load runs: running at
// or above its floor less the tolerance, stopped at or below the tolerance,
// neither between them or where there is no usable reading
// (REQ-COMMISSIONING-CHECK-001.C8).
func drawSays(d site.Reading, floorW, tolW float64) (running, stopped bool) {
	if d.Received.IsZero() || math.IsNaN(d.Value) {
		return false, false
	}
	return d.Value >= floorW-tolW-eps, d.Value <= tolW+eps
}

// checkRunState compares the run state the load reports with its measured
// draw, once the load has had the response time to follow its command: a load
// drawing at least its floor, less the tolerance, is running, and one drawing
// no more than the tolerance is stopped; between them the draw says nothing of
// whether it runs. A state that has not yet caught up is given two report
// intervals to (REQ-COMMISSIONING-CHECK-001.C8).
func (c *check) checkRunState(step int) error {
	if !c.decl.Reports("run state") {
		return nil
	}
	limit := c.clk.Now().Add(2 * c.report)
	for {
		rs, d := c.rep.RunState, c.rep.Draw
		// observe has ended the check on an unknown run state, so rs is
		// Running or Stopped here.
		agrees, running := runStateAgrees(rs, d, c.cfg.Load.FloorW, c.tolW())
		if agrees {
			return nil
		}
		if c.clk.Now().After(limit) {
			c.rec.Findings = append(c.rec.Findings, runStateFinding(step, rs, d, running))
			return nil
		}
		if err := c.tick(); err != nil {
			return err
		}
	}
}

// progressStep is one reported step of a load's progress: a whole unit.
const progressStep = 1.0

// progressBound is the longest the load is held at the top of its range for
// its progress to show movement: the time the configured minimum rate needs to
// move it two reported steps, and two report intervals for the readings to
// arrive.
func (c *check) progressBound() time.Duration {
	return time.Duration(2*progressStep/c.progMin*float64(time.Hour)) + 2*c.report
}

// checkProgress holds a load that reports progress at the top of its range
// until its reported progress has changed at least twice, or the time the
// configured minimum rate needs has passed. It reports a mismatch only when the
// observed change, allowing one reported step either way, rules out the
// configured plausible rate or the direction the load's draw should drive it,
// and that the progress did not move where nothing did within the bound
// (REQ-COMMISSIONING-CHECK-001.C9). top is the level the load is held at.
func (c *check) checkProgress(top float64) error {
	if !c.decl.ReportsProgress() || !(c.progMin > 0) || !(c.progMax >= c.progMin) || c.cur < top-eps {
		return nil
	}
	base := c.rep.Progress
	if base.Received.IsZero() || math.IsNaN(base.Value) {
		c.find(KindNoReading, 0, 0, "the load's declaration says it reports its progress but none arrived while it was held at the top of its range")
		return nil
	}
	last, prev, changes := base, base.Value, 0
	limit := c.clk.Now().Add(c.progressBound())
	for changes < 2 && !c.clk.Now().After(limit) {
		if err := c.tick(); err != nil {
			return err
		}
		if p := c.rep.Progress; !p.Received.IsZero() && !math.IsNaN(p.Value) && p.Received.After(last.Received) {
			last = p
			if p.Value != prev {
				changes++
				prev = p.Value
			}
		}
	}
	d, hours := last.Value-base.Value, last.Received.Sub(base.Received).Hours()
	switch {
	case changes == 0:
		c.find(KindProgressStuck, 0, 0, "the load's reported progress did not move in %s at the top of its range, the time its configured minimum rate of %g %s per hour needs to move it two steps",
			c.progressBound().Round(time.Second), c.progMin, c.decl.ProgressUnit)
	case d < -progressStep:
		c.find(KindProgress, 0, 0, "the load's reported progress fell by %g %s while it ran at the top of its range", -d, c.decl.ProgressUnit)
	case !(hours > 0):
	case (d+progressStep)/hours < c.progMin:
		c.find(KindProgress, 0, 0, "the load's reported progress moved by %g %s in %s, at most %.3g %s per hour, below the configured minimum of %g %s per hour",
			d, c.decl.ProgressUnit, last.Received.Sub(base.Received).Round(time.Second), (d+progressStep)/hours, c.decl.ProgressUnit, c.progMin, c.decl.ProgressUnit)
	case math.Max(0, d-progressStep)/hours > c.progMax:
		c.find(KindProgress, 0, 0, "the load's reported progress moved by %g %s in %s, at least %.3g %s per hour, above the configured maximum of %g %s per hour",
			d, c.decl.ProgressUnit, last.Received.Sub(base.Received).Round(time.Second), math.Max(0, d-progressStep)/hours, c.decl.ProgressUnit, c.progMax, c.decl.ProgressUnit)
	}
	return nil
}

// siteAgrees compares the change in the load's reported draw across a step
// with the change at the site's grid measurement, and records both in the step
// (REQ-COMMISSIONING-CHECK-001.C7).
func (c *check) siteAgrees(j stepJudge, st *Step, settled, before, gridBefore site.Reading) error {
	if settled.Received.IsZero() {
		return nil
	}
	grid, err := c.awaitGrid(settled.Received, settled.Received.Add(c.cfg.Site.Grid.MaxAge))
	if err != nil {
		return err
	}
	if grid.Received.IsZero() {
		c.rec.Findings = append(c.rec.Findings, j.noGrid())
		return nil
	}
	if f, bad := j.site(st, settled.Value-before.Value, grid.Value-gridBefore.Value); bad {
		c.rec.Findings = append(c.rec.Findings, f)
	}
	return nil
}

// baselinePair is the pair of the load's reports that bracket a site
// measurement received at g: the latest received before it and the first
// received at or after it. It gives the later one, and whether the two agree
// within step (REQ-COMMISSIONING-CHECK-001.C7).
func baselinePair(samples []sample, g time.Time, step float64) (sample, bool) {
	var prev, next sample
	var havePrev, haveNext bool
	for _, s := range samples {
		if s.at.Before(g) {
			prev, havePrev = s, true
		} else {
			next, haveNext = s, true
			break
		}
	}
	if !havePrev || !haveNext || math.Abs(next.drawW-prev.drawW) > step+eps {
		return sample{}, false
	}
	return next, true
}

// awaitBaseline polls until a grid measurement received at or after since is
// bracketed by two reports of the load that agree within the configured step,
// the newest such measurement, and gives the later report and it. It gives no command of its
// own; the held level is repeated by each tick. It ends the check as not ready
// when no such pair arrives within the site measurement's maximum age and two
// report intervals of its start (REQ-COMMISSIONING-CHECK-001.C7).
func (c *check) awaitBaseline(since time.Time) (site.Reading, site.Reading, error) {
	bound := c.cfg.Site.Grid.MaxAge + 2*c.report
	limit := c.clk.Now().Add(bound)
	for {
		for i := len(c.grids) - 1; i >= 0 && !c.grids[i].Received.Before(since); i-- {
			if s, ok := baselinePair(c.samples, c.grids[i].Received, c.tolW()); ok {
				return site.Reading{Value: s.drawW, Received: s.at}, c.grids[i], nil
			}
		}
		if c.clk.Now().After(limit) {
			if c.grid.Received.IsZero() || c.grid.Received.Before(since) {
				return site.Reading{}, site.Reading{}, c.end(KindNotReady, "no site measurement arrived within %s to take the baseline of the step from; check the site's measurement", bound.Round(time.Second))
			}
			return site.Reading{}, site.Reading{}, c.end(KindNotReady, "the load's reported draw did not settle across a site measurement within %s: its reports either side of one differed by more than the resolution of %.0f W; check that the load is drawing steadily and reporting its draw",
				bound.Round(time.Second), c.tolW())
		}
		if err := c.tick(); err != nil {
			return site.Reading{}, site.Reading{}, err
		}
	}
}

// resolutionKey is the key of the load's entry that states how finely it is
// commanded: its resolution, or for a load with one level its on draw.
func (c *check) resolutionKey() string {
	if c.onOff() {
		return "on_draw_w"
	}
	return c.key("resolution")
}

// key is the key of the load's entry that states name in the unit the load is
// commanded in.
func (c *check) key(name string) string {
	if c.unit == device.Watts {
		return name + "_w"
	}
	return name + "_a"
}

// unreached records the part of the configured range a limit kept the sweep
// from, from the level it reached to the top.
func (c *check) unreached(limit string) {
	if c.rec.Unreached != nil {
		return
	}
	c.rec.Unreached = &Unreached{FromW: c.reached, ToW: c.cfg.CeilingW(), Limit: limit}
}

// await polls until the load has given a draw reading received at or after
// after, and since t0, and gives it; the zero reading where none arrived by
// limit.
func (c *check) await(t0, after, limit time.Time) (site.Reading, error) {
	for {
		if d := c.rep.Draw; d.Received.After(t0) && !d.Received.Before(after) {
			return d, nil
		}
		if c.clk.Now().After(limit) {
			return site.Reading{}, nil
		}
		if err := c.tick(); err != nil {
			return site.Reading{}, err
		}
	}
}

// awaitLevel polls until the load has given a draw reading within tol of w,
// received since t0, and gives it; the zero reading where none did by limit.
func (c *check) awaitLevel(t0 time.Time, w, tol float64, limit time.Time) (site.Reading, error) {
	for {
		if err := c.tick(); err != nil {
			return site.Reading{}, err
		}
		if d := c.rep.Draw; d.Received.After(t0) && math.Abs(d.Value-w) <= tol+eps {
			return d, nil
		}
		if c.clk.Now().After(limit) {
			return site.Reading{}, nil
		}
	}
}

// awaitGrid polls until the site has given a grid reading received at or after
// after, and gives it; the zero reading where none arrived by limit.
func (c *check) awaitGrid(after, limit time.Time) (site.Reading, error) {
	for {
		if g := c.grid; !g.Received.Before(after) {
			return g, nil
		}
		if c.clk.Now().After(limit) {
			return site.Reading{}, nil
		}
		if err := c.tick(); err != nil {
			return site.Reading{}, err
		}
	}
}

// failSafe stops refreshing the load's control, which the load holds at its
// smallest step above the floor, and observes the device's own fail-safe
// engage within the declared time, before any higher step is commanded
// (REQ-COMMISSIONING-CHECK-001.C2). The load's reading is judged to have
// reached its fail-safe once its draw is no more than the most it draws under
// it; the time allowed is the declared fail-safe time and one reporting
// interval of the load, the soonest its draw can be seen to have fallen.
func (c *check) failSafe() error {
	cfg := c.cfg
	band := cfg.StepW() / 2
	// An on/off load's fail-safe level is taken as zero: it stops.
	failSafeW := cfg.Load.FailSafeW
	if c.onOff() {
		failSafeW = 0
	}
	if c.cur <= failSafeW+band {
		return c.end(KindFailSafe, "the smallest step above the floor (%.0f W) is no higher than what the device draws under its fail-safe (%.0f W), so engaging cannot be seen", c.cur, failSafeW)
	}
	if failSafeW < cfg.Load.FloorW-eps {
		if err := c.awaitFailSafeStop(failSafeW + band); err != nil {
			return err
		}
	}
	if err := c.Path.StopRefresh(c.Load, true); err != nil {
		return c.end(KindInterrupted, "the check could not stop refreshing the load's control: %v", err)
	}
	c.refreshing = false
	defer func() {
		_ = c.Path.StopRefresh(c.Load, false)
		c.refreshing = true
	}()
	from := c.clk.Now()
	limit := from.Add(cfg.Load.FailSafeTime + c.report)
	for {
		if err := c.tick(); err != nil {
			return err
		}
		if d := c.rep.Draw; !d.Received.Before(from) && d.Value <= failSafeW+band {
			// The device's fail-safe has taken the load off what the check held it
			// at: a stopped load has nothing to refresh, and its restart is a start.
			c.cur = 0
			c.rec.FailSafe = FailSafe{Observed: true, After: Duration(d.Received.Sub(from).Round(time.Second)), DrawW: d.Value}
			return nil
		}
		if c.clk.Now().After(limit) {
			c.find(KindFailSafe, 0, c.rep.Draw.Value, "the load did not reach its device fail-safe (%.0f W or less) within the declared %s after refreshing stopped; it still drew %.0f W",
				failSafeW, cfg.Load.FailSafeTime, c.rep.Draw.Value)
			return errEnded
		}
	}
}

// awaitFailSafeStop waits, before the check ceases to refresh a load its
// device fail-safe will stop, while a protection holds that stop. A load that
// meanwhile stops by itself or reports it has all it needs is not ready: a
// draw already at or below atW, or a stopped run state, would be taken for the
// fail-safe engaging (REQ-COMMISSIONING-CHECK-001.C2).
func (c *check) awaitFailSafeStop(atW float64) error {
	// While it waits, what the load reports of itself counts; with no wait,
	// only its draw does, so a run state that disagrees with a running load
	// stays the finding it is.
	stopped := func(waiting bool) error {
		when := "before the check observed its fail-safe"
		if waiting {
			when = "while the check waited to observe its fail-safe"
		}
		switch {
		case waiting && c.rep.Satisfied:
			return c.end(KindNotReady, "the load reported it has all it needs %s", when)
		case waiting && c.rep.RunState == protect.Stopped || c.rep.Draw.Value <= atW:
			return c.end(KindNotReady, "the load stopped by itself %s", when)
		}
		return nil
	}
	c.guard = func() error { return stopped(true) }
	defer func() { c.guard = nil }()
	waited, err := c.waitStop("letting its device fail-safe stop it", "", c.tick)
	if err != nil {
		return err
	}
	// A load that followed its last step is read and judged without a wait
	// too, as it may have stopped since. One that did not follow has stopped
	// nothing by itself, and its deviation is already found.
	if n := len(c.rec.Steps); !waited && (n == 0 || !c.rec.Steps[n-1].Followed) {
		return nil
	}
	if err := c.observe(c.Path.Snapshot()); err != nil {
		return err
	}
	return stopped(waited)
}

// freshEnergy is the load's cumulative energy reading, when it has a fresh one.
func (c *check) freshEnergy() (site.Reading, bool) {
	e := c.rep.Energy
	return e, !e.Received.IsZero() && c.cfg.DrawFresh(c.rep.Draw, c.clk.Now())
}

// checkEnergy compares the increase in the load's reported cumulative energy
// over the check with its measured draw integrated over the same time
// (REQ-COMMISSIONING-CHECK-001.C10). Draw readings are joined by straight
// lines; a gap between two of them longer than the freshness bound of the
// draw reading is time the draw was not measured, so the energy cannot be
// verified and is reported.
func (c *check) checkEnergy() error {
	last := c.samples[len(c.samples)-1]
	for i := len(c.samples) - 1; i >= 0; i-- {
		if c.samples[i].energyFresh {
			last = c.samples[i]
			break
		}
	}
	start := c.energy0
	reported := last.energyWh - start.Value
	var integral float64
	var prev *sample
	gap := time.Duration(c.rec.Entry.DrawFreshness)
	for i := range c.samples {
		s := &c.samples[i]
		if s.at.Before(start.Received) || s.at.After(last.energyAt) {
			continue
		}
		if prev != nil {
			dt := s.at.Sub(prev.at)
			if dt >= gap {
				c.rec.Energy = Energy{ReportedWh: reported}
				c.find(KindEnergyDisagrees, 0, 0, "the load's draw was not measured for %s during the check, so its reported energy cannot be checked against it", dt.Round(time.Second))
				return nil
			}
			integral += (prev.drawW + s.drawW) / 2 * dt.Hours()
		}
		prev = s
	}
	c.rec.Energy = Energy{ReportedWh: reported, IntegratedWh: integral, Compared: true}
	base := math.Max(math.Abs(integral), math.Abs(reported))
	c.rec.Energy.Agrees = base > 0 && math.Abs(reported-integral) <= c.energyT*base
	if !c.rec.Energy.Agrees {
		c.find(KindEnergyDisagrees, 0, 0, "the load's reported energy rose by %.1f Wh over the check but its measured draw integrates to %.1f Wh, further apart than the configured %.0f%%",
			reported, integral, c.energyT*100)
	}
	return nil
}

// finish leaves the load at no more than its floor, whichever way the check
// ended: the refresh is resumed and the floor commanded through the gate, and
// the load is given the time to follow where the check was not stopped. An
// on/off load is switched off only once no device protection holds the stop;
// where the caller ends the check, or the wait outlasts its bound, it is left
// running (JRN-CONFIGURE-SITE-001.C9, OBL-SAFETY-001.C6).
func (c *check) finish() {
	_ = c.Path.StopRefresh(c.Load, false)
	c.refreshing = false
	if c.leftRunning && c.onOff() {
		return
	}
	// A check that ended before it commanded anything, or in a wait for a
	// start, has still to bring a running load down to its floor; a load that
	// is not running is sent nothing, so the held start is not made.
	if (!c.started || c.leftStopped) && !c.foundRunning() {
		return
	}
	if c.onOff() {
		if _, err := c.waitStop("switching it off", "; it is left running", c.pollAtEnd); err != nil {
			return
		}
	}
	snap := c.Path.Snapshot()
	floor := snap.Config(c.Load).Load.FloorW
	if c.onOff() {
		// An on/off load's floor is its on draw, and it is left off.
		floor = 0
	}
	c.send(snap, floor)
	c.cur = floor
	if c.ctx.Err() != nil {
		// Stopping: the floor is given one poll to be sent, no more.
		c.Sleep(c.poll)
		return
	}
	limit := c.clk.Now().Add(c.cfg.ResponseTime() + c.report)
	for c.clk.Now().Before(limit) {
		c.Sleep(c.poll)
		snap = c.Path.Snapshot()
		rep, _ := snap.Report(c.Load)
		c.send(snap, floor)
		if rep.Link.IsZero() || len(rep.Conditions) > 0 {
			return
		}
		if d := rep.Draw; !d.Received.IsZero() && d.Value <= floor+c.tolW() {
			return
		}
	}
}

// foundRunning is whether a continuous load held running by the gate's record
// may be above its floor, so that commanding the floor lowers it and starts
// nothing (REQ-COMMISSIONING-CHECK-001.C3): the command in force on it is
// above the floor, whatever its draw reads, or no fresh draw shows it at or
// below the floor. A load the record holds stopped is commanded nothing. An
// on/off load's floor is its on draw.
func (c *check) foundRunning() bool {
	snap := c.Path.Snapshot()
	rep, ok := snap.Report(c.Load)
	cfg := snap.Config(c.Load)
	if !ok || cfg.Kind == core.KindOnOff {
		return false
	}
	running, inForceW := c.Path.Running(c.Load, snap)
	floor := cfg.Load.FloorW + eps
	return running && (inForceW > floor || !cfg.DrawFresh(rep.Draw, snap.Time()) || rep.Draw.Value > floor)
}

// pollAtEnd waits one poll of the wait to switch the load off, the check
// having reached its result: it reads nothing into the findings, and ends the
// wait only where the caller ends the check.
func (c *check) pollAtEnd() error {
	if err := c.ended(); err != nil {
		return err
	}
	c.Sleep(c.poll)
	return nil
}
