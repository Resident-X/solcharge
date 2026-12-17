package load_test

import (
	"errors"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM,
// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: while a check holds a load the
// gate passes the control path nothing for it, whatever the control path
// issues, and the checking handle's commands still pass the same limits; after
// the release the control path commands it again.
func TestClaimedLoadIsCommandedOnlyByTheCheck(t *testing.T) {
	m := loadtest.New(report(0, t0))
	f := gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
	release, err := f.Commissioning.Claim("car")
	if err != nil {
		t.Fatal(err)
	}
	if !f.Control.Claimed("car") {
		t.Fatal("the load is not reported held")
	}
	before := len(m.Sent())
	ps := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(floorW)}}, grid(-4000, t0), covered, t0)
	if c := ps[0].Command(); c.Kind != load.None || ps[0].Reason() != load.ReasonUnderCommissioning || len(m.Sent()) != before {
		t.Errorf("the control path commanded a claimed load: %+v %q, %d sent", c, ps[0].Reason(), len(m.Sent())-before)
	}
	// The check's own command passes the gate, within every limit: a level
	// above the load's hard limit is lowered as for any path.
	p := passOne(t, f, m, commissioning, level(floorW), grid(-4000, t0), nil, t0)
	if p.Command().W != floorW {
		t.Errorf("the check's command did not pass: %+v %q", p.Command(), p.Reason())
	}
	release()
	release()
	if f.Control.Claimed("car") {
		t.Error("the load is still held after the release")
	}
	now := t0.Add(time.Second)
	m.Set(func(r *load.Report) { *r = report(floorW, now) })
	if p := passOne(t, f, m, control, level(floorW), grid(-4000, now), covered, now); p.Reason() == load.ReasonUnderCommissioning {
		t.Error("the control path is still held after the release")
	}
}

// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: only the commissioning
// handle claims a load, and a load already under a check, or none, is refused.
func TestClaimRefusals(t *testing.T) {
	f := gate(t, installation(t, "ocpp-charger", "40", "5000"), loadtest.New(report(0, t0)))
	if _, err := f.Control.Claim("car"); !errors.Is(err, load.ErrNotCommissioning) {
		t.Errorf("the control path claimed a load: %v", err)
	}
	if _, err := f.Commissioning.Claim("nosuch"); err == nil {
		t.Error("an unknown load was claimed")
	}
	if _, err := f.Commissioning.Claim("car"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Commissioning.Claim("car"); !errors.Is(err, load.ErrUnderCommissioning) {
		t.Errorf("a load already under a check was claimed again: %v", err)
	}
}

// DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH,
// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: only the commissioning handle
// puts a configuration in force, and only one the validate command accepted.
func TestReplaceRefusals(t *testing.T) {
	inst := installation(t, "ocpp-charger", "40", "5000")
	f := gate(t, inst, loadtest.New(report(0, t0)))
	if err := f.Control.Replace(inst); !errors.Is(err, load.ErrNotCommissioning) {
		t.Errorf("the control path replaced the configuration: %v", err)
	}
	if err := f.Commissioning.Replace(new(config.Installation)); err == nil {
		t.Error("a configuration the validate command did not accept was put in force")
	}
	if err := f.Commissioning.Replace(inst); err != nil {
		t.Errorf("the same configuration is refused: %v", err)
	}
}
