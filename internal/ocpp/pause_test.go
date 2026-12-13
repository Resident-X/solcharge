package ocpp_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
)

// DEC-CHARGER-ADMISSION-AND-PAUSE: a charger connecting with a charge point
// id no charger load is configured with is refused, logged and never
// commanded; where a password is set, one connecting without it, or with a
// wrong one, is refused too.
func TestOnlyConfiguredChargersAdmitted(t *testing.T) {
	r := newRig(t, "    # password: change-me\n", "    password: s3cret\n")
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	for _, c := range []struct{ id, password, why string }{
		{"intruder", "s3cret", "no charger load is configured with that charge point id"},
		{"wallbox", "", "its password is missing or wrong"},
		{"wallbox", "guess", "its password is missing or wrong"},
	} {
		cp := r.newCP(c.id, c.password)
		if err := cp.Connect(ctx); err == nil {
			t.Errorf("%s with password %q was admitted", c.id, c.password)
		}
		if len(cp.Calls()) != 0 {
			t.Errorf("a refused charger was sent %v", actions(cp, 0))
		}
		if !strings.Contains(r.log.String(), c.why) {
			t.Errorf("the log does not say %q:\n%s", c.why, r.log.String())
		}
	}
	if rep := r.d.Report(); !rep.Link.IsZero() {
		t.Errorf("a refused charger established a link: %+v", rep)
	}
	r.use(r.newCP("wallbox", "s3cret"))
	r.connect(r.cp)
	if rep := r.d.Report(); rep.Link.IsZero() || !rep.FailSafeConfirmed() {
		t.Errorf("the configured charger with its password: %+v", rep)
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE: by default a load pauses by a zero-amp
// limit.
func TestPauseByZeroLimit(t *testing.T) {
	r := newRig(t)
	r.running(16)
	k := len(r.cp.Calls())
	p := r.pass(amps(0), core.BindingNoSustainedSurplus)
	if p.Command().W != 0 || p.Reason() != "" {
		t.Fatalf("passed %+v (%s)", p.Command(), p.Reason())
	}
	if got := limits(t, r.cp, k); len(got) != 1 || got[0] != 0 {
		t.Errorf("sent %v, want one zero limit", got)
	}
	if r.cp.DrawW(time.Time{}) != 0 || r.cp.Transaction() == 0 {
		t.Errorf("paused by a zero limit: draws %v W, transaction %d; want no draw, the transaction kept", r.cp.DrawW(time.Time{}), r.cp.Transaction())
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE: where the charger does not honour the zero
// limit, which is its refusing or erroring it, its transaction is stopped
// instead; a resume after it is a start the gate judges like any other, and
// starts the transaction again. A charger that accepts the zero limit but
// keeps drawing is left to the core's measured-draw judgement, not stopped.
func TestPauseFallsBackToStop(t *testing.T) {
	r := newRig(t)
	r.running(16)
	r.cp.RefuseProfiles(true)
	k := len(r.cp.Calls())
	r.pass(amps(0), core.BindingNoSustainedSurplus)
	got := actions(r.cp, k)
	if len(got) != 2 || got[0] != ocppj.SetChargingProfile || got[1] != ocppj.RemoteStopTransaction {
		t.Fatalf("calls: %v, want the zero limit, then the stop", got)
	}
	r.advance(10*time.Second, 5*time.Second)
	if r.cp.Transaction() != 0 || r.cp.DrawW(time.Time{}) != 0 {
		t.Fatalf("after the stop: transaction %d, draw %v W", r.cp.Transaction(), r.cp.DrawW(time.Time{}))
	}
	r.cp.RefuseProfiles(false)
	r.pass(amps(0), core.BindingNoSustainedSurplus) // the gate sees it stopped
	k = len(r.cp.Calls())
	p := r.pass(amps(10), core.BindingLatest)
	if p.Command().W != 10*volts {
		t.Fatalf("the resume as a start: passed %+v (%s)", p.Command(), p.Reason())
	}
	if got := actions(r.cp, k); len(got) < 2 || got[0] != ocppj.RemoteStartTransaction || got[1] != ocppj.SetChargingProfile {
		t.Errorf("calls for the resume: %v, want the transaction started, then the limit", got)
	}
	r.advance(10*time.Second, 5*time.Second)
	if r.cp.DrawW(time.Time{}) != 10*volts {
		t.Errorf("after the resume it draws %v W, want 10 A", r.cp.DrawW(time.Time{}))
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE: a load configured to hold at its floor is
// held there on a pause the core issues for want of sustained surplus, and
// the floor is reported as the command in force; every other stop (a cut for
// import above the limit, stale or missing readings, a fault, an off request)
// still sends the zero limit.
func TestHoldAtFloorOnlyForSurplusFade(t *testing.T) {
	r := newRig(t, "    pause_method: zero-limit\n", "    pause_method: hold-floor\n")
	r.running(16)
	k := len(r.cp.Calls())
	p := r.pass(amps(0), core.BindingNoSustainedSurplus)
	if p.Command().W != floorA*volts || p.Reason() != load.ReasonHeldAtFloor || p.Level() != floorA {
		t.Fatalf("a pause for want of surplus: passed %+v (%s) at level %v, want the floor held", p.Command(), p.Reason(), p.Level())
	}
	if got := limits(t, r.cp, k); len(got) != 1 || got[0] != floorA {
		t.Errorf("sent %v, want the %v A floor", got, floorA)
	}
	r.advance(10*time.Second, 5*time.Second)
	if r.cp.DrawW(time.Time{}) != floorA*volts {
		t.Errorf("held at its floor it draws %v W", r.cp.DrawW(time.Time{}))
	}
	for _, b := range []core.Binding{core.BindingImportCut, core.BindingStale, core.BindingFault, core.BindingRequest,
		core.BindingImportCap} {
		r.pass(amps(16), core.BindingLatest)
		r.advance(10*time.Second, 5*time.Second)
		r.pass(amps(16), core.BindingLatest)
		k := len(r.cp.Calls())
		p := r.pass(amps(0), b)
		if p.Command().W != 0 || p.Reason() == load.ReasonHeldAtFloor {
			t.Errorf("a stop under %s: passed %+v (%s), want the stop", b, p.Command(), p.Reason())
		}
		if got := limits(t, r.cp, k); len(got) != 1 || got[0] != 0 {
			t.Errorf("a stop under %s sent %v, want a zero limit", b, got)
		}
	}
}
