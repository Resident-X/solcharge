package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// OBL-SAFETY-001.C3: the site's import limit comes from the installation
// configuration, and no request causes a command beyond it: a forced run is
// delivered at the level the limit leaves, one at that level whole, and one
// well under it whole.
func TestNoRequestCommandsBeyondTheConfiguredImportLimit(t *testing.T) {
	setup := rs.Setup{ImportLimitW: "3000"}
	p := rs.New(t, setup).Params()
	left := float64(int(p.ImportLimitW/p.StepW)) * p.StepW // the level the limit leaves, in the load's resolution
	for _, c := range []struct {
		name   string
		forced float64
		want   float64
	}{
		{"positive", 2 * p.ImportLimitW, left},
		{"near-miss", p.FloorW, p.FloorW},
		{"boundary", left, left},
		{"boundary one step over", left + p.StepW, left},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, setup)
			r.RequestForced(c.forced)
			r.Run(time.Minute)
			if got := r.LevelW(); got != c.want {
				t.Errorf("a forced run of %v W under an import limit of %v W was delivered at %v W, want %v W", c.forced, p.ImportLimitW, got, c.want)
			}
			if m := maxLevel(r); m > p.ImportLimitW {
				t.Errorf("commanded at %v W, beyond the import limit of %v W", m, p.ImportLimitW)
			}
		})
	}
}

// OBL-SAFETY-001.C3: how long import may stay above the site's import limit
// comes from the installation configuration, and a forced run does not extend
// it: import above the limit for longer than the configured time cuts the
// load, import above it for less does not.
func TestImportMayStayAboveTheLimitOnlyForTheConfiguredTime(t *testing.T) {
	setup := rs.Setup{ImportLimitW: "3000"}
	p := rs.New(t, setup).Params()
	const forced = 2300.0
	over := func(d time.Duration) *rs.Rig {
		r := rs.New(t, setup)
		r.RequestForced(forced)
		r.Run(time.Minute)
		if r.LevelW() != forced {
			t.Fatalf("the forced run was at %v W, want %v W", r.LevelW(), forced)
		}
		// The house adds import beyond the limit for d, then stops.
		r.SetSurplus(-(p.ImportLimitW - forced + p.ToleranceW))
		r.Run(d)
		r.SetSurplus(0)
		r.Run(time.Minute)
		return r
	}
	t.Run("positive", func(t *testing.T) {
		r := over(p.ImportLimitTime + every)
		if _, ok := firstChange(r, time.Minute, func(w float64) bool { return w < forced }); !ok {
			t.Errorf("import above the limit for %v, over the configured %v, did not cut the forced run", p.ImportLimitTime+every, p.ImportLimitTime)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		r := over(p.ImportLimitTime - every)
		if at, ok := firstChange(r, time.Minute, func(w float64) bool { return w < forced }); ok {
			t.Errorf("import above the limit for %v, under the configured %v, cut the load at %v", p.ImportLimitTime-every, p.ImportLimitTime, at)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// The cut comes no sooner than the configured time after import
		// first went over.
		r := over(2 * p.ImportLimitTime)
		at, ok := firstChange(r, time.Minute, func(w float64) bool { return w < forced })
		if !ok || at-time.Minute < p.ImportLimitTime {
			t.Errorf("cut at %v (%v) after import went over at %v, want no sooner than the configured %v", at, ok, time.Minute, p.ImportLimitTime)
		}
	})
}

// OBL-SAFETY-001.C3: the freshness bound of the site's measurement comes from
// the installation configuration, and a forced run does not extend it: a
// forced run is not started on a site measurement older than the bound, and
// is on one within it.
func TestNoRequestStartsOnSiteDataOlderThanTheConfiguredBound(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	const forced = 2300.0
	// last measurement arrives at every; the request comes after the meter
	// falls silent, when that reading is the given age.
	run := func(age time.Duration) *rs.Rig {
		r := rs.New(t, rs.Setup{})
		r.Run(every)
		r.SiteSilent(true)
		r.Run(age)
		r.RequestForced(forced)
		r.Run(decisionEvery)
		return r
	}
	t.Run("positive", func(t *testing.T) {
		r := run(p.SiteFreshness + every)
		if r.LevelW() != 0 {
			t.Errorf("a forced run started on a site measurement %v old, over the configured bound of %v", p.SiteFreshness+every, p.SiteFreshness)
		}
	})
	t.Run("near-miss", func(t *testing.T) {
		r := run(p.SiteFreshness - 2*decisionEvery)
		if r.LevelW() != forced {
			t.Errorf("a forced run did not start on a site measurement %v old, inside the configured bound of %v", p.SiteFreshness-2*decisionEvery, p.SiteFreshness)
		}
	})
	t.Run("boundary", func(t *testing.T) {
		// The request is decided one decision after it is made, so a request
		// made when the reading is a decision short of the bound is judged on
		// a reading exactly as old as the bound, which is stale; one more
		// decision short is judged on a fresh one.
		fresh, stale := run(p.SiteFreshness-2*decisionEvery), run(p.SiteFreshness-decisionEvery)
		if fresh.LevelW() != forced || stale.LevelW() != 0 {
			t.Errorf("judged on a reading a decision inside the bound the forced run is at %v W (want %v), on one exactly at the bound %v W (want 0)", fresh.LevelW(), forced, stale.LevelW())
		}
	})
}

// OBL-SAFETY-001.C3: a device protection comes only from the declaration as
// tightened by the installation configuration, and no request causes a
// command beyond it: the minimum off time a forced run waits for is the
// configured one, whatever it is set to, and none is waited for where none is
// configured.
func TestProtectionsComeFromTheConfigurationAndNoRequestPassesThem(t *testing.T) {
	const forced = 2300.0
	for _, c := range []struct {
		name   string
		minOff string
	}{
		{"positive", "4m"},
		{"near-miss", ""}, // nothing configured: nothing to wait for
		{"boundary", "3m10s"},
	} {
		t.Run(c.name, func(t *testing.T) {
			prot := map[string]string{}
			if c.minOff != "" {
				prot["min_off"] = c.minOff
			}
			r := rs.New(t, rs.Setup{Protections: prot})
			p := r.Params()
			r.RequestForced(forced)
			r.Run(p.MinOff + time.Minute)
			want := every // the first site measurement
			if p.MinOff > 0 {
				want = p.MinOff
			}
			if (c.minOff == "") != (p.MinOff == 0) {
				t.Fatalf("the configuration gave a minimum off time of %v for %q", p.MinOff, c.minOff)
			}
			if at, ok := firstChange(r, 0, isOn); !ok || at != want {
				t.Errorf("a forced run began at %v (%v), want exactly %v: the configured minimum off time", at, ok, want)
			}
		})
	}
}
