package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// otherChangeRun is the two-load rig with the second load ranked ahead and held
// at its level by its own cap, then a surplus that leaves the first room to
// start once it has persisted; the second's cap is lifted after lift, so its
// command rises at a moment the case chooses. It returns when, after the
// surplus step, the second's last change and the first's start were.
func otherChangeRun(t *testing.T, lift time.Duration) (secondChange, firstStart time.Duration, resp, every time.Duration) {
	t.Helper()
	r := rs.New(t, twoDemandSetup(true))
	p, q := r.Params(), r.Second().Params()
	r.SetSurplus(4000)
	r.Run(10 * time.Minute)
	r.Second().Cap(r.Second().LevelW() - 1)
	r.SetSurplus(q.MaxW + p.FloorW + 400)
	t0 := r.Elapsed()
	r.Run(lift)
	r.Second().Cap(100000)
	r.Run(5 * time.Minute)
	for _, c := range r.Second().Changes() {
		if at := c.At.Sub(r.Epoch()) - t0; at > 0 {
			secondChange = at
		}
	}
	for _, c := range r.Changes() {
		if at := c.At.Sub(r.Epoch()) - t0; at > 0 && c.W > 0 && firstStart == 0 {
			firstStart = at
		}
	}
	if firstStart == 0 || secondChange == 0 {
		t.Fatalf("the first started at %v, the second last changed at %v: want both after the surplus step", firstStart, secondChange)
	}
	return secondChange, firstStart, q.ResponseTime, 10 * time.Second
}

// REQ-NO-OVERSTATED-SURPLUS-001.C2: through the running program, a site
// measurement taken while the second load is mid-change, up to the end of its
// response time included, starts neither load: the run of surplus the first's
// start waits on begins at the first measurement after that response time
// (positive); that measurement may begin it (boundary); a second load that
// changed long before leaves the start as soon as the run allows (near-miss).
func TestASiteReadingTheSecondLoadWasMidChangeAtStartsNoLoad(t *testing.T) {
	startTime := rs.New(t, twoDemandSetup(true)).Second().Params().StartTime
	for _, c := range []struct {
		name  string
		lift  time.Duration // when the second's cap is lifted after the surplus step
		exact bool          // the start is the first reading after the response time plus the start time
	}{
		{"near-miss: the second changed long before the reading", 100 * time.Second, false},
		{"boundary: the reading is the first after the response time", 135 * time.Second, true},
		{"boundary: the reading is at the end of the response time", 137500 * time.Millisecond, true},
		{"positive: the reading is inside the response time", 140 * time.Second, true},
		{"positive: the second changed at the reading", 145 * time.Second, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			change, start, resp, every := otherChangeRun(t, c.lift)
			end := change + resp
			clean := (end/every + 1) * every // the first reading strictly after the response time
			if c.exact {
				if want := clean + startTime; start != want {
					t.Errorf("the first started at %v, want %v: the first reading after the second's response time (changed at %v, ending %v) plus the start time %v", start, want, change, end, startTime)
				}
				return
			}
			if lo, hi := end+startTime, end+startTime+every+every; start < lo || start > hi {
				t.Errorf("the first started at %v, want between %v and %v after the second's change settled", start, lo, hi)
			}
		})
	}
}
