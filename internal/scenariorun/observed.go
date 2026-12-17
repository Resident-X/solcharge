package scenariorun

import (
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/scenario"
)

// ObservedDay is what a whole-program walk saw of one played day from outside
// the program: when each load drew what, whether it was available, and the
// state directory the program kept its deadline records in. The benchmark's
// verdicts read a [MultiTrace], so a walk that plays a day through the released
// program builds one here and is judged by the same achievability verdict
// (DEC-MULTI-LOAD-DAY-RUNS-IN-CONTROL-MODE-ON-THE-RELEASE-RIG).
type ObservedDay struct {
	ID         string
	Start, End time.Time
	// Interval is the spacing of the observations.
	Interval time.Duration
	// Demands are the day's deadline demands as the standing policy states them.
	Demands []scenario.Demand
	// At is the time of each observation; Available and DrawW hold, for each
	// load, its availability and true draw at each.
	At        []time.Time
	Available map[string][]bool
	DrawW     map[string][]float64
	// StateDir is the program's state directory, where it persisted its
	// deadline records.
	StateDir string
}

// Trace is the multi-load trace of the observed day under the installation it
// ran: each load's limits and declared protections from the installation, each
// observation as a tick, and the persisted deadline records.
func (o ObservedDay) Trace(inst *config.Installation) MultiTrace {
	tr := MultiTrace{ID: o.ID, Start: o.Start, End: o.End, Interval: o.Interval, Commands: map[string][]Command{}}
	var names []string
	for i, l := range inst.Loads() {
		c := inst.CoreConfig(i, site.Reading{}, o.Start)
		f := LoadFacts{Name: l.Name, Kind: scenario.Continuous, FloorW: c.Load.FloorW, MaxW: c.Control.MaxW}
		if l.Declaration.Shape == device.Discrete {
			f.Kind, f.FloorW, f.MaxW = scenario.OnOff, c.OnOff.OnW, c.OnOff.OnW
		}
		f.MinOn, f.MinOff = l.Protections.MinOn, l.Protections.MinOff
		tr.Loads = append(tr.Loads, f)
		names = append(names, l.Name)
	}
	for _, d := range o.Demands {
		tr.Demands = append(tr.Demands, DemandFacts{Demand: d})
	}
	for k, at := range o.At {
		t := Tick{At: at}
		for _, f := range tr.Loads {
			t.Loads = append(t.Loads, LoadTick{DrawW: o.DrawW[f.Name][k], Available: o.Available[f.Name][k]})
		}
		tr.Ticks = append(tr.Ticks, t)
	}
	tr.Deadlines = deadlineOutcomes(o.StateDir, names)
	return tr
}
