package core_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/onoff"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// The fields a tick sets afresh, as [core.State] documents them: on a
// connected tick, and on a lost one. Every other field is carried forward.
var (
	connectedResets = []string{"Command", "Run", "Window", "Control", "Protect", "LimitCap", "PeakCap", "Given", "StepW", "CommandedAt",
		"Available", "AbsentSince", "LostSince", "LostCountedW", "SentAt", "SelfStopped", "SelfStops",
		"SelfStopPending", "StopSatisfied", "ByHeadroom"}
	lostResets = []string{"LimitCap", "PeakCap", "LostSince", "Protect", "Restart", "Control", "LostCountedW", "SelfStopPending"}
	// On a connected tick from a load that runs, confirmed on fresh data, the
	// rules of the rule-specific fields can fire, so each of these is set
	// afresh by its own rule: fresh data ends the stale stretch (StaleSince);
	// the pending restart commands the floor and is spent (Restart), which
	// reduces the load from 2000 W (ReducedAt); a load that follows its
	// command is responding (NotResponding); and the fresh draw is the latest
	// (DrawW), which an ended underdraw cap's memory follows too (CapClaim).
	// Every other field is still carried forward.
	runningFreshResets = append(append([]string(nil), connectedResets...),
		"StaleSince", "Restart", "ReducedAt", "Missed", "MissedMarginW", "NotResponding", "DrawW", "CapClaim")
)

// everyFieldSet is a previous state, at now, with every field set to a
// non-zero value: by hand where the value must make sense to the decision
// step, and by reflection for any field of a plain kind added later.
func everyFieldSet(t *testing.T, now time.Time) core.State {
	t.Helper()
	prev := core.State{
		Command: core.Level(2000),
		Run:     site.Run{Start: now.Add(-time.Minute), Last: now.Add(-10 * time.Second)},
		Window:  site.Window{Samples: []site.Sample{{At: now.Add(-10 * time.Second), W: 2500, Mean: 2500}}},
		Control: continuous.State{Commands: []continuous.Commanded{{At: now.Add(-2 * time.Minute), W: 2000}}},
		OnOff:   onoff.State{Learned: 1800, Runs: []float64{1790, 1810, 1800}},
		// Within the stale grace, so stale data holds rather than stops.
		StaleSince: now.Add(-30 * time.Second),
		Protect: protect.State{Begun: coretest.T0, Known: true, Running: true, StartedAt: coretest.T0,
			Seen: protect.Running},
		LimitCap:      continuous.CapStretch{OverSince: now.Add(-time.Minute)},
		Given:         []core.Reduction{{At: now.Add(-2 * time.Minute), W: 2000}},
		PeakCap:       continuous.CapStretch{OverSince: now.Add(-time.Minute)},
		AutoStoppedAt: coretest.At(time.Minute),
		StepW:         200,
		ReducedAt:     now.Add(-time.Minute), Alternative: true,
		LostSince: now.Add(-time.Minute), CommandedAt: now.Add(-2 * time.Minute), LostCountedW: 1400,
		Restart:   core.BindingFault,
		Available: true, SessionStart: coretest.T0, AbsentSince: now.Add(-time.Second),
		SentAt:  now.Add(-2 * time.Minute),
		Retries: 1, RetriedAt: now.Add(-3 * time.Minute), NotResponding: true,
		SelfStopped: true, SelfStops: []time.Time{now.Add(-time.Minute)}, SelfStopPending: true, StopSatisfied: true,
		DrawW: 1900, DrawSeen: true,
		CapClaim: core.CapClaim{Held: true, CappedW: 9000, HighW: 1600},
		Link:     coretest.T0,
	}
	v := reflect.ValueOf(&prev).Elem()
	for i := range v.NumField() {
		f, name := v.Field(i), v.Type().Field(i).Name
		if !f.IsZero() {
			continue
		}
		switch f.Kind() {
		case reflect.Bool:
			f.SetBool(true)
		case reflect.Float32, reflect.Float64:
			f.SetFloat(1)
		case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
			f.SetInt(1)
		case reflect.String:
			f.SetString("set")
		default:
			t.Fatalf("State.%s is zero: give it a non-zero value here", name)
		}
	}
	// A cap's memory is of the session it is in.
	prev.CapClaim.Session = prev.SessionStart
	return prev
}

// persists checks, field by field, that next keeps every field of prev not on
// the list of fields the tick sets afresh.
func persists(t *testing.T, path string, prev, next core.State, resets []string) {
	t.Helper()
	p, n := reflect.ValueOf(prev), reflect.ValueOf(next)
	listed := map[string]bool{}
	for _, name := range resets {
		if _, ok := p.Type().FieldByName(name); !ok {
			t.Errorf("%s: %s is listed as set afresh but is no field of the state", path, name)
		}
		listed[name] = true
	}
	for i := range p.NumField() {
		name := p.Type().Field(i).Name
		if listed[name] {
			continue
		}
		if !reflect.DeepEqual(n.Field(i).Interface(), p.Field(i).Interface()) {
			t.Errorf("%s: State.%s was %v and is now %v; a tick keeps it unless it is listed as set afresh",
				path, name, p.Field(i).Interface(), n.Field(i).Interface())
		}
	}
}

// DEC-LAYERED-PURE-DECISION-CORE: the decision step's memory carries every
// field forward across a tick, on the ordinary path and the lost-load path
// alike, unless the tick sets it afresh: a field added to the state persists
// without being listed, and none is silently dropped. On the ordinary tick
// the load reports again after a lost stretch with its measurements stale,
// and a stop request turns it off; on the lost tick it has not reported for
// longer than the loss bound; on the third it runs, confirmed on fresh data, so
// the rule-specific fields meet a tick on which their rules can fire.
func TestEveryStateFieldPersistsUnlessSetAfresh(t *testing.T) {
	now := coretest.At(10 * time.Minute)
	for _, c := range []struct {
		path   string
		in     core.Inputs
		resets []string
	}{
		{"connected", core.Inputs{Available: true, RunState: protect.Running, LastReport: now, FailSafeConfirmed: true,
			Request: core.Request{Kind: core.RequestStop}}, connectedResets},
		{"lost", core.Inputs{Available: true, LastReport: now.Add(-2 * time.Minute), FailSafeConfirmed: true},
			lostResets},
		{"connected, running and confirmed on fresh data", runningFresh(now), runningFreshResets},
	} {
		prev := everyFieldSet(t, now)
		chk := safetycheck.New(t)
		chk.StartFrom(prev.Command, prev.SentAt)
		_, next := chk.Decide(coretest.Cfg, c.in, prev, now)
		persists(t, c.path, prev, next, c.resets)
	}
}

// runningFresh is fresh inputs at now from a load that runs at its commanded
// 2000 W, a fresh draw confirming it, with nothing requested.
func runningFresh(now time.Time) core.Inputs {
	in := coretest.Fresh(now)
	in.RunState, in.LoadDraw = protect.Running, coretest.R(2000, now)
	in.Site.Grid = coretest.R(-500, now)
	return in
}
