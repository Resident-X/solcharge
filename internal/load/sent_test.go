package load_test

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: what was sent to a load is
// the level its driver accepted, in watts at the voltage it was converted with.
// A command not delivered, or past its deadline, leaves the earlier one.
func TestSentIsWhatTheDriverAccepted(t *testing.T) {
	inst := installation(t, "ocpp-charger", "40", "0")
	m := loadtest.New(report(3000, t0))
	f := gate(t, inst, m)
	sent := func() float64 { return f.Control.Snapshot().SentW("car") }
	if w := sent(); w != 0 {
		t.Fatalf("before any command %v W was sent", w)
	}
	// 3600 W at 231 V is 15.58 A, sent as 15.5 A.
	now := t0.Add(time.Second)
	m.Set(func(r *load.Report) { *r = report(3000, now); r.Voltage.Value = 231 })
	passOne(t, f, m, control, level(3600), grid(-6000, now), covered, now)
	if w := sent(); w != 15.5*231 {
		t.Fatalf("sent %v W, want 15.5 A at 231 V", w)
	}
	// The voltage moving without a command changes nothing sent.
	m.Set(func(r *load.Report) { r.Voltage.Value = 229 })
	if w := sent(); w != 15.5*231 {
		t.Errorf("sent %v W after the voltage moved", w)
	}
	now = now.Add(time.Second)
	m.Fail(errors.New("no write"))
	if p := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(1380)}}, grid(-6000, now), covered, now); p[0].Reason() != load.ReasonNotDelivered {
		t.Fatalf("premise: not delivered, got %q", p[0].Reason())
	}
	if w := sent(); w != 15.5*231 {
		t.Errorf("after an undelivered command %v W was sent", w)
	}
	m.Fail(load.ErrExpired)
	if p := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(1380)}}, grid(-6000, now), covered, now); p[0].Reason() != load.ReasonLate {
		t.Fatalf("premise: late, got %q", p[0].Reason())
	}
	if w := sent(); w != 15.5*231 {
		t.Errorf("after a late command %v W was sent", w)
	}
	m.Fail(nil)
	passOne(t, f, m, control, level(0), grid(-6000, now), covered, now)
	if w := sent(); w != 0 {
		t.Errorf("after a stop %v W was sent", w)
	}
}

// wattsInstallation is the fixture with its load a continuous one commanded in
// watts, in steps of 100 W.
func wattsInstallation(t *testing.T) *config.Installation {
	t.Helper()
	d := onOffHeater()
	d.Type, d.Shape, d.Min, d.Max, d.Resolution = "watts-heater", device.Continuous, 1000, 3000, 100
	text := strings.NewReplacer("TYPE", d.Type, "SITE_A", "40", "LIMIT_W", "5000",
		"    variant: single-phase\n", "    variant: mains\n", "    hard_limit_a: 20\n", "    hard_limit_a: 15\n",
		"    charge_point_id: cp-1\n", "").Replace(fixture)
	reg, err := device.NewRegistry(device.Charger, d)
	if err != nil {
		t.Fatal(err)
	}
	in, rep := config.Parse([]byte(text), reg)
	if len(rep) > 0 {
		t.Fatalf("the watts fixture is refused:\n%s", rep.Error())
	}
	return in
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: a load commanded in watts is
// sent the level its driver accepted, a whole step, not the command: at a step,
// just above one and just short of the next.
func TestSentToAWattsLoadIsTheAcceptedLevel(t *testing.T) {
	for _, c := range []struct{ cmdW, want float64 }{{1700, 1700}, {1701, 1700}, {1799, 1700}} {
		m := loadtest.New(report(0, t0))
		f := gate(t, wattsInstallation(t), m)
		passOne(t, f, m, control, level(c.cmdW), grid(-6000, t0), covered, t0)
		if w := f.Control.Snapshot().SentW("car"); w != c.want {
			t.Errorf("commanded %v W: sent %v W, want %v", c.cmdW, w, c.want)
		}
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: an on/off command carries no
// level, so an on/off load is sent its on draw, a part of a watt included, and
// nothing when commanded off.
func TestSentToAnOnOffLoadIsItsOnDraw(t *testing.T) {
	m := loadtest.New(report(0, t0))
	f := gate(t, onOffInstallation(t, "    on_draw_w: 1500.5\n"), m)
	passOne(t, f, m, control, load.Command{Kind: load.OnOff, W: 1500.5}, grid(-6000, t0), covered, t0)
	if w := f.Control.Snapshot().SentW("car"); w != 1500.5 {
		t.Fatalf("sent %v W, want the on draw", w)
	}
	now := t0.Add(time.Second)
	passOne(t, f, m, control, load.Command{Kind: load.OnOff}, grid(-6000, now), covered, now)
	if w := f.Control.Snapshot().SentW("car"); w != 0 {
		t.Errorf("sent %v W after off", w)
	}
}

// DEC-LOAD-SLOW-ONLY-WHEN-ENERGY-REGISTER-OVERDUE: what was sent to a load is
// forgotten when its link is lost, so a first send that fails after its return
// leaves nothing sent. Near-miss: a decision a moment later, the load not lost,
// keeps it.
func TestALostLinkForgetsWhatWasSent(t *testing.T) {
	for _, c := range []struct {
		name  string
		after time.Duration
		want  float64
	}{{"not lost", time.Second, 3450}, {"lost", 10 * time.Minute, 0}} {
		inst := installation(t, "ocpp-charger", "40", "0")
		m := loadtest.New(report(3000, t0))
		f := gate(t, inst, m)
		passOne(t, f, m, control, level(3450), grid(-6000, t0), covered, t0)
		now := t0.Add(c.after)
		passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(3450)}}, grid(-6000, now), covered, now)
		back := now.Add(time.Second)
		m.Set(func(r *load.Report) { *r = report(3000, back) })
		m.Fail(errors.New("no write"))
		passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(1380)}}, grid(-6000, back), covered, back)
		if w := f.Control.Snapshot().SentW("car"); w != c.want {
			t.Errorf("%s: sent %v W, want %v", c.name, w, c.want)
		}
	}
}
