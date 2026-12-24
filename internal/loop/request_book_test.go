package loop_test

import (
	"math"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// carPolicy is the car's one surplus-only demand through the day, so a stop or
// a withdrawal has something to return to.
const carPolicy = "standing_policy:\n  demands:\n" +
	"    - name: car solar\n      load: car\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n" +
	"  priority:\n    - {load: car, demand: car solar}\n"

// bookRig is the car on the simulated site with a state directory, so its
// requests are kept and a second rig over the same directory is a restart.
// With no sun the car is off unless something asks it to run.
func bookRig(t *testing.T, start time.Time, dir string, solarW float64) *rig {
	t.Helper()
	r := newRigAt(t, start, fixture+carPolicy, load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, writeEvery, 4, 3
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(500 + solarW))
	return r
}

// advance moves the virtual clock d with the site meter reading every second.
func (r *rig) advance(d time.Duration) {
	stop := r.meter(time.Second)
	r.clock.Advance(d)
	stop()
}

// last is the latest decision of the car.
func (r *rig) last() decision {
	ds := r.rec.decisions()
	return ds[len(ds)-1]
}

// at is the latest decision of the car taken at or before t.
func (r *rig) at(t time.Time) decision {
	var out decision
	for _, d := range r.rec.decisions() {
		if !d.at.After(t) {
			out = d
		}
	}
	return out
}

func mustRequest(t *testing.T, r *rig, q request.Request) {
	t.Helper()
	if err := r.loop.Request("car", q); err != nil {
		t.Fatalf("the request %+v was refused: %v", q, err)
	}
}

// A level target: 20 % to 80 % of a 50 kWh battery.
func levelGoal(by time.Time) request.Request {
	return request.Request{Kind: request.Goal, WantLevel: &request.Level{Start: 20, Goal: 80, CapacityWh: 50000}, By: by}
}

// REQ-ONE-OFF-LIFETIME-001.C1, JRN-OVERRIDE-001.C1: a forced run for a duration
// reaches the decision of the very tick that follows the request and drives
// the load's command, and returns the load to its demands at the stated end,
// the end instant included.
func TestForcedRunForADurationDrivesTheLoadAndReturnsToDemandsAtItsEnd(t *testing.T) {
	r := bookRig(t, t0, t.TempDir(), 0)
	r.loop.Start()
	r.advance(time.Minute)
	if got := r.last().in.Request.Kind; got != core.RequestNone {
		t.Fatalf("a request is in force before any was made: %v", got)
	}
	asked := r.clock.Now()
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: 10 * time.Minute})
	if d := r.last(); d.in.Request.Kind != core.RequestForced || !d.at.Equal(asked) || d.cmd.W() < 3000-1 {
		t.Fatalf("the decision at the request has %+v, command %v W: want the forced run at 3000 W in that tick", d.in.Request, d.cmd.W())
	}
	end := asked.Add(10 * time.Minute)
	r.advance(10*time.Minute - time.Second)
	if d := r.last(); d.in.Request.Kind != core.RequestForced || !d.at.Before(end) {
		t.Errorf("a second before the end the forced run is %+v at %v, want in force", d.in.Request, d.at)
	}
	r.advance(time.Second)
	if d := r.at(end); d.in.Request.Kind != core.RequestNone || d.cmd.W() >= 3000 {
		t.Errorf("at the end instant the request is %+v and the load is commanded %v W, want it back on its demands, no longer at the forced 3000 W", d.in.Request, d.cmd.W())
	}
	r.loop.Stop()
}

// REQ-ONE-OFF-LIFETIME-001.C2, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a stop and a session target with a deadline and a starting value each
// reach the decision at once; the target is planned toward its deadline for a
// load that has no deadline demand, so a deadline too close for the surplus
// makes the load take guaranteed draw.
func TestAStopAndATargetWithADeadlineReachTheDecision(t *testing.T) {
	r := bookRig(t, t0, t.TempDir(), 5000)
	r.loop.Start()
	r.advance(5 * time.Minute)
	if r.last().cmd.W() <= 0 {
		t.Fatalf("the car did not run on 5 kW of surplus: %v", r.last().cmd.W())
	}
	mustRequest(t, r, request.Request{Kind: request.Stop})
	if d := r.last(); d.in.Request.Kind != core.RequestStop || d.cmd.W() != 0 {
		t.Errorf("the decision at the stop has %+v, command %v W, want a stop", d.in.Request, d.cmd.W())
	}
	if err := r.loop.Withdraw("car", request.Stop); err != nil {
		t.Fatal(err)
	}
	r.advance(time.Minute)
	if d := r.last(); d.in.Request.Kind != core.RequestNone {
		t.Errorf("after the stop was withdrawn the request is %+v", d.in.Request)
	}
	by := r.clock.Now().Add(2 * time.Hour)
	mustRequest(t, r, levelGoal(by))
	d := r.last()
	if !d.in.OneOff.Set() || d.in.OneOff.Wh != 30000 || !d.in.OneOff.By.Equal(by) || !d.in.Standing.OneOff {
		t.Errorf("the decision at the target has OneOff %+v, standing one-off %v, want 30 kWh by %v", d.in.OneOff, d.in.Standing.OneOff, by)
	}
	r.loop.Stop()
	// The deadline is planned as for a standing deadline demand: 30 kWh in two
	// hours is not within what a 7.4 kW charger gives, so the demand is urgent
	// and the load is guaranteed its draw whatever the surplus.
	q := bookRig(t, t0, t.TempDir(), 0)
	q.loop.Start()
	q.advance(time.Minute)
	mustRequest(t, q, levelGoal(q.clock.Now().Add(2*time.Hour)))
	q.advance(time.Minute)
	if d := q.last(); !d.in.Standing.Urgent || d.cmd.W() <= 0 {
		t.Errorf("a deadline two hours off for 30 kWh left the load at %v W, urgent %v: want it planned and run", d.cmd.W(), d.in.Standing.Urgent)
	}
	q.loop.Stop()
}

// REQ-ONE-OFF-LIFETIME-001.C3: withdrawing a kind removes only that kind; withdrawing none changes
// nothing (the withdrawal of none is not "clear everything").
func TestWithdrawingAKindRemovesOnlyThatKind(t *testing.T) {
	r := bookRig(t, t0, t.TempDir(), 0)
	r.loop.Start()
	r.advance(time.Minute)
	mustRequest(t, r, levelGoal(time.Time{}))
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: time.Hour})
	if d := r.last(); d.in.Request.Kind != core.RequestForced || !d.in.OneOff.Set() {
		t.Fatalf("the forced run and the target do not stand together: %+v %+v", d.in.Request, d.in.OneOff)
	}
	if err := r.loop.Withdraw("car", request.None); err != nil {
		t.Fatal(err)
	}
	if d := r.last(); d.in.Request.Kind != core.RequestForced || !d.in.OneOff.Set() {
		t.Errorf("withdrawing none changed what is in force: %+v %+v", d.in.Request, d.in.OneOff)
	}
	if err := r.loop.Withdraw("car", request.Forced); err != nil {
		t.Fatal(err)
	}
	if d := r.last(); d.in.Request.Kind != core.RequestNone || !d.in.OneOff.Set() {
		t.Errorf("withdrawing the forced run left %+v and the target %v, want only the run gone", d.in.Request, d.in.OneOff.Set())
	}
	if err := r.loop.Withdraw("car", request.Goal); err != nil {
		t.Fatal(err)
	}
	if d := r.last(); d.in.OneOff.Set() {
		t.Errorf("withdrawing the target left %+v", d.in.OneOff)
	}
	r.loop.Stop()
}

// energyRun makes the same forced run of the given energy bound in a fresh
// rig and reports, for each decision after it, whether the run is in force,
// with the delivered energy the ledger shows at each tick.
func energyRun(t *testing.T, boundWh float64) (inForce []bool, deliveredAt []float64) {
	t.Helper()
	r := bookRig(t, t0, t.TempDir(), 0)
	r.loop.Start()
	r.advance(time.Minute)
	base := r.loop.Ledger().Loads["car"].Total.Sum()
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, EnergyWh: boundWh})
	for range 200 {
		before := len(r.rec.decisions())
		r.advance(time.Second)
		ds := r.rec.decisions()
		for _, d := range ds[before:] {
			inForce = append(inForce, d.in.Request.Kind == core.RequestForced)
			deliveredAt = append(deliveredAt, r.loop.Ledger().Loads["car"].Total.Sum()-base)
		}
	}
	r.loop.Stop()
	return inForce, deliveredAt
}

// REQ-ONE-OFF-LIFETIME-001.C1, JRN-OVERRIDE-001.C1: a forced run for an amount of energy
// continues below the amount, still runs one watt-hour short, and ends where
// the energy delivered since it was accepted reaches the amount. The delivered
// energy the decision judges is the ledger's total as of the previous tick,
// the same record that covers every load.
func TestForcedRunForAnAmountOfEnergyEndsWhenThatEnergyIsDelivered(t *testing.T) {
	t.Parallel()
	probe, delivered := energyRun(t, 1e9) // never ends: the energy the run delivers, tick by tick
	if len(probe) < 20 || !probe[len(probe)-1] {
		t.Fatalf("the probe run did not keep running: %d decisions", len(probe))
	}
	// A bound the ledger reaches at the k-th decision after the request: the
	// decision at i judges the total of the tick before it, delivered[i-1].
	// endsAt is the first decision whose judged total is at or over a bound.
	const k = 12
	endsAt := func(bound float64) int {
		for i := 1; i < len(delivered); i++ {
			if delivered[i-1] >= bound {
				return i
			}
		}
		return -1
	}
	bound := delivered[k-1]
	if endsAt(bound) != k || endsAt(bound+1) <= k {
		t.Fatalf("the probe's energy steps are too coarse for a one watt-hour near-miss: %v", delivered[:k+3])
	}
	for _, c := range []struct {
		name    string
		boundWh float64
		ends    int // the first decision with no run in force
	}{
		{"positive: well below the bound", bound * 3, endsAt(bound * 3)},
		{"near-miss: one watt-hour short of the bound", bound + 1, endsAt(bound + 1)},
		{"boundary: at the bound", bound, k},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, _ := energyRun(t, c.boundWh)
			first := -1
			for i, in := range got {
				if !in {
					first = i
					break
				}
			}
			if first != c.ends {
				t.Errorf("a bound of %.3f Wh (%.3f Wh is delivered by decision %d): the run ends at decision %d, want %d", c.boundWh, delivered[k-1], k, first, c.ends)
			}
			if c.boundWh > bound && first <= k {
				t.Errorf("a bound over the energy delivered by decision %d ended the run at decision %d", k, first)
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C2, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a request the book refuses
// (no session open, an end already past, a forced run with no bound, a target
// the load cannot take) names every problem found and changes nothing: the
// load's decisions, commands and kept requests are those of the same run with
// no request made.
func TestARefusedRequestChangesNothingAndNamesEveryProblem(t *testing.T) {
	t.Parallel()
	refused := []struct {
		name      string
		unplugged bool // the car is never available, so no session is ever open
		make      func(r *rig) request.Request
		named     []string
	}{
		{"no session open", true, func(r *rig) request.Request {
			return request.Request{Kind: request.Forced, W: 3000, For: time.Minute}
		}, []string{"no session is open"}},
		{"every problem at once", true, func(r *rig) request.Request {
			return request.Request{Kind: request.Forced, W: math.NaN(), EnergyWh: -5, Until: r.clock.Now().Add(-time.Minute)}
		}, []string{"no session is open", "stated end is not after", "not a finite power", "not a finite amount"}},
		{"a forced run with no bound", false, func(r *rig) request.Request {
			return request.Request{Kind: request.Forced, W: 3000}
		}, []string{"needs an end"}},
		{"a negative duration", false, func(r *rig) request.Request {
			return request.Request{Kind: request.Forced, W: 3000, For: -1}
		}, []string{"a duration is only for a forced run with no stated end. It must be above zero"}},
		{"a duration beside a stated end", false, func(r *rig) request.Request {
			return request.Request{Kind: request.Forced, W: 3000, For: time.Minute, Until: r.clock.Now().Add(time.Hour)}
		}, []string{"a duration is only for a forced run with no stated end. It must be above zero"}},
		{"a target the load cannot take", false, func(r *rig) request.Request {
			return request.Request{Kind: request.Goal, WantLevel: &request.Level{Start: 80, Goal: 20, CapacityWh: 50000}}
		}, []string{"must be above its start"}},
	}
	for _, c := range refused {
		t.Run(c.name, func(t *testing.T) {
			run := func(withRequest bool) (*rig, error) {
				dir := t.TempDir()
				r := bookRig(t, t0, dir, 5000)
				if c.unplugged {
					r.car.Set(func(rp *load.Report) { rp.Available = false })
				}
				r.loop.Start()
				r.advance(2 * time.Minute)
				var err error
				if withRequest {
					before := len(r.rec.decisions())
					err = r.loop.Request("car", c.make(r))
					if n := len(r.rec.decisions()); n != before {
						t.Errorf("a refused request caused %d decisions", n-before)
					}
				}
				r.advance(2 * time.Minute)
				r.loop.Stop()
				if f, rerr := state.Read(dir); rerr == nil {
					if _, held := f.Sections[loop.RequestsSection]; held {
						t.Errorf("a refused request left a requests section: %s", f.Sections[loop.RequestsSection])
					}
				}
				return r, err
			}
			with, err := run(true)
			if err == nil {
				t.Fatal("the request was accepted")
			}
			for _, w := range c.named {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("the refusal %q does not name %q", err, w)
				}
			}
			without, _ := run(false)
			a, b := with.rec.decisions(), without.rec.decisions()
			if len(a) != len(b) {
				t.Fatalf("%d decisions with the refused request, %d without", len(a), len(b))
			}
			for i := range a {
				if !a[i].at.Equal(b[i].at) || a[i].cmd != b[i].cmd || a[i].in.Request != b[i].in.Request || a[i].in.OneOff != b[i].in.OneOff {
					t.Errorf("decision %d differs with the refused request: %v %v %+v vs %v %v %+v", i, a[i].at, a[i].cmd, a[i].in.Request, b[i].at, b[i].cmd, b[i].in.Request)
				}
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C2: a refusal leaves an earlier request in force.
func TestARefusedRequestLeavesAnEarlierRequestInForce(t *testing.T) {
	r := bookRig(t, t0, t.TempDir(), 0)
	r.loop.Start()
	r.advance(time.Minute)
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: time.Hour})
	if err := r.loop.Request("car", request.Request{Kind: request.Forced, W: 2000}); err == nil {
		t.Fatal("an unbounded forced run was accepted")
	}
	r.advance(time.Minute)
	if d := r.last(); d.in.Request.Kind != core.RequestForced || d.in.Request.W != 3000 {
		t.Errorf("after the refusal the request is %+v, want the earlier forced run at 3000 W", d.in.Request)
	}
	r.loop.Stop()
}

// restartAt is a second rig over dir at start, with the car's availability as
// given: the program started again after an outage.
func restartAt(t *testing.T, start time.Time, dir string, available bool) *rig {
	t.Helper()
	r := bookRig(t, start, dir, 0)
	r.car.Set(func(rp *load.Report) { rp.Available = available })
	return r
}

// JRN-OVERRIDE-001.C2, REQ-ONE-OFF-LIFETIME-001.C2: (positive, near-miss and
// boundary): a forced run, a stop and a target with a deadline in force when
// the loop is stopped are in force when it is started again over the same
// state directory, to their original end and session; one whose end has
// passed during the outage is not, and one whose end is exactly the first
// decision's instant is not either.
func TestRequestsInForceSurviveARestartToTheirOriginalEnd(t *testing.T) {
	dir := t.TempDir()
	r := bookRig(t, t0, dir, 0)
	r.loop.Start()
	r.advance(time.Minute)
	asked := r.clock.Now()
	end := asked.Add(30 * time.Minute)
	by := asked.Add(6 * time.Hour)
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, Until: end})
	mustRequest(t, r, levelGoal(by))
	session := r.loop.Ledger().Open["car"].Start
	r.advance(10 * time.Second)
	r.loop.Stop()

	cases := []struct {
		name    string
		at      time.Time
		inForce bool
	}{
		{"positive: restarted mid-request", asked.Add(5 * time.Minute), true},
		{"near-miss: one second before the end", end.Add(-time.Second), true},
		{"boundary: at exactly the end", end, false},
		{"near-miss: after the end", end.Add(time.Minute), false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			// each case restarts from its own copy of what the first run wrote
			cp := t.TempDir()
			raw, err := os.ReadFile(state.Path(dir))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(state.Path(cp), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			r2 := restartAt(t, c.at, cp, true)
			r2.loop.Start()
			d := r2.last()
			forced := d.in.Request.Kind == core.RequestForced
			if forced != c.inForce {
				t.Errorf("restarted at %v (end %v): forced run in force %v, want %v", c.at, end, forced, c.inForce)
			}
			if c.inForce && end.Sub(c.at) > time.Minute { // the load follows it a few ticks after a restart
				r2.advance(20 * time.Second)
				if got := r2.last(); got.in.Request.W != 3000 || got.cmd.W() <= 0 || !strings.Contains(d.in.Request.Ends, end.In(siteZone(t)).Format("15:04")) {
					t.Errorf("the restored run is %+v, command %v W, want 3000 W to its original end %v", got.in.Request, got.cmd.W(), end)
				}
			}
			if got := r2.loop.Ledger().Open["car"].Start; !got.Equal(session) {
				t.Errorf("the session after the restart began %v, want the saved %v", got, session)
			}
			// the target outlives the run: it ends with its session, not its end
			if !d.in.OneOff.Set() || d.in.OneOff.Wh != 30000 || !d.in.OneOff.By.Equal(by) || !d.in.OneOff.Since.Equal(asked) {
				t.Errorf("the restored target is %+v, want 30 kWh by %v set at %v", d.in.OneOff, by, asked)
			}
			r2.loop.Stop()
		})
	}
}

// JRN-OVERRIDE-001.C2, REQ-ONE-OFF-LIFETIME-001.C1: a stop in force survives a restart, and a session that ended during the
// outage takes its requests with it.
func TestAStopSurvivesARestartAndASessionEndedInTheOutageTakesItsRequests(t *testing.T) {
	dir := t.TempDir()
	r := bookRig(t, t0, dir, 5000)
	r.loop.Start()
	r.advance(3 * time.Minute)
	mustRequest(t, r, request.Request{Kind: request.Stop})
	r.advance(10 * time.Second)
	r.loop.Stop()
	raw, err := os.ReadFile(state.Path(dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name      string
		available bool
		stopped   bool
	}{{"the car is still plugged in", true, true}, {"the car was unplugged during the outage", false, false}} {
		t.Run(c.name, func(t *testing.T) {
			cp := t.TempDir()
			if err := os.WriteFile(state.Path(cp), raw, 0o600); err != nil {
				t.Fatal(err)
			}
			r2 := bookRig(t, t0.Add(10*time.Minute), cp, 5000)
			r2.car.Set(func(rp *load.Report) { rp.Available = c.available })
			r2.loop.Start()
			r2.advance(40 * time.Second) // longer than the session absence
			if got := r2.last().in.Request.Kind == core.RequestStop; got != c.stopped {
				t.Errorf("the stop is in force after the restart: %v, want %v", got, c.stopped)
			}
			if c.stopped && r2.last().cmd.W() != 0 {
				t.Errorf("the load is commanded %v W under a stop", r2.last().cmd.W())
			}
			r2.loop.Stop()
		})
	}
}

// JRN-OVERRIDE-001.C2, REQ-ONE-OFF-LIFETIME-001.C2: a forced run for an amount of energy counts that energy across a
// restart, from the baseline it was accepted at.
func TestAnEnergyBoundedRunCountsItsEnergyAcrossARestart(t *testing.T) {
	dir := t.TempDir()
	r := bookRig(t, t0, dir, 0)
	r.loop.Start()
	r.advance(time.Minute)
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, EnergyWh: 120})
	r.advance(30 * time.Second) // about 25 Wh of 120
	r.loop.Stop()
	r2 := bookRig(t, t0.Add(time.Minute+31*time.Second), dir, 0)
	r2.loop.Start()
	if d := r2.last(); d.in.Request.Kind != core.RequestForced {
		t.Fatalf("after the restart, 25 Wh into a 120 Wh run, the request is %+v", d.in.Request)
	}
	r2.advance(3 * time.Minute)
	if d := r2.last(); d.in.Request.Kind != core.RequestNone {
		t.Errorf("3 minutes at 3 kW after the restart the 120 Wh run is still %+v", d.in.Request)
	}
	r2.loop.Stop()
}

// REQ-ONE-OFF-LIFETIME-001.C2: an unreadable requests section starts with
// no requests, said once, so the load goes on from its demands and is never
// raised.
func TestAnUnreadableRequestsSectionStartsWithNoRequests(t *testing.T) {
	dir := t.TempDir()
	f := state.Empty()
	f, err := f.With(loop.RequestsSection, "not a map of books")
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	r := bookRig(t, t0, dir, 0)
	r.loop.Start()
	r.advance(time.Minute)
	if d := r.last(); d.in.Request.Kind != core.RequestNone || d.cmd.W() != 0 {
		t.Errorf("an unreadable section left %+v, command %v W", d.in.Request, d.cmd.W())
	}
	lines := r.lines()
	said := 0
	for _, l := range lines {
		if strings.Contains(l, "one-off requests are lost") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("%d lines report the lost requests, want one:\n%s", said, strings.Join(lines, "\n"))
	}
}
