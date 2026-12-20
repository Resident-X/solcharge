package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// levelAt is the level the load was commanded at by time d after the rig's
// epoch: the last level change at or before it, zero before the first.
func levelAt(r *rs.Rig, d time.Duration) float64 {
	w := 0.0
	for _, c := range r.Changes() {
		if c.At.Sub(r.Epoch()) <= d {
			w = c.W
		}
	}
	return w
}

// firstChange is the time, from the rig's epoch, of the first change at or
// after from that satisfies pred, and whether there was one.
func firstChange(r *rs.Rig, from time.Duration, pred func(w float64) bool) (time.Duration, bool) {
	for _, c := range r.Changes() {
		if at := c.At.Sub(r.Epoch()); at >= from && pred(c.W) {
			return at, true
		}
	}
	return 0, false
}

func isOff(w float64) bool { return w == 0 }
func isOn(w float64) bool  { return w > 0 }

// decisionEvery is how often a decision is taken: the harness's loop decides
// on each of the site meter's deliveries and on its own timer; a stretch this
// long covers any one decision.
const decisionEvery = 2500 * time.Millisecond

// maxLevel is the highest level the load was ever commanded at.
func maxLevel(r *rs.Rig) float64 {
	m := 0.0
	for _, d := range r.Delivered() {
		m = max(m, d.W)
	}
	return m
}

// firstBinding is the time, from the rig's epoch, of the first decision at or
// after from that was set by the named binding, and whether there was one.
func firstBinding(r *rs.Rig, from time.Duration, binding string) (time.Duration, bool) {
	for _, d := range r.Decisions() {
		if at := d.At.Sub(r.Epoch()); at >= from && d.Binding == binding {
			return at, true
		}
	}
	return 0, false
}

// runningOnSurplus is a rig with the setup, started on a plentiful surplus
// and run until the load is drawing.
func runningOnSurplus(t *testing.T, s rs.Setup) *rs.Rig {
	t.Helper()
	r := rs.New(t, s)
	r.SetSurplus(3000)
	r.Run(5 * time.Minute)
	if r.DrawW() == 0 {
		t.Fatal("the load is not running on surplus")
	}
	return r
}

// since returns the times as elapsed times from the rig's epoch.
func since(r *rs.Rig, ts []time.Time) []time.Duration {
	var out []time.Duration
	for _, x := range ts {
		out = append(out, x.Sub(r.Epoch()))
	}
	return out
}

// shownAt is whether a decision at or after from showed the condition, and the
// time of the first that did.
func shownAt(r *rs.Rig, from time.Duration, condition string) (time.Duration, bool) {
	for _, d := range r.Decisions() {
		at := d.At.Sub(r.Epoch())
		if at < from {
			continue
		}
		for _, c := range d.Shown {
			if c == condition {
				return at, true
			}
		}
	}
	return 0, false
}

// leaves makes a running load leave its commanded state and stay away: it
// stops by itself and refuses the commands that would bring it back.
func leaves(r *rs.Rig) time.Duration {
	at := r.Elapsed()
	r.Refuse(true)
	r.StopByItself()
	return at
}

// sameCommands reports whether two rigs commanded the load at the same
// levels at the same moments.
func sameCommands(a, b *rs.Rig) bool {
	x, y := a.Changes(), b.Changes()
	if len(x) != len(y) {
		return false
	}
	for i := range x {
		if x[i].At != y[i].At || x[i].W != y[i].W {
			return false
		}
	}
	return true
}

// loadKinds are the control shapes a load that leaves its commanded state is
// proven for: the on/off kind declares a protection against starts.
var loadKinds = []struct {
	name          string
	setup         rs.Setup
	holdsStanding bool
}{
	{"continuous", rs.Setup{}, false},
	{"on-off", rs.Setup{OnOff: true}, true},
}
