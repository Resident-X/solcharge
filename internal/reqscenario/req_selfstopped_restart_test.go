package reqscenario_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// restartKinds are the control shapes a self-stopped load is proven for, each
// declaring a minimum off time (6 minutes) longer than a decision and than the
// start wait, so the protection, not the control, is what holds the restart.
func restartKinds() []struct {
	name  string
	setup rs.Setup
} {
	const minOff = "6m"
	return []struct {
		name  string
		setup rs.Setup
	}{
		{"continuous", rs.Setup{Protections: map[string]string{"min_off": minOff}}},
		{"on-off", rs.Setup{OnOff: true, Protections: map[string]string{"min_off": minOff}}},
	}
}

// runUp is a rig with the setup, run on a plentiful surplus until the load
// has started and run for longer than any minimum off or on time here.
func runUp(t *testing.T, s rs.Setup) *rs.Rig {
	t.Helper()
	r := rs.New(t, s)
	r.SetSurplus(3000)
	r.Run(15 * time.Minute)
	if r.DrawW() == 0 {
		t.Fatal("the load is not running on surplus")
	}
	return r
}

// firstRunAfter is the time, from the rig's epoch, of the first command to run
// the load delivered at or after from, and whether there was one.
func firstRunAfter(r *rs.Rig, from time.Duration) (time.Duration, bool) {
	for _, d := range r.Delivered() {
		if at := d.At.Sub(r.Epoch()); at >= from && d.W > 0 && !d.Kept {
			return at, true
		}
	}
	return 0, false
}

// REQ-SELF-STOPPED-LOAD-001.C1, OBL-SAFETY-001.C6,
// REQ-PROTECTION-STATE-UNKNOWN-001.C2: a load seen running that stops by itself
// and does not report itself satisfied is commanded to run only once its
// declared minimum off time has passed since it stopped. Near-miss: no command
// to run reaches it in the decisions before; boundary: the first one reaches it
// within one decision of the minimum off time passing, and it is the counted
// resume, alerted a retry interval after it when the load does not follow.
func TestASelfStoppedLoadIsRestartedOnlyAfterItsMinimumOffAsItsCountedResume(t *testing.T) {
	for _, k := range restartKinds() {
		t.Run(k.name, func(t *testing.T) {
			r := runUp(t, k.setup)
			p := r.Params()
			at := leaves(r)
			r.Run(3 * p.RetryInterval)
			first, ok := firstRunAfter(r, at+time.Millisecond)
			if !ok {
				t.Fatalf("no command to run in %v after the load stopped by itself", 3*p.RetryInterval)
			}
			// The stop is seen by the decision after it, within one decision.
			if first < at+p.MinOff {
				t.Errorf("commanded to run %v after it stopped, inside its minimum off time %v", first-at, p.MinOff)
			}
			if first >= at+p.MinOff+2*decisionEvery {
				t.Errorf("commanded to run %v after it stopped, later than the minimum off time %v and a decision", first-at, p.MinOff)
			}
			resumes := since(r, r.Resumes())
			if len(resumes) != p.RetryCount || resumes[0] != first {
				t.Fatalf("counted resumes at %v, want %d, the first at the command to run at %v", resumes, p.RetryCount, first)
			}
			if alert, ok := shownAt(r, at, "not-responding"); !ok || alert != resumes[len(resumes)-1]+p.RetryInterval {
				t.Errorf("alerted at %v (%v), want a retry interval after the last resume, %v", alert, ok, resumes[len(resumes)-1]+p.RetryInterval)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1: the minimum off time passes and the load is
// resumed whatever its alert state; a load that follows its resume is running
// again and is not alerted.
func TestASelfStoppedLoadThatFollowsItsResumeRunsAgainAndIsNotAlerted(t *testing.T) {
	for _, k := range restartKinds() {
		t.Run(k.name, func(t *testing.T) {
			r := runUp(t, k.setup)
			p := r.Params()
			at := r.Elapsed()
			r.StopByItself()
			r.Run(3 * p.RetryInterval)
			if r.DrawW() == 0 {
				t.Fatalf("the load is not running again")
			}
			if first, _ := firstRunAfter(r, at+time.Millisecond); first < at+p.MinOff {
				t.Errorf("commanded to run %v after it stopped, inside its minimum off time %v", first-at, p.MinOff)
			}
			if got := len(r.Resumes()); got != 1 {
				t.Errorf("%d resumes (%v), want its restart counted once", got, since(r, r.Resumes()))
			}
			if alert, ok := shownAt(r, at, "not-responding"); ok {
				t.Errorf("alerted at %v for a load that followed its resume", alert)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, .C2: a self-stopped load that reports itself
// satisfied is left idle: it is neither switched off and on nor commanded to
// start, however long its minimum off time, and is never alerted.
func TestASatisfiedLoadIsNeitherSwitchedOffAndOnNorStarted(t *testing.T) {
	for _, k := range restartKinds() {
		t.Run(k.name, func(t *testing.T) {
			r := runUp(t, k.setup)
			at := r.Elapsed()
			r.Satisfy(true)
			r.Run(40 * time.Minute)
			for _, c := range r.Changes() {
				if c.At.Sub(r.Epoch()) >= at+decisionEvery && c.W == 0 {
					t.Errorf("switched off at %v after it reported itself satisfied", c.At.Sub(r.Epoch())-at)
				}
			}
			if got := len(r.Resumes()); got != 0 {
				t.Errorf("%d resumes (%v) for a satisfied load", got, since(r, r.Resumes()))
			}
			if alert, ok := shownAt(r, at, "not-responding"); ok {
				t.Errorf("alerted at %v for a satisfied load", alert)
			}
		})
	}
}

// flaps makes the load stop by itself the given number of times, each time run
// until it draws again (restarted by its counted resume after its minimum off
// time) and a while longer; it returns when each self-stop was made, from the
// rig's epoch. The rig's load has no sessions, so following gives its count
// back and each restart is a counted resume.
func flaps(t *testing.T, r *rs.Rig, n int) []time.Duration {
	t.Helper()
	var at []time.Duration
	for i := 1; i <= n; i++ {
		at = append(at, r.Elapsed())
		r.StopByItself()
		for waited := time.Duration(0); r.DrawW() == 0; waited += time.Second {
			if waited > 30*time.Minute {
				t.Fatalf("the load stopped by itself the %d time was not restarted", i)
			}
			r.Run(time.Second)
		}
		r.Run(2 * time.Minute)
	}
	return at
}

// REQ-SELF-STOPPED-LOAD-001.C3: a load that stops by itself the configured
// number of times within the configured period (three in 40 minutes here), and
// whose own report tells a finished cycle from a trip, is shown as keeping
// stopping at the decision that finds the last self-stop that reaches the
// number and not one before; the same load stopping one time fewer, or a load
// reporting itself satisfied as it stops, is not. It clears at the end of the
// period counted from the first self-stop, the step under it still counting.
func TestALoadThatKeepsStoppingByItselfIsShownAtTheLastSelfStopAndClearsWithThePeriod(t *testing.T) {
	const period = 40 * time.Minute
	for _, k := range restartKinds() {
		t.Run(k.name, func(t *testing.T) {
			setup := k.setup
			setup.Sessionless = true
			setup.Tuning = map[string]string{"self_stop_count": "3", "self_stop_period": period.String()}
			r := runUp(t, setup)
			at := flaps(t, r, 3)
			shown, ok := shownAt(r, at[0], "keeps-stopping")
			if !ok || shown < at[2] || shown >= at[2]+4*decisionEvery {
				t.Fatalf("shown at %v (%v), want at the third self-stop, %v, once it has stood one decision", shown, ok, at[2])
			}
			// one short of the number: only the first two self-stops, no alert.
			for _, d := range r.Decisions() {
				if x := d.At.Sub(r.Epoch()); x < at[2] && slices.Contains(d.Shown, "keeps-stopping") {
					t.Fatalf("shown at %v, before the third self-stop at %v", x, at[2])
				}
			}
			r.Run(at[0] + period + 5*time.Minute - r.Elapsed())
			var cleared time.Duration
			for _, d := range r.Decisions() {
				if x := d.At.Sub(r.Epoch()); x > shown && !slices.Contains(d.Shown, "keeps-stopping") {
					cleared = x
					break
				}
			}
			// the first self-stop is found by the next decision after it
			if cleared < at[0]+period || cleared >= at[0]+period+2*decisionEvery {
				t.Errorf("cleared at %v, want it %v after the first self-stop at %v, within a decision", cleared, period, at[0])
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C3: a load that reports itself satisfied as it
// stops is a finished cycle: stopping that way as often as the configured
// number raises nothing.
func TestASatisfiedLoadThatStopsOftenIsNeverShownKeepingStopping(t *testing.T) {
	for _, k := range restartKinds() {
		t.Run(k.name, func(t *testing.T) {
			setup := k.setup
			setup.Tuning = map[string]string{"self_stop_count": "2"}
			r := runUp(t, setup)
			for range 4 {
				r.Satisfy(true)
				r.Run(10 * time.Minute)
				r.Satisfy(false)
				r.Run(10 * time.Minute)
			}
			if x, ok := shownAt(r, 0, "keeps-stopping"); ok {
				t.Errorf("shown keeping stopping at %v for a load that finished its cycles", x)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, .C2, OBL-SAFETY-001.C6: a load seen running that
// stops by itself is held to its minimum off time whatever its satisfied report
// does after: one that reports itself satisfied as it stops, and no longer one
// decision later, is not commanded to run inside its minimum off time. Near-miss:
// no command to run reaches it before the minimum off time has passed since it
// stopped; boundary: the first reaches it within one decision of it passing, and
// it is a start of a finished cycle. The satisfied report neither counts the stop as a
// self-stop nor raises the alert.
func TestASatisfiedReportThatClearsAfterOneDecisionDoesNotReopenTheRestart(t *testing.T) {
	for _, k := range restartKinds() {
		t.Run(k.name, func(t *testing.T) {
			setup := k.setup
			setup.Tuning = map[string]string{"self_stop_count": "1"}
			r := runUp(t, setup)
			p := r.Params()
			at := leaves(r) // the load refuses a restart, so the command is not followed
			r.Satisfy(true)
			r.Run(decisionEvery)
			r.Satisfy(false)
			// The command held while it reported satisfied is left idle, no start.
			cleared := r.Elapsed()
			r.Run(3 * p.RetryInterval)
			first, ok := firstRunAfter(r, cleared+time.Millisecond)
			if !ok {
				t.Fatalf("no command to run in %v after the load stopped", 3*p.RetryInterval)
			}
			if first < at+p.MinOff {
				t.Errorf("commanded to run %v after it stopped, inside its minimum off time %v", first-at, p.MinOff)
			}
			if first >= at+p.MinOff+2*decisionEvery {
				t.Errorf("commanded to run %v after it stopped, later than the minimum off time %v and a decision", first-at, p.MinOff)
			}
			if x, ok := shownAt(r, at, "keeps-stopping"); ok {
				t.Errorf("shown keeping stopping at %v for a stop reported satisfied", x)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C3: the decision that shows a load keeping stopping
// by itself says in its reason that the load stopped by itself and when it is
// restarted, so the household reads the time with the alert.
func TestTheKeepsStoppingDecisionSaysWhenTheLoadIsRestarted(t *testing.T) {
	for _, k := range restartKinds() {
		t.Run(k.name, func(t *testing.T) {
			setup := k.setup
			setup.Sessionless = true
			setup.Tuning = map[string]string{"self_stop_count": "3", "self_stop_period": "40m"}
			r := runUp(t, setup)
			at := flaps(t, r, 2)
			third := r.Elapsed()
			r.StopByItself()
			r.Run(3 * decisionEvery)
			var found bool
			for _, d := range r.Decisions() {
				if d.At.Sub(r.Epoch()) < third || !slices.Contains(d.Shown, "keeps-stopping") {
					continue
				}
				found = true
				if !strings.Contains(d.Reason, "The load stopped by itself.") ||
					!(strings.Contains(d.Reason, "restarted no earlier than") || strings.Contains(d.Reason, "restarted as soon as")) {
					t.Errorf("reason %q at %v, want it said the load stopped by itself and when it is restarted", d.Reason, d.At.Sub(r.Epoch()))
				}
				break
			}
			if !found {
				t.Fatalf("not shown keeping stopping after the third self-stop at %v (first at %v)", third, at[0])
			}
		})
	}
}

// selfStopsAt runs the rig to each given time from its epoch and has the load
// stop by itself there, running up again after each until the next; it returns
// when the last self-stop was made.
func selfStopsAt(t *testing.T, r *rs.Rig, times ...time.Duration) {
	t.Helper()
	for _, at := range times {
		if r.Elapsed() > at {
			t.Fatalf("the rig is at %v, past the self-stop wanted at %v", r.Elapsed(), at)
		}
		r.Run(at - r.Elapsed())
		if r.DrawW() == 0 {
			t.Fatalf("the load is not running at %v to stop by itself", at)
		}
		r.StopByItself()
		r.Run(decisionEvery)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C3: a self-stop is counted only within the
// configured period before the last one. Near-miss: the first self-stop of
// three falls just outside the period (two decisions past its end, a self-stop being found within a decision) when the third
// arrives, and nothing is shown; boundary: with the third two decisions short of
// that, the first still counts, and the load is shown keeping stopping.
func TestASelfStopOutsideThePeriodIsNotCountedAndOneInsideIs(t *testing.T) {
	t.Parallel()
	const period = 40 * time.Minute
	for _, k := range restartKinds() {
		for _, c := range []struct {
			name   string
			third  time.Duration // after the first self-stop
			wanted bool
		}{
			{"two decisions inside", period - 2*decisionEvery, true},
			{"two decisions outside", period + 2*decisionEvery, false},
		} {
			t.Run(k.name+"/"+c.name, func(t *testing.T) {
				setup := k.setup
				setup.Sessionless = true
				setup.Tuning = map[string]string{"self_stop_count": "3", "self_stop_period": period.String()}
				r := runUp(t, setup)
				first := r.Elapsed() + decisionEvery
				selfStopsAt(t, r, first, first+20*time.Minute, first+c.third)
				r.Run(3 * decisionEvery)
				x, got := shownAt(r, first, "keeps-stopping")
				if got != c.wanted {
					t.Errorf("shown keeping stopping %v (at %v), want %v with the third self-stop %v after the first, the period %v", got, x, c.wanted, c.third, period)
				}
			})
		}
	}
}
