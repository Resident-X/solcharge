package loop_test

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/request"
	coresite "github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

func zoneNamed(t *testing.T, name string) *time.Location {
	t.Helper()
	z, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return z
}

// siteZone is the zone the fixture configures the site in.
func siteZone(t *testing.T) *time.Location { t.Helper(); return zoneNamed(t, "Europe/London") }

// The hosts' zones the cases run in. At t0, 11:00 on 1 June at the site, ahead
// reads 22:00 on 1 June and farAhead reads 00:00 on 2 June, so each disagrees
// with the site about the hour, and about which day some ends fall on.
const (
	ahead    = "Pacific/Auckland"
	farAhead = "Pacific/Kiritimati"
)

// reasonNow is a rig of the car on a host in the zone named, and the latest
// reason its view published.
func reasonNow(t *testing.T, host string) (*rig, func() string) {
	t.Helper()
	var mu sync.Mutex
	why := ""
	r := newRigAt(t, t0.In(zoneNamed(t, host)), fixture+carPolicy, load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.Observe = func(o loop.Observation) {
			mu.Lock()
			defer mu.Unlock()
			for _, v := range o.Loads {
				why = v.Reason
			}
		}
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(5500))
	return r, func() string {
		mu.Lock()
		defer mu.Unlock()
		return why
	}
}

// OBL-USABILITY-001.C1: on a host whose clock is in another zone, the clock end
// stated on a stop or a target, and a target's deadline, are said in the reason
// in the site's time, and "today" and "tomorrow" follow the site's date. The
// request keeps the times it was given, in the zone it was given them.
func TestAStopsAndATargetsEndAreSaidInSiteTimeOnAHostInAnotherZone(t *testing.T) {
	// The requests are made at 11:01 site time.
	const sameDay, nextDay = 3 * time.Hour, 13*time.Hour + 30*time.Minute
	for _, c := range []struct {
		name, host string
		in         time.Duration
		want       string
	}{
		{"the host already on the next day", ahead, sameDay, "14:01 today"},
		{"the site on the next day and the host not", farAhead, nextDay, "00:31 tomorrow"},
	} {
		for _, k := range []struct {
			name string
			req  func(end time.Time) request.Request
		}{
			{"stop", func(end time.Time) request.Request { return request.Request{Kind: request.Stop, Until: end} }},
			{"target with an end", func(end time.Time) request.Request {
				return request.Request{Kind: request.Goal, WantWh: 2000, Until: end}
			}},
			{"target with a deadline", func(end time.Time) request.Request {
				return request.Request{Kind: request.Goal, WantWh: 2000, By: end}
			}},
		} {
			t.Run(k.name+", "+c.name, func(t *testing.T) {
				r, why := reasonNow(t, c.host)
				r.loop.Start()
				defer r.loop.Stop()
				r.advance(time.Minute)
				end := r.clock.Now().Add(c.in)
				mustRequest(t, r, k.req(end))
				r.advance(10 * time.Second)
				got := why()
				// A deadline on the day itself is said by its time alone.
				want := c.want
				if k.name == "target with a deadline" {
					want = end.In(siteZone(t)).Format("15:04")
				}
				if !strings.Contains(got, want) || strings.Contains(got, end.Format("15:04")) {
					t.Errorf("the reason is %q, want the end %q in site time and not %q", got, want, end.Format("15:04"))
				}
				held := r.loop.RequestsOf("car")[0]
				if at := held.Until; !at.IsZero() && at != end {
					t.Errorf("the request holds the end %v, want %v unaltered", at, end)
				}
				if !held.By.IsZero() && held.By != end {
					t.Errorf("the request holds the deadline %v, want %v unaltered", held.By, end)
				}
			})
		}
	}
}

// OBL-USABILITY-001.C1: a forced run's end is said in the site's time, by the
// site's date, in the reason and in the preview of withdrawing the target
// beside it, on a host in another zone.
func TestAForcedRunsEndIsSaidInSiteTimeOnAHostInAnotherZone(t *testing.T) {
	for _, c := range []struct {
		name, host string
		minutes    int
		end        string
	}{
		{"the host already on the next day", ahead, 180, "14:00 today"},
		{"the site on the next day and the host not", farAhead, 810, "00:30 tomorrow"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := startProgram(t, t0.In(zoneNamed(t, c.host)), "", false)
			registerAt(p.r, 0)
			p.r.clock.Advance(10 * time.Second)
			p.view()
			p.hold(`{"command":"target","kwh":2}`, fmt.Sprintf(`{"command":"forced_run","power_w":3000,"minutes":%d}`, c.minutes))
			p.r.clock.Advance(10 * time.Second)
			p.view()
			want := "until " + c.end + " or the session ends"
			if got := p.views.last().Loads[0].Reason; !strings.Contains(got, want) {
				t.Errorf("the reason is %q, want %q", got, want)
			}
			p.previewsWithdrawal("target", withTarget, "The forced run at 3 kW goes on until "+c.end+" or the session ends.")
		})
	}
}

// OBL-USABILITY-001.C1: the end of a protection hold, and the time a stop it
// delays takes effect, are said in the site's time with its abbreviation and
// date, on a host in another zone.
func TestAProtectionsEndIsSaidInSiteTimeOnAHostInAnotherZone(t *testing.T) {
	t.Parallel()
	for _, host := range []string{ahead, farAhead} {
		start := t0.In(zoneNamed(t, host))
		t.Run("hold reason, host in "+host, func(t *testing.T) {
			by, ats, _ := heaterRunFrom(t, start, 3700, 19*time.Minute)
			seen := 0
			for _, at := range ats {
				if r := by[at]; isProtection(r) {
					seen++
					if !strings.Contains(r, holdEndWords) {
						t.Errorf("the reason is %q, want %q", r, holdEndWords)
					}
				}
			}
			if seen == 0 {
				t.Fatal("no decision showed the hold")
			}
		})
		t.Run("pending stop, host in "+host, func(t *testing.T) {
			const want = "The stop asked for takes effect at 11:12:05 BST on 1 Jun."
			seen := 0
			for _, r := range heaterStopRunFrom(t, start, 8*time.Minute, time.Time{}) {
				if pendingAt(r) {
					seen++
					if !strings.Contains(r, want) {
						t.Errorf("the reason is %q, want %q", r, want)
					}
				}
			}
			if seen == 0 {
				t.Fatal("no decision showed the stop pending")
			}
		})
	}
}

// OBL-USABILITY-001.C1, REQ-SELF-STOPPED-LOAD-001.C3: when a load that stopped
// by itself is restarted is said in the site's time, in its reason, both as the
// protection's end and as the restart time where no protection is named, and
// in the alert that it keeps stopping, on a host in another zone.
func TestARestartTimeIsSaidInSiteTimeOnAHostInAnotherZone(t *testing.T) {
	const at = "11:20:02 BST on 1 Jun."
	for _, c := range []struct {
		name   string
		solarW float64
		reason string
	}{
		{"the protection is the binding", 5000, "This lasts until " + at},
		{"another constraint is the binding", 0, "It is restarted no earlier than " + at},
	} {
		t.Run(c.name, func(t *testing.T) {
			d := newDuoOff(t, t0.In(zoneNamed(t, ahead)), daytime("water", "heater")+daytime("sun", "car"),
				heaterFirst+"tuning:\n  self_stop_count: 1\n", 5*time.Minute)
			d.site.SetHouse(simsite.Constant(0))
			d.site.SetSolar(simsite.Constant(5000))
			d.loop.Start()
			t.Cleanup(d.loop.Stop)
			d.to(15 * time.Minute)
			d.heater.StopByItself()
			d.site.SetSolar(simsite.Constant(c.solarW))
			d.to(16 * time.Minute)
			if got := d.heaterWhy.get(); !strings.Contains(got, "stopped by itself") || !strings.Contains(got, c.reason) {
				t.Errorf("the reason is %q, want %q", got, c.reason)
			}
			want := "heater keeps stopping by itself. It is restarted no earlier than " + at
			var alerts []string
			for _, a := range d.heaterObs.alerts() {
				alerts = append(alerts, a.Words)
			}
			if len(alerts) != 1 || alerts[0] != want {
				t.Errorf("the alerts are %q, want %q", alerts, want)
			}
		})
	}
}

// OBL-USABILITY-001.C1: the words for the protection that holds another load,
// handed to the decision of the load waiting on it, name its end in the site's
// time, on a host in another zone.
func TestALoadHeldByAProtectionIsNamedWithItsEndInSiteTime(t *testing.T) {
	base := strings.Replace(fixture, "    charge_point_id: cp-1\n",
		"    charge_point_id: cp-1\n    protections:\n      min_on: 30m\n", 1) + van
	inst := newPairIn(t, t0.In(zoneNamed(t, ahead)), base,
		daytime("van sun", "van")+daytime("car sun", "car"), "    - {load: van, demand: van sun}\n    - {load: car, demand: car sun}\n")
	inst.van.Set(func(r *load.Report) { r.Available = false })
	inst.site.SetHouse(simsite.Constant(0))
	inst.site.SetSolar(simsite.Constant(2000))
	inst.loop.Start()
	stop := inst.site.Meter(5*time.Second, func(coresite.Reading) { inst.loop.Measured() })
	inst.clock.Advance(5 * time.Minute)
	inst.van.Set(func(r *load.Report) { r.Available = true })
	inst.clock.Advance(5 * time.Minute)
	stop()
	inst.loop.Stop()
	const want = "car is held by its minimum on time until 11:32:05 BST on 1 Jun"
	seen := 0
	for _, d := range inst.rec["van"].decisions() {
		if why := d.in.Alloc.Why; strings.Contains(why, "is held by") {
			seen++
			if !strings.HasSuffix(why, want) {
				t.Errorf("the van is told %q, want it to end %q", why, want)
			}
		}
	}
	if seen == 0 {
		t.Fatal("no decision was told of the hold")
	}
}

// atClock is a load's step that records each decision time differing from what
// the clock itself reads as the decision is taken, when virtual time stands
// still.
type atClock struct {
	loop.Step
	clock clock.Clock
	off   *[]string
}

func (s atClock) Decide(cfg core.Config, in core.Inputs, prev core.State, now time.Time) (core.Decision, core.State) {
	// Exact equality: the instant, the zone and the monotonic reading.
	if own := s.clock.Now(); now != own {
		*s.off = append(*s.off, fmt.Sprintf("%v, the clock's own %v", now, own))
	}
	return s.Step.Decide(cfg, in, prev, now)
}

// REQ-FRESHNESS-001.C3: the time each decision and each one-off request is made
// at is the clock's own value, in its zone and with its monotonic reading, so
// no elapsed or freshness judgement comes to rest on the wall clock; the reason
// of the same run says the site's time.
func TestTheDecisionsTimeIsTheClocksOwnValue(t *testing.T) {
	start := time.Now()
	if start == start.Round(0) {
		t.Fatal("the clock carries no monotonic reading")
	}
	name := ahead
	_, hostOff := start.Zone()
	if _, off := start.In(zoneNamed(t, name)).Zone(); off == hostOff {
		name = "America/New_York"
	}
	zone := zoneNamed(t, name)
	var mu sync.Mutex
	why := ""
	var off []string
	r := newRigAt(t, start, strings.Replace(fixture, "Europe/London", name, 1)+carPolicy, load.Passes{"car": true}, nil, func(o *loop.Options) {
		steps, c := o.Steps, o.Clock
		o.Steps = func(n string) loop.Step { return atClock{steps(n), c, &off} }
		o.Observe = func(o loop.Observation) {
			mu.Lock()
			defer mu.Unlock()
			for _, v := range o.Loads {
				why = v.Reason
			}
		}
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(5500))
	r.loop.Start()
	defer r.loop.Stop()
	r.advance(time.Minute)
	asked := r.clock.Now()
	end := asked.Add(time.Hour)
	mustRequest(t, r, request.Request{Kind: request.Forced, W: 3000, Until: end})
	r.advance(10 * time.Second)

	if got := r.loop.RequestsOf("car")[0].SetAt; got != asked {
		t.Errorf("the request was made at %v, want the clock's own %v", got, asked)
	}
	ds := r.rec.decisions()
	if len(ds) < 60 {
		t.Fatalf("%d decisions, want one for each reading", len(ds))
	}
	if len(off) > 0 {
		t.Errorf("%d decisions were not made at the clock's own value, the first at %s", len(off), off[0])
	}
	mu.Lock()
	defer mu.Unlock()
	if want := "until " + end.In(zone).Format("15:04"); !strings.Contains(why, want) {
		t.Errorf("the reason is %q, want %q, the site's time", why, want)
	}
}
