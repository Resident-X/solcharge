package demand_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/demand"
)

// REQ-HA-LOAD-PROGRESS-001.C3: the outcome says a load is reached where every
// covering demand has reached its target, one unit short is not reached, and
// a window no demand covers is not reached but off.
func TestOutcomeReachedWhereEveryCoveringDemandReachedItsTarget(t *testing.T) {
	e := demand.Entry{Name: "top", Kind: demand.KindDemand, Rank: 1, Schedule: sched("00:00", "00:00", time.Friday), TargetWh: 1000}
	now := at(2026, 12, 4, 10, 0, 0)
	start := at(2026, 12, 4, 0, 0, 0)
	for _, c := range []struct {
		name      string
		wh        float64
		reached   bool
		governing bool
	}{{"one unit short", 999.9, false, true}, {"exactly at the target", 1000, true, false}, {"over", 1000.1, true, false}} {
		o := demand.Resolve(sydney, []demand.Entry{e}, map[string]demand.Occurrence{"top": {Start: start, EnergyWh: c.wh}}, now)
		if o.Reached != c.reached || (o.Entry != "") != c.governing {
			t.Errorf("%s: reached %v, entry %q", c.name, o.Reached, o.Entry)
		}
	}
	if o := demand.Resolve(sydney, []demand.Entry{e}, nil, at(2026, 12, 5, 10, 0, 0)); o.Reached {
		t.Errorf("a day no demand covers is off, not reached: %+v", o)
	}
	// A one-off target reached, with and without a standing demand covering.
	if o := demand.ResolveWith(sydney, []demand.Entry{e}, nil, now, override(5000, 5000)); !o.Reached {
		t.Errorf("a reached one-off target replacing a standing one is reached: %+v", o)
	}
	if o := demand.ResolveWith(sydney, []demand.Entry{e}, nil, now, override(5000, 4999.9)); o.Reached {
		t.Errorf("a one-off target one unit short is not reached: %+v", o)
	}
	if o := demand.ResolveWith(sydney, nil, nil, now, override(5000, 5000)); !o.Reached {
		t.Errorf("a reached one-off target with no standing demand is reached: %+v", o)
	}
}
