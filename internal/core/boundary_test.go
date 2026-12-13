package core_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// boundaryCtl is the controller's configuration as the decision step sets it.
func boundaryCtl() continuous.Config {
	ctl := coretest.Cfg.Control
	ctl.FloorW, ctl.Site = coretest.Cfg.Load.FloorW, coretest.Cfg.Site
	return ctl
}

// decideAt is one decision, through the safety check, of a load the core
// commanded at cmdW at change, with prev's other fields, on inputs fresh at
// now with the load drawing drawW measured at now.
func decideAt(t *testing.T, cfg core.Config, prev core.State, change, now time.Time, drawW float64,
	edit func(*core.Inputs)) (core.Decision, core.State) {
	t.Helper()
	chk := safetycheck.New(t)
	chk.StartFrom(prev.Command, change)
	in := coretest.Fresh(now)
	in.LoadDraw = coretest.R(drawW, now)
	if edit != nil {
		edit(&in)
	}
	return chk.Decide(cfg, in, prev, now)
}

// REQ-CHANGE-CONFIRMATION-001.C1, OBL-SAFETY-001.C2: every rule that asks
// whether a change has had its response time reads the one shared test, so a
// measurement just before, exactly at and just after the response time is
// judged the same way by all of them: only one taken strictly more than the
// response time after the change shows the load's response.
func TestEveryRuleReadsTheResponseTimeBoundaryAlike(t *testing.T) {
	ctl := boundaryCtl()
	rt := ctl.ResponseTime
	change := coretest.At(5 * time.Minute)
	record := []continuous.Commanded{{At: change.Add(-time.Minute), W: 1000}, {At: change, W: 2000}}
	for _, off := range []struct {
		name string
		d    time.Duration
	}{{"just before", rt - time.Nanosecond}, {"exactly at", rt}, {"just after", rt + time.Nanosecond}} {
		at := change.Add(off.d)
		want := ctl.Responded(change, at)
		if want != (off.d > rt) {
			t.Fatalf("%s: the shared test says %v, want strictly after the response time", off.name, want)
		}
		s := continuous.State{Commands: record[1:], ExcessKnown: true} // the change alone
		_, limit, _ := continuous.Command(ctl, continuous.Inputs{Draw: coretest.R(2000, at), DrawFresh: true,
			Grid: coretest.R(-3000, at), GridFresh: true}, 2000, continuous.State{Commands: record})
		learned := continuous.State{Commands: record}.Observe(ctl, 2000, coretest.R(2000, at), true, true, at)
		pruned := continuous.State{Commands: record}.Changed(ctl, at, 2000, 2500)

		// A load commanded at its floor that is measured not drawing is resumed
		// once it has left its commanded state.
		retry := coretest.Cfg
		retry.RetryInterval, retry.RetryCount = time.Minute, 2
		floor := retry.Load.FloorW
		resumed, _ := decideAt(t, retry, core.State{Command: core.Command{W: floor}, SentAt: change}, change, at, 0,
			func(in *core.Inputs) { in.AllowanceW, in.Site.Grid = floor, coretest.R(0, at) })

		// A load that has not followed a reduction, drawing above the band
		// around its command, is reduced by the declared alternative.
		alt := coretest.Cfg
		alt.Load.Alternative = true
		_, pursued := decideAt(t, alt, core.State{Command: core.Command{W: 2000}, ReducedAt: change, SentAt: change,
			Control: continuous.State{Commands: record}}, change, at, 3000, nil)

		for rule, got := range map[string]bool{
			"a measurement shows the response once it is past the change's span": !s.MidChange(ctl, at),
			"a command's response time has passed for the pairing's cap":         !s.Commanded(ctl, at).Settled.IsZero(),
			"a measurement confirms the last change":                             limit != continuous.Unconfirmed,
			"a measurement teaches the load's usual excess":                      learned.ExcessKnown,
			"a command it can no longer be drawing is pruned from the record":    len(pruned.Commands) == len(record),
			"a load not drawing has left its commanded state":                    resumed.Resume,
			"a load drawing above a reduction has not followed it":               pursued.Alternative,
		} {
			if got != want {
				t.Errorf("%s the response time: %q is %v, the shared test %v", off.name, rule, got, want)
			}
		}
	}
}

// OBL-SAFETY-001.C2, REQ-CHANGE-CONFIRMATION-001.C1: every rule that asks
// whether a load is drawing, or whether its draw is at a target, reads the one
// shared test of the tolerance, so a draw just inside, exactly at and just
// outside the tolerance is judged the same way by all of them: a load is
// drawing only strictly above the tolerance, and a draw within the tolerance
// of a target, edges included, is at that target.
func TestEveryRuleReadsTheToleranceBoundaryAlike(t *testing.T) {
	ctl := boundaryCtl()
	tol := ctl.ToleranceW
	change := coretest.At(5 * time.Minute)
	at := change.Add(ctl.ResponseTime + time.Second) // every change has had its response time
	record := []continuous.Commanded{{At: change, W: 2000}}

	for _, w := range []float64{tol - 1, tol, tol + 1} {
		want := ctl.Drawing(w)
		if want != (w > tol) {
			t.Fatalf("%v W: the shared test says drawing %v, want strictly above the %v W tolerance", w, want, tol)
		}
		_, first := decideAt(t, coretest.Cfg, core.State{}, change, at, w, nil)
		forgot := continuous.State{Commands: record, ExcessW: 50, ExcessKnown: true}.
			Observe(ctl, 2000, coretest.R(w, at), true, false, at)
		retry := coretest.Cfg
		retry.RetryInterval, retry.RetryCount = time.Minute, 2
		floor := retry.Load.FloorW
		entitled := func(in *core.Inputs) { in.AllowanceW, in.Site.Grid = floor, coretest.R(0, at) }
		resumed, _ := decideAt(t, retry, core.State{Command: core.Command{W: floor}, SentAt: change}, change, at, w,
			entitled)
		spent, _ := decideAt(t, retry, core.State{Command: core.Command{W: floor}, SentAt: change, Retries: 2,
			RetriedAt: change.Add(-time.Hour), NotResponding: true}, change, at, w, entitled)
		for rule, got := range map[string]bool{
			"its run state is running":                      first.Protect.Seen == protect.Running,
			"its usual excess is kept, not forgotten":       forgot.ExcessKnown,
			"it has not left its commanded state":           !resumed.Resume,
			"it is following a command again, not reported": !spent.Conditions.NotResponding,
		} {
			if got != want {
				t.Errorf("%v W: %q is %v, the shared test's drawing %v", w, rule, got, want)
			}
		}
	}

	const cmdW = 2000
	for _, w := range []float64{cmdW - tol - 1, cmdW - tol, cmdW - tol + 1, cmdW + tol - 1, cmdW + tol, cmdW + tol + 1} {
		band := ctl.Band(w, cmdW)
		wantBand := 0
		switch {
		case w < cmdW-tol:
			wantBand = -1
		case w > cmdW+tol:
			wantBand = 1
		}
		if band != wantBand {
			t.Fatalf("%v W against %v W: the shared test says %d, want %d, the edges within", w, cmdW, band, wantBand)
		}
		_, limit, _ := continuous.Command(ctl, continuous.Inputs{Draw: coretest.R(w, at), DrawFresh: true,
			Grid: coretest.R(-3000, at), GridFresh: true}, cmdW, continuous.State{Commands: record})
		seen := continuous.State{Commands: record}.Observe(ctl, cmdW, coretest.R(w, at), true, true, at)
		alt := coretest.Cfg
		alt.Load.Alternative = true
		_, pursued := decideAt(t, alt, core.State{Command: core.Command{W: cmdW}, ReducedAt: change, SentAt: change,
			Control: continuous.State{Commands: record}}, change, at, w, nil)
		later := site.Commands{HighW: cmdW + 500, Later: []site.Command{{At: change, W: cmdW}}, ToleranceW: tol}
		for rule, c := range map[string]struct{ got, want bool }{
			"a measurement confirms the last change":           {limit != continuous.Unconfirmed, band == 0},
			"a measurement teaches the load's usual excess":    {seen.ExcessKnown, band >= 0},
			"the load draws less than its command":             {!seen.UnderSince.IsZero(), band < 0},
			"the load has not followed a reduction":            {pursued.Alternative, band > 0},
			"the load has followed the reduction":              {pursued.ReducedAt.IsZero(), band <= 0},
			"a measurement after a reduction narrows the pair": {later.FollowedBy(at, w), band < 0},
		} {
			if c.got != c.want {
				t.Errorf("%s: %q is %v, the shared test's band %d", fmt.Sprintf("%v W against %v W", w, cmdW), rule,
					c.got, band)
			}
		}
	}
}
