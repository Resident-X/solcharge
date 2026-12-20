package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// REQ-SELF-STOPPED-LOAD-001.C1: a load that reports itself satisfied is shown
// as idle, raises no alert and is not repeatedly commanded to resume: over
// several retry intervals it is shown idle, is never reported not responding
// and is sent no resume.
func TestASatisfiedLoadIsIdleNotAFault(t *testing.T) {
	r := runningOnSurplus(t, rs.Setup{})
	p := r.Params()
	at := r.Elapsed()
	r.Satisfy(true)
	r.Run(3*p.RetryInterval + time.Minute)
	if _, ok := shownAt(r, at, "idle"); !ok {
		t.Errorf("a satisfied load was never shown as idle")
	}
	if got, ok := shownAt(r, at, "not-responding"); ok {
		t.Errorf("a satisfied load was reported not responding at %v", got)
	}
	if sent := r.Resumes(); len(sent) != 0 {
		t.Errorf("a satisfied load was sent resumes at %v", since(r, sent))
	}
	if r.DrawW() != 0 {
		t.Errorf("the satisfied load draws %v W", r.DrawW())
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1: a load that leaves its commanded state without
// reporting itself satisfied is the near-miss of the above: it is not shown as
// idle, is commanded again and, once that fails, is alerted.
func TestALoadThatLeftWithoutBeingSatisfiedIsNotIdle(t *testing.T) {
	r := runningOnSurplus(t, rs.Setup{})
	p := r.Params()
	at := leaves(r)
	r.Run(2*p.RetryInterval + time.Minute)
	if _, ok := shownAt(r, at, "idle"); ok {
		t.Errorf("a load that left without reporting itself satisfied was shown as idle")
	}
	if len(r.Resumes()) == 0 {
		t.Errorf("a load that left without being satisfied was never commanded again")
	}
	if _, ok := shownAt(r, at, "not-responding"); !ok {
		t.Errorf("a load that left and did not come back was never alerted as not responding")
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, REQ-SELF-STOPPED-LOAD-001.C2: where the load
// reports itself satisfied is the boundary, for each kind: reported up to the
// decision before its resume is due, no resume is sent; reported at the
// decision where the resume is due, the one resume stands, and no more follow
// nor an alert. The decision the resume is due at is found with a probe that
// is never satisfied (the on/off kind's waits out its declared minimum off
// time, so it is not the first decision).
func TestSatisfiedAsItLeavesIsNotResumed(t *testing.T) {
	for _, k := range loadKinds {
		probe := runningOnSurplus(t, k.setup)
		pp := probe.Params()
		pat := leaves(probe)
		probe.Run(2 * pp.RetryInterval)
		first := since(probe, probe.Resumes())
		if len(first) == 0 {
			t.Fatalf("%s: the probe was never resumed", k.name)
		}
		due := first[0] - pat
		for _, c := range []struct {
			name  string
			after time.Duration
			want  int
		}{
			{"as it leaves", 0, 0},
			{"the decision before the resume is due", due - decisionEvery, 0},
			{"the decision the resume is due", due, 1},
		} {
			t.Run(k.name+"/"+c.name, func(t *testing.T) {
				r := runningOnSurplus(t, k.setup)
				p := r.Params()
				at := leaves(r)
				r.Run(c.after)
				r.Satisfy(true)
				r.Run(3*p.RetryInterval + time.Minute)
				if got := len(r.Resumes()); got != c.want {
					t.Errorf("%d resumes (%v), want %d for a load reporting itself satisfied %v after it left (resume due at %v)", got, since(r, r.Resumes()), c.want, c.after, due)
				}
				if got, ok := shownAt(r, at, "not-responding"); ok {
					t.Errorf("reported not responding at %v though it reported itself satisfied", got)
				}
			})
		}
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a load that leaves its commanded state without
// reporting itself satisfied while its demand entitles it is commanded again no
// more often than the configured interval and no more than the configured
// number of times, and alerted as not responding when that fails: with the
// default count of one, one resume is sent and, a retry interval after it, the
// alert is shown, not before.
func TestALoadThatLeftIsResumedBoundedAndThenAlerted(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			r := runningOnSurplus(t, k.setup)
			p := r.Params()
			at := leaves(r)
			r.Run(4 * p.RetryInterval)
			resumes := since(r, r.Resumes())
			if len(resumes) != p.RetryCount || resumes[0] < at {
				t.Fatalf("resumes at %v after leaving at %v, want exactly %d", resumes, at, p.RetryCount)
			}
			alert, ok := shownAt(r, at, "not-responding")
			if want := resumes[0] + p.RetryInterval; !ok || alert != want {
				t.Errorf("alerted at %v (%v), want exactly the retry interval after the last resume, %v", alert, ok, want)
			}
			notShownBefore(t, r, at, alert)
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a load told to start from off that never draws
// is the other way to leave its commanded state: it is commanded again, no
// more than the configured number of times, and alerted a retry interval after
// the last, not before; the command it stands under is held, never sent off, while it waits.
func TestALoadThatNeverStartsIsResumedBoundedAndThenAlerted(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			r := rs.New(t, k.setup)
			p := r.Params()
			r.Refuse(true)
			r.SetSurplus(3000)
			r.Run(6 * p.RetryInterval)
			resumes := since(r, r.Resumes())
			if len(resumes) != p.RetryCount {
				t.Fatalf("resumes at %v, want exactly %d", resumes, p.RetryCount)
			}
			alert, ok := shownAt(r, 0, "not-responding")
			if want := resumes[len(resumes)-1] + p.RetryInterval; !ok || alert != want {
				t.Errorf("alerted at %v (%v), want a retry interval after the last resume, %v", alert, ok, want)
			}
			notShownBefore(t, r, 0, alert)
			// No retry beyond the configured count, however long it stays away.
			r.Run(4 * p.RetryInterval)
			if got := since(r, r.Resumes()); len(got) != p.RetryCount {
				t.Errorf("resumes at %v, want no more than the %d configured", got, p.RetryCount)
			}
			// The command it stands under is held, never sent off and started
			// again: no change below the floor between the first and the alert.
			for _, c := range r.Changes() {
				if at := c.At.Sub(r.Epoch()); at > 0 && at < alert && c.W < p.FloorW {
					t.Fatalf("sent %v W at %v, below the floor %v W, before the alert at %v", c.W, at, p.FloorW, alert)
				}
			}
		})
	}
}

// notShownBefore fails if a decision from from up to, but not including, the
// time showed not-responding: no alert earlier than the one expected, the
// decision one step before it included.
func notShownBefore(t *testing.T, r *rs.Rig, from, until time.Duration) {
	t.Helper()
	var last time.Duration = -1
	for _, d := range r.Decisions() {
		at := d.At.Sub(r.Epoch())
		if at < from || at >= until {
			continue
		}
		last = at
		for _, c := range d.Shown {
			if c == "not-responding" {
				t.Errorf("not-responding shown at %v, before the expected %v", at, until)
			}
		}
	}
	if last < until-decisionEvery {
		t.Errorf("no decision at %v, one step before %v, so the boundary is not checked (last %v)", until-decisionEvery, until, last)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a load told to start from off that follows the
// retry itself (it refuses the first command, then follows the resume) is
// resumed once and never alerted.
func TestALoadThatNeverStartedButFollowsTheRetryIsNotAlerted(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			probe := rs.New(t, k.setup)
			p := probe.Params()
			probe.Refuse(true)
			probe.SetSurplus(3000)
			probe.Run(2 * p.RetryInterval)
			first := since(probe, probe.Resumes())
			if len(first) == 0 {
				t.Fatal("the probe was never resumed")
			}
			r := rs.New(t, k.setup)
			r.Refuse(true)
			r.SetSurplus(3000)
			r.Run(first[0] - decisionEvery)
			r.Refuse(false) // follows from the retry on
			r.Run(3 * p.RetryInterval)
			if r.DrawW() == 0 {
				t.Fatalf("the load does not draw after the retry at %v", first[0])
			}
			if got := len(r.Resumes()); got != 1 {
				t.Errorf("%d resumes (%v), want the one the load followed", got, since(r, r.Resumes()))
			}
			if alert, ok := shownAt(r, 0, "not-responding"); ok {
				t.Errorf("alerted not responding at %v for a load that followed the retry", alert)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a load that leaves its state while its demand no
// longer entitles it (the near-miss of the clause's condition) is neither
// commanded again nor alerted: a stop is requested as it leaves, so the
// system is stopping it anyway.
func TestALoadThatLeftWithoutEntitlementIsNotResumed(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			r := runningOnSurplus(t, k.setup)
			p := r.Params()
			r.Run(p.MinOn) // past the minimum on time, so the stop takes effect
			r.RequestStop()
			at := leaves(r)
			// Long enough to cover the decision an entitled load is resumed at,
			// the on/off kind's after its declared minimum off time.
			r.Run(3*p.RetryInterval + time.Minute)
			if sent := r.Resumes(); len(sent) != 0 {
				t.Errorf("a load whose demand was withdrawn was sent resumes at %v", since(r, sent))
			}
			if got, ok := shownAt(r, at, "not-responding"); ok {
				t.Errorf("a load whose demand was withdrawn was reported not responding at %v", got)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: the interval and the count are the configured
// ones: with a count of two, the second resume is sent exactly a retry
// interval after the first, no sooner, and the alert a retry interval after
// the second. The interval is set to one other than the default, above the
// on/off kind's minimum off time, so the spacing and the alert follow it.
func TestResumesAreSpacedByTheConfiguredInterval(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			setup := k.setup
			setup.Tuning = map[string]string{"retry_count": "2", "retry_interval": "7m"}
			r := runningOnSurplus(t, setup)
			p := r.Params()
			if p.RetryInterval != 7*time.Minute {
				t.Fatalf("retry interval %v, the case configures 7m", p.RetryInterval)
			}
			at := leaves(r)
			r.Run(4 * p.RetryInterval)
			resumes := since(r, r.Resumes())
			if p.RetryCount != 2 || len(resumes) != 2 {
				t.Fatalf("count %d, resumes at %v, want two", p.RetryCount, resumes)
			}
			if resumes[1]-resumes[0] != p.RetryInterval {
				t.Errorf("resumes at %v and %v, %v apart, want exactly the retry interval %v", resumes[0], resumes[1], resumes[1]-resumes[0], p.RetryInterval)
			}
			if alert, ok := shownAt(r, at, "not-responding"); !ok || alert != resumes[1]+p.RetryInterval {
				t.Errorf("alerted at %v (%v), want a retry interval after the second resume, %v", alert, ok, resumes[1]+p.RetryInterval)
			}
			// One decision step short of the interval, nothing is alerted.
			notShownBefore(t, r, at, resumes[1]+p.RetryInterval)
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: with a count of two, a load told to start from
// off that never draws is resumed the second time exactly one configured
// interval after the first, and the first no sooner than the interval after
// the start; the alert follows a retry interval after the second.
func TestANeverDrawingLoadIsResumedTwiceAtTheConfiguredInterval(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			setup := k.setup
			setup.Tuning = map[string]string{"retry_count": "2"}
			r := rs.New(t, setup)
			p := r.Params()
			r.Refuse(true)
			r.SetSurplus(3000)
			r.Run(8 * p.RetryInterval)
			resumes := since(r, r.Resumes())
			if p.RetryCount != 2 || len(resumes) != 2 {
				t.Fatalf("count %d, resumes at %v, want two", p.RetryCount, resumes)
			}
			if resumes[0] < p.RetryInterval {
				t.Errorf("first resume at %v, sooner than the retry interval %v after the start", resumes[0], p.RetryInterval)
			}
			if resumes[1]-resumes[0] != p.RetryInterval {
				t.Errorf("resumes at %v and %v, %v apart, want exactly the retry interval %v", resumes[0], resumes[1], resumes[1]-resumes[0], p.RetryInterval)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a load that comes back when resumed is not
// alerted (the near-miss: the retry succeeds): one resume, the load drawing
// again, and no alert however long it runs.
func TestALoadThatFollowsTheResumeIsNotAlerted(t *testing.T) {
	for _, k := range loadKinds {
		t.Run(k.name, func(t *testing.T) {
			r := runningOnSurplus(t, k.setup)
			p := r.Params()
			at := r.Elapsed()
			r.StopByItself()
			r.Run(3 * p.RetryInterval)
			if r.DrawW() == 0 {
				t.Fatalf("the load draws %v W after %d resumes, want it back", r.DrawW(), len(r.Resumes()))
			}
			if k.holdsStanding {
				// An on/off load returns by the standing command, not a retry:
				// no resume is counted.
				if got := len(r.Resumes()); got != 0 {
					t.Errorf("%d resumes (%v) for a load that returned by the standing command, want none", got, since(r, r.Resumes()))
				}
			} else if len(r.Resumes()) == 0 {
				t.Errorf("no resume for a load that came back when resumed")
			}
			if alert, ok := shownAt(r, at, "not-responding"); ok {
				t.Errorf("alerted not responding at %v for a load that came back", alert)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a load that stops by itself three times in a
// row and follows the standing command each time is never alerted and spends
// no retry. This pins the ruled scope boundary: a command the system keeps
// giving a load is routine control, not a load commanded again, so the retry
// count and the alert bind only a load that does not follow its command. It
// holds for the kind that returns by the standing command (on/off); a
// continuous load returns by a counted resume, so it is not this boundary.
func TestAFlappingLoadThatFollowsTheStandingCommandIsNeverAlerted(t *testing.T) {
	for _, k := range loadKinds {
		if !k.holdsStanding {
			continue
		}
		t.Run(k.name, func(t *testing.T) {
			r := runningOnSurplus(t, k.setup)
			p := r.Params()
			at := r.Elapsed()
			for i := 1; i <= 3; i++ {
				r.StopByItself()
				r.Run(2 * p.RetryInterval)
				if r.DrawW() == 0 {
					t.Fatalf("the load did not draw again after stopping by itself the %d time", i)
				}
			}
			if got := len(r.Resumes()); got != 0 {
				t.Errorf("%d resumes (%v) for a load that follows the standing command, want none", got, since(r, r.Resumes()))
			}
			if alert, ok := shownAt(r, at, "not-responding"); ok {
				t.Errorf("alerted not responding at %v for a load that followed the standing command each time", alert)
			}
		})
	}
}

// restartCase is a load kind, with sessions or without, at the default retry
// count and at a count of two (the exact boundary: exactly two resumes, no
// third).
type restartCase struct {
	name  string
	setup rs.Setup
	count int // the retry count the case configures; 0 is the default
}

func restartCases(sessionless bool) []restartCase {
	var out []restartCase
	for _, k := range loadKinds {
		for _, count := range []string{"", "2"} {
			s := k.setup
			s.Sessionless = sessionless
			name := k.name + "/default-count"
			if count != "" {
				s.Tuning = map[string]string{"retry_count": count}
				name = k.name + "/count-" + count
			}
			n := 0
			if count != "" {
				n = 2
			}
			out = append(out, restartCase{name, s, n})
		}
	}
	return out
}

// REQ-SELF-STOPPED-LOAD-001.C2: the count starts again with each session: a
// load that was resumed and alerted, then unplugged and plugged in again
// (a new session), is resumed the full count again when it leaves again (no
// fewer, no more), and alerted a retry interval after the last.
func TestTheResumeCountStartsAgainWithEachSession(t *testing.T) {
	for _, c := range restartCases(false) {
		t.Run(c.name, func(t *testing.T) {
			r := runningOnSurplus(t, c.setup)
			p := r.Params()
			if c.count != 0 && p.RetryCount != c.count {
				t.Fatalf("retry count %d, the case configures %d", p.RetryCount, c.count)
			}
			leaves(r)
			r.Run(time.Duration(p.RetryCount+1)*p.RetryInterval + 2*time.Minute)
			if len(r.Resumes()) != p.RetryCount {
				t.Fatalf("resumes %v before the new session, want %d", since(r, r.Resumes()), p.RetryCount)
			}
			r.Refuse(false)
			r.Plug(false)
			r.Run(time.Minute)
			r.Plug(true)
			r.Run(10 * time.Minute)
			if r.DrawW() == 0 {
				t.Fatal("the load did not start again in its new session")
			}
			before := len(r.Resumes())
			again := leaves(r)
			r.Run(time.Duration(p.RetryCount+2)*p.RetryInterval + time.Minute)
			resumes := since(r, r.Resumes())
			if len(resumes) != before+p.RetryCount || resumes[len(resumes)-1] < again {
				t.Errorf("resumes %v, want %d more after leaving again at %v in a new session", resumes, p.RetryCount, again)
			}
			if alert, ok := shownAt(r, again, "not-responding"); !ok || alert != resumes[len(resumes)-1]+p.RetryInterval {
				t.Errorf("alerted at %v (%v), want a retry interval after the new session's last resume %v", alert, ok, resumes[len(resumes)-1]+p.RetryInterval)
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: within one session a load that is seen following
// a command again does not get its count back (the near-miss of the above): it
// leaves again, is sent no further resume and is alerted at once.
func TestFollowingAgainWithinASessionDoesNotRestartTheCount(t *testing.T) {
	for _, c := range restartCases(false) {
		t.Run(c.name, func(t *testing.T) {
			r := runningOnSurplus(t, c.setup)
			p := r.Params()
			if c.count != 0 && p.RetryCount != c.count {
				t.Fatalf("retry count %d, the case configures %d", p.RetryCount, c.count)
			}
			leaves(r)
			r.Run(time.Duration(p.RetryCount)*p.RetryInterval + time.Minute)
			r.Refuse(false)
			r.Run(time.Minute)
			if r.DrawW() == 0 {
				t.Fatal("the load did not follow again")
			}
			before := len(r.Resumes())
			again := leaves(r)
			r.Run(2*p.RetryInterval + time.Minute)
			if got := len(r.Resumes()); got != before {
				t.Errorf("%d resumes after leaving again in the same session, want the %d it had", got, before)
			}
			if _, ok := shownAt(r, again, "not-responding"); !ok {
				t.Errorf("a load that left again with its resumes spent was not alerted")
			}
		})
	}
}

// REQ-SELF-STOPPED-LOAD-001.C2: a load without sessions (a synthetic device
// type declaring none) gets its count back once it is seen following a command
// again: it leaves again and is resumed the full count again, no more, and
// alerted a retry interval after the last.
func TestALoadWithoutSessionsGetsItsCountBackOnceFollowing(t *testing.T) {
	for _, c := range restartCases(true) {
		t.Run(c.name, func(t *testing.T) {
			r := runningOnSurplus(t, c.setup)
			p := r.Params()
			if c.count != 0 && p.RetryCount != c.count {
				t.Fatalf("retry count %d, the case configures %d", p.RetryCount, c.count)
			}
			leaves(r)
			r.Run(time.Duration(p.RetryCount)*p.RetryInterval + time.Minute)
			if len(r.Resumes()) != p.RetryCount {
				t.Fatalf("resumes %v before following again, want %d", since(r, r.Resumes()), p.RetryCount)
			}
			r.Refuse(false)
			r.Run(time.Minute)
			if r.DrawW() == 0 {
				t.Fatal("the load did not follow again")
			}
			before := len(r.Resumes())
			again := leaves(r)
			r.Run(time.Duration(p.RetryCount+2)*p.RetryInterval + time.Minute)
			resumes := since(r, r.Resumes())
			if len(resumes) != before+p.RetryCount || resumes[len(resumes)-1] < again {
				t.Errorf("resumes %v, want %d more after the load followed again and left at %v", resumes, p.RetryCount, again)
			}
			if alert, ok := shownAt(r, again, "not-responding"); !ok || alert != resumes[len(resumes)-1]+p.RetryInterval {
				t.Errorf("alerted at %v (%v), want a retry interval after the last resume %v", alert, ok, resumes[len(resumes)-1]+p.RetryInterval)
			}
		})
	}
}
