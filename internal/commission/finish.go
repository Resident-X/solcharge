package commission

import (
	"math"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/state"
)

// Finisher finishes a check whose sweep a limit stopped short: it measures the
// part of the range not reached once control commands the load that far in any
// case, without the installer acting and without the load ever being run for
// the purpose. It only watches: each decision hands it what the gate passed
// and what each load and the site reported, and it never commands anything. A
// step is observed when control passes a command into the unreached part,
// above the level reached so far, after a baseline pair like the check's, and
// holds it unchanged for as long as the check would hold the step; it is
// judged by the check's own judgement ([stepJudge]) and the result is
// appended to the load's kept check and kept through the same keep path the
// check's is (REQ-COMMISSIONING-CHECK-001.C11, DEC-LIMIT-CUT-SWEEP-STILL-PASSES,
// DEC-STATE-IN-ONE-ATOMIC-FILE). A step control changes before it is judged,
// or that a limit, a lost link or stale data interrupts, is dropped unjudged,
// with no finding.
type Finisher struct {
	o  FinisherOptions
	mu sync.Mutex
	by map[string]*watch
	// protected is whether the state file at creation must not be replaced;
	// read once there, never on the decision path (OBL-SAFETY-001.C11).
	protected bool
}

// FinisherOptions are what a finisher runs on.
type FinisherOptions struct {
	// Passes holds the kept checks; a result is appended to the load's there.
	Passes *Coverage
	// Path is the load interface, read for each load's declaration and the
	// tuning.
	Path *load.Path
	// Dir is the state directory: a state file there that must not be
	// replaced, as found when the finisher is created, stops a result being
	// kept. It is read once, at creation, so no decision waits on the disk.
	Dir string
	// Keep hands the state file's writer the whole commissioning section,
	// off the decision path; nil keeps nothing.
	Keep func(Section) error
	// ConfigPath is the installation configuration file, named in the adopt
	// command a proposal is reported with.
	ConfigPath string
	// Ended, where set, is told how a load's kept check now stands once a
	// measurement changed it: what it failed on in plain words, with the
	// proposal it carries named, empty for a pass. It is called on the
	// decision path and must not block.
	Ended func(load, failure string)
}

// NewFinisher is a finisher on the given options.
func NewFinisher(o FinisherOptions) *Finisher {
	f := &Finisher{o: o, by: map[string]*watch{}}
	if o.Dir != "" {
		// DEC-STATE-IN-ONE-ATOMIC-FILE: a state file that must not be
		// replaced is never written over, nor is the load's pass changed.
		_, _, err := Read(o.Dir)
		f.protected = state.Protected(err)
	}
	return f
}

// watchKeep bounds how many readings of each kind a load's watch holds.
const watchKeep = 64

// watch is what the finisher holds of one load between decisions.
type watch struct {
	samples []sample
	grids   []site.Reading
	// cmd is the level control last passed and since when; set says there is
	// one.
	cmd   float64
	cmdAt time.Time
	set   bool
	pend  *pending
}

// phases of a step being observed.
const (
	phaseRespond  = iota // waiting for the load's draw at the response time
	phaseLater           // it was off the level then: waiting for it to settle
	phaseGrid            // waiting for the grid measurement after it settled
	phaseRunState        // comparing the run state the load reports with its draw
)

// pending is a step being observed.
type pending struct {
	checkedAt  time.Time // the check it finishes
	link       time.Time
	cmdW       float64
	top        bool // whether the command is at the top of the range
	t0         time.Time
	before     site.Reading
	gridBefore site.Reading
	j          stepJudge
	st         Step
	got        site.Reading
	settled    site.Reading
	findings   []Finding
	phase      int
	phaseAt    time.Time
	basis      Basis
}

// Passed is told, after each decision's commands were passed, what each load
// the loop commanded was passed and what it and the site reported at the
// decision (the loop's hook after the command gate). It never blocks the
// decision: a result is handed to the state file's writer, which writes it on
// its own goroutine.
func (f *Finisher) Passed(snap load.Snapshot, issued []load.Issued, passed []load.Passed) {
	seen := map[string]bool{}
	f.mu.Lock()
	defer f.mu.Unlock()
	for k, p := range passed {
		if k >= len(issued) {
			break
		}
		name := issued[k].Load
		seen[name] = true
		f.observe(snap, name, p)
	}
	for name, w := range f.by {
		if !seen[name] {
			// A load no decision commanded (under a check, say) is not observed.
			w.pend, w.set = nil, false
		}
	}
}

func (f *Finisher) watchOf(name string) *watch {
	w := f.by[name]
	if w == nil {
		w = &watch{}
		f.by[name] = w
	}
	return w
}

// record keeps the newest draw reading and grid measurement, a bounded few.
func (w *watch) record(d, g site.Reading) {
	if !d.Received.IsZero() && (len(w.samples) == 0 || d.Received.After(w.samples[len(w.samples)-1].at)) {
		w.samples = append(w.samples, sample{at: d.Received, drawW: d.Value})
		if len(w.samples) > watchKeep {
			w.samples = w.samples[len(w.samples)-watchKeep:]
		}
	}
	if !g.Received.IsZero() && (len(w.grids) == 0 || g.Received.After(w.grids[len(w.grids)-1].Received)) {
		w.grids = append(w.grids, g)
		if len(w.grids) > watchKeep {
			w.grids = w.grids[len(w.grids)-watchKeep:]
		}
	}
}

// track notes the level control commands (nothing but a level that was sent
// is one) and whether it changed, with the time the one before took effect.
func (w *watch) track(p load.Passed, now time.Time) (cmdW float64, level, changed bool, prevSince time.Time, haveBefore bool) {
	cmd := p.Command()
	level = cmd.Kind == load.Level
	if level {
		cmdW = cmd.W
	}
	changed = !w.set || math.Abs(cmdW-w.cmd) > eps
	prevSince = w.cmdAt
	haveBefore = w.set
	if changed {
		w.cmd, w.cmdAt, w.set = cmdW, now, true
	}
	return
}

// dropIfStale drops a step being observed, unjudged and with no finding, when
// a command control changed, a new check came, a link was established again or
// data went stale before it was judged.
func (w *watch) dropIfStale(eligible, changed bool, rec Record, rep load.Report) {
	if w.pend != nil && (!eligible || changed || !w.pend.checkedAt.Equal(rec.CheckedAt) || !rep.Link.Equal(w.pend.link)) {
		w.pend = nil
	}
}

// observe takes one load's decision.
func (f *Finisher) observe(snap load.Snapshot, name string, p load.Passed) {
	w := f.watchOf(name)
	now := snap.Time()
	rep, ok := snap.Report(name)
	entry, known := f.o.Path.Entry(name)
	if !ok || !known || p.Held() {
		w.pend, w.set = nil, false
		return
	}
	cfg, in := snap.Config(name), snap.Inputs(name)
	w.record(rep.Draw, in.Site.Grid)
	cmdW, level, changed, prevSince, haveBefore := w.track(p, now)
	rec, kept := f.o.Passes.Get(name)
	covered, _ := f.o.Passes.Covers(name, rep)
	eligible := kept && covered && rec.Passed && rec.Unreached != nil && cfg.Kind != core.KindOnOff && level &&
		interruptedBy(entry.Declaration, cfg, in, rep, now) == ""
	w.dropIfStale(eligible, changed, rec, rep)
	if w.pend == nil {
		if !eligible || !changed || !haveBefore {
			return
		}
		if w.pend = begin(w, cfg, rep, rec, entry.Declaration, f.o.Path.Tuning(), cmdW, prevSince, now); w.pend == nil {
			return
		}
	}
	w.pend.basis = basisOf(f.o.Path, name, entry, cfg)
	f.advance(name, w, cfg, rep, entry.Declaration, now)
}

// interruptedBy says what interrupts the observation of a step: the load's
// link lost, a condition on it, a role its declaration says it reports that it
// does not, a load that cannot take power, or stale data, the check's own list
// (REQ-COMMISSIONING-CHECK-001.C3).
func interruptedBy(decl device.Declaration, cfg core.Config, in core.Inputs, rep load.Report, now time.Time) string {
	switch {
	case rep.Link.IsZero():
		return "the load has no link"
	case len(rep.Conditions) > 0:
		return "the load reported a condition"
	case !rep.Available:
		return "the load cannot take power"
	case silentRole(decl, rep) != "":
		return "the load stopped reporting its " + silentRole(decl, rep)
	case !cfg.SiteFresh(in.Site, now):
		return "the site measurement is stale"
	case !cfg.DrawFresh(rep.Draw, now):
		return "the load's draw reading is stale"
	}
	return ""
}

// begin starts observing a step control has just commanded into the unreached
// part, where a baseline pair exists: a grid measurement taken once the level
// before had had its response time, bracketed by two reports of the load that
// agree, as the check takes its baseline (REQ-COMMISSIONING-CHECK-001.C7). It
// gives nil where the command is not above the level reached and within the
// top of the range, or no baseline exists: the step is then never judged.
func begin(w *watch, cfg core.Config, rep load.Report, rec Record, decl device.Declaration, t config.Tuning, cmdW float64, prevSince, now time.Time) *pending {
	step := cfg.StepW()
	if !(step > 0) {
		return nil
	}
	expected := wholeStep(cmdW, step)
	top := math.Min(rec.Unreached.ToW, cfg.CeilingW())
	floor := cfg.Load.FloorW
	topLevel := floor + math.Floor((top-floor)/step+eps)*step
	if !(expected > rec.Unreached.FromW+eps) || cmdW > top+eps {
		return nil
	}
	steady := prevSince.Add(cfg.ResponseTime())
	var before, gridBefore site.Reading
	found := false
	for i := len(w.grids) - 1; i >= 0 && !w.grids[i].Received.Before(steady); i-- {
		if w.grids[i].Received.After(now) {
			continue
		}
		var bracket []sample
		for _, s := range w.samples {
			if !s.at.After(now) {
				bracket = append(bracket, s)
			}
		}
		if s, ok := baselinePair(bracket, w.grids[i].Received, cfg.StepW()); ok {
			before, gridBefore, found = site.Reading{Value: s.drawW, Received: s.at}, w.grids[i], true
			break
		}
	}
	if !found {
		return nil
	}
	n := len(rec.Steps) + 1
	return &pending{checkedAt: rec.CheckedAt, link: rep.Link, cmdW: cmdW, top: cmdW >= topLevel-eps, t0: now,
		before: before, gridBefore: gridBefore, phaseAt: now,
		st: Step{RequestedW: cmdW, CommandedW: cmdW, ExpectedW: expected},
		j: stepJudge{n: n, expectedW: expected, tolW: stepTolW(cfg), siteTolW: t.CommissionSiteToleranceW,
			resp: cfg.ResponseTime(), resolution: resolutionKey(decl), report: t.ReportInterval}}
}

// resolutionKey is the key of a load's entry that states its resolution, in
// the unit the load is commanded in.
func resolutionKey(decl device.Declaration) string {
	if decl.Unit == device.Watts {
		return "resolution_w"
	}
	return "resolution_a"
}

// advance takes a step being observed as far as the readings so far allow:
// the draw at the first reading once the response time has passed, the later
// reading where that was off the level, the grid measurement after it, and
// the run state the load reports. It ends in a result once all were judged.
func (f *Finisher) advance(name string, w *watch, cfg core.Config, rep load.Report, decl device.Declaration, now time.Time) {
	pd := w.pend
	j := pd.j
	for {
		switch pd.phase {
		case phaseRespond:
			after := pd.t0.Add(j.resp)
			// The check's own window: a reading after the response time and no
			// later than the bound it waits to (REQ-COMMISSIONING-CHECK-001.C11).
			limit := after.Add(2 * j.report)
			got, ok := firstSample(w.samples, func(s sample) bool { return s.at.After(pd.t0) && !s.at.Before(after) && !s.at.After(limit) })
			if !ok {
				if !now.After(after.Add(2 * j.report)) {
					return
				}
				pd.findings = append(pd.findings, j.noDraw())
				pd.phase, pd.phaseAt = phaseRunState, now
				continue
			}
			pd.got = site.Reading{Value: got.drawW, Received: got.at}
			pd.st.MeasuredW = got.drawW
			if j.follows(got.drawW) {
				pd.st.Followed, pd.settled, pd.phase = true, pd.got, phaseGrid
			} else {
				pd.phase = phaseLater
			}
		case phaseLater:
			bound := pd.t0.Add(j.settleBound())
			later, ok := firstSample(w.samples, func(s sample) bool {
				return s.at.After(pd.got.Received) && !s.at.After(bound) && math.Abs(s.drawW-j.expectedW) <= j.tolW+eps
			})
			switch {
			case ok:
				pd.settled = site.Reading{Value: later.drawW, Received: later.at}
				pd.findings = append(pd.findings, j.slow(pd.got.Value, pd.t0, later.at))
			case now.After(bound):
				last := pd.got
				for _, s := range w.samples {
					if !s.at.After(bound) && s.at.After(last.Received) {
						last = site.Reading{Value: s.drawW, Received: s.at}
					}
				}
				pd.settled = last
				pd.findings = append(pd.findings, j.coarse(pd.got.Value, last.Value))
			default:
				return
			}
			pd.phase = phaseGrid
		case phaseGrid:
			if pd.settled.Received.IsZero() {
				pd.phase, pd.phaseAt = phaseRunState, now
				continue
			}
			var grid site.Reading
			for _, g := range w.grids {
				if !g.Received.Before(pd.settled.Received) {
					grid = g
					break
				}
			}
			switch {
			case !grid.Received.IsZero():
				if fd, bad := j.site(&pd.st, pd.settled.Value-pd.before.Value, grid.Value-pd.gridBefore.Value); bad {
					pd.findings = append(pd.findings, fd)
				}
			case now.After(pd.settled.Received.Add(cfg.Site.Grid.MaxAge)):
				pd.findings = append(pd.findings, j.noGrid())
			default:
				return
			}
			pd.phase, pd.phaseAt = phaseRunState, now
		default:
			if decl.Reports("run state") {
				agrees, running := runStateAgrees(rep.RunState, rep.Draw, cfg.Load.FloorW, j.tolW)
				if !agrees {
					if !now.After(pd.phaseAt.Add(2 * j.report)) {
						return
					}
					pd.findings = append(pd.findings, runStateFinding(j.n, rep.RunState, rep.Draw, running))
				}
			}
			w.pend = nil
			f.finish(name, pd)
			return
		}
	}
}

// firstSample is the first reading that match accepts.
func firstSample(ss []sample, match func(sample) bool) (sample, bool) {
	for _, s := range ss {
		if match(s) {
			return s, true
		}
	}
	return sample{}, false
}

// finish appends a judged step and its findings to the load's kept check, in
// place of it, and keeps the result as the check's own is kept: the unreached
// range now starts at the level judged and is gone once the top of the range
// was; the check passes unless the check's own rule would fail it now; its
// checked time and its other results stand
// (REQ-COMMISSIONING-CHECK-001.C11).
func (f *Finisher) finish(name string, pd *pending) {
	if f.protected {
		return
	}
	var kept Record
	sec, ok := f.o.Passes.Update(name, func(r Record) (Record, bool) {
		if !r.CheckedAt.Equal(pd.checkedAt) || !r.Passed || r.Unreached == nil {
			return r, false
		}
		st := pd.st
		st.MeasuredAt = pd.settled.Received
		r.Steps = append(append([]Step{}, r.Steps...), st)
		r.Findings = append(append([]Finding{}, r.Findings...), pd.findings...)
		u := *r.Unreached
		u.FromW = math.Max(u.FromW, pd.cmdW)
		r.Unreached = &u
		if pd.top {
			r.Unreached = nil
		}
		r.Passed = r.FailSafe.Observed && len(r.Findings) == 0
		// The proposal is built again from every finding the load's record
		// holds, so a response time the check measured is not lost
		// (REQ-COMMISSIONING-CHECK-001.C4).
		r.Proposal, r.Faults = Propose(name, r, pd.basis)
		kept = r
		return r, true
	})
	if ok && f.o.Keep != nil {
		_ = f.o.Keep(sec) // the loop reports a failure to write as it happens
	}
	if ok && f.o.Ended != nil {
		f.o.Ended(name, kept.FailureWith(f.o.ConfigPath))
	}
}
