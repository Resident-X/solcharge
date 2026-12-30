package loop_test

import (
	"fmt"
	"maps"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// plan is a standing policy of the duo, as a case states it.
type plan struct {
	demands, runs, priority string
	capW                    float64 // the policy's peak-import cap, zero for none
	with                    func(*config.Policy)
}

func (p plan) text() string {
	s := "standing_policy:\n  demands:\n" + p.demands
	if p.runs != "" {
		s += "  forced_runs:\n" + p.runs
	}
	return s + "  priority:\n" + p.priority
}

func (p plan) policy(t *testing.T) config.Policy {
	t.Helper()
	reg, err := device.NewRegistry(append(device.Compiled().All(), heater())...)
	if err != nil {
		t.Fatal(err)
	}
	inst, rep := config.Parse([]byte(fixture+heaterLoad+p.text()), reg)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	out := inst.Policy()
	out.PeakImportCapW = p.capW
	if p.with != nil {
		p.with(&out)
	}
	return out
}

// under is the duo five minutes into the day under the plan, with the import
// limit given, no solar, a steady 500 W of house load and nothing drawing yet.
func under(t *testing.T, limitW float64, p plan) *duo {
	t.Helper()
	d := newDuoSite(t, t0, p.demands+forcedSection(p.runs), p.priority, protect.Declared{}, learned(t, 0),
		func(*device.Declaration) {}, limited(0, limitW))
	d.site.SetHouse(simsite.Constant(500))
	d.site.SetSolar(simsite.Constant(0))
	d.site.SetPeakCap(p.capW)
	d.loop.Start()
	d.to(5 * time.Minute)
	return d
}

func forcedSection(runs string) string {
	if runs == "" {
		return ""
	}
	return "  forced_runs:\n" + runs
}

// served drops from the decision's starts those of the demands a preview says
// its load will not serve now, which states no start for them.
func served(decided map[string]string, rows []loop.TodayDemand) (map[string]string, map[string]string) {
	out := maps.Clone(decided)
	var shown []loop.TodayDemand
	for _, r := range rows {
		if r.Held {
			delete(out, r.Load+"/"+r.Entry.Name)
		} else {
			shown = append(shown, r)
		}
	}
	return out, starts(shown)
}

// starts is what today's rows with a deadline say of each load's start.
func starts(rows []loop.TodayDemand) map[string]string {
	out := map[string]string{}
	for _, r := range rows {
		if !r.Deadline.IsZero() {
			out[r.Load+"/"+r.Entry.Name] = fmt.Sprintf("grid from %v, grid now %v, met %v, not yet known %v",
				r.GridFrom.Truncate(time.Second).UTC().Format("15:04:05"), r.NeedsGrid, r.Met, r.NotYetKnown)
		}
	}
	return out
}

// moved reports whether a start both show differs, or one shows a start the
// other does not and another's differs.
func moved(was, is map[string]string) bool {
	for k, v := range was {
		if w, ok := is[k]; ok && w != v {
			return true
		}
	}
	return false
}

func runOf(name, load, w string) string {
	return "    - name: " + name + "\n      load: " + load + "\n      days: [mon]\n      from: \"11:00\"\n      until: \"17:00\"\n      power_w: " + w + "\n"
}

var carBy1700 = strings.Replace(carEvening, `"18:00"`, `"17:00"`, 1)

const (
	carThenHeater = "    - {load: car, demand: by evening}\n    - {load: heater, demand: water}\n"
	heaterThenCar = "    - {load: heater, demand: water}\n    - {load: car, demand: by evening}\n"
)

// DEC-LAYERED-PURE-DECISION-CORE, OBL-USABILITY-001.C3: a preview of a policy
// change gives, for every load, the start the decision gives once the change is
// accepted, and the first decision under it gives what the next does. Every
// part of the policy is either changed here or cannot move a start.
func TestAPreviewOfAPolicyChangeGivesTheStartsTheDecisionWill(t *testing.T) {
	t.Parallel()
	car := plan{demands: carBy1700, priority: carFirst}
	both := func(kwh, at, priority string) plan {
		return plan{demands: carBy1700 + heaterDue(kwh, at), priority: priority}
	}
	// The heater, ranked first and due first, leaves the car's start ahead of
	// the instant judged at, so nothing draws yet.
	base := both("4", "16:00", heaterThenCar)
	capped := func(p plan, w float64) plan { p.capW = w; return p }
	with := func(p plan, f func(*config.Policy)) plan { p.with = f; return p }
	small := strings.Replace(carBy1700, "target_kwh: 8", "target_kwh: 5", 1)
	carAlone := plan{demands: small, priority: carFirst}
	heaterRun := plan{demands: small, runs: runOf("warm", "heater", "2000"), priority: carFirst + "    - {load: heater, demand: warm}\n"}
	carRun := func(w string) plan {
		return plan{demands: carBy1700 + heaterDue("4", "18:00"), runs: runOf("push", "car", w),
			priority: "    - {load: car, demand: push}\n" + carThenHeater, capW: 9000}
	}
	cases := []struct {
		name  string
		field string
		// limitW is the site's import limit.
		limitW   float64
		from, to plan
		// moves says a start changes, and acts that the change starts or stops
		// a load, which the decision after the first then sees.
		moves, acts bool
	}{
		{"the other load's demand removed", "Demands", 3000, base, car, true, false},
		{"the other load's demand added", "Demands", 3000, car, base, true, false},
		{"its deadline moved after the car's", "Demands", 3000, base, both("4", "18:00", heaterThenCar), true, false},
		{"its deadline moved before the car's", "Demands", 3000, both("4", "18:00", heaterThenCar), base, true, false},
		{"its target raised", "Demands", 3000, base, both("4.5", "16:00", heaterThenCar), true, false},
		{"its target raised so the car is due at once", "Demands", 3000, base, both("8", "16:00", heaterThenCar), true, true},
		{"the car's deadline moved past reach", "Demands", 3000, base, plan{demands: strings.Replace(carBy1700, `"17:00"`, `"11:30"`, 1) + heaterDue("4", "16:00"), priority: heaterThenCar}, true, true},
		{"the ranks reordered", "Demands", 3000, both("4", "18:00", carThenHeater), both("4", "18:00", heaterThenCar), true, false},
		{"a scheduled run added", "Demands", 4000, carAlone, heaterRun, true, true},
		{"a scheduled run removed", "Demands", 4000, heaterRun, carAlone, true, true},
		{"a scheduled run re-powered", "Demands", 0, carRun("1400"), carRun("4600"), true, true},
		{"a peak cap set", "PeakImportCapW", 0, base, capped(base, 3000), true, false},
		{"the peak cap changed", "PeakImportCapW", 0, capped(base, 3000), capped(base, 9000), true, false},
		{"the peak cap cleared", "PeakImportCapW", 0, capped(base, 3000), base, true, false},
		{"the battery entry changed", "Battery", 3000, base, with(base, func(p *config.Policy) {
			p.Battery = config.BatteryEntry{Listed: true, Rank: 1, ThresholdSet: true, ThresholdPct: 50}
		}), false, false},
		{"the largest target changed", "MaxTargetKWh", 3000, base, with(base, func(p *config.Policy) { p.MaxTargetKWh = 50 }), false, false},
		{"the one-off limits changed", "OneOff", 3000, base, with(base, func(p *config.Policy) {
			p.OneOff = map[string]config.OneOffLimits{"heater": {ForcedRunsSet: true}}
		}), false, false},
	}
	fields := map[string]bool{}
	for _, c := range cases {
		fields[c.field] = true
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := under(t, c.limitW, c.from)
			defer d.loop.Stop()
			was := starts(d.latest.Today)
			next := c.to.policy(t)
			// The cap reaches the decision through the site's link.
			d.site.SetPeakCap(c.from.capW)
			rows := d.loop.PreviewPolicy(next)
			d.site.SetPeakCap(next.PeakImportCapW)
			d.loop.SetPolicy(next, nil)
			first := starts(d.latest.Today)
			if decided, preview := served(first, rows); !maps.Equal(preview, decided) || len(preview) == 0 {
				t.Errorf("the preview shows %v, the decision %v", preview, decided)
			}
			d.loop.Measured()
			if again := starts(d.latest.Today); !c.acts && !maps.Equal(first, again) {
				t.Errorf("the first decision shows %v, the next %v", first, again)
			}
			if got := moved(was, first); got != c.moves {
				t.Errorf("a start moved %v, want %v: before %v, after %v", got, c.moves, was, first)
			}
		})
	}
	for _, f := range reflect.VisibleFields(reflect.TypeFor[config.Policy]()) {
		if !fields[f.Name] {
			t.Errorf("no case changes the policy's %s, and none says it cannot move a start", f.Name)
		}
	}
}

// startShown fails unless what a request's preview says of its own load's
// start is what the decision then says.
func startShown(t *testing.T, d *duo, name string, p loop.RequestPreview) {
	t.Helper()
	got := d.latestStart(t, name)
	if p.GridFrom.IsZero() || p.GridFrom.Sub(got).Abs() > time.Second {
		t.Errorf("the preview starts the %s's grid at %v, the decision at %v", name, p.GridFrom, got)
	}
}

// DEC-LAYERED-PURE-DECISION-CORE, OBL-USABILITY-001.C3: under a one-off
// request the preview's start for its load is the decision's, today's plan and
// a preview of the policy agree for every load, and the first decision gives
// what the next does. Every kind of request is made here.
func TestAPreviewOfARequestGivesTheStartsTheDecisionWill(t *testing.T) {
	t.Parallel()
	p := plan{demands: strings.Replace(carBy1700, "target_kwh: 8", "target_kwh: 7", 1) + heaterDue("4", "18:00"), priority: heaterThenCar}
	sixteen := t0.Add(5 * time.Hour)
	goal := func(wh float64) request.Request { return request.Request{Kind: request.Goal, WantWh: wh, By: sixteen} }
	forced := request.Request{Kind: request.Forced, W: 2000, For: time.Hour}
	stop := request.Request{Kind: request.Stop, Until: t0.Add(2 * time.Hour)}
	cases := []struct {
		name     string
		load     string
		req      request.Request
		withdraw bool
		// shows says the preview states the load's own start; acts as above.
		shows, moves, acts bool
	}{
		{"a target with its own deadline", "heater", goal(4500), false, true, true, false},
		{"a target on the load planned", "car", goal(8500), false, true, true, false},
		// The heater, ranked higher and due later, starts by the car's run, and
		// the car leaves time for the part of the heater's run before its own
		// deadline: both are read from the request shown.
		{"a target whose run moves the higher-ranked start", "car",
			request.Request{Kind: request.Goal, WantWh: 6000, By: t0.Add(4 * time.Hour)}, false, true, true, false},
		{"a forced run", "heater", forced, false, false, true, true},
		// A stop that ends before the deadline keeps the load's time, so the
		// others' starts stay.
		{"a stop", "heater", stop, false, false, false, false},
		{"a target withdrawn", "heater", goal(4500), true, false, true, false},
		// The car's run is over before the heater, ranked higher and due later,
		// has to start, with the run or without it.
		{"a forced run withdrawn", "heater", forced, true, false, false, true},
	}
	kinds := map[request.Kind]bool{}
	for _, c := range cases {
		kinds[c.req.Kind] = true
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			d := under(t, 4000, p)
			defer d.loop.Stop()
			if c.withdraw {
				if err := d.loop.Request(c.load, c.req); err != nil {
					t.Fatal(err)
				}
			}
			was := starts(d.latest.Today)
			var shown loop.RequestPreview
			var err error
			if c.withdraw {
				shown, err = d.loop.PreviewWithdraw(c.load, c.req.Kind)
			} else {
				shown, err = d.loop.PreviewRequest(c.load, c.req)
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.withdraw {
				err = d.loop.Withdraw(c.load, c.req.Kind)
			} else {
				err = d.loop.Request(c.load, c.req)
			}
			if err != nil {
				t.Fatal(err)
			}
			first := starts(d.latest.Today)
			if c.shows {
				startShown(t, d, c.load, shown)
			}
			if decided, preview := served(first, d.loop.PreviewPolicy(p.policy(t))); !maps.Equal(preview, decided) || len(preview) == 0 {
				t.Errorf("today's plan shows %v, a preview %v", decided, preview)
			}
			d.loop.Measured()
			if again := starts(d.latest.Today); !c.acts && !maps.Equal(first, again) {
				t.Errorf("the first decision shows %v, the next %v", first, again)
			}
			if got := moved(was, first); got != c.moves {
				t.Errorf("a start moved %v, want %v: before %v, after %v", got, c.moves, was, first)
			}
		})
	}
	for k := request.Stop; k.Words() != ""; k++ {
		if !kinds[k] {
			t.Errorf("no case makes a %s request", k.Words())
		}
	}
}
