package load_test

import (
	"errors"
	"testing"
	"time"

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
