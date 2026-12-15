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
	// a device protection to allow a start.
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
	}
	err := c.run()
	c.finish()
	c.rec.CheckedAt = c.clk.Now()
	c.rec.Passed = err == nil && len(c.rec.Findings) == 0 && c.rec.FailSafe.Observed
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
	e0, ok := c.freshEnergy()
	if !ok {
		return c.end(KindNoReading, "the load has reported no cumulative energy, so its energy cannot be checked")
	}
	c.energy0 = e0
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
	return c.checkEnergy()
}

// levels are the levels the sweep steps through above the floor, in watts: its
// smallest step above the floor, then evenly spread steps to the top of the
// configured range, each a whole step of the load.
func (c *check) levels() []float64 {
	floor, step, top := c.cfg.Load.FloorW, c.cfg.Control.StepW, c.cfg.MaxW()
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
		return c.end(KindInterrupted, "the check was stopped: %v", err)
	}
	c.Sleep(c.poll)
	snap := c.Path.Snapshot()
	if err := c.observe(snap); err != nil {
		return err
	}
	if c.refreshing && c.cur > 0 {
		p := c.send(snap, c.cur)
		if w := p.Command().W; w < c.cur-eps {
			return c.end(KindInterrupted, "the gate lowered the held command from %.0f W to %.0f W (%s)", c.cur, w, p.Reason())
		}
	}
	return nil
}

// send passes a level through the gate, on the snapshot given.
func (c *check) send(snap load.Snapshot, w float64) load.Passed {
	return c.Path.Pass([]load.Issued{{Load: c.Load, Command: load.Command{Kind: load.Level, W: w}}}, snap, nil)[0]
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
		why = notReady(rep, cfg, in, snap.Time())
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

// notReady says what keeps a load from being checked, empty where nothing
// does.
func notReady(rep load.Report, cfg core.Config, in core.Inputs, now time.Time) string {
	var why []string
	for _, cond := range rep.Conditions {
		why = append(why, cond.Cause)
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

// waitExpired is whether a load held off by its device protection has waited
// longer than its minimum off time and two report intervals, the bound on the
// wait for a start (REQ-COMMISSIONING-CHECK-001.C1).
func waitExpired(waited, minOff, report time.Duration) bool {
	return waited > waitBound(minOff, report)
}

// waitBound is the longest a start may be waited for: the minimum off time and
// two report intervals. A variable only so a test can shorten it.
var waitBound = func(minOff, report time.Duration) time.Duration { return minOff + 2*report }

// wholeStep is w rounded down to a whole number of steps.
func wholeStep(w, step float64) float64 {
	if !(step > 0) {
		return w
	}
	return math.Floor(w/step+eps) * step
}

// waitProtection handles a start the gate refused with the load's device
// protection, which is the gate's own judgement that the load is stopped (at
// the first start or after the fail-safe stop): it keeps the load off, lets
// the next report arrive and has the caller offer the level again, until the
// protection allows it, within the bound (REQ-PROTECTION-STATE-UNKNOWN-001.C2,
// REQ-COMMISSIONING-CHECK-001.C1).
func (c *check) waitProtection(waitFrom *time.Time, t0 time.Time) error {
	minOff := time.Duration(c.rec.Entry.MinOff)
	if waitFrom.IsZero() {
		*waitFrom = t0
		if c.Notify != nil {
			c.Notify(fmt.Sprintf("load %s: waiting for its minimum off time of %s before starting it, for at most %s; interrupting the command ends the check without starting the load",
				c.Load, minOff.Round(time.Second), waitBound(minOff, c.report).Round(time.Second)))
		}
	}
	if waited := t0.Sub(*waitFrom); waitExpired(waited, minOff, c.report) {
		return c.end(KindNotReady, "a device protection did not allow the load to start within %s (its minimum off time of %s and two report intervals)",
			waited.Round(time.Second), minOff)
	}
	return c.tick()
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
		p = c.send(snap, w)
		if p.Reason() != load.ReasonProtection {
			break
		}
		if err := c.waitProtection(&waitFrom, t0); err != nil {
			return false, err
		}
	}
	n := len(c.rec.Steps) + 1
	resp := c.cfg.Control.ResponseTime
	st := Step{RequestedW: w, CommandedW: p.Command().W}
	limit := limitName(p.Reason())
	switch {
	case p.Held() || p.Reason() != "" && limit == "" && p.Reason() != load.ReasonHeldAtFloor:
		return false, c.end(KindInterrupted, "step %d was not commanded: the gate gave %s", n, p.Reason())
	case limit != "":
		st.HeldBackBy, held = limit, true
	}
	if cmd := p.Command(); cmd.Kind != load.Level || cmd.W <= c.cur+eps {
		// A limit held the step at the level already held, or off: nothing
		// new was commanded, so there is nothing to compare.
		c.rec.Steps = append(c.rec.Steps, st)
		c.unreached(st.HeldBackBy)
		return true, nil
	}
	c.cur, c.started = st.CommandedW, true
	c.reached = max(c.reached, c.cur)
	st.ExpectedW = wholeStep(st.CommandedW, c.cfg.Control.StepW)
	tol := c.cfg.Control.StepW
	after := t0.Add(resp)
	// The first reading taken once the response time has passed.
	got, err := c.await(t0, after, after.Add(2*c.report))
	if err != nil {
		return false, err
	}
	settled := got
	switch {
	case got.Received.IsZero():
		c.find(KindNoReading, n, 0, "step %d: no reading of the load's draw arrived after the response time of %s", n, resp)
	case math.Abs(got.Value-st.ExpectedW) <= tol+eps:
		st.Followed, st.MeasuredW = true, got.Value
	default:
		st.MeasuredW = got.Value
		later, err := c.awaitLevel(t0, st.ExpectedW, tol, t0.Add(3*resp+2*c.report))
		if err != nil {
			return false, err
		}
		if later.Received.IsZero() {
			last := c.rep.Draw
			c.find(KindCoarseResolution, n, last.Value, "step %d: the load settled at %.0f W, not the commanded %.0f W within the resolution of %.0f W (at the response time it drew %.0f W); if the device cannot be commanded this finely, state its resolution with %s in the load's entry of the installation configuration",
				n, last.Value, st.ExpectedW, tol, got.Value, c.key("resolution"))
			settled = last
		} else {
			settled = later
			took := (later.Received.Sub(t0) + time.Second - 1).Truncate(time.Second)
			c.find(KindSlowResponse, n, got.Value, "step %d: the load drew %.0f W when the response time of %s had passed, not the commanded %.0f W; it reached it only after %s; if the device responds this slowly, state a response time of at least %s with response_time in the load's entry of the installation configuration",
				n, got.Value, resp, st.ExpectedW, took, took)
		}
	}
	// The site's grid measurement across the same change.
	if !settled.Received.IsZero() {
		grid, err := c.awaitGrid(settled.Received, settled.Received.Add(c.cfg.Site.Grid.MaxAge))
		if err != nil {
			return false, err
		}
		if grid.Received.IsZero() {
			c.find(KindNoReading, n, 0, "step %d: no grid measurement arrived after the change", n)
		} else {
			st.LoadChangeW, st.SiteChangeW = settled.Value-before.Value, grid.Value-gridBefore.Value
			st.SiteAgrees = math.Abs(st.SiteChangeW-st.LoadChangeW) <= c.siteTolW
			if !st.SiteAgrees {
				c.find(KindSiteDisagrees, n, st.LoadChangeW, "step %d: the load's reported draw changed by %.0f W but the site's grid measurement changed by %.0f W, further apart than the configured %.0f W",
					n, st.LoadChangeW, st.SiteChangeW, c.siteTolW)
			}
		}
	}
	c.rec.Steps = append(c.rec.Steps, st)
	if held {
		c.unreached(st.HeldBackBy)
	}
	return held, nil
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
			if s, ok := baselinePair(c.samples, c.grids[i].Received, c.cfg.Control.StepW); ok {
				return site.Reading{Value: s.drawW, Received: s.at}, c.grids[i], nil
			}
		}
		if c.clk.Now().After(limit) {
			if c.grid.Received.IsZero() || c.grid.Received.Before(since) {
				return site.Reading{}, site.Reading{}, c.end(KindNotReady, "no site measurement arrived within %s to take the baseline of the step from; check the site's measurement", bound.Round(time.Second))
			}
			return site.Reading{}, site.Reading{}, c.end(KindNotReady, "the load's reported draw did not settle across a site measurement within %s: its reports either side of one differed by more than the resolution of %.0f W; check that the load is drawing steadily and reporting its draw",
				bound.Round(time.Second), c.cfg.Control.StepW)
		}
		if err := c.tick(); err != nil {
			return site.Reading{}, site.Reading{}, err
		}
	}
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
	c.rec.Unreached = &Unreached{FromW: c.reached, ToW: c.cfg.MaxW(), Limit: limit}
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
	band := cfg.Control.StepW / 2
	if c.cur <= cfg.Load.FailSafeW+band {
		return c.end(KindFailSafe, "the smallest step above the floor (%.0f W) is no higher than what the device draws under its fail-safe (%.0f W), so engaging cannot be seen", c.cur, cfg.Load.FailSafeW)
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
		if d := c.rep.Draw; !d.Received.Before(from) && d.Value <= cfg.Load.FailSafeW+band {
			// The device's fail-safe has taken the load off what the check held it
			// at: a stopped load has nothing to refresh, and its restart is a start.
			c.cur = 0
			c.rec.FailSafe = FailSafe{Observed: true, After: Duration(d.Received.Sub(from).Round(time.Second)), DrawW: d.Value}
			return nil
		}
		if c.clk.Now().After(limit) {
			c.find(KindFailSafe, 0, c.rep.Draw.Value, "the load did not reach its device fail-safe (%.0f W or less) within the declared %s after refreshing stopped; it still drew %.0f W",
				cfg.Load.FailSafeW, cfg.Load.FailSafeTime, c.rep.Draw.Value)
			return errEnded
		}
	}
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
	c.rec.Energy = Energy{ReportedWh: reported, IntegratedWh: integral}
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
// the load is given the time to follow where the check was not stopped.
func (c *check) finish() {
	_ = c.Path.StopRefresh(c.Load, false)
	c.refreshing = false
	if !c.started {
		return
	}
	snap := c.Path.Snapshot()
	floor := snap.Config(c.Load).Load.FloorW
	c.send(snap, floor)
	c.cur = floor
	if c.ctx.Err() != nil {
		// Stopping: the floor is given one poll to be sent, no more.
		c.Sleep(c.poll)
		return
	}
	limit := c.clk.Now().Add(c.cfg.Control.ResponseTime + c.report)
	for c.clk.Now().Before(limit) {
		c.Sleep(c.poll)
		snap = c.Path.Snapshot()
		rep, _ := snap.Report(c.Load)
		c.send(snap, floor)
		if rep.Link.IsZero() || len(rep.Conditions) > 0 {
			return
		}
		if d := rep.Draw; !d.Received.IsZero() && d.Value <= floor+snap.Config(c.Load).Control.StepW {
			return
		}
	}
}
