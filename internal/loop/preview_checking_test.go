package loop_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
)

// OBL-USABILITY-001.C3, DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: while
// a commissioning check claims a load, a policy preview marks its demand and a
// withdrawal preview says it is held by the check; before the check and once it
// has ended (near-miss) neither does.
func TestPreviewsSayACommissioningCheckUnderWayHoldsTheLoad(t *testing.T) {
	r, _ := progressRig(t, t0, t.TempDir(), "  demands:\n"+daytime("car solar", "car"))
	r.loop.Start()
	defer r.loop.Stop()
	defer r.meter(time.Second)()
	registerAt(r, 0)
	r.clock.Advance(10 * time.Second)
	now := r.clock.Now()
	candidate := config.Policy{Demands: map[string][]demand.Entry{"car": {{Name: "all day", Kind: demand.KindDemand,
		Schedule: calendar.Weekly{Days: []time.Weekday{now.Weekday()}}, Rank: 1}}}}
	check := func(what string, held bool) {
		t.Helper()
		rows := r.loop.PreviewPolicy(candidate)
		if len(rows) != 1 || rows[0].Held != held || rows[0].Hold.UnderCheck != held {
			t.Errorf("%s: the policy preview's rows are %+v, want held by the check %t", what, rows, held)
		}
		p, err := r.loop.PreviewWithdraw("car", request.Forced)
		if err != nil {
			t.Fatal(err)
		}
		if p.After.Held.UnderCheck != held {
			t.Errorf("%s: the withdrawal holds %+v, want held by the check %t", what, p.After.Held, held)
		}
	}
	check("before the check", false)
	release, err := r.loads.Commissioning.Claim("car")
	if err != nil {
		t.Fatal(err)
	}
	check("during the check", true)
	release()
	check("after the check", false)
}
