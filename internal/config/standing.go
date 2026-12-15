package config

import (
	"fmt"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/core/calendar"
	"github.com/Resident-X/solcharge/internal/core/demand"
)

// readStanding reads the standing demands and scheduled forced runs of the
// standing-policy section, each against the load it names, as strictly as the
// rest of the file: an unknown or out-of-range entry is refused with the entry
// named by its place (REQ-DEMAND-WINDOWS-001.C1, DEC-INSTALLATION-CONFIG-STRICT-YAML).
// It runs after the loads are read, because a power is judged against the
// load's own limits. A load's entries keep the order the file lists them,
// demands first.
func (f *file) readStanding(top *section, in *Installation) {
	s := f.policy
	if s == nil {
		return
	}
	byLoad := map[string][]demand.Entry{}
	for _, kind := range []demand.Kind{demand.KindDemand, demand.KindRun} {
		key, keys := "demands", demandKeys
		if kind == demand.KindRun {
			key, keys = "forced_runs", runKeys
		}
		n := s.vals[key]
		if n == nil {
			continue
		}
		if n.Kind != yaml.SequenceNode {
			s.r.add(n, join(s.path, key), "must be a list (each entry starting with \"- \"), not %s", describe(n))
			continue
		}
		for i, item := range n.Content {
			es := s.r.section(item, item, fmt.Sprintf("%s[%d]", join(s.path, key), i), keys)
			if e, load, ok := f.readEntry(es, kind, in); ok {
				byLoad[load] = append(byLoad[load], e)
			}
		}
	}
	for name, entries := range byLoad {
		i := f.loadIndex(name)
		if err := demand.CheckSet(entries, f.limits(i)); err != nil {
			s.r.add(s.vals["demands"], join(s.path, "demands"), "load %s: %v", name, err)
			continue
		}
	}
	if len(byLoad) > 0 && len(s.r.problems) == 0 {
		in.policy.Demands = byLoad
	}
}

func (f *file) loadIndex(name string) int {
	for i, l := range f.in.loads {
		if l.Name == name {
			return i
		}
	}
	return -1
}

// limits are the load's lowest running power and the most it may be commanded
// to, at its nominal voltage. A load whose own values were refused has no
// limits to judge by, so none are applied.
func (f *file) limits(i int) demand.Limits {
	if i < 0 || len(f.in.loads) == 0 || len(f.policy.r.problems) > 0 {
		return demand.Limits{FloorW: 0, MaxW: 1e12, MaxTargetKWh: f.in.policy.MaxTargetKWh}
	}
	c := f.in.coreAt(i, f.in.loads[i].Variant.NominalV)
	return demand.Limits{FloorW: c.Load.FloorW, MaxW: c.Control.MaxW, MaxTargetKWh: f.in.policy.MaxTargetKWh}
}

// readEntry reads one demand or forced run, and the load it is for.
func (f *file) readEntry(s *section, kind demand.Kind, in *Installation) (demand.Entry, string, bool) {
	e := demand.Entry{Kind: kind}
	bad := len(s.r.problems)
	var ok bool
	if e.Name, ok = s.text("name"); !ok && !s.has("name") {
		s.missing("name", "what this entry is called; each name is unique among the load's entries")
	}
	load, _ := s.text("load")
	switch {
	case !s.has("load"):
		s.missing("load", "the controlled load this entry is for")
	case load != "" && f.loadIndex(load) < 0:
		s.r.add(s.vals["load"], join(s.path, "load"), "%q is not a load in this file; the loads are %s", load, f.loadNames())
	}
	e.Schedule = f.readSchedule(s)
	if e.Rank, ok = s.count("rank", false); !ok && !s.has("rank") {
		s.missing("rank", "the entry's priority against the load's others, a whole number from 1 up, 1 the highest; equal ranks are allowed")
	}
	if kind == demand.KindDemand {
		if w, ok := s.atLeast("minimum_power_w", 0, true); ok {
			e.MinW = w
		}
		if kwh, ok := s.atLeast("target_kwh", 0, true); ok {
			e.TargetWh = kwh * 1000
		}
	} else {
		f.readRun(s, &e)
	}
	if len(s.r.problems) > bad {
		return e, "", false
	}
	// The values are judged as the rest of the system judges them, against
	// the load's limits.
	if err := e.Check(f.limits(f.loadIndex(load))); err != nil {
		s.r.add(s.at, s.path, "%v", err)
		return e, "", false
	}
	return e, load, true
}

func (f *file) loadNames() string {
	var out string
	for i, l := range f.in.loads {
		if i > 0 {
			out += ", "
		}
		out += l.Name
	}
	return out
}

// readSchedule reads the days and the wall-clock window an entry applies in.
func (f *file) readSchedule(s *section) calendar.Weekly {
	var w calendar.Weekly
	switch n := s.vals["days"]; {
	case n == nil:
		s.missing("days", "the days the entry applies to (mon to sun); a span past midnight belongs to the day it starts on, and a load is off on any day no entry lists")
	case n.Kind != yaml.SequenceNode:
		s.r.add(n, join(s.path, "days"), "must be a list of days (mon to sun), not %s", describe(n))
	default:
		var names []string
		for _, d := range n.Content {
			names = append(names, d.Value)
		}
		if days, err := demand.ParseDays(names); err != nil {
			s.r.add(n, join(s.path, "days"), "%v", err)
		} else {
			w.Days = days
		}
	}
	clock := func(key, why string) calendar.Clock {
		v, ok := s.text(key)
		if !ok {
			if !s.has(key) {
				s.missing(key, why)
			}
			return calendar.Clock{}
		}
		c, err := demand.ParseClock(v)
		if err != nil {
			s.r.add(s.vals[key], join(s.path, key), "%v", err)
		}
		return c
	}
	w.Start = clock("from", "the time of day the window starts, as hh:mm in the site's zone")
	w.End = clock("until", "the time of day the window ends, as hh:mm; an end at or before the start is the next day, so the same time twice is a whole day")
	return w
}

// readRun reads what is particular to a scheduled forced run: its set power
// and what bounds it.
func (f *file) readRun(s *section, e *demand.Entry) {
	var ok bool
	if e.PowerW, ok = s.atLeast("power_w", 0, true); !ok && !s.has("power_w") {
		s.missing("power_w", "the power the load is held at, in watts, from its lowest running power to the most it may be commanded to")
	}
	kind := "window"
	if s.has("bound") {
		kind, _ = s.oneOf("bound", "window", "duration", "energy")
	}
	switch kind {
	case "duration":
		e.Bound = demand.BoundDuration
		var d time.Duration
		if d, ok = s.duration("duration", false); ok {
			e.Duration = d
		} else if !s.has("duration") {
			s.missing("duration", "how long the load runs in each occurrence, such as 1h; time it was not running does not count")
		}
	case "energy":
		e.Bound = demand.BoundEnergy
		if kwh, ok := s.atLeast("energy_kwh", 0, true); ok {
			e.EnergyWh = kwh * 1000
		} else if !s.has("energy_kwh") {
			s.missing("energy_kwh", "the energy, in kilowatt-hours, that ends each occurrence once the load has drawn it")
		}
	}
	if kind != "duration" && s.has("duration") {
		s.r.add(s.vals["duration"], join(s.path, "duration"), "only a run bounded by duration has one: set bound to duration, or remove it")
	}
	if kind != "energy" && s.has("energy_kwh") {
		s.r.add(s.vals["energy_kwh"], join(s.path, "energy_kwh"), "only a run bounded by energy has one: set bound to energy, or remove it")
	}
}
