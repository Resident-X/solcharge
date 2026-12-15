package ocpp_test

import (
	"sync/atomic"
	"testing"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// JRN-CONFIGURE-SITE-001.C8, DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES, DEC-CHARGER-ADMISSION-AND-PAUSE:
// a charger whose floor is raised is held to that floor, not the declared
// minimum, while its fail-safe is unconfirmed: the floor the gate passes is
// delivered, nothing above it is, and the fail-safe stays at no more than the
// floor.
func TestRaisedFloorIsTheFloorOnAnUnconfirmedFailSafe(t *testing.T) {
	const raised = 8.0
	r := newRig(t, "    pause_method: zero-limit\n", "    pause_method: zero-limit\n    floor_a: 8\n")
	var hits atomic.Int32
	r.cp.React(every(isInstall, simcp.Refuse, &hits))
	r.connect(r.cp)
	if hits.Load() == 0 || r.d.Report().FailSafeConfirmed() {
		t.Fatalf("setup: the install was not refused (%d) or the fail-safe is confirmed: %+v", hits.Load(), r.d.Report())
	}
	k := len(r.cp.Calls())
	p := r.pass(amps(16), core.BindingLatest)
	if p.Command().W != raised*volts {
		t.Fatalf("the gate passed %+v (%s), want the raised floor of %v A", p.Command(), p.Reason(), raised)
	}
	sent := limits(t, r.cp, k)
	if len(sent) == 0 || sent[len(sent)-1] != raised {
		t.Errorf("the driver sent limits %v, want the raised floor of %v A delivered", sent, raised)
	}
	for _, a := range sent {
		if a > raised {
			t.Errorf("the driver sent %v A on an unconfirmed fail-safe, above the floor of %v A", a, raised)
		}
	}
	if rep := r.d.Report(); rep.Refused {
		t.Errorf("the floor was reported not delivered: %+v", rep)
	}
}
