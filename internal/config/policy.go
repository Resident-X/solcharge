package config

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/Resident-X/solcharge/internal/core/demand"
)

// PolicyBook holds the standing policy in force, which the owner can change
// while the system runs (DEC-HA-CARD-AND-ANSWERED-COMMANDS). Everything that
// reads the policy reads it from the one book, so a change reaches each reader
// at its next read and none keeps a copy that goes stale.
type PolicyBook struct{ p atomic.Pointer[Policy] }

// NewPolicyBook is a book holding p.
func NewPolicyBook(p Policy) *PolicyBook {
	b := &PolicyBook{}
	b.Set(p)
	return b
}

// Get is the policy in force.
func (b *PolicyBook) Get() Policy { return *b.p.Load() }

// Set puts a policy in force.
func (b *PolicyBook) Set(p Policy) { c := p.clone(); b.p.Store(&c) }

// clone is a copy of the policy that shares nothing with it.
func (p Policy) clone() Policy {
	c := p
	c.Demands = make(map[string][]demand.Entry, len(p.Demands))
	for k, v := range p.Demands {
		c.Demands[k] = slices.Clone(v)
	}
	c.OneOff = make(map[string]OneOffLimits, len(p.OneOff))
	for k, v := range p.OneOff {
		c.OneOff[k] = v
	}
	return c
}

// plainProblem is a problem in the words an owner reading a policy document,
// not a file, can follow: the item's place in the document and what is wrong
// with it, with no line or column.
func plainProblem(p Problem) string {
	path := strings.TrimPrefix(p.Path, "standing_policy")
	path = strings.TrimPrefix(path, ".")
	if path == "" {
		return p.Message
	}
	return path + ": " + p.Message
}

// CheckPolicy checks a standing-policy document, JSON or YAML, against this
// installation by the very checks the installation configuration's own
// standing-policy section is read with, and bounded by its hard limits and
// declared loads. It gives the policy and no problem, or every problem found
// in plain words and no policy; it changes nothing
// (DEC-HA-CARD-AND-ANSWERED-COMMANDS).
func (in *Installation) CheckPolicy(doc []byte) (Policy, []string) {
	r := &reader{}
	root := decodeDocument(r, doc)
	if root == nil {
		return Policy{}, plainProblems(r.sorted())
	}
	// The section is read where the file's own is: under the one key, so the
	// same reader runs and each problem is named by its place in the document.
	key := &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "standing_policy", Line: root.Line, Column: root.Column}
	wrap := &yaml.Node{Kind: yaml.MappingNode, Line: root.Line, Column: root.Column, Content: []*yaml.Node{key, root}}
	top := r.section(wrap, wrap, "", []string{"standing_policy"})
	c := in.Clone()
	c.accepted = true
	f := &file{in: c}
	c.policy, f.policy = readPolicy(top, c.site)
	f.readStanding(top, c)
	if len(r.problems) > 0 {
		return Policy{}, plainProblems(r.sorted())
	}
	return c.policy.clone(), nil
}

func plainProblems(rep Report) []string {
	out := make([]string, 0, len(rep))
	for _, p := range rep {
		out = append(out, plainProblem(p))
	}
	return out
}

var dayWords = [...]string{"sun", "mon", "tue", "wed", "thu", "fri", "sat"}

// Document is the policy as the document the owner's change command takes: the
// same keys the installation configuration's standing-policy section has, so
// what is read can be edited and sent back. Its order is the priority list's.
func (p Policy) Document() map[string]any {
	doc := map[string]any{}
	if p.MaxTargetKWh > 0 {
		doc["max_target_kwh"] = p.MaxTargetKWh
	}
	if p.PeakImportCapW > 0 {
		doc["peak_import_cap_w"] = p.PeakImportCapW
	}
	loads := make([]string, 0, len(p.Demands))
	for l := range p.Demands {
		loads = append(loads, l)
	}
	sort.Strings(loads)
	var all []placedEntry
	demands, runs := []any{}, []any{}
	for _, l := range loads {
		for _, e := range p.Demands[l] {
			all = append(all, placedEntry{l, e})
			if e.Kind == demand.KindRun {
				runs = append(runs, runDoc(l, e))
			} else {
				demands = append(demands, demandDoc(l, e))
			}
		}
	}
	if len(demands) > 0 {
		doc["demands"] = demands
	}
	if len(runs) > 0 {
		doc["forced_runs"] = runs
	}
	if list := priorityDocument(all, p.Battery); len(list) > 0 {
		doc["priority"] = list
	}
	var oneOff []any
	for _, l := range slices.Sorted(maps.Keys(p.OneOff)) {
		o := p.OneOff[l]
		body := map[string]any{"load": l}
		if o.ForcedRunsSet {
			body["forced_runs_allowed"] = o.ForcedRuns
		}
		if o.StopsSet {
			body["stops_allowed"] = o.Stops
		}
		if o.MaxForcedRunW > 0 {
			body["forced_run_max_w"] = o.MaxForcedRunW
		}
		oneOff = append(oneOff, body)
	}
	if len(oneOff) > 0 {
		doc["one_off_requests"] = oneOff
	}
	return doc
}

type placedEntry struct {
	load string
	e    demand.Entry
}

type priorityItem struct {
	rank  int
	seat  int
	group string
	body  map[string]any
}

// priorityDocument is the priority list: one place for each demand, run and the battery, in
// order, a share group's members together.
func priorityDocument(all []placedEntry, battery BatteryEntry) []any {
	var items []priorityItem
	for _, a := range all {
		body := map[string]any{"load": a.load, "demand": a.e.Name}
		if a.e.Weight > 0 {
			body["weight"] = a.e.Weight
		}
		items = append(items, priorityItem{a.e.Rank, a.e.Seat, a.e.Group, body})
	}
	if b := battery; b.Listed {
		body := map[string]any{}
		if b.Weight > 0 {
			body["weight"] = b.Weight
		}
		if b.ThresholdSet {
			body["threshold"] = []any{map[string]any{"state_of_charge": b.ThresholdPct}}
		}
		items = append(items, priorityItem{b.Rank, b.Seat, b.Group, map[string]any{"battery": body}})
	}
	sort.SliceStable(items, func(i, j int) bool {
		if items[i].rank != items[j].rank {
			return items[i].rank < items[j].rank
		}
		return items[i].seat < items[j].seat
	})
	list := []any{}
	for i := 0; i < len(items); {
		j := i + 1
		if items[i].group != "" {
			for j < len(items) && items[j].rank == items[i].rank && items[j].group == items[i].group {
				j++
			}
		}
		if items[i].group == "" {
			list = append(list, items[i].body)
		} else {
			members := []any{}
			for _, m := range items[i:j] {
				members = append(members, m.body)
			}
			list = append(list, map[string]any{"group": members})
		}
		i = j
	}
	return list
}

func entryDoc(load string, e demand.Entry) map[string]any {
	days := make([]any, 0, len(e.Schedule.Days))
	for _, d := range e.Schedule.Days {
		days = append(days, dayWords[d])
	}
	return map[string]any{"name": e.Name, "load": load, "days": days, "from": e.Schedule.Start.String(), "until": e.Schedule.End.String()}
}

func demandDoc(load string, e demand.Entry) map[string]any {
	m := entryDoc(load, e)
	if e.MinW > 0 {
		m["minimum_power_w"] = e.MinW
	}
	if e.BatterySet {
		m["from_battery"] = e.FromBattery
	}
	if e.TargetWh > 0 {
		m["target_kwh"] = e.TargetWh / 1000
	}
	if e.HasDeadline {
		m["deadline"] = e.Deadline.String()
	}
	return m
}

func runDoc(load string, e demand.Entry) map[string]any {
	m := entryDoc(load, e)
	m["power_w"] = e.PowerW
	switch e.Bound {
	case demand.BoundDuration:
		m["bound"], m["duration"] = "duration", durationWord(e.Duration)
	case demand.BoundEnergy:
		m["bound"], m["energy_kwh"] = "energy", e.EnergyWh/1000
	}
	return m
}

func durationWord(d time.Duration) string { return fmt.Sprint(d) }
