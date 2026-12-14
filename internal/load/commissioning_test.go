package load_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// refreshable is an in-memory driver that can stop refreshing.
type refreshable struct {
	*loadtest.Memory
	on bool
}

func (r *refreshable) SetRefreshing(on bool) { r.on = on }

// REQ-COMMISSIONING-CHECK-001.C3, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR: a
// command from the commissioning check passes the same gate: while the fail-safe
// is unconfirmed, or the load's own draw is stale, it passes no more than the
// lower of the command in force and the floor; while the site measurement is
// stale it raises nothing and starts nothing.
func TestCommissioningCommandsMeetTheGuards(t *testing.T) {
	// A load the check holds running at 2300 W.
	running := func(t *testing.T) (load.Paths, *loadtest.Memory) {
		m := loadtest.New(report(0, t0))
		f := gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
		passOne(t, f, m, commissioning, level(floorW), grid(-4000, t0), nil, t0)
		m.Set(func(r *load.Report) { *r = report(floorW, t0) })
		passOne(t, f, m, commissioning, level(2300), grid(-4000, t0), nil, t0)
		now := t0.Add(time.Second)
		m.Set(func(r *load.Report) { *r = report(2300, now) })
		if p := passOne(t, f, m, commissioning, level(2300), grid(-4000, now), nil, now); p.Command().W != 2300 {
			t.Fatalf("the load is not held at 2300 W: %+v", p.Command())
		}
		return f, m
	}
	now := t0.Add(2 * time.Second)
	t.Run("the fail-safe unconfirmed", func(t *testing.T) {
		f, m := running(t)
		r := report(2300, now)
		r.FailSafeArmed = time.Time{}
		m.Set(func(x *load.Report) { *x = r })
		want(t, passOne(t, f, m, commissioning, level(3000), grid(-4000, now), nil, now), floorW, load.ReasonFailSafe)
	})
	t.Run("the load's own draw stale", func(t *testing.T) {
		f, m := running(t)
		r := report(2300, now.Add(-time.Minute))
		r.LastReport = now // its link is live: only its own draw reading is stale
		m.Set(func(x *load.Report) { *x = r })
		want(t, passOne(t, f, m, commissioning, level(3000), grid(-4000, now), nil, now), floorW, load.ReasonDrawStale)
	})
	t.Run("the site measurement stale", func(t *testing.T) {
		f, m := running(t)
		m.Set(func(x *load.Report) { *x = report(2300, now) })
		p := passOne(t, f, m, commissioning, level(3000), grid(-4000, now.Add(-5*time.Minute)), nil, now)
		want(t, p, 2300, load.ReasonSiteStale)
	})
	t.Run("the site measurement stale, nothing running", func(t *testing.T) {
		m := loadtest.New(report(0, t0))
		f := gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
		r := report(0, t0)
		r.RunState = protect.Stopped
		m.Set(func(x *load.Report) { *x = r })
		want(t, passOne(t, f, m, commissioning, level(floorW), grid(-4000, t0.Add(-5*time.Minute)), nil, t0), 0, load.ReasonSiteStale)
	})
}

// DEC-DEVICES-OWN-THEIR-FAIL-SAFE, REQ-COMMISSIONING-CHECK-001.C2: only the
// commissioning handle can stop a load's control being refreshed; the control
// path's handle cannot, and a driver that cannot stop is reported.
func TestOnlyTheCommissioningHandleStopsRefreshing(t *testing.T) {
	d := &refreshable{Memory: loadtest.New(report(0, t0)), on: true}
	in := installation(t, "ocpp-charger", "40", "5000")
	f, err := load.New(in, simsite.NewVirtual(t0), &meter{}, map[string]load.Driver{"car": d})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Control.StopRefresh("car", true); !errors.Is(err, load.ErrNotCommissioning) || !d.on {
		t.Errorf("the control path stopped the refresh: %v (refreshing %v)", err, d.on)
	}
	if err := f.Commissioning.StopRefresh("car", true); err != nil || d.on {
		t.Errorf("the commissioning handle could not stop the refresh: %v (refreshing %v)", err, d.on)
	}
	if err := f.Commissioning.StopRefresh("car", false); err != nil || !d.on {
		t.Errorf("the refresh was not resumed: %v", err)
	}
	m := loadtest.New(report(0, t0))
	g := gate(t, in, m)
	if err := g.Commissioning.StopRefresh("car", true); !errors.Is(err, load.ErrNotRefreshable) {
		t.Errorf("a driver that cannot stop refreshing: %v", err)
	}
}
