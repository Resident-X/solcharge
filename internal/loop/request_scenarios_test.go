package loop_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// bookRigOn is [bookRig] on the installation text given (the car's one demand
// is added to it).
func bookRigOn(t *testing.T, text, dir string, solarW float64) *rig {
	t.Helper()
	r := newRigAt(t, t0, text+carPolicy, load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, writeEvery, 4, 3
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(500 + solarW))
	return r
}

// started is a rig on the text given, running for three minutes on solarW of
// surplus, so a session is open and the car has taken what the surplus gives.
func started(t *testing.T, text string, solarW float64) *rig {
	t.Helper()
	r := bookRigOn(t, text, t.TempDir(), solarW)
	r.loop.Start()
	r.advance(3 * time.Minute)
	return r
}

// unplug makes the car unavailable, lets one second pass and gives the instant
// the session record first saw it gone.
func (r *rig) unplug(t *testing.T) time.Time {
	t.Helper()
	r.car.Set(func(rp *load.Report) { rp.Available = false })
	r.advance(time.Second)
	since := r.loop.Ledger().Open["car"].AbsentSince
	if since.IsZero() {
		t.Fatal("the session record did not see the car go")
	}
	return since
}

func (r *rig) plug() {
	r.car.Set(func(rp *load.Report) { rp.Available = true })
}

// held is the kind of one-off request the decision holds in force, as the
// decision's inputs say it.
func held(d decision, k request.Kind) bool {
	switch k {
	case request.Stop:
		return d.in.Request.Kind == core.RequestStop
	case request.Forced:
		return d.in.Request.Kind == core.RequestForced
	}
	return d.in.OneOff.Set()
}

// kindsOfRequest are one request of each kind, with the stated end given (zero
// for none).
func kindsOfRequest(until time.Time) []struct {
	name string
	kind request.Kind
	req  request.Request
} {
	return []struct {
		name string
		kind request.Kind
		req  request.Request
	}{
		{"a stop", request.Stop, request.Request{Kind: request.Stop, Until: until}},
		{"a forced run", request.Forced, request.Request{Kind: request.Forced, W: 3000, Until: until, EnergyWh: boundIf(until)}},
		{"a target", request.Goal, request.Request{Kind: request.Goal, WantWh: 1e6, Until: until}},
	}
}

// boundIf gives a forced run its bound when it has no stated end.
func boundIf(until time.Time) float64 {
	if until.IsZero() {
		return 1e6
	}
	return 0
}

// REQ-ONE-OFF-LIFETIME-001.C1, DEF-SESSION: a request of every kind applies
// until its session ends, and the session ends only once the load has been
// unavailable for the configured absence: one tick before it the request is in
// force, at the instant it is not; a load back inside the absence keeps it.
func TestARequestLapsesWithItsSessionAtTheConfiguredAbsence(t *testing.T) {
	for _, c := range kindsOfRequest(time.Time{}) {
		t.Run(c.name, func(t *testing.T) {
			r := started(t, fixture, 0)
			mustRequest(t, r, c.req)
			r.advance(10 * time.Second)
			if d := r.last(); !held(d, c.kind) {
				t.Fatalf("%s is not in force with the car plugged in: %+v %+v", c.name, d.in.Request, d.in.OneOff)
			}
			since := r.unplug(t)
			absence := r.last().cfg.SessionAbsence
			if absence != 30*time.Second {
				t.Fatalf("the configured absence is %v, this scenario is written for 30s", absence)
			}
			r.advance(absence + 3*time.Second)
			lapse := since.Add(absence)
			for _, at := range []time.Time{lapse.Add(-time.Second), lapse} {
				if got := r.at(at); !got.at.Equal(at) {
					t.Fatalf("no decision at %v, the nearest is at %v", at.Sub(t0), got.at.Sub(t0))
				}
			}
			for _, d := range r.rec.decisions() {
				if d.at.Before(since) {
					continue
				}
				if want := d.at.Before(lapse); held(d, c.kind) != want {
					t.Errorf("%s at %v (the car gone since %v, absence %v): in force %v, want %v", c.name, d.at.Sub(t0), since.Sub(t0), absence, held(d, c.kind), want)
				}
			}
			ss := r.loop.Ledger().Sessions
			if len(ss) == 0 || !ss[len(ss)-1].End.Equal(since) {
				t.Errorf("the ended session is %+v, want it ended when the car was first seen gone, %v", ss, since)
			}
			r.loop.Stop()
		})
	}
	t.Run("the car back one tick before the absence is over keeps it", func(t *testing.T) {
		r := started(t, fixture, 0)
		mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: time.Hour})
		since := r.unplug(t)
		r.advance(since.Add(29 * time.Second).Sub(r.clock.Now()))
		r.plug()
		r.advance(time.Minute)
		for _, d := range r.rec.decisions() {
			if !d.at.Before(since) && d.in.Request.Kind != core.RequestForced {
				t.Errorf("the forced run lapsed at %v though the car was back after 29 s", d.at.Sub(t0))
			}
		}
		if d := r.last(); d.cmd.W() < 3000 {
			t.Errorf("the forced run did not resume with the car back: %v W", d.cmd.W())
		}
		r.loop.Stop()
	})
}

// REQ-ONE-OFF-LIFETIME-001.C1: a request lapses at its stated time, the
// instant included, for a stop, a forced run and a target alike; one tick
// before it is in force.
func TestARequestLapsesAtItsStatedTimeThroughTheLoop(t *testing.T) {
	for _, c := range kindsOfRequest(t0.Add(3*time.Minute + 5*time.Minute)) {
		t.Run(c.name, func(t *testing.T) {
			r := started(t, fixture, 5000)
			end := t0.Add(8 * time.Minute)
			mustRequest(t, r, c.req)
			r.advance(end.Add(-time.Second).Sub(r.clock.Now()))
			if d := r.last(); !d.at.Equal(end.Add(-time.Second)) || !held(d, c.kind) {
				t.Errorf("one tick before the end (%v) the decision at %v has it in force: %v", end.Sub(t0), d.at.Sub(t0), held(d, c.kind))
			}
			r.advance(time.Second)
			if d := r.at(end); !d.at.Equal(end) || held(d, c.kind) {
				t.Errorf("at the end instant the decision at %v has it in force: %v", d.at.Sub(t0), held(d, c.kind))
			}
			r.advance(time.Second)
			if d := r.last(); held(d, c.kind) {
				t.Errorf("a tick after its end the request is still in force")
			}
			if c.kind == request.Stop {
				r.advance(3 * time.Minute)
				if d := r.last(); d.cmd.W() <= 0 {
					t.Errorf("after the stop ended the car is commanded %v W on 5 kW of surplus", d.cmd.W())
				}
			}
			r.loop.Stop()
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C3: a later request on the same load replaces an
// earlier one that conflicts with it, whether of the same kind or another, and
// the earlier no longer applies, not even once the later one has ended. A
// forced run and a target do not conflict, so they stand together
// (DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION).
func TestALaterConflictingRequestReplacesTheEarlierOne(t *testing.T) {
	cases := []struct {
		name         string
		first, later request.Request
		// after the later one ends, nothing is in force
		inForce func(d decision) (later bool)
		earlier func(d decision) bool
	}{
		{"a forced run by a forced run",
			request.Request{Kind: request.Forced, W: 3000, For: time.Hour},
			request.Request{Kind: request.Forced, W: 2000, For: 30 * time.Second},
			func(d decision) bool { return d.in.Request.Kind == core.RequestForced && d.in.Request.W == 2000 },
			func(d decision) bool { return d.in.Request.Kind != core.RequestNone }},
		{"a stop by a forced run",
			request.Request{Kind: request.Stop},
			request.Request{Kind: request.Forced, W: 2000, For: 30 * time.Second},
			func(d decision) bool { return d.in.Request.Kind == core.RequestForced },
			func(d decision) bool { return d.in.Request.Kind != core.RequestNone }},
		{"a forced run by a stop",
			request.Request{Kind: request.Forced, W: 3000, For: time.Hour},
			request.Request{Kind: request.Stop, Until: t0.Add(3*time.Minute + 40*time.Second)},
			func(d decision) bool { return d.in.Request.Kind == core.RequestStop },
			func(d decision) bool { return d.in.Request.Kind != core.RequestNone }},
		{"a target by a target",
			request.Request{Kind: request.Goal, WantWh: 1e6},
			request.Request{Kind: request.Goal, WantWh: 2e6, Until: t0.Add(3*time.Minute + 40*time.Second)},
			func(d decision) bool { return d.in.OneOff.Wh == 2e6 },
			func(d decision) bool { return d.in.OneOff.Set() }},
		{"a target by a stop",
			request.Request{Kind: request.Goal, WantWh: 1e6},
			request.Request{Kind: request.Stop, Until: t0.Add(3*time.Minute + 40*time.Second)},
			func(d decision) bool { return d.in.Request.Kind == core.RequestStop && !d.in.OneOff.Set() },
			func(d decision) bool { return d.in.OneOff.Set() }},
		{"a stop by a target",
			request.Request{Kind: request.Stop},
			request.Request{Kind: request.Goal, WantWh: 2e6, Until: t0.Add(3*time.Minute + 40*time.Second)},
			func(d decision) bool { return d.in.OneOff.Wh == 2e6 && d.in.Request.Kind == core.RequestNone },
			func(d decision) bool { return d.in.Request.Kind != core.RequestNone }},
		{"a stop by a stop",
			request.Request{Kind: request.Stop, Until: t0.Add(10 * time.Minute)},
			request.Request{Kind: request.Stop, Until: t0.Add(3*time.Minute + 40*time.Second)},
			func(d decision) bool { return d.in.Request.Kind == core.RequestStop },
			func(d decision) bool { return d.in.Request.Kind != core.RequestNone }},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := started(t, fixture, 0)
			mustRequest(t, r, c.first)
			r.advance(5 * time.Second)
			mustRequest(t, r, c.later)
			if d := r.last(); !c.inForce(d) {
				t.Fatalf("the later request is not the one in force: %+v %+v", d.in.Request, d.in.OneOff)
			}
			r.advance(10 * time.Second)
			if d := r.last(); !c.inForce(d) {
				t.Errorf("the later request does not hold: %+v %+v", d.in.Request, d.in.OneOff)
			}
			r.advance(time.Minute) // past the later one's end
			if d := r.last(); c.earlier(d) {
				t.Errorf("the earlier request applies again once the later one ended: %+v %+v", d.in.Request, d.in.OneOff)
			}
			r.loop.Stop()
		})
	}
	t.Run("a forced run and a target stand together", func(t *testing.T) {
		r := started(t, fixture, 0)
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: 1e6})
		mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: time.Hour})
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: 2e6})
		if d := r.last(); d.in.Request.Kind != core.RequestForced || d.in.OneOff.Wh != 2e6 {
			t.Errorf("a new target replaced the forced run or kept the old target: %+v %+v", d.in.Request, d.in.OneOff)
		}
		r.loop.Stop()
	})
}

// REQ-ONE-OFF-LIFETIME-001.C2, JRN-OVERRIDE-001.C2: a target whose session
// ended during an outage is gone, and a stop whose stated end passed during
// one is not in force, both at the first decision after the restart.
func TestARequestWhoseEndPassedInAnOutageIsGoneAfterTheRestart(t *testing.T) {
	cases := []struct {
		name      string
		req       request.Request
		kind      request.Kind
		available bool
		at        time.Duration // the restart, after the request was made
		inForce   bool
	}{
		{"a target, session ended in the outage", request.Request{Kind: request.Goal, WantWh: 1e6}, request.Goal, false, 5 * time.Minute, false},
		{"a target, car still plugged in", request.Request{Kind: request.Goal, WantWh: 1e6}, request.Goal, true, 5 * time.Minute, true},
		{"a stop, stated end one second ahead", request.Request{Kind: request.Stop, Until: t0.Add(3*time.Minute + 5*time.Minute)}, request.Stop, true, 5*time.Minute - time.Second, true},
		{"a stop, stated end now", request.Request{Kind: request.Stop, Until: t0.Add(3*time.Minute + 5*time.Minute)}, request.Stop, true, 5 * time.Minute, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := bookRigOn(t, fixture, dir, 0)
			r.loop.Start()
			r.advance(3 * time.Minute)
			mustRequest(t, r, c.req)
			asked := r.clock.Now()
			r.advance(5 * time.Second)
			r.loop.Stop()
			r2 := newRigAt(t, asked.Add(c.at), fixture+carPolicy, load.Passes{"car": true}, nil, func(o *loop.Options) {
				o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, writeEvery, 4, 3
			})
			r2.site.SetHouse(simsite.Constant(500))
			r2.site.SetSolar(simsite.Constant(500))
			r2.car.Set(func(rp *load.Report) { rp.Available = c.available })
			r2.loop.Start()
			if got := held(r2.last(), c.kind); got != c.inForce && c.available {
				t.Errorf("at the first decision %v after the request: in force %v, want %v", c.at, got, c.inForce)
			}
			if !c.available {
				if got := held(r2.last(), c.kind); !got {
					t.Errorf("the session had not yet been away the absence at the first decision, yet the request is gone")
				}
				r2.advance(35 * time.Second) // longer than the absence
				if got := held(r2.last(), c.kind); got != c.inForce {
					t.Errorf("after the absence: in force %v, want %v", got, c.inForce)
				}
			}
			r2.loop.Stop()
		})
	}
}

// forcedAt is the command the car is passed 30 s into a forced run of w
// watts for an hour, on an installation and the surplus given.
func forcedAt(t *testing.T, text string, solarW, w float64) float64 {
	t.Helper()
	r := started(t, text, solarW)
	mustRequest(t, r, request.Request{Kind: request.Forced, W: w, For: time.Hour})
	r.advance(30 * time.Second)
	got := r.last()
	r.loop.Stop()
	if got.in.Request.Kind != core.RequestForced || got.in.Request.W != w {
		t.Fatalf("the forced run of %v W is not in force: %+v", w, got.in.Request)
	}
	return got.cmd.W()
}

// JRN-OVERRIDE-001.C1, OBL-SAFETY-001: a forced run draws its requested power
// whatever the surplus, as the load's resolution gives it (whole half amps at
// 230 V, rounded up), and a request one watt over the load's hard limit is
// held at the limit, not refused or stopped.
func TestAForcedRunDrawsItsPowerWhateverTheSurplusWithinTheLoadsHardLimit(t *testing.T) {
	t.Parallel()
	for _, solar := range []float64{0, 6000} {
		for _, c := range []struct {
			name      string
			w, want   float64
			surplusIs string
		}{
			{"the requested power", 3000, 3105, ""},
			{"one control step under the load's limit (19.5 A)", 4485, 4485, ""},
			{"at the load's limit (20 A)", 4600, 4600, ""},
			{"one watt over the load's limit", 4601, 4600, ""},
			{"far over the load's limit", 9000, 4600, ""},
		} {
			t.Run(fmt.Sprintf("%v W of surplus, %s", solar, c.name), func(t *testing.T) {
				if got := forcedAt(t, fixture, solar, c.w); got != c.want {
					t.Errorf("a forced run of %v W on %v W of surplus is commanded %v W, want %v W", c.w, solar, got, c.want)
				}
			})
		}
	}
	t.Run("with no run the car draws nothing on no surplus", func(t *testing.T) {
		r := started(t, fixture, 0)
		if d := r.last(); d.cmd.W() != 0 {
			t.Errorf("the car is commanded %v W with no request and no surplus", d.cmd.W())
		}
		r.loop.Stop()
	})
}

// JRN-OVERRIDE-001.C1, OBL-SAFETY-001.C8: a forced run draws within the site's
// hard limit (16 A, 3680 W), which bounds the controlled loads' commanded draw
// and not the house load: up to it as asked, one watt over held at it, whatever
// the house draws.
func TestAForcedRunIsHeldAtTheSitesHardLimit(t *testing.T) {
	site16 := strings.Replace(fixture, "hard_limit_a: 40", "hard_limit_a: 16", 1)
	for _, house := range []float64{0, 500, 2000} {
		for _, c := range []struct {
			name    string
			w, want float64
		}{
			{"one control step under the limit (15.5 A)", 3565, 3565},
			{"at the limit (16 A)", 3680, 3680},
			{"one watt over the limit", 3681, 3680},
		} {
			t.Run(fmt.Sprintf("%v W of house load, %s", house, c.name), func(t *testing.T) {
				r := bookRigOn(t, site16, t.TempDir(), 0)
				r.site.SetHouse(simsite.Constant(house))
				r.site.SetSolar(simsite.Constant(house))
				r.loop.Start()
				r.advance(3 * time.Minute)
				mustRequest(t, r, request.Request{Kind: request.Forced, W: c.w, For: time.Hour})
				r.advance(30 * time.Second)
				got := r.last()
				r.loop.Stop()
				if got.in.Request.Kind != core.RequestForced || got.in.Request.W != c.w {
					t.Fatalf("the forced run of %v W is not in force: %+v", c.w, got.in.Request)
				}
				if got.cmd.W() != c.want {
					t.Errorf("a forced run of %v W on a 3680 W site with %v W of house load is commanded %v W, want %v W", c.w, house, got.cmd.W(), c.want)
				}
			})
		}
	}
}

// JRN-OVERRIDE-001.C1: cancelling a forced run returns the load to its
// demands at once, in the decision the withdrawal causes.
func TestCancellingAForcedRunReturnsTheLoadToItsDemandsAtOnce(t *testing.T) {
	r := started(t, fixture, 0)
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: time.Hour})
	r.advance(20 * time.Second)
	if d := r.last(); d.cmd.W() < 3000 {
		t.Fatalf("the forced run does not draw: %v W", d.cmd.W())
	}
	if err := r.loop.Withdraw("car", request.Forced); err != nil {
		t.Fatal(err)
	}
	// the demands give it no surplus to run on, so it falls from the run's
	// power to no more than its floor (1380 W) in the decision at the cancel
	if d := r.last(); !d.at.Equal(r.clock.Now()) || d.in.Request.Kind != core.RequestNone || d.cmd.W() > 1380 {
		t.Errorf("the decision at the cancel is at %v with %+v, command %v W: want the demands, no more than the floor, in that tick", d.at.Sub(t0), d.in.Request, d.cmd.W())
	}
	r.loop.Stop()
}

// JRN-OVERRIDE-001.C1, JRN-SESSION-TARGET-001.C2: a forced run ends with the
// load becoming unavailable: the load is commanded off at once, and the run
// lapses with its session once the configured absence has passed.
func TestAForcedRunEndsWhenTheLoadBecomesUnavailable(t *testing.T) {
	r := started(t, fixture, 0)
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: time.Hour})
	r.advance(20 * time.Second)
	since := r.unplug(t)
	r.advance(40 * time.Second)
	for _, d := range r.rec.decisions() {
		if d.at.Before(since) {
			continue
		}
		if d.cmd.W() != 0 {
			t.Errorf("at %v, the car being gone, it is commanded %v W", d.at.Sub(t0), d.cmd.W())
		}
		if d.in.Request.Kind == core.RequestForced && !d.at.Before(since.Add(30*time.Second)) {
			t.Errorf("at %v, past the absence, the forced run is still in force", d.at.Sub(t0))
		}
	}
	r.plug()
	r.advance(2 * time.Minute)
	if d := r.last(); d.in.Request.Kind != core.RequestNone || d.cmd.W() != 0 {
		t.Errorf("a car back after its session ended is under %+v at %v W, want a new session with no request", d.in.Request, d.cmd.W())
	}
	r.loop.Stop()
}

// trailOf runs n ticks and gives, per tick, the command the load is passed and
// the energy the session record holds after it; index 0 is the moment before
// the first tick. The decision at tick j judges the energy of tick j-1.
func (r *rig) trailOf(n int) (cmd, energy []float64) {
	cmd = []float64{r.last().cmd.W()}
	energy = []float64{r.loop.Ledger().Open["car"].EnergyWh()}
	for range n {
		r.advance(time.Second)
		cmd = append(cmd, r.last().cmd.W())
		energy = append(energy, r.loop.Ledger().Open["car"].EnergyWh())
	}
	return cmd, energy
}

// stopsAt is the first tick at which a target of wh is judged reached: the
// first j whose judged energy, that of tick j-1, covers it.
func stopsAt(energy []float64, wh float64) int {
	for j := 1; j < len(energy); j++ {
		if energy[j-1] >= wh {
			return j
		}
	}
	return -1
}

// firstOff is the first tick at which the car is commanded off.
func firstOff(cmd []float64) int {
	for j := 1; j < len(cmd); j++ {
		if cmd[j] == 0 {
			return j
		}
	}
	return -1
}

// runToTarget runs the car on 5 kW for three minutes, makes the request and
// gives the trail of the following n ticks, with the rig still running.
func runToTarget(t *testing.T, text string, q *request.Request, n int) (r *rig, cmd, energy []float64) {
	t.Helper()
	r = started(t, text, 5000)
	if q != nil {
		mustRequest(t, r, *q)
	}
	cmd, energy = r.trailOf(n)
	return r, cmd, energy
}

// probeBound is the energy the session holds after tick k-1 of a run with no
// target: a target of exactly that is covered by the decision at tick k.
func probeBound(t *testing.T, text string, k int) float64 {
	t.Helper()
	r, cmd, energy := runToTarget(t, text, nil, k+3)
	r.loop.Stop()
	if firstOff(cmd) != -1 {
		t.Fatalf("the probe run stopped by itself: %v", cmd)
	}
	if energy[k]-energy[k-1] <= 1 {
		t.Fatalf("the probe's energy step %v is too small for a one watt-hour near-miss", energy[k]-energy[k-1])
	}
	return energy[k-1]
}

// JRN-SESSION-TARGET-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a
// session target is reached when the energy delivered in the session covers it:
// the load draws while the energy is short of it, one watt-hour short included,
// and is off in the decision that judges it covered, at the target exactly.
func TestASessionTargetStopsTheLoadWhereTheDeliveredEnergyCoversIt(t *testing.T) {
	const k = 12
	bound := probeBound(t, fixture, k)
	for _, c := range []struct {
		name string
		wh   float64
		ends int
	}{
		{"positive: ten watt-hours past the bound", bound + 10, -1},
		{"near-miss: one watt-hour short of the bound's cover", bound + 1, k + 1},
		{"boundary: exactly the bound", bound, k},
	} {
		t.Run(c.name, func(t *testing.T) {
			r, cmd, energy := runToTarget(t, fixture, &request.Request{Kind: request.Goal, WantWh: c.wh}, 40)
			defer r.loop.Stop()
			want := stopsAt(energy, c.wh)
			if c.ends != -1 && want != c.ends {
				t.Fatalf("the scenario is off: a target of %v is covered at tick %d, expected %d", c.wh, want, c.ends)
			}
			if got := firstOff(cmd); got != want {
				t.Errorf("a target of %v Wh: the load is first off at tick %d, want tick %d (the decision that judges the energy covered)", c.wh, got, want)
			}
			for j := want; j < len(cmd); j++ {
				if cmd[j] != 0 {
					t.Fatalf("the load draws %v W at tick %d, after the target was reached", cmd[j], j)
				}
			}
		})
	}
}

// JRN-SESSION-TARGET-001.C1: a reached target keeps the load stopped for the
// rest of the session, however long, and a new target set above the energy
// delivered resumes it; one the energy already covers does not; a session that
// has ended takes the target with it, so the car charges on surplus again.
func TestAReachedTargetStaysStoppedUntilTheSessionEndsOrANewTargetIsSet(t *testing.T) {
	t.Parallel()
	const k = 12
	bound := probeBound(t, fixture, k)
	reached := func(t *testing.T) *rig {
		r, cmd, _ := runToTarget(t, fixture, &request.Request{Kind: request.Goal, WantWh: bound}, 30)
		if firstOff(cmd) != k {
			t.Fatalf("the target was not reached at tick %d: %v", k, cmd)
		}
		return r
	}
	drew := func(r *rig, from int) bool {
		for _, d := range r.rec.decisions()[from:] {
			if d.cmd.W() > 0 {
				return true
			}
		}
		return false
	}
	t.Run("stopped for ten minutes of sun", func(t *testing.T) {
		r := reached(t)
		n := len(r.rec.decisions())
		r.advance(10 * time.Minute)
		if drew(r, n) {
			t.Errorf("the load drew again with the target reached and the session open")
		}
		r.loop.Stop()
	})
	t.Run("a new target one watt-hour above the delivered energy resumes it", func(t *testing.T) {
		r := reached(t)
		e := r.loop.Ledger().Open["car"].EnergyWh()
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: e + 1})
		n := len(r.rec.decisions())
		r.advance(10 * time.Minute) // the load's own minimum off time passes first
		if !drew(r, n) {
			t.Errorf("a new target of %v Wh above the %v Wh delivered did not resume the load", e+1, e)
		}
		r.loop.Stop()
	})
	t.Run("a new target the delivered energy already covers does not", func(t *testing.T) {
		r := reached(t)
		e := r.loop.Ledger().Open["car"].EnergyWh()
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: e})
		n := len(r.rec.decisions())
		r.advance(3 * time.Minute)
		if drew(r, n) {
			t.Errorf("a new target of %v Wh, already delivered, resumed the load", e)
		}
		r.loop.Stop()
	})
	t.Run("the session ending takes the target with it", func(t *testing.T) {
		r := reached(t)
		r.unplug(t)
		r.advance(40 * time.Second)
		r.plug()
		n := len(r.rec.decisions())
		r.advance(10 * time.Minute) // the load's own minimum off time passes first
		if !drew(r, n) {
			t.Errorf("a car plugged in for a new session did not charge on 5 kW of surplus")
		}
		if d := r.last(); d.in.OneOff.Set() {
			t.Errorf("the new session still has the old target %+v", d.in.OneOff)
		}
		r.loop.Stop()
	})
}

// frozenSession is a rig whose car has charged for three minutes and been
// unplugged for a few seconds, so its session is open and its energy is held
// still, the energy given; the session ends 30 s after the car was first seen
// gone.
func frozenSession(t *testing.T) (*rig, float64) {
	t.Helper()
	r := started(t, fixture, 5000)
	r.unplug(t)
	r.advance(6 * time.Second)
	e := r.loop.Ledger().Open["car"].EnergyWh()
	r.advance(2 * time.Second)
	if again := r.loop.Ledger().Open["car"].EnergyWh(); again != e || e <= 0 {
		t.Fatalf("the session's energy is %v then %v, want a still, positive amount", e, again)
	}
	return r, e
}

// endedSession lets the absence pass and gives the one ended session.
func endedSession(t *testing.T, r *rig) core.Session {
	t.Helper()
	r.advance(40 * time.Second)
	ss := r.loop.Ledger().Sessions
	r.loop.Stop()
	if len(ss) != 1 {
		t.Fatalf("the record holds %d ended sessions, want 1", len(ss))
	}
	return ss[0]
}

// REQ-SESSION-RECORD-001.C2: an ended session's record states the target set
// for it or none, whether it was reached and when: energy just under the target
// is not reached, energy exactly covering it is reached at the decision that
// covered it, and a replaced target is the one stated, its outcome started
// afresh.
func TestAnEndedSessionRecordStatesItsTargetAndWhetherItWasReached(t *testing.T) {
	t.Run("no target set", func(t *testing.T) {
		r, _ := frozenSession(t)
		if tg := endedSession(t, r).Target; tg != nil {
			t.Errorf("a session with no target states %+v", tg)
		}
	})
	t.Run("near-miss: a hundredth of a watt-hour short", func(t *testing.T) {
		r, e := frozenSession(t)
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: e + 0.01})
		tg := endedSession(t, r).Target
		if tg == nil || tg.Wh != e+0.01 || tg.Reached || !tg.ReachedAt.IsZero() || strings.TrimSpace(tg.Text) == "" {
			t.Errorf("the record of a target %v Wh over the %v Wh delivered states %+v", e+0.01, e, tg)
		}
	})
	t.Run("boundary: exactly covered", func(t *testing.T) {
		r, e := frozenSession(t)
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: e})
		// the energy already covers it, and the decision that follows the
		// request is the first to judge it so
		asked := r.clock.Now().Add(time.Second)
		tg := endedSession(t, r).Target
		if tg == nil || tg.Wh != e || !tg.Reached || !tg.ReachedAt.Equal(asked) || strings.TrimSpace(tg.Text) == "" {
			t.Errorf("the record of a target of exactly the %v Wh delivered states %+v, want it reached at %v", e, tg, asked.Sub(t0))
		}
	})
	t.Run("a reached target replaced by one not yet reached", func(t *testing.T) {
		r, e := frozenSession(t)
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: e})
		r.advance(time.Second)
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: e + 0.01})
		tg := endedSession(t, r).Target
		if tg == nil || tg.Wh != e+0.01 || tg.Reached || !tg.ReachedAt.IsZero() {
			t.Errorf("the record states %+v, want only the later target, not reached", tg)
		}
	})
	t.Run("a target not yet reached replaced by one reached", func(t *testing.T) {
		r, e := frozenSession(t)
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: e + 1000})
		r.advance(time.Second)
		mustRequest(t, r, request.Request{Kind: request.Goal, WantWh: e})
		asked := r.clock.Now().Add(time.Second) // the decision that follows the request
		tg := endedSession(t, r).Target
		if tg == nil || tg.Wh != e || !tg.Reached || !tg.ReachedAt.Equal(asked) {
			t.Errorf("the record states %+v, want only the later target, reached at %v", tg, asked.Sub(t0))
		}
	})
}

// withConversion is the installation with the car's efficiency and the
// capacity configured.
func withConversion(efficiency float64, capacityKWh any) string {
	return strings.Replace(fixture, "    hard_limit_a: 20\n",
		fmt.Sprintf("    hard_limit_a: 20\n    efficiency: %v\n    capacity_kwh: %v\n", efficiency, capacityKWh), 1)
}

// level is a level target from half to full: (100-50)/100 is exact, so with an
// efficiency of one half the energy to deliver is exactly the capacity.
func level(capacityWh float64) request.Request {
	return request.Request{Kind: request.Goal, WantLevel: &request.Level{Start: 50, Goal: 100, CapacityWh: capacityWh}}
}

// REQ-CHARGE-LEVEL-TARGET-001.C1, JRN-SESSION-TARGET-001.C1: a target with a
// starting level is reached once the delivered energy, converted at the
// request's capacity and the configured efficiency, covers the difference:
// just under is not reached, exactly covering is, and over stays reached.
func TestALevelTargetIsReachedWhereTheConvertedEnergyCoversTheDifference(t *testing.T) {
	t.Parallel()
	const k = 12
	text := withConversion(0.5, 50) // a configured capacity the request's overrides
	bound := probeBound(t, text, k)
	for _, c := range []struct {
		name       string
		capacityWh float64
		ends       int
	}{
		{"near-miss: a watt-hour more than the bound needs", bound + 1, k + 1},
		{"boundary: exactly the bound", bound, k},
	} {
		t.Run(c.name, func(t *testing.T) {
			q := level(c.capacityWh)
			r, cmd, energy := runToTarget(t, text, &q, 40)
			defer r.loop.Stop()
			if wh := r.last().in.OneOff.Wh; wh != c.capacityWh {
				t.Fatalf("the level converts to %v Wh, want %v: the half to full of the request's capacity at half efficiency", wh, c.capacityWh)
			}
			if want := stopsAt(energy, c.capacityWh); want != c.ends || firstOff(cmd) != c.ends {
				t.Errorf("a level needing %v Wh: covered at tick %d, load first off at tick %d, want both at %d", c.capacityWh, want, firstOff(cmd), c.ends)
			}
		})
	}
	t.Run("over stays reached", func(t *testing.T) {
		q := level(bound)
		r, cmd, _ := runToTarget(t, text, &q, 30)
		defer r.loop.Stop()
		if firstOff(cmd) != k {
			t.Fatalf("the level was not reached at tick %d: %v", k, cmd)
		}
		// a forced run ignores the target and takes the energy over it
		mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, For: 3 * time.Minute})
		r.advance(2 * time.Minute)
		if d := r.last(); d.in.Request.Kind != core.RequestForced || !d.in.OneOff.Set() {
			t.Fatalf("the forced run beside the target is %+v, target %+v", d.in.Request, d.in.OneOff)
		}
		e := r.loop.Ledger().Open["car"]
		if e.EnergyWh() <= bound+50 || e.Target == nil || !e.Target.Reached {
			t.Errorf("with %v Wh delivered over a %v Wh level the session states %+v, want it still reached", e.EnergyWh(), bound, e.Target)
		}
	})
	t.Run("the configured capacity when the request gives none", func(t *testing.T) {
		// capacity_kwh is read in kilowatt-hours and the target in watt-hours:
		// pick a bound whose conversion is exact, and its next watt-hour too.
		r, _, energy := runToTarget(t, text, nil, 63)
		r.loop.Stop()
		kk := 0
		for j := 10; j <= 60 && kk == 0; j++ {
			if x := energy[j-1]; x/1000*1000 == x && (x+1)/1000*1000 == x+1 {
				kk = j
			}
		}
		if kk == 0 {
			t.Fatal("no tick of the probe has a bound whose kilowatt-hour conversion is exact")
		}
		for _, c := range []struct {
			name string
			wh   float64
			ends int
		}{
			{"near-miss: a watt-hour more than the bound needs", energy[kk-1] + 1, kk + 1},
			{"boundary: exactly the bound", energy[kk-1], kk},
		} {
			cfg := withConversion(0.5, c.wh/1000)
			q := level(0)
			r, cmd, energy := runToTarget(t, cfg, &q, 70)
			if wh := r.last().in.OneOff.Wh; wh != c.wh {
				t.Errorf("%s: the level converts to %v Wh, want %v", c.name, wh, c.wh)
			}
			if want := stopsAt(energy, c.wh); want != c.ends || firstOff(cmd) != c.ends {
				t.Errorf("%s: covered at tick %d, load first off at tick %d, want both at %d", c.name, want, firstOff(cmd), c.ends)
			}
			r.loop.Stop()
		}
	})
}

// restartEnergyRun makes a forced run for boundWh on a car that meters its own
// energy, stops the program, restarts it on the same state with downWh drawn
// while it was down, and reports whether the run is in force at the first
// decision after the restart, with the energy since the run was accepted that
// the record shows then.
func restartEnergyRun(t *testing.T, boundWh, downWh float64) (inForce bool, deliveredWh float64) {
	t.Helper()
	dir := t.TempDir()
	build := func(start time.Time, base float64) (*rig, *meteredCar) {
		var car *meteredCar
		now := func() time.Time { return start } // until the rig's clock exists
		r := newRigAt(t, start, fixture+carPolicy, load.Passes{"car": true}, func(m *loadtest.Memory) load.Driver {
			car = &meteredCar{Memory: m, base: base, now: func() time.Time { return now() }}
			return car
		}, func(o *loop.Options) {
			o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, writeEvery, 4, 3
		})
		now = r.clock.Now
		r.site.SetHouse(simsite.Constant(500))
		r.site.SetSolar(simsite.Constant(500))
		return r, car
	}
	r1, _ := build(t0, 1000)
	r1.loop.Start()
	r1.advance(time.Minute)
	baseWh := r1.loop.Ledger().Loads["car"].Total.Sum()
	mustRequest(t, r1, request.Request{Kind: request.Forced, W: 3000, EnergyWh: boundWh})
	r1.advance(30 * time.Second)
	r1.loop.Stop()
	m1 := saved(t, dir).Meters["car"]
	r2, _ := build(t0.Add(time.Minute+31*time.Second), m1.Wh+downWh)
	r2.loop.Start()
	r2.advance(time.Second) // the meter's first reading brings the gap's energy in
	delivered := r2.loop.Ledger().Loads["car"].Total.Sum() - baseWh
	r2.advance(time.Second) // the next decision judges that total
	d := r2.last()
	r2.loop.Stop()
	return d.in.Request.Kind == core.RequestForced, delivered
}

// REQ-ONE-OFF-LIFETIME-001.C2, JRN-OVERRIDE-001.C2: a forced run for an amount
// of energy survives a restart to its original amount, counted from the
// energy record that covers every load, including energy drawn while the
// program was down: one watt-hour short of the amount it still runs, at the
// amount it ends, and the same amount ends sooner when the down time drew.
func TestAnEnergyBoundedRunEndsAtItsAmountAcrossARestartWithEnergyDrawnWhileDown(t *testing.T) {
	for _, downWh := range []float64{400, 1500} {
		t.Run(fmt.Sprintf("%.0f Wh drawn while down", downWh), func(t *testing.T) {
			_, got := restartEnergyRun(t, 1e9, downWh)
			if got < downWh {
				t.Fatalf("the probe shows %.2f Wh at the restart, want at least the %.0f Wh drawn while down", got, downWh)
			}
			// the energy at the first decision after the restart, taken
			// from a run with the same inputs; the bound is set against it
			bound := got
			for _, c := range []struct {
				name    string
				boundWh float64
				runs    bool
			}{
				{"well over: runs", bound + 100, true},
				{"near-miss: one watt-hour over runs", bound + 1, true},
				{"boundary: at the amount ends", bound, false},
				{"just under: ends", bound - 1, false},
			} {
				in, _ := restartEnergyRun(t, c.boundWh, downWh)
				if in != c.runs {
					t.Errorf("%s: a bound of %.3f Wh with %.3f Wh delivered at the restart: in force %v, want %v", c.name, c.boundWh, bound, in, c.runs)
				}
			}
		})
	}
	t.Run("energy drawn while down ends a run that would otherwise go on", func(t *testing.T) {
		_, noDown := restartEnergyRun(t, 1e9, 0)
		in, _ := restartEnergyRun(t, noDown+100, 0)
		if !in {
			t.Fatalf("a bound 100 Wh over what the run delivered by the restart ended without the down time")
		}
		if in, _ := restartEnergyRun(t, noDown+100, 400); in {
			t.Errorf("400 Wh drawn while down against a bound 100 Wh over the run's own energy did not end the run")
		}
	})
}

// withoutSessions is the car on a device type declared always available, so
// the load has no sessions (DEF-SESSION), with one surplus-only demand that
// applies every day around the clock, so a stop or a withdrawal has the
// standing demand to return to on any day.
func withoutSessions(t *testing.T, solarW float64) *rig {
	t.Helper()
	d := device.Charger
	d.AlwaysAvailable = true
	reg, err := device.NewRegistry(d)
	if err != nil {
		t.Fatal(err)
	}
	policy := "standing_policy:\n  demands:\n    - name: car solar\n      load: car\n      days: [mon, tue, wed, thu, fri, sat, sun]\n      from: \"00:00\"\n      until: \"00:00\"\n" +
		"  priority:\n    - {load: car, demand: car solar}\n"
	r := newRigIn(t, t0, reg, fixture+policy, load.Passes{"car": true}, nil, nil)
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(500 + solarW))
	return r
}

// metered advances the virtual clock d with the site meter reading every 40 s,
// inside the freshness of the site's measurement.
func (r *rig) metered(d time.Duration) {
	stop := r.meter(40 * time.Second)
	r.clock.Advance(d)
	stop()
}

// stopWithNoEnd stops a load without sessions with no stated end, runs the
// stretches given with surplus available throughout, checks the load is held
// off at every decision through each, then withdraws the stop.
func stopWithNoEnd(t *testing.T, stretches ...time.Duration) {
	t.Helper()
	r := withoutSessions(t, 5000)
	r.loop.Start()
	r.metered(3 * time.Minute)
	if d := r.last(); d.cmd.W() <= 0 {
		t.Fatalf("the surplus does not start the load before the stop: %v W", d.cmd.W())
	}
	mustRequest(t, r, request.Request{Kind: request.Stop})
	skip := len(r.rec.decisions()) - 1
	from := r.last().at
	if d := r.last(); !held(d, request.Stop) || d.cmd.W() != 0 {
		t.Fatalf("the stop is not in force at the decision of the request: %+v, %v W", d.in.Request, d.cmd.W())
	}
	var total time.Duration
	for _, s := range stretches {
		r.metered(s)
		total += s
		ds := r.rec.decisions()[skip:]
		for _, d := range ds {
			if !held(d, request.Stop) || d.cmd.W() != 0 {
				t.Fatalf("after %v: at %v the stop is in force %v and the load is commanded %v W", total, d.at.Sub(t0), held(d, request.Stop), d.cmd.W())
			}
		}
		last := ds[len(ds)-1]
		if last.at.Sub(from) < total-time.Minute || last.in.Site.Grid.Received.Before(last.at.Add(-time.Minute)) {
			t.Fatalf("after %v the last decision is at %v on a measurement from %v: surplus was not available throughout", total, last.at.Sub(from), last.in.Site.Grid.Received.Sub(from))
		}
	}
	before := len(r.rec.decisions())
	if err := r.loop.Withdraw("car", request.Stop); err != nil {
		t.Fatal(err)
	}
	ds := r.rec.decisions()
	if len(ds) != before+1 || !ds[before].at.Equal(r.clock.Now()) || held(ds[before], request.Stop) {
		t.Fatalf("the withdrawal was not decided on at once, without the stop: %d decisions, was %d", len(ds), before)
	}
	r.metered(3 * time.Minute)
	if d := r.last(); held(d, request.Stop) || d.cmd.W() <= 0 {
		t.Errorf("after the withdrawal the load is commanded %v W on 5 kW of surplus", d.cmd.W())
	}
	r.loop.Stop()
}

// REQ-ONE-OFF-LIFETIME-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN: a
// stop that states no end holds a load without sessions off through available
// surplus, the load commanded above off at no decision, and a withdrawal takes
// it out of the very decision it is made at and returns the load to its
// standing demand, which starts it on the surplus. This is the fast case, an
// hour; the day and the week are the slow case below.
func TestAStopWithNoEndHoldsALoadWithoutSessionsUntilWithdrawn(t *testing.T) {
	stopWithNoEnd(t, 30*time.Minute, 30*time.Minute)
}

// REQ-ONE-OFF-LIFETIME-001.C5, DEC-STOP-WITHOUT-END-HOLDS-UNTIL-WITHDRAWN: the
// same stop still holds after a day and after a week of available surplus,
// however long. Slow: a week of decisions is over the per-test target.
func TestAStopWithNoEndStillHoldsAfterADayAndAWeek(t *testing.T) {
	if testing.Short() {
		t.Skip("a week of virtual time is over the per-test target; it runs on demand and in the daily run")
	}
	stopWithNoEnd(t, 24*time.Hour, 6*24*time.Hour)
}

// REQ-ONE-OFF-LIFETIME-001.C5: on a load without sessions a stop that states
// an end still lapses at it, one tick before it in force and at the instant
// not, the load returning to its demand.
func TestAStopWithAnEndOnALoadWithoutSessionsLapsesAtIt(t *testing.T) {
	r := withoutSessions(t, 5000)
	r.loop.Start()
	r.metered(3 * time.Minute)
	end := r.clock.Now().Add(5 * time.Minute)
	mustRequest(t, r, request.Request{Kind: request.Stop, Until: end})
	r.advance(end.Add(-time.Second).Sub(r.clock.Now()))
	if d := r.last(); !d.at.Equal(end.Add(-time.Second)) || !held(d, request.Stop) || d.cmd.W() != 0 {
		t.Errorf("one tick before the end the decision at %v has the stop in force: %v, %v W", d.at.Sub(t0), held(d, request.Stop), d.cmd.W())
	}
	r.advance(time.Second)
	if d := r.at(end); !d.at.Equal(end) || held(d, request.Stop) {
		t.Errorf("at the end instant the decision at %v has the stop in force", d.at.Sub(t0))
	}
	r.advance(3 * time.Minute)
	if d := r.last(); held(d, request.Stop) || d.cmd.W() <= 0 {
		t.Errorf("after the stop ended the load is commanded %v W on 5 kW of surplus", d.cmd.W())
	}
	r.loop.Stop()
}
