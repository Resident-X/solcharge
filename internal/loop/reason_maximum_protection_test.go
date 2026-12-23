package loop_test

import (
	"sort"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/simsite"
)

const (
	fullDraw = "The load is at its full draw."
	// carMaxW is the car's maximum draw, and carFullSurplusW the least surplus
	// that lifts it there: the maximum, the export margin and the raise
	// hysteresis (continuous.Config.StartNeedW's terms) over a house-free site.
	carMaxW         = 4600
	carFullSurplusW = 4792
)

// carAtSurplus runs the car, with the van beside it on the same site wanting
// nothing, for a quarter hour on surplusW of spare solar, and returns the pair
// at the end.
func carAtSurplus(t *testing.T, surplusW float64) *pair {
	t.Helper()
	p := newPair(t, daytime("car sun", "car"), "", "    - {load: car, demand: car sun}\n")
	p.site.SetHouse(simsite.Constant(0))
	p.site.SetSolar(simsite.Constant(surplusW))
	p.run(15 * time.Minute)
	return p
}

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: through the load's reason at
// a decision paired with the loads' own measurements, a charger running at its
// maximum reads that it is at its full draw (positive); one step under, it
// reads what holds it, never the full draw (near-miss); the surplus that
// lifts it to exactly its maximum reads the full draw, and one watt less does
// not (boundary). What it draws and is granted is its maximum in each case.
func TestChargerAtItsMaximumReadsFullDraw(t *testing.T) {
	for _, c := range []struct {
		name     string
		surplusW float64
		drawW    float64
		full     bool
	}{
		{"ample surplus (positive)", 12000, carMaxW, true},
		{"exactly the surplus for its maximum (boundary)", carFullSurplusW, carMaxW, true},
		{"one watt under it, one step below the maximum (near-miss)", carFullSurplusW - 1, carMaxW - 115, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := carAtSurplus(t, c.surplusW)
			if got := p.car.Report().Draw.Value; got != c.drawW {
				t.Errorf("the car draws %v W, want %v W: the reason must not change what it is commanded", got, c.drawW)
			}
			got := p.reasonOf("car")
			if (got == fullDraw) != c.full {
				t.Errorf("the car at %v W reads %q, full draw wanted: %v", c.drawW, got, c.full)
			}
			if !c.full && got != core.BindingWords(core.BindingHysteresis) {
				t.Errorf("one step under its maximum the car reads %q, want what holds it: %q", got, core.BindingWords(core.BindingHysteresis))
			}
			// The allocation is unchanged: the car's ceiling is what the surplus
			// gives, never lowered by the naming.
			ds := p.rec["car"].decisions()
			last := ds[len(ds)-1]
			if last.in.Alloc.CeilW < c.drawW || last.in.Alloc.Wait == allocate.WaitProtection {
				t.Errorf("the car's grant is %v W (%v) at %v W drawn, want a ceiling that does not lower it", last.in.Alloc.CeilW, last.in.Alloc.Wait, c.drawW)
			}
		})
	}
}

// heaterRun runs the car and the heater (2000 W on draw, so a start needs 2100
// W of surplus with the export margin) on surplusW of solar under a declared
// minimum off time of 20 minutes from the start, and returns the heater's
// reason at each decision, by time, with the decisions' times in order.
func heaterRun(t *testing.T, surplusW float64, until time.Duration) (map[time.Time]string, []time.Time, *duo) {
	t.Helper()
	return heaterRunFrom(t, t0, surplusW, until)
}

// heaterRunFrom is heaterRun on a clock started at start, which is t0 as the
// host's own zone reads it.
func heaterRunFrom(t *testing.T, start time.Time, surplusW float64, until time.Duration) (map[time.Time]string, []time.Time, *duo) {
	t.Helper()
	d := newDuoOff(t, start, daytime("water", "heater")+daytime("sun", "car"), heaterFirst, 20*time.Minute)
	d.site.SetHouse(simsite.Constant(0))
	d.site.SetSolar(simsite.Constant(surplusW))
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	d.to(until)
	d.heaterObs.mu.Lock()
	defer d.heaterObs.mu.Unlock()
	by := map[time.Time]string{}
	var ats []time.Time
	for at, r := range d.heaterObs.by {
		by[at] = r
		ats = append(ats, at)
	}
	sort.Slice(ats, func(i, j int) bool { return ats[i].Before(ats[j]) })
	return by, ats, d
}

func isProtection(r string) bool { return strings.Contains(r, "The device's protection holds") }

const holdEndWords = "This lasts until 11:20:00 BST on 1 Jun."

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: a heater off under its
// minimum off time, with the surplus to start it, reads the protection and when
// it ends at every decision of the hold, including the last one before it ends
// (positive); at the end of the hold it reads neither the protection nor the
// full draw (boundary); and what it is commanded and granted is unchanged: it
// stays off, with the allocator's ceiling, throughout the hold.
func TestHeaterHeldByMinimumOffTimeReadsTheProtectionAndWhenItEnds(t *testing.T) {
	const holdEnd = 20 * time.Minute
	by, ats, d := heaterRun(t, 3700, holdEnd+time.Minute)
	held := 0
	for _, at := range ats {
		r := by[at]
		switch {
		case at.Sub(t0) < 5*time.Second:
			// The first decision awaits the site's first measurement.
		case at.Sub(t0) < holdEnd:
			held++
			if !isProtection(r) || !strings.Contains(r, "minimum off time") || !strings.Contains(r, holdEndWords) {
				t.Errorf("at %s in the hold the heater reads %q, want the protection, its minimum off time and %q", at.Sub(t0), r, holdEndWords)
			}
		default:
			if isProtection(r) || r == fullDraw {
				t.Errorf("at %s, the hold's end or after, the heater reads %q, want neither the protection nor the full draw", at.Sub(t0), r)
			}
		}
	}
	if held == 0 {
		t.Fatal("no decision fell inside the hold")
	}
	if r := by[t0.Add(holdEnd-decisionEvery)]; !isProtection(r) {
		t.Errorf("at the decision before the hold ends the heater reads %q, want the protection", r)
	}
	if r := by[t0.Add(holdEnd)]; isProtection(r) {
		t.Errorf("at the end of the hold the heater reads %q, want not the protection", r)
	}
	for _, x := range d.rec["heater"].decisions() {
		if x.at.Sub(t0) < holdEnd && x.in.Alloc.Set && (x.cmd.W() != 0 || x.in.Alloc.CeilW != 0) {
			t.Errorf("at %s the heater is commanded %v W with a ceiling of %v W, want it off with the allocator's zero ceiling", x.at.Sub(t0), x.cmd.W(), x.in.Alloc.CeilW)
		}
	}
}

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: the heater is marked held
// by its protection only where the surplus would otherwise start it: exactly
// its start need (2100 W: the on draw and the export margin) reads the
// protection (boundary); one watt under it reads the surplus words, as does no
// surplus to speak of (near-misses).
func TestHeaterHeldByMinimumOffTimeReadsTheProtectionOnlyWithSurplusToStart(t *testing.T) {
	surplusWords := core.BindingWords(core.BindingLatest)
	for _, c := range []struct {
		name     string
		surplusW float64
		held     bool
	}{
		{"exactly its start need (boundary)", heaterNeedW, true},
		{"one watt under its start need (near-miss)", heaterNeedW - 1, false},
		{"no surplus to start it", 500, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			by, ats, d := heaterRun(t, c.surplusW, 19*time.Minute)
			seen := 0
			for _, at := range ats {
				if at.Sub(t0) < 5*time.Second {
					continue
				}
				seen++
				r := by[at]
				if isProtection(r) != c.held || (!c.held && r != surplusWords) {
					t.Errorf("at %s the heater reads %q, want the protection: %v, else %q", at.Sub(t0), r, c.held, surplusWords)
				}
			}
			if seen == 0 {
				t.Fatal("no decision judged the heater")
			}
			if h := d.heater.Report().Draw.Value; h != 0 {
				t.Errorf("the heater draws %v W in its hold, want it off", h)
			}
		})
	}
}

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: an on/off load running at
// its on draw reads that it is at its full draw.
func TestOnOffLoadAtItsOnDrawReadsFullDraw(t *testing.T) {
	d := newDuo(t, t0, daytime("water", "heater")+daytime("sun", "car"), heaterFirst)
	d.site.SetHouse(simsite.Constant(0))
	d.site.SetSolar(simsite.Constant(3700))
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	if _, heater := d.to(15 * time.Minute); heater != 2000 {
		t.Fatalf("the heater draws %v W, want its on draw", heater)
	}
	d.heaterObs.mu.Lock()
	defer d.heaterObs.mu.Unlock()
	if r := d.heaterObs.by[d.heaterObs.at[len(d.heaterObs.at)-1]]; r != fullDraw {
		t.Errorf("the heater at its on draw reads %q, want %q", r, fullDraw)
	}
}
