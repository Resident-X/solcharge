package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// OBL-SAFETY-001.C15: a hard limit is obeyed before a one-off request. A forced
// run asking for more than the load's hard limit is delivered at the limit,
// never above it; one at the limit is delivered whole; one a step under it is
// delivered whole too.
func TestHardLimitOutranksARequest(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	for _, c := range []struct {
		name   string
		forced float64
		want   float64
	}{
		{"positive", 2 * p.MaxW, p.MaxW},
		{"near-miss", p.MaxW - p.StepW, p.MaxW - p.StepW},
		{"boundary", p.MaxW + p.StepW, p.MaxW},
		{"boundary at the limit", p.MaxW, p.MaxW},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{})
			r.RequestForced(c.forced)
			r.Run(time.Minute)
			if got := r.LevelW(); got != c.want {
				t.Errorf("a forced run of %v W against a hard limit of %v W was delivered at %v W, want %v W", c.forced, p.MaxW, got, c.want)
			}
			if m := maxLevel(r); m > p.MaxW {
				t.Errorf("the load was commanded at %v W, above its hard limit of %v W", m, p.MaxW)
			}
		})
	}
}

// OBL-SAFETY-001.C15: a hard limit is obeyed before a device protection. Import
// above the site's import limit for longer than the configured time cuts the
// load to off inside its minimum on time; import at the limit does not cut, and
// the protection then holds the load at its floor until the minimum on time
// has passed.
func TestHardLimitOutranksADeviceProtection(t *testing.T) {
	const limit = "1500"
	setup := rs.Setup{ImportLimitW: limit, Protections: map[string]string{"min_on": "20m"}}
	p := rs.New(t, setup).Params()
	// over is how far above the limit the import is while the load runs at its
	// floor: the surplus is the negative of the house's import beside it.
	run := func(over float64) *rs.Rig {
		r := rs.New(t, setup)
		r.SetSurplus(3000)
		r.Run(5 * time.Minute) // started on surplus, the minimum on time just begun
		r.SetSurplus(-(p.ImportLimitW - p.FloorW + over))
		r.Run(10 * time.Minute)
		return r
	}
	started := func(r *rs.Rig) time.Duration {
		at, ok := startedAt(r)
		if !ok {
			t.Fatal("the load never started on surplus")
		}
		return at
	}
	t.Run("positive", func(t *testing.T) {
		r := run(p.ToleranceW)
		at, ok := firstChange(r, started(r), isOff)
		if !ok || at >= started(r)+p.MinOn {
			t.Fatalf("stopped at %v (%v), want inside the minimum on time of %v from the start at %v: the import limit outranks the protection", at, ok, p.MinOn, started(r))
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		r := run(-p.ToleranceW) // import stays inside the limit
		if at, ok := firstChange(r, started(r), isOff); ok && at < started(r)+p.MinOn {
			t.Errorf("stopped at %v inside the minimum on time with import inside the limit", at)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// Import exactly at the limit is not above it; a watt more is, and
		// cuts after the configured time.
		at0 := run(0)
		if at, ok := firstChange(at0, started(at0), isOff); ok && at < started(at0)+p.MinOn {
			t.Errorf("import at the limit cut the load at %v", at)
		}
		r := run(1)
		at, ok := firstChange(r, started(r), isOff)
		if !ok || at >= started(r)+p.MinOn {
			t.Fatalf("import one watt over the limit stopped at %v (%v), want a cut inside the minimum on time", at, ok)
		}
	})
}

// OBL-SAFETY-001.C15: a device protection is obeyed before a one-off request.
// A forced run inside the minimum off time waits for it to pass, and a stop
// request inside the minimum on time holds the load at its floor until it has.
func TestDeviceProtectionOutranksARequest(t *testing.T) {
	setup := rs.Setup{Protections: map[string]string{"min_on": "5m", "min_off": "3m"}}
	p := rs.New(t, setup).Params()
	const forced = 2300.0
	t.Run("forced run waits for the minimum off time", func(t *testing.T) {
		r := rs.New(t, setup)
		r.RequestForced(forced)
		r.Run(p.MinOff + time.Minute)
		at, ok := firstChange(r, 0, isOn)
		if !ok || at != p.MinOff {
			t.Errorf("a forced run requested from the start began at %v (%v), want exactly the minimum off time %v", at, ok, p.MinOff)
		}
	})
	t.Run("near-miss: a forced run after the minimum off time is not delayed", func(t *testing.T) {
		r := rs.New(t, setup)
		r.Run(p.MinOff)
		r.RequestForced(forced)
		r.Run(time.Minute)
		at, ok := firstChange(r, 0, isOn)
		if !ok || at > p.MinOff+every {
			t.Errorf("a forced run requested at %v began at %v (%v), want within one site measurement", p.MinOff, at, ok)
		}
	})
	t.Run("stop request waits for the minimum on time", func(t *testing.T) {
		r := rs.New(t, setup)
		r.RequestForced(forced)
		r.Run(p.MinOff + time.Minute)
		on, _ := startedAt(r)
		r.RequestStop()
		r.Run(p.MinOn + time.Minute)
		off, ok := firstChange(r, on, isOff)
		if !ok || off != on+p.MinOn {
			t.Errorf("a stop requested at %v after a start at %v took effect at %v (%v), want exactly the minimum on time later, %v", p.MinOff+time.Minute, on, off, ok, on+p.MinOn)
		}
		if got := levelAt(r, on+p.MinOn-decisionEvery); got != p.FloorW {
			t.Errorf("held at %v W inside the minimum on time, want its floor %v W", got, p.FloorW)
		}
	})
	t.Run("near-miss: a stop request after the minimum on time acts at once", func(t *testing.T) {
		r := rs.New(t, setup)
		r.RequestForced(forced)
		r.Run(p.MinOff + p.MinOn + time.Minute)
		on, _ := startedAt(r)
		ask := r.Elapsed()
		r.RequestStop()
		r.Run(time.Minute)
		off, ok := firstChange(r, on, isOff)
		if !ok || off > ask+decisionEvery {
			t.Errorf("a stop requested at %v after the minimum on time took effect at %v (%v), want within one decision", ask, off, ok)
		}
	})
}

// OBL-SAFETY-001.C15: the standing policy is obeyed before a one-off request.
// A forced run is limited to what the standing policy's peak-import cap leaves,
// to the level at or under the cap; a cap above the request leaves it whole; a
// request one step over the level the cap allows is cut to it.
func TestStandingPolicyOutranksARequest(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	cap := 2000.0
	allowed := float64(int(cap/p.StepW)) * p.StepW // the cap rounded down to the load's resolution
	for _, c := range []struct {
		name         string
		cap, forced  float64
		want         float64
		wantUnderCap bool
	}{
		{"positive", cap, 2 * cap, allowed, true},
		{"near-miss", 2 * cap, allowed, allowed, false},
		{"boundary", cap, allowed, allowed, true},
		{"boundary one step over", cap, allowed + p.StepW, allowed, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, rs.Setup{})
			r.PeakCap(c.cap)
			r.RequestForced(c.forced)
			r.Run(time.Minute)
			if got := r.LevelW(); got != c.want {
				t.Errorf("a forced run of %v W under a peak cap of %v W was delivered at %v W, want %v W", c.forced, c.cap, got, c.want)
			}
			if c.wantUnderCap && maxLevel(r) > c.cap {
				t.Errorf("the load was commanded at %v W, above the peak cap of %v W", maxLevel(r), c.cap)
			}
		})
	}
}

// OBL-SAFETY-001.C15: a one-off request is obeyed before the objective. A stop
// request stops a load the surplus would run; a forced run runs a load the
// surplus would not, and one a step above what the surplus supports is
// delivered whole.
func TestRequestOutranksTheObjective(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	t.Run("positive: a stop request stops a load the surplus would run", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(3000)
		r.Run(5 * time.Minute)
		if r.LevelW() == 0 {
			t.Fatal("the load did not start on surplus")
		}
		ask := r.Elapsed()
		r.RequestStop()
		r.Run(time.Minute)
		off, ok := firstChange(r, ask, isOff)
		if !ok || off > ask+decisionEvery || r.Binding() != "request" {
			t.Errorf("stopped at %v (%v) after a request at %v, binding %q, want within one decision and bound by the request", off, ok, ask, r.Binding())
		}
	})
	t.Run("positive: a forced run runs a load with no surplus", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.RequestForced(p.FloorW)
		r.Run(time.Minute)
		if got := r.LevelW(); got != p.FloorW || r.Binding() != "request" {
			t.Errorf("a forced run at the floor with no surplus was delivered at %v W, binding %q", got, r.Binding())
		}
	})
	t.Run("near-miss: with no request the objective governs", func(t *testing.T) {
		r := rs.New(t, rs.Setup{})
		r.Run(time.Minute)
		if r.LevelW() != 0 {
			t.Errorf("a load with no surplus and no request was commanded at %v W", r.LevelW())
		}
	})
	t.Run("boundary: a forced run a step above what the surplus supports", func(t *testing.T) {
		surplus := 3000.0
		auto := rs.New(t, rs.Setup{})
		auto.SetSurplus(surplus)
		auto.Run(10 * time.Minute)
		supported := auto.LevelW()
		r := rs.New(t, rs.Setup{})
		r.SetSurplus(surplus)
		r.RequestForced(supported + p.StepW)
		r.Run(time.Minute)
		if got := r.LevelW(); got != supported+p.StepW {
			t.Errorf("a forced run a step above the surplus's %v W was delivered at %v W, want %v W", supported, got, supported+p.StepW)
		}
	})
}
