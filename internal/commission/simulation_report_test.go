package commission_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE: a simulation's report of a
// failed check states the same findings with no proposed change, no advice to
// adopt one and nothing saying a device, its wiring or the configuration must
// be changed; the record it was made from keeps them all.
func TestSimulationReportAsksForNoChange(t *testing.T) {
	for name, set := range map[string]func(*simcp.ChargePoint){
		"slow response":      func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) },
		"coarser resolution": func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			set(r.cp)
			rec := r.check(context.Background(), nil)
			asks := func(report string) (found []string) {
				for _, s := range []string{"installation configuration", "proposal", "adopt", "fault [", "wiring", "must be"} {
					if strings.Contains(report, s) {
						found = append(found, s)
					}
				}
				return found
			}
			real := commission.Report("charger", rec, "site.yaml")
			if len(asks(real)) == 0 {
				t.Fatalf("the check of a real device asks for no change:\n%s", real)
			}
			sim := commission.Report("charger", rec.ForSimulation(), "site.yaml")
			if got := asks(sim + rec.ForSimulation().FailureWith("site.yaml")); got != nil {
				t.Errorf("a simulation's report says %q:\n%s", got, sim)
			}
			for _, f := range rec.ForSimulation().Findings {
				if !strings.Contains(sim, "finding ["+f.Kind+"]: step ") {
					t.Errorf("a simulation's report does not state the finding %s:\n%s", f.Kind, sim)
				}
			}
			if len(rec.ForSimulation().Findings) != len(rec.Findings) {
				t.Errorf("findings were dropped:\n%s", sim)
			}
			if again := commission.Report("charger", rec, "site.yaml"); again != real {
				t.Errorf("the record was changed:\n%s", again)
			}
		})
	}
}
