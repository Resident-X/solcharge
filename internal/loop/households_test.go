package loop_test

// Generated households run through the loop in virtual time, against the promise
// that a load which starts behaving more slowly may finish late once, and not
// again for the same behaviour, and that a load never late starts as it would
// with no memory (REQ-LATEST-START-001.C3,
// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).

import (
	"fmt"
	"math"
	"math/rand/v2"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// carBehaviour is how the car takes what it is offered: the share of it and the
// most it draws (zero for no limit of its own), and from where in a day it
// takes slower still: after slowAfter of drawing, or once taperWh is in it, by
// the factor given.
type carBehaviour struct {
	yield, capW     float64
	slowAfter       time.Duration
	taperWh         float64
	slowBy, taperBy float64
}

// noFaster is whether k delivers no more than i at any offer and any time.
func noFaster(k, i carBehaviour) bool {
	own := func(w float64) float64 {
		if w == 0 {
			return math.Inf(1)
		}
		return w
	}
	if k.yield > i.yield || own(k.capW) > own(i.capW) {
		return false
	}
	if i.slowAfter > 0 && (k.slowAfter == 0 || k.slowAfter > i.slowAfter || k.slowBy > i.slowBy) {
		return false
	}
	if i.taperWh > 0 && (k.taperWh == 0 || k.taperWh > i.taperWh || k.taperBy > i.taperBy) {
		return false
	}
	return true
}

func (b carBehaviour) String() string {
	return fmt.Sprintf("{yield: %g, capW: %g, slowAfter: %d * time.Minute, slowBy: %g, taperWh: %g, taperBy: %g}",
		b.yield, b.capW, b.slowAfter/time.Minute, b.slowBy, b.taperWh, b.taperBy)
}

// homeDay is one day: the car, its 8 kWh or other target due at 18:00, the house
// load, whether a forced run of the heater holds room (under a hard limit), a
// sunny stretch, a forced top-up of the car just after midnight, and whether the
// day is missed altogether (the system not running).
type homeDay struct {
	car     carBehaviour
	kwh     float64
	houseW  float64
	forced  bool
	sunW    float64
	sunAt   time.Duration // from midnight
	sunFor  time.Duration
	topUp   time.Duration
	skipped bool
}

func (d homeDay) String() string {
	return fmt.Sprintf("{car: carBehaviour%v, kwh: %g, houseW: %g, forced: %v, sunW: %g, sunAt: %d * time.Minute, sunFor: %d * time.Minute, topUp: %d * time.Minute, skipped: %v}",
		d.car, d.kwh, d.houseW, d.forced, d.sunW, d.sunAt/time.Minute, d.sunFor/time.Minute, d.topUp/time.Minute, d.skipped)
}

// home is a household: the site's limit, a hard limit in amps or an import cap
// in watts, neither when zero, and its days.
type home struct {
	hardA, capW float64
	days        []homeDay
}

func (h home) String() string {
	var b strings.Builder
	fmt.Fprintf(&b, "home{hardA: %g, capW: %g, days: []homeDay{\n", h.hardA, h.capW)
	for _, d := range h.days {
		fmt.Fprintf(&b, "\t%v,\n", d)
	}
	b.WriteString("}}")
	return b.String()
}

const homeLearnedW = 4600

// dayResult is what one day gave: whether its deadline was met, how long the
// car drew at its slowest before it, and what was remembered after it.
type dayResult struct {
	met        bool
	slowest    time.Duration
	remembered bool
}

// liveHome runs the household, each day on the loop restarted over the same
// state.
func liveHome(t testing.TB, h home) []dayResult {
	t.Helper()
	dir := t.(*testing.T).TempDir()
	f, err := state.Empty().With(loop.LearnedRateSection, map[string]deadline.Learner{"car": {Samples: []float64{homeLearnedW, homeLearnedW, homeLearnedW}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	out := make([]dayResult, len(h.days))
	for i, day := range h.days {
		if day.skipped {
			out[i].met = true
			continue
		}
		out[i] = liveDay(t.(*testing.T), h, i, day, dir)
	}
	return out
}

func liveDay(t *testing.T, h home, i int, day homeDay, dir string) dayResult {
	t.Helper()
	demands := "    - name: by evening\n      load: car\n      days: [mon, tue, wed, thu, fri, sat, sun]\n" +
		fmt.Sprintf("      from: \"00:00\"\n      until: \"19:00\"\n      target_kwh: %g\n      deadline: \"18:00\"\n", day.kwh)
	priority := carFirst
	if day.forced && h.hardA > 0 {
		demands += "  forced_runs:\n    - name: heat\n      load: heater\n      days: [mon, tue, wed, thu, fri, sat, sun]\n" +
			"      from: \"00:00\"\n      until: \"19:00\"\n      power_w: 2000\n"
		priority = "    - {load: heater, demand: heat}\n" + carFirst
	}
	at := time.Duration(i) * 24 * time.Hour
	midnight := at - time.Duration(t0.Hour())*time.Hour
	start := t0.Add(midnight)
	d := newDuoSite(t, start, demands, priority, protect.Declared{}, dir,
		func(*device.Declaration) {}, slowTicks(limited(h.hardA, h.capW)))
	d.site.SetHouse(simsite.Constant(day.houseW))
	sunFrom, sunTo := start.Add(day.sunAt), start.Add(day.sunAt+day.sunFor)
	d.site.SetSolar(func(at time.Time) float64 {
		if !at.Before(sunFrom) && at.Before(sunTo) {
			return day.sunW
		}
		return 0
	})
	b := day.car
	d.car.SetYield(b.yield)
	d.car.Cap(b.capW)
	d.loop.Start()
	const step = 2 * time.Minute
	var drawn time.Duration
	var res dayResult
	began := d.car.RegisterWh(start)
	deadlineAt := midnight + 17*time.Hour
	topped := false
	stop := d.site.Meter(4*time.Minute, func(site.Reading) { d.loop.Measured() })
	defer stop()
	for off := midnight; off < midnight+18*time.Hour+10*time.Minute; off += step {
		// While the sun is up the meter is read often enough for its surplus
		// to count.
		quick := func() {}
		if day.sunW > 0 && !d.clock.Now().Before(sunFrom) && d.clock.Now().Before(sunTo) {
			quick = d.site.Meter(20*time.Second, func(site.Reading) { d.loop.Measured() })
		}
		d.clock.Advance(off + step - d.clock.Now().Sub(t0))
		quick()
		if !topped && day.topUp > 0 && off >= midnight+time.Hour {
			topped = true
			if err := d.loop.Request("car", request.Request{Kind: request.Forced, W: 4600, For: day.topUp}); err != nil {
				t.Fatal(err)
			}
		}
		draw := d.car.Report().Draw.Value
		if draw > 0 {
			drawn += step
		}
		slow := b.slowAfter > 0 && drawn >= b.slowAfter
		taper := b.taperWh > 0 && d.car.RegisterWh(d.clock.Now())-began >= b.taperWh
		y := b.yield
		if slow {
			y *= b.slowBy
		}
		if taper {
			y *= b.taperBy
		}
		d.car.SetYield(y)
		// Time drawing in the slowest regime, offered more than the surplus
		// alone: what a measurement of it could be taken from.
		if off+step <= deadlineAt && draw > 0 && (b.slowAfter == 0 || slow) && (b.taperWh == 0 || taper) {
			sunny := day.sunW > 0 && !d.clock.Now().Before(sunFrom) && d.clock.Now().Before(sunTo)
			if !sunny {
				res.slowest += step
			}
		}
	}
	stop()
	recs := d.records(t, "car")
	res.met = true
	for _, r := range recs {
		if r.Start.In(start.Location()).Add(0).After(start.Add(-12*time.Hour)) && r.Start.Before(start.Add(19*time.Hour)) {
			res.met = r.Met
		}
	}
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var rates map[string]deadline.Learner
	if _, err := f.Get(loop.LearnedRateSection, &rates); err != nil {
		t.Fatal(err)
	}
	res.remembered = rates["car"].HeldShare > 0 || rates["car"].HeldCeilingW > 0
	return res
}

// revealing is the drawing time at its slowest that a late finish needs for the
// system to have been able to learn the slower delivery: two of the configured
// shortest measurable runs, so that one stretch lies wholly inside it. A late
// finish with less is a shortfall no information could have revealed: a load
// that slows only after longer than it ran, or only nearer full than it got.
const revealing = 10 * time.Minute

// broken says what of the promise the household's days break, or "".
func broken(h home, res []dayResult) string {
	missed := false
	for i, r := range res {
		if h.days[i].skipped {
			continue
		}
		if !r.met {
			missed = true
			if !reachable(h, h.days[i]) {
				continue
			}
			for j := range i {
				if res[j].met || h.days[j].skipped || res[j].slowest < revealing {
					continue
				}
				same := true
				for k := j; k <= i; k++ {
					same = same && noFaster(h.days[k].car, h.days[i].car)
				}
				if same {
					return fmt.Sprintf("day %d is late again for the behaviour of day %d", i+1, j+1)
				}
			}
		}
		if !missed && r.remembered {
			return fmt.Sprintf("day %d: something is remembered of a load never late", i+1)
		}
	}
	return ""
}

// offered is the level the site's limits leave the car on the day.
func offered(h home, d homeDay) float64 {
	offer := float64(homeLearnedW)
	switch {
	case h.capW > 0:
		offer = math.Min(offer, h.capW-d.houseW)
	case h.hardA > 0 && d.forced:
		offer = math.Min(offer, h.hardA*230-2000)
	case h.hardA > 0:
		offer = math.Min(offer, h.hardA*230)
	}
	return 115 * math.Floor(offer/115)
}

// reachable is whether the day's target can be delivered from its start to an
// hour before its deadline, offered all the room the limits leave.
func reachable(h home, d homeDay) bool {
	offer := offered(h, d)
	b := d.car
	if b.capW > 0 {
		offer = math.Min(offer, b.capW)
	}
	// With no solar reading, export under an import cap hides the house load
	// (the house load is then the net import), so nothing can say the room is
	// less until the sun has gone: the time before that does not count.
	seen := time.Duration(0)
	if h.capW > 0 && d.sunW > d.houseW {
		seen = d.sunAt + d.sunFor
	}
	wh := 0.0
	for t := time.Duration(0); t < 16*time.Hour-seen; t += time.Minute {
		y := b.yield
		if b.slowAfter > 0 && t >= b.slowAfter {
			y *= b.slowBy
		}
		if b.taperWh > 0 && wh >= b.taperWh {
			y *= b.taperBy
		}
		wh += offer * y / 60
	}
	return wh >= d.kwh*1000
}

func pick[T any](r *rand.Rand, xs ...T) T { return xs[r.IntN(len(xs))] }

// generateHome is the household of the seed.
func generateHome(seed uint64) home {
	r := rand.New(rand.NewPCG(seed, 0x50))
	var h home
	switch r.IntN(5) {
	case 0:
	case 1:
		h.hardA = pick(r, 20.0, 22.0)
	default:
		h.capW = pick(r, 2500.0, 3500.0, 4700.0, 5100.0)
	}
	behaviour := func() carBehaviour {
		b := carBehaviour{yield: 1, slowBy: 1, taperBy: 1}
		switch r.IntN(4) {
		case 0:
			b.yield = pick(r, 0.93, 0.8, 0.6, 0.45)
		case 1:
			b.capW = pick(r, 3680.0, 3000.0, 2000.0, 1600.0)
		case 2:
			b.yield, b.capW = pick(r, 0.93, 0.8, 0.7), pick(r, 3200.0, 2000.0)
		}
		if r.IntN(4) == 0 {
			b.slowAfter, b.slowBy = pick[time.Duration](r, 20, 40, 75, 150)*time.Minute, pick(r, 0.7, 0.5, 0.45)
		}
		if r.IntN(5) == 0 {
			b.taperWh, b.taperBy = pick(r, 3000.0, 6000.0, 9000.0), pick(r, 0.6, 0.4)
		}
		return b
	}
	full := carBehaviour{yield: 1, slowBy: 1, taperBy: 1}
	car := full
	if r.IntN(3) == 0 {
		car = behaviour()
	}
	slow := behaviour()
	steady := r.IntN(2) == 0
	houseW := pick(r, 300.0, 500.0, 1500.0)
	forced := r.IntN(3) == 0
	kwh := 8.0
	n := 4 + r.IntN(4)
	for range n {
		switch r.IntN(6) {
		case 0, 1:
			car = slow
		case 2:
			if r.IntN(2) == 0 {
				car = behaviour()
			}
		}
		d := homeDay{car: car, kwh: kwh, houseW: houseW, forced: forced}
		if !steady {
			if h.capW > 0 {
				d.houseW = pick(r, 300.0, 500.0, 1500.0, 2000.0)
				if h.capW-d.houseW < 1500 {
					d.houseW = h.capW - 1500
				}
			}
			d.forced = r.IntN(3) == 0
		}
		if r.IntN(3) == 0 {
			d.kwh = pick(r, 4.0, 6.0, 10.0, 12.0, 14.0)
		}
		if r.IntN(5) == 0 {
			d.sunW = pick(r, 3000.0, 4000.0, 8000.0)
			d.sunAt = pick[time.Duration](r, 2, 5, 9) * time.Hour
			d.sunFor = pick[time.Duration](r, 30, 90, 240, 600) * time.Minute
		}
		if r.IntN(8) == 0 {
			d.topUp = pick[time.Duration](r, 20, 45, 90) * time.Minute
		}
		d.skipped = r.IntN(12) == 0
		h.days = append(h.days, d)
	}
	return h
}

// shrink takes from a household that breaks the promise all it can while it
// still does.
func shrink(t *testing.T, h home) home {
	breaks := func(c home) (b bool) {
		t.Run("shrink", func(t *testing.T) { b = broken(c, liveHome(t, c)) != "" })
		return b
	}
	for changed := true; changed; {
		changed = false
		try := func(c home) {
			if c.String() != h.String() && breaks(c) {
				h, changed = c, true
			}
		}
		for i := len(h.days) - 1; i >= 0; i-- {
			if i < len(h.days) {
				c := h
				c.days = slices.Delete(slices.Clone(h.days), i, i+1)
				try(c)
			}
		}
		for i := 0; i < len(h.days); i++ {
			for _, simpler := range []func(*homeDay){
				func(d *homeDay) { d.sunW, d.sunAt, d.sunFor = 0, 0, 0 },
				func(d *homeDay) { d.topUp = 0 },
				func(d *homeDay) { d.skipped = false },
				func(d *homeDay) { d.kwh = 8 },
				func(d *homeDay) { d.houseW = 500 },
				func(d *homeDay) { d.forced = false },
				func(d *homeDay) { d.car.taperWh, d.car.taperBy = 0, 1 },
				func(d *homeDay) { d.car.slowAfter, d.car.slowBy = 0, 1 },
				func(d *homeDay) { d.car.capW = 0 },
				func(d *homeDay) { d.car.yield = 1 },
			} {
				if i >= len(h.days) {
					break
				}
				c := h
				c.days = slices.Clone(h.days)
				simpler(&c.days[i])
				try(c)
			}
		}
	}
	return h
}

func checkHomes(t *testing.T, seeds []uint64) {
	for _, seed := range seeds {
		t.Run(fmt.Sprintf("seed %d", seed), func(t *testing.T) {
			t.Parallel()
			h := generateHome(seed)
			res := liveHome(t, h)
			why := broken(h, res)
			if why == "" {
				return
			}
			if os.Getenv("SOLCHARGE_HOUSEHOLD_SHRINK") != "" {
				h = shrink(t, h)
				res = liveHome(t, h)
				why = broken(h, res)
			}
			t.Errorf("%s: %+v\n%v", why, res, h)
		})
	}
}

// REQ-LATEST-START-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: generated
// households keep the promise.
func TestGeneratedHouseholdsAreLateOnlyOnce(t *testing.T) {
	t.Parallel()
	// The first seeds, and some that have broken the promise.
	seeds := []uint64{54, 79, 100, 136, 1096, 1172, 1650, 2079}
	for seed := range uint64(24) {
		seeds = append(seeds, seed)
	}
	checkHomes(t, seeds)
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: the promise over as many households as
// SOLCHARGE_HOUSEHOLD_SEEDS counts, run by name.
func TestManyGeneratedHouseholdsAreLateOnlyOnce(t *testing.T) {
	t.Parallel()
	n, _ := strconv.ParseUint(os.Getenv("SOLCHARGE_HOUSEHOLD_SEEDS"), 10, 64)
	if n == 0 {
		t.Skip("set SOLCHARGE_HOUSEHOLD_SEEDS to the number of households")
	}
	seeds := make([]uint64, n)
	for i := range seeds {
		seeds[i] = 1000 + uint64(i)
	}
	checkHomes(t, seeds)
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a later run's average over a load that
// slows after a time is not applied in less room than it was offered, where the
// load takes less before it slows: the late finish's figures are.
func TestALaterRunDoesNotStandInLessRoomThanItMeasured(t *testing.T) {
	t.Parallel()
	car := carBehaviour{yield: 1, slowBy: 0.45, slowAfter: 150 * time.Minute, taperBy: 1}
	res := liveHome(t, home{capW: 2500, days: []homeDay{{car: car, kwh: 8, houseW: 500}, {car: car, kwh: 12, houseW: 500}, {car: car, kwh: 12, houseW: 1000}}})
	if res[0].met || !res[1].met || !res[2].met {
		t.Errorf("%+v, want only the first day missed", res)
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a later run's average is not applied to
// a demand part of which is already delivered, the load's faster part with it.
func TestALaterRunDoesNotStandForADemandPartDelivered(t *testing.T) {
	t.Parallel()
	car := carBehaviour{yield: 1, capW: 3200, slowBy: 1, taperWh: 6000, taperBy: 0.4}
	res := liveHome(t, home{days: []homeDay{{car: car, kwh: 8, houseW: 500, topUp: 90 * time.Minute}, {car: car, kwh: 10, houseW: 500}, {car: car, kwh: 12, houseW: 500, topUp: 45 * time.Minute}}})
	if res[0].met || !res[1].met || !res[2].met {
		t.Errorf("%+v, want only the first day missed", res)
	}
}
