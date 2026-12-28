package main

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
)

// oneLoadRun is one play of the two-load site through the released program: both
// loads are checked and pass, the system then runs with the surplus the site
// offers, the charger is checked n times inside that one run (each by the
// commission command as a client of the running system), and the day plays on
// after. It gives, for each check, the exit code, the report, the sends the
// charger received while it was checked and the virtual time the check began
// and ended, and the run's whole record.
type oneLoadRun struct {
	r      *relRig
	codes  []int
	out    []string
	from   []time.Time
	to     []time.Time
	heater [][2]int // the commands the heater had been given as each check began and ended
	tap    *relTap
}

func playOneLoadChecked(t *testing.T, n int) *oneLoadRun {
	t.Helper()
	r := twoLoads(t, nil, nil)
	r.solar = func(time.Time) float64 { return 9000 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("both loads were not commissioned: exit %d\n%s", code, out)
	}
	p := &oneLoadRun{r: r}
	heaterCmds := func() int { return len(r.bridge.fleet.Device("heater").Commands()) }
	code, log, tap := r.control(func() {
		r.play([]relSeg{{d: 4 * time.Minute, solar: 9000}})
		for i := 0; i < n; i++ {
			from, h0 := r.vclk.Now(), heaterCmds()
			code, out := r.client("commission", "charger")
			p.codes, p.out = append(p.codes, code), append(p.out, out)
			p.from, p.to = append(p.from, from), append(p.to, r.vclk.Now())
			p.heater = append(p.heater, [2]int{h0, heaterCmds()})
			r.play([]relSeg{{d: 90 * time.Second, solar: 9000}})
		}
	})
	if code != exitOK {
		t.Fatalf("the system exited %d:\n%s", code, log)
	}
	p.tap = tap
	return p
}

// checkedOnlyByTheCheck asserts the charger received, while it was checked,
// only the levels the check recorded for it, in order, ending at its floor.
func checkedOnlyByTheCheck(t *testing.T, p *oneLoadRun, i int) {
	t.Helper()
	sent := between(sendsOf(p.tap.events()), p.from[i], p.to[i])
	sec, _, err := commission.Read(p.r.dir)
	if err != nil {
		t.Fatal(err)
	}
	var want []float64
	for _, s := range sec.Loads["charger"].Steps {
		if !s.MeasuredAt.IsZero() {
			continue // a step the running system observed after the check ended
		}
		if len(want) == 0 || want[len(want)-1] != s.CommandedW {
			want = append(want, s.CommandedW)
		}
	}
	if want[len(want)-1] != relFloorW {
		want = append(want, relFloorW) // the check ends the load at its floor
	}
	if got := distinctWatts(sent); !slices.Equal(got, want) {
		t.Errorf("check %d: the charger received %v W while it was checked, the check's recorded steps and its end at the floor are %v W", i+1, got, want)
	}
}

// otherKeptControlled asserts the heater, the other load, was commanded through
// the check and followed: it drew its 2 kW at every sample the check spanned.
func otherKeptControlled(t *testing.T, p *oneLoadRun, i int) {
	t.Helper()
	if cmds := p.heater[i]; cmds[1] <= cmds[0] {
		t.Errorf("check %d: the heater was given no command while the charger was checked (%d before, %d after)", i+1, cmds[0], cmds[1])
	}
	var n int
	for _, s := range p.r.sample {
		if s.at.After(p.from[i]) && !s.at.After(p.to[i]) {
			n++
			if s.heaterW != 2000 {
				t.Errorf("check %d: at %s the heater drew %v W, want its 2000 W commanded", i+1, s.at, s.heaterW)
			}
		}
	}
	if n < 60 {
		t.Errorf("check %d: only %d samples span the check", i+1, n)
	}
}

// controlResumed asserts the charger was commanded above its floor by control
// after the check ended.
func controlResumed(t *testing.T, p *oneLoadRun, i int) {
	t.Helper()
	end := p.to[i].Add(90 * time.Second)
	var raised bool
	for _, e := range between(sendsOf(p.tap.events()), p.to[i].Add(time.Second), end) {
		raised = raised || e.p.Command().W > relFloorW
	}
	if !raised {
		t.Errorf("check %d: the charger was not controlled above its floor in the 90 s after the check", i+1)
	}
}

// JRN-CONFIGURE-SITE-001.C7, REQ-COMMISSIONING-CHECK-001.C6: the released
// program with the charger and the bridged heater runs the charger's check
// through its channel while solar is available: the heater keeps being
// commanded and following, the charger is left to the check and is controlled
// again after it.
func TestWalkOneLoadIsCheckedWhileTheOtherIsControlled(t *testing.T) {
	p := playOneLoadChecked(t, 1)
	if p.codes[0] != exitOK || !strings.Contains(p.out[0], "load charger: commissioning check PASSED") {
		t.Fatalf("the check: exit %d\n%s", p.codes[0], p.out[0])
	}
	if strings.Contains(p.out[0], "load heater") {
		t.Errorf("the check named for the charger reported on another load:\n%s", p.out[0])
	}
	checkedOnlyByTheCheck(t, p, 0)
	otherKeptControlled(t, p, 0)
	controlResumed(t, p, 0)
}

// JRN-CONFIGURE-SITE-001.C7: the check repeated twice for one load inside one
// running system: the other load is commanded throughout each, the checked load
// receives only the check's commands, its pass stands after each, and control
// of it resumes after each (boundary: after the second, the last).
func TestWalkTheCheckRepeatedForOneLoadLeavesTheOthersControlled(t *testing.T) {
	p := playOneLoadChecked(t, 2)
	for i := range p.codes {
		if p.codes[i] != exitOK || !strings.Contains(p.out[i], "load charger: commissioning check PASSED") {
			t.Fatalf("check %d: exit %d\n%s", i+1, p.codes[i], p.out[i])
		}
		checkedOnlyByTheCheck(t, p, i)
		otherKeptControlled(t, p, i)
		controlResumed(t, p, i)
	}
	sec, _, err := commission.Read(p.r.dir)
	if err != nil || !sec.Loads["charger"].Passed || !sec.Loads["heater"].Passed {
		t.Errorf("the passes after the repeated checks: charger %v heater %v, %v", sec.Loads["charger"].Passed, sec.Loads["heater"].Passed, err)
	}
}

// JRN-CONFIGURE-SITE-001.C7: the heater's check is repeated inside one running
// system while the charger stays controlled.
//   - Positive: the charger is commanded throughout each check and its draw
//     stays what it was as the check began, above its floor.
//   - Near-miss: the heater receives only the check's commands while it is
//     checked.
//   - Boundary: control of the heater resumes when each check ends, and the
//     check can be repeated.
func TestWalkTheHeatersCheckIsRepeatedWhileTheChargerIsControlled(t *testing.T) {
	r := twoLoads(t, nil, nil)
	// More than the charger can take, so the heater's check has its draw.
	const solarW = 12000.0
	r.solar = func(time.Time) float64 { return solarW }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("both loads were not commissioned: exit %d\n%s", code, out)
	}
	heater := func() []string { return r.bridge.fleet.Device("heater").Commands() }
	type check struct {
		code         int
		out          string
		from, to     time.Time
		given, after []string // the heater's commands during the check and after it
	}
	var checks []check
	code, log, tap := r.control(func() {
		r.play([]relSeg{{d: 4 * time.Minute, solar: solarW}})
		for range 2 {
			c, n := check{from: r.vclk.Now()}, len(heater())
			c.code, c.out = r.client("commission", "heater")
			c.to, c.given = r.vclk.Now(), heater()[n:]
			n = len(heater())
			r.play([]relSeg{{d: 90 * time.Second, solar: solarW}})
			c.after = heater()[n:]
			checks = append(checks, c)
		}
	})
	if code != exitOK {
		t.Fatalf("the system exited %d:\n%s", code, log)
	}
	for i, c := range checks {
		if c.code != exitOK || !strings.Contains(c.out, "load heater: commissioning check PASSED") || strings.Contains(c.out, "load charger") {
			t.Fatalf("check %d: exit %d\n%s", i+1, c.code, c.out)
		}
		// The check's own run of the heater: off, on, and off again as it
		// ends; a command of control's would break that shape.
		if got := slices.Compact(slices.Clone(c.given)); !slices.Equal(got, []string{"OFF", "ON", "OFF"}) {
			t.Errorf("check %d: the heater was given %q while it was checked", i+1, got)
		}
		if !slices.Contains(c.after, "ON") {
			t.Errorf("check %d: control did not run the heater again within 90 s of the check: %q", i+1, slices.Compact(c.after))
		}
		if len(between(sendsOf(tap.events()), c.from, c.to)) == 0 {
			t.Errorf("check %d: the charger was given no command while the heater was checked", i+1)
		}
		// What the charger drew as the check began, which it keeps throughout.
		var n int
		var before float64
		var changed bool
		for _, s := range r.sample {
			if !s.at.After(c.from) {
				before = s.drawW
				continue
			}
			if !s.at.After(c.to) {
				n++
				if s.drawW != before && !changed {
					changed = true
					t.Errorf("check %d: at %s the charger drew %v W, it drew %v W as the check began", i+1, s.at, s.drawW, before)
				}
			}
		}
		if !(before > relFloorW) {
			t.Errorf("check %d: the charger drew %v W as the check began, so a cut to its %v W floor would not show", i+1, before, float64(relFloorW))
		}
		if n < 20 {
			t.Errorf("check %d: only %d samples span the check", i+1, n)
		}
	}
}
