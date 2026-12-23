package reqscenario_test

import (
	"strings"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// JRN-OVERRIDE-001.C1, JRN-SESSION-TARGET-001.C2: a forced run lasts no longer
// than the load's session, which ends once the load has been unavailable for
// the configured absence time, timed from the first decision that sees it
// unavailable.
//   - Positive: a load away for a few decisions resumes its run on return.
//   - Near-miss: away one decision step less than the absence time, it resumes.
//   - Boundary: away exactly the absence time, the returning load is on its
//     demands and no forced run holds it.
//
// A returning load may first wait for confirmation of its last change, so
// resumption is judged past that wait.
func TestAForcedRunSurvivesAnAbsenceShorterThanTheConfiguredAbsenceAndEndsAtIt(t *testing.T) {
	const (
		// runW is a whole command step, so it is commanded exactly.
		runW = 2990.0
		held = "A one-off request sets the load"
		// confirming is how many decisions past awayFor's own the returned
		// load is given to have its last change confirmed.
		confirming = 2
	)
	absence := rs.New(t, rs.Setup{}).Params().SessionAbsence
	if absence < 3*decisionEvery || absence%decisionEvery != 0 {
		t.Fatalf("the absence time %v is not a few whole decision steps", absence)
	}
	for _, c := range []struct {
		name string
		span time.Duration
		kept bool
	}{
		{"positive: away for a few decisions", 2 * decisionEvery, true},
		{"near-miss: away one decision step short of the absence time", absence - decisionEvery, true},
		{"boundary: away exactly the absence time", absence, false},
	} {
		for _, surplus := range []struct {
			name string
			w    float64
		}{
			{"ample surplus", 6000},
			{"no surplus", 0},
		} {
			t.Run(c.name+"/"+surplus.name, func(t *testing.T) {
				r := rs.New(t, rs.Setup{})
				r.SetSurplus(surplus.w)
				r.Run(5 * time.Minute)
				demandsW := r.LevelW()
				if (surplus.w > 0) != (demandsW > 0) || demandsW == runW {
					t.Fatalf("on its demands the load is commanded %v W at %v W of surplus, want off with none and otherwise a level other than the run's %v W", demandsW, surplus.w, runW)
				}
				holds := func(when string) {
					t.Helper()
					if r.LevelW() != runW || !strings.Contains(r.Reason(), held) {
						t.Fatalf("%s: commanded %v W, %q; want the run's %v W and %q", when, r.LevelW(), r.Reason(), runW, held)
					}
				}
				if err := r.AskForced(runW, time.Hour); err != nil {
					t.Fatal(err)
				}
				r.Run(time.Minute)
				holds("before the absence")

				before := len(r.Decisions())
				awayFor(t, r, c.span)

				// The decisions after the return are those past the one that
				// saw the load unavailable for the whole span.
				ds := r.Decisions()
				last := before
				for last < len(ds) && ds[last].At.Before(ds[before].At.Add(c.span)) {
					last++
				}
				if last >= len(ds)-1 || !ds[last].At.Equal(ds[before].At.Add(c.span)) {
					t.Fatalf("no decision spans the absence of %v with others after it", c.span)
				}
				returned := last + 1

				if c.kept {
					r.Run(confirming * decisionEvery)
					for range int(time.Minute / decisionEvery) {
						holds("after an absence of " + c.span.String())
						r.Run(decisionEvery)
					}
					return
				}

				for range int(5 * time.Minute / decisionEvery) {
					r.Run(decisionEvery)
					if surplus.w == 0 && r.LevelW() != 0 {
						t.Fatalf("commanded %v W at %v with no surplus, want off", r.LevelW(), r.Elapsed())
					}
				}
				for _, d := range r.Decisions()[returned:] {
					if strings.Contains(d.Reason, held) {
						t.Fatalf("the decision at %v still says %q", d.At, d.Reason)
					}
				}
				for _, d := range r.Delivered() {
					if d.At.Before(ds[returned].At) {
						continue
					}
					if d.W == runW || (surplus.w == 0 && d.W != 0) {
						t.Fatalf("commanded %v W at %v after the run ended", d.W, d.At)
					}
				}
				if r.LevelW() != demandsW {
					t.Errorf("commanded %v W five minutes after the return, want the demands' level %v W", r.LevelW(), demandsW)
				}
			})
		}
	}
}
