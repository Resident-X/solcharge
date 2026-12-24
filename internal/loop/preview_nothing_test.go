package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// previewRun is a ten minute run of the car on a deadline demand with surplus,
// its energy register climbing, ending in the state file's sections; where
// hostile is set, every kind of preview is asked of the loop every step,
// including ones that would be refused.
func previewRun(t *testing.T, hostile bool) map[string]string {
	t.Helper()
	dir := t.TempDir()
	r, v := progressRig(t, t0, dir, evening)
	r.site.SetSolar(simsite.Constant(4000))
	candidate, rep := config.Parse([]byte(windowText(eveningWith("12", "[mon]"))), device.Compiled())
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	r.loop.Start()
	stop := r.meter(time.Second)
	wh := 0.0
	for i := 0; i < 60; i++ {
		wh += 100
		registerAt(r, wh)
		r.clock.Advance(15 * time.Second)
		if !hostile {
			continue
		}
		by := r.clock.Now().Add(3 * time.Hour)
		for _, q := range []request.Request{
			{Kind: request.Goal, WantWh: 5000, By: by}, {Kind: request.Goal, WantWh: 5000},
			{Kind: request.Forced, W: 2000, For: time.Hour}, {Kind: request.Stop},
			{Kind: request.Forced, W: 99999, For: time.Hour}, {Kind: request.Goal, WantWh: -1},
		} {
			_, _ = r.loop.PreviewRequest("car", q)
			_, _ = r.loop.PreviewRequest("nowhere", q)
		}
		for _, k := range []request.Kind{request.Stop, request.Forced, request.Goal} {
			_, _ = r.loop.PreviewWithdraw("car", k)
			_, _ = r.loop.PreviewWithdraw("nowhere", k)
		}
		r.loop.PreviewPolicy(candidate.Policy())
		r.loop.PreviewPolicy(config.Policy{})
	}
	last := v.last().Loads[0]
	if last.StopHeld || last.ForcedHeld {
		t.Errorf("hostile=%v: a request is held after only previews: %+v", hostile, last)
	}
	stop()
	r.loop.Stop()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for k, raw := range f.Sections {
		out[k] = string(raw)
	}
	return out
}

// OBL-USABILITY-001.C3, DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: a preview changes
// nothing, and never feeds the learner. A run of the program in virtual time
// with every kind of preview, valid, refused and for a load that does not
// exist, asked every step ends with exactly the records of the same run with
// none: the learned rate, the deadline occurrences and records, the requests,
// the window progress and the energy. The deadline demand's learner did learn
// something in the run, so the comparison is not of empty records.
func TestPreviewsLeaveEveryRecordAsTheSameRunWithNoneHasIt(t *testing.T) {
	plain, hostile := previewRun(t, false), previewRun(t, true)
	if !strings.Contains(plain[loop.LearnedRateSection], `"in_run": true`) || !strings.Contains(plain[loop.LearnedRateSection], `"moved_wh"`) {
		t.Fatalf("the run had the learner counting a run, so there is something to compare: %v", plain[loop.LearnedRateSection])
	}
	for _, k := range []string{loop.LearnedRateSection, loop.DeadlinesSection, loop.RequestsSection, loop.WindowsSection, loop.EnergySection} {
		if plain[k] != hostile[k] {
			t.Errorf("section %s differs after previews:\n without: %s\n with:    %s", k, plain[k], hostile[k])
		}
	}
	if len(plain) != len(hostile) {
		t.Errorf("sections %d without previews, %d with", len(plain), len(hostile))
	}
}

// OBL-USABILITY-001.C3, DEF-LATEST-START: a previewed target needs grid import
// now from its latest start, and not a second before. The car's 8.28 kWh is six
// hours at its predicted 1380 W and the margin is 15 minutes, so a deadline
// 6 h 15 m on has its latest start at this instant, and one a second later
// has it a second on.
func TestAPreviewedTargetNeedsGridImportFromItsLatestStartAndNotBefore(t *testing.T) {
	for _, c := range []struct {
		name string
		by   time.Duration
		grid bool
	}{
		{"latest start at this instant", 6*time.Hour + 15*time.Minute, true},
		{"latest start a second on", 6*time.Hour + 15*time.Minute + time.Second, false},
		{"latest start long past", 3 * time.Hour, true},
	} {
		r, _ := progressRig(t, t0, t.TempDir(), tuesdayOnly)
		r.loop.Start()
		stop := r.meter(time.Second)
		registerAt(r, 0)
		r.clock.Advance(10 * time.Second)
		now := r.clock.Now()
		p, err := r.loop.PreviewRequest("car", request.Request{Kind: request.Goal, WantWh: 8280, By: now.Add(c.by)})
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		if p.NeedsGrid != c.grid {
			t.Errorf("%s: needs grid %v (grid from %s), want %v", c.name, p.NeedsGrid, p.GridFrom, c.grid)
		}
		if !c.grid && !p.GridFrom.Equal(now.Add(time.Second)) {
			t.Errorf("%s: grid from %s, want %s", c.name, p.GridFrom, now.Add(time.Second))
		}
		stop()
		r.loop.Stop()
	}
}
