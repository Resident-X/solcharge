package config

import (
	"cmp"
	"errors"
	"fmt"
	"slices"
	"strings"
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
	rejected := map[string]bool{}
	// named counts the entries whose load and name were read, sound or not,
	// and unread holds those where one of the two was not.
	named := map[priorityKey]int{}
	var unread blind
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
			s.r.owner("must be a list, not %s", describe(n))
			unread.all = true
			continue
		}
		for i, item := range n.Content {
			es := s.r.section(item, item, fmt.Sprintf("%s[%d]", join(s.path, key), i), keys)
			e, load, ok := f.readEntry(es, kind, in)
			if ok {
				byLoad[load] = append(byLoad[load], e)
			} else if k := rejectedKey(es); k != "" {
				rejected[k] = true
			}
			loadName, name := plainText(es, "load"), plainText(es, "name")
			if f.loadIndex(loadName) < 0 {
				loadName = ""
			}
			if loadName == "" || name == "" {
				unread.add(loadName, name)
				continue
			}
			k := priorityKey{loadName, name}
			if named[k]++; named[k] == 2 {
				s.r.add(s.vals["demands"], join(s.path, "demands"), "load %s: the name %q is used twice. Each must be unique", loadName, name)
				s.r.owner("%s has two entries called %q. Give each a name of its own", loadName, name)
			}
		}
	}
	oneOff := f.readOneOff(s)
	battery := f.readPriority(s, byLoad, rejected, named, unread)
	if len(s.r.problems) == 0 {
		in.policy.Battery = battery
		if len(byLoad) > 0 {
			in.policy.Demands = byLoad
		}
		if len(oneOff) > 0 {
			in.policy.OneOff = oneOff
		}
	}
}

// readPriority reads the standing policy's one ordered priority list and gives
// each demand and scheduled forced run its place in it: position is the
// priority, 1 the highest, so a tie cannot arise by accident, and equal ranks
// exist only among the members of a share group, which hold one place together
// and may each carry a weight that shares only spare surplus
// (DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS). Every entry of every
// load is listed exactly once; one that is not, is named
// (DEC-INSTALLATION-CONFIG-STRICT-YAML).
func (f *file) readPriority(s *section, byLoad map[string][]demand.Entry, rejected map[string]bool, named map[priorityKey]int, unread blind) BatteryEntry {
	pr := &priorityReader{f: f, s: s, byLoad: byLoad, rejected: rejected, named: named, unread: unread,
		where: map[string]priorityAt{}, listed: map[priorityKey]int{}}
	for l, es := range byLoad {
		for i, e := range es {
			pr.where[l+"/"+e.Name] = priorityAt{l, i}
		}
	}
	n := s.vals["priority"]
	if n != nil && n.Kind != yaml.SequenceNode {
		s.r.add(n, join(s.path, "priority"), "must be a list (each entry starting with \"- \"), not %s", describe(n))
		s.r.owner("must be a list, not %s", describe(n))
		return pr.battery
	}
	if n != nil {
		for i, item := range n.Content {
			pr.item(item, fmt.Sprintf("%s[%d]", join(s.path, "priority"), i), i)
		}
	}
	pr.reportUnlisted()
	return pr.battery
}

// priorityAt is where a demand sits in its load's entries.
type priorityAt struct {
	load string
	i    int
}

// priorityKey is what a place in the priority list names.
type priorityKey struct{ load, name string }

// blind records what could not be read of entries or places, so that a check
// needing it is skipped rather than adding a second, false problem
// (JRN-SET-POLICY-001.C2).
type blind struct {
	// places are the unread ones, each by what of it is known.
	places []priorityKey
	// all says the whole list, or a group of it, could not be read at all.
	all bool
}

// add records an unread one by whichever of its load and name is known.
func (b *blind) add(load, name string) {
	if load != "" {
		name = ""
	}
	b.places = append(b.places, priorityKey{load, name})
}

// fits says the unread one could be this entry.
func (p priorityKey) fits(k priorityKey) bool {
	return (p.load == "" || p.load == k.load) && (p.name == "" || p.name == k.name)
}

func (b blind) covers(load, name string) bool {
	return b.all || slices.ContainsFunc(b.places, func(p priorityKey) bool { return p.fits(priorityKey{load, name}) })
}

// unexplained are the entries left out that the unread places cannot all be,
// each place being one entry at most: of each set of entries that share places,
// all where they cannot all be placed, since which of them is left out is not
// known.
func (b blind) unexplained(keys []priorityKey) map[priorityKey]bool {
	named := map[priorityKey]bool{}
	if b.all {
		return named
	}
	taken := make([]int, len(b.places)) // the entry of each place, from 1
	var place func(i int, tried []bool) bool
	place = func(i int, tried []bool) bool {
		for p, at := range b.places {
			if tried[p] || !at.fits(keys[i]) {
				continue
			}
			tried[p] = true
			if taken[p] == 0 || place(taken[p]-1, tried) {
				taken[p] = i + 1
				return true
			}
		}
		return false
	}
	var left []int
	for i := range keys {
		if !place(i, make([]bool, len(b.places))) {
			left = append(left, i)
		}
	}
	// Every entry that could take another's place shares in what is left out.
	for len(left) > 0 {
		k := keys[left[0]]
		left = left[1:]
		if named[k] {
			continue
		}
		named[k] = true
		for p, at := range b.places {
			if taken[p] > 0 && at.fits(k) {
				left = append(left, taken[p]-1)
			}
		}
	}
	return named
}

// priorityReader holds one reading of the priority list.
type priorityReader struct {
	f             *file
	s             *section
	byLoad        map[string][]demand.Entry
	where         map[string]priorityAt
	rejected      map[string]bool
	named         map[priorityKey]int
	listed        map[priorityKey]int
	unread        blind // entries
	unplaced      blind // places
	battery       BatteryEntry
	batteryListed bool
}

func isBatteryItem(m *yaml.Node) bool {
	return m.Kind == yaml.MappingNode && len(m.Content) >= 2 && m.Content[0].Value == "battery"
}

// item reads one entry of the list: the battery, a share group or a place.
func (pr *priorityReader) item(item *yaml.Node, path string, i int) {
	s := pr.s
	switch {
	case isBatteryItem(item):
		pr.placeBattery(item, path, "", i+1, 0)
	case item.Kind == yaml.MappingNode && len(item.Content) >= 2 && item.Content[0].Value == "group":
		pr.group(item, path, i)
	default:
		pr.place(s.r.section(item, item, path, priorityKeys), "", i+1, 0)
	}
}

// group reads one share group: its members share one place.
func (pr *priorityReader) group(item *yaml.Node, path string, i int) {
	s := pr.s
	g := s.r.section(item, item, path, []string{"group"})
	gn := g.vals["group"]
	if gn == nil || gn.Kind != yaml.SequenceNode || len(gn.Content) < 2 {
		s.r.add(item, join(path, "group"), "a share group is a list of at least two members, each naming a load and a demand")
		if gn == nil || gn.Kind != yaml.SequenceNode {
			pr.unplaced.all = true
			return
		}
	}
	for j, m := range gn.Content {
		mp, name := fmt.Sprintf("%s.group[%d]", path, j), fmt.Sprintf("group-%d", i+1)
		if isBatteryItem(m) {
			pr.placeBattery(m, mp, name, i+1, j)
			continue
		}
		pr.place(s.r.section(m, m, mp, priorityKeys), name, i+1, j)
	}
}

// place gives one demand or forced run its place.
func (pr *priorityReader) place(sec *section, group string, rank, seat int) {
	load, _ := sec.text("load")
	name, _ := sec.text("demand")
	for _, k := range []string{"load", "demand"} {
		if !sec.has(k) {
			sec.missing(k, "the "+k+" this place in the list is for")
		}
	}
	var weight float64
	if sec.has("weight") {
		if x, ok := sec.atLeast("weight", 0, true); ok {
			weight = x
		}
		if group == "" {
			sec.r.add(sec.vals["weight"], join(sec.path, "weight"), "a weight is for a member of a share group: put the entry in a group, or remove the weight")
		}
	}
	if load == "" || name == "" {
		if pr.f.loadIndex(load) < 0 {
			load = ""
		}
		pr.unplaced.add(load, name)
		return
	}
	k := priorityKey{load, name}
	w, has := pr.where[load+"/"+name]
	// JRN-SET-POLICY-001.C2: a rejected entry's own problems are already
	// named; saying it does not exist would be a second, false one.
	if pr.named[k] == 0 && !pr.rejected[load+"/"+name] {
		if pr.listed[k]++; pr.listed[k] > 1 || pr.unread.covers(load, name) {
			return
		}
		sec.r.add(sec.at, sec.path, "%q has no demand or forced run called %q. List a name from standing_policy.demands or forced_runs", load, name)
		sec.r.owner("%q has no demand or forced run called %q. List one the policy has", load, name)
		if pr.f.loadIndex(load) < 0 {
			load = ""
		}
		pr.unplaced.add(load, name)
		return
	}
	// A name two entries share is already refused: a place for each of them
	// is not listing one twice.
	times := max(pr.named[k], 1)
	if pr.listed[k]++; pr.listed[k] > times {
		if pr.listed[k] == times+1 {
			sec.r.add(sec.at, sec.path, "%q of %q is listed twice. List each once", name, load)
		}
		return
	}
	if !has {
		return
	}
	e := &pr.byLoad[w.load][w.i]
	e.Rank, e.Group, e.Seat, e.Weight = rank, group, seat, weight
}

// placeBattery gives the battery its place, with its optional weight and
// threshold.
func (pr *priorityReader) placeBattery(m *yaml.Node, path, group string, rank, seat int) {
	s := pr.s
	bs := s.r.section(m, m, path, []string{"battery"})
	again := pr.batteryListed
	if again {
		s.r.add(m, path, "the battery is listed twice. List it once")
	}
	pr.batteryListed = true
	e := BatteryEntry{Listed: true, Rank: rank, Group: group, Seat: seat}
	if pr.f.in.site.Battery.Topic == "" && !again {
		s.r.add(m, path, "a battery entry needs a battery: declare site.battery with its power, or remove the entry")
		s.r.owner("the site has no battery, so the priority list can give it no place. Remove it")
	}
	// A bare entry: the battery holds its place and claims no surplus.
	if body := bs.vals["battery"]; body != nil && !(body.Kind == yaml.ScalarNode && body.Value == "") {
		b := bs.sub("battery", batteryEntryKeys)
		if b.has("weight") {
			if x, ok := b.atLeast("weight", 0, true); ok {
				e.Weight = x
			}
			if group == "" {
				s.r.add(b.vals["weight"], join(b.path, "weight"), "a weight is for a member of a share group: put the entry in a group, or remove the weight")
			}
		}
		pr.batteryThreshold(b, &e)
	}
	if !again {
		pr.battery = e
	}
}

// batteryThreshold reads the battery entry's flat threshold, if it has one.
func (pr *priorityReader) batteryThreshold(b *section, e *BatteryEntry) {
	s := pr.s
	t := b.vals["threshold"]
	if t == nil {
		return
	}
	switch {
	case t.Kind != yaml.SequenceNode:
		s.r.add(t, join(b.path, "threshold"), "must be a list of points (each \"- state_of_charge: 80\"), not %s", describe(t))
		s.r.owner("must be a list holding one charge level, not %s", describe(t))
	case len(t.Content) == 0:
		s.r.add(t, join(b.path, "threshold"), "must hold a point. Remove the threshold for a battery that claims no surplus")
		s.r.owner("is empty. Remove it for a battery that claims no surplus")
	default:
		if len(t.Content) > 1 {
			s.r.add(t.Content[1], fmt.Sprintf("%s[1]", join(b.path, "threshold")), "only one point is supported, a flat threshold: remove the second")
			s.r.owner("only one charge level can be set: remove the second")
		}
		noSoC := false // named once, however many points need it
		for i, node := range t.Content {
			pt := s.r.section(node, node, fmt.Sprintf("%s[%d]", join(b.path, "threshold"), i), batteryPointKeys)
			x, ok := pt.number("state_of_charge")
			switch {
			case !ok:
				if !pt.has("state_of_charge") {
					pt.missing("state_of_charge", "the state of charge, in percent, below which the battery keeps its charging power")
				}
				continue
			case x < 0 || x > 100:
				s.r.add(pt.vals["state_of_charge"], join(pt.path, "state_of_charge"), "%v is out of range: it must be a state of charge from 0 to 100 percent", x)
				continue
			case pr.f.in.site.BatterySoC.Topic == "":
				if !noSoC {
					noSoC = true
					s.r.add(pt.vals["state_of_charge"], join(pt.path, "state_of_charge"), "a threshold needs a state of charge: set site.battery.state_of_charge, or remove it")
					s.r.owner("a charge level can be set only where the site reports the battery's charge. Remove it")
				}
				continue
			}
			if i == 0 {
				e.ThresholdSet, e.ThresholdPct = true, x
			}
		}
	}
}

// reportUnlisted names every entry the list leaves out, save those a place
// that could not be read may have been for.
func (pr *priorityReader) reportUnlisted() {
	keys := make([]priorityKey, 0, len(pr.named))
	for k := range pr.named {
		keys = append(keys, k)
	}
	slices.SortFunc(keys, func(a, b priorityKey) int { return cmp.Compare(a.load+"/"+a.name, b.load+"/"+b.name) })
	omitted := slices.DeleteFunc(keys, func(k priorityKey) bool { return pr.listed[k] > 0 })
	named := pr.unplaced.unexplained(omitted)
	for _, k := range omitted {
		if named[k] {
			pr.s.r.add(pr.s.at, join(pr.s.path, "priority"), "%q of %q is not listed: list every demand and forced run once, highest first", k.name, k.load)
		}
	}
}

// rejectedKey is the load/name key of a rejected entry, read without adding
// a problem; empty when the entry names no usable load or name.
func rejectedKey(s *section) string {
	load, name := plainText(s, "load"), plainText(s, "name")
	if load == "" || name == "" {
		return ""
	}
	return load + "/" + name
}

// plainText is a key's text, read without adding a problem; empty when it
// holds none.
func plainText(s *section, key string) string {
	if n := s.vals[key]; n != nil && n.Kind == yaml.ScalarNode && n.Tag == "!!str" && strings.TrimSpace(n.Value) != "" {
		return n.Value
	}
	return ""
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
// to, at its nominal voltage. A check is skipped only where its own input was
// refused (JRN-SET-POLICY-001.C2): a load whose values give no limits has
// none applied, whatever else is wrong in the policy, and a refused largest
// target bounds none.
func (f *file) limits(i int) demand.Limits {
	lim := demand.Limits{FloorW: 0, MaxW: unbounded, MaxTargetKWh: f.in.policy.MaxTargetKWh}
	r := f.policy.r
	if !r.clean("standing_policy.max_target_kwh") {
		lim.MaxTargetKWh = unbounded
	}
	if i < 0 || !f.loadJudgeable(i) {
		return lim
	}
	at := fmt.Sprintf("loads[%d].", i)
	if !r.clean("site.hard_limit_a", at+"hard_limit_a", at+"floor_a", at+"floor_w", at+"on_draw_w", at+"variant") {
		return lim
	}
	c := f.in.coreAt(i, f.in.loads[i].Variant.NominalV)
	lim.FloorW, lim.MaxW = c.Load.FloorW, c.CeilingW()
	return lim
}

// unbounded stands for a limit that is not judged.
const unbounded = 1e12

// readEntry reads one demand or forced run, and the load it is for.
func (f *file) readEntry(s *section, kind demand.Kind, in *Installation) (demand.Entry, string, bool) {
	e := demand.Entry{Kind: kind}
	bad := len(s.r.problems)
	var ok bool
	if e.Name, ok = s.text("name"); !ok && !s.has("name") {
		s.missing("name", "what this entry is called. Each name is unique among the load's entries")
	}
	load, _ := s.text("load")
	switch {
	case !s.has("load"):
		s.missing("load", "the controlled load this entry is for")
	case load != "" && f.loadIndex(load) < 0:
		s.r.add(s.vals["load"], join(s.path, "load"), "%q is not a load in this file. The loads are %s", load, f.loadNames())
		s.r.owner("%q is not one of the site's loads. The loads are %s", load, f.loadNames())
	}
	e.Schedule = f.readSchedule(s)
	// The entry's rank is its place in the standing policy's priority list,
	// set once the list is read; the placeholder stands only for the check.
	e.Rank = 1
	if kind == demand.KindDemand {
		if w, ok := s.atLeast("minimum_power_w", 0, true); ok {
			e.MinW = w
		}
		if v, ok := s.flag("from_battery"); ok {
			e.BatterySet, e.FromBattery = true, v
		}
		if kwh, ok := s.atLeast("target_kwh", 0, true); ok {
			e.TargetWh = kwh * 1000
		}
		if s.has("deadline") {
			if v, ok := s.text("deadline"); ok {
				c, err := demand.ParseClock(v)
				if err != nil {
					s.r.add(s.vals["deadline"], join(s.path, "deadline"), "%v", err)
				} else {
					e.HasDeadline, e.Deadline = true, c
				}
			}
		}
	} else {
		f.readRun(s, &e)
	}
	// REQ-BATTERY-DRAW-001.C5: on a site with a battery, each demand whose
	// allowance entitles grid draw states whether it may draw from the battery.
	if kind == demand.KindDemand && f.in.site.Battery.Topic != "" && e.EntitlesGrid() && !e.BatterySet && !s.has("from_battery") {
		s.missing("from_battery", fmt.Sprintf("whether the demand %q may draw from the battery while it discharges (true or false). The site has a battery and the demand's allowance entitles grid draw", e.Name))
	}
	// The values are judged as the rest of the system judges them, against
	// the load's limits, each fault unless a value it is judged from was
	// itself refused.
	refused := map[string]bool{}
	for _, p := range s.r.problems[bad:] {
		key := strings.TrimPrefix(p.Path, s.path+".")
		if i := strings.IndexAny(key, ".["); i >= 0 {
			key = key[:i]
		}
		refused[key] = true
	}
	for _, fault := range e.Faults(f.limits(f.loadIndex(load))) {
		if refused[s.path] || slices.ContainsFunc(fault.Inputs, func(k string) bool { return refused[k] }) {
			continue
		}
		s.r.add(s.at, s.path, "%v", fault.Err)
		if errors.Is(fault.Err, demand.ErrDeadlineNeedsTarget) {
			s.r.owner("a deadline needs a target: give the energy it is to be reached by")
		}
	}
	if len(s.r.problems) > bad {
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
		s.missing("days", "the days the entry applies to (mon to sun). A span past midnight belongs to its first day. A load is off on any day no entry lists")
	case n.Kind != yaml.SequenceNode:
		s.r.add(n, join(s.path, "days"), "must be a list of days (mon to sun), not %s", describe(n))
	default:
		var names []string
		for _, d := range n.Content {
			names = append(names, d.Value)
		}
		days, faults := demand.DayFaults(names)
		for _, err := range faults {
			s.r.add(n, join(s.path, "days"), "%v", err)
		}
		if len(faults) == 0 {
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
	w.End = clock("until", "the time of day the window ends, as hh:mm. An end at or before the start is the next day. The same time twice is a whole day")
	return w
}

// readRun reads what is particular to a scheduled forced run: its set power
// and what bounds it.
func (f *file) readRun(s *section, e *demand.Entry) {
	var ok bool
	if e.PowerW, ok = s.atLeast("power_w", 0, true); !ok && !s.has("power_w") {
		s.missing("power_w", "the power the load is held at, in watts, from its lowest running power to its most")
	}
	kind, known := "window", true
	if s.has("bound") {
		kind, known = s.oneOf("bound", "window", "duration", "energy")
	}
	if !known {
		// What may go with the bound cannot be judged; each value still can.
		if s.has("duration") {
			s.duration("duration", false)
		}
		if s.has("energy_kwh") {
			s.atLeast("energy_kwh", 0, true)
		}
		return
	}
	switch kind {
	case "duration":
		e.Bound = demand.BoundDuration
		var d time.Duration
		if d, ok = s.duration("duration", false); ok {
			e.Duration = d
		} else if !s.has("duration") {
			s.missing("duration", "how long the load runs in each occurrence, such as 1h. Time it was not running does not count")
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
		s.r.owner("only a run that ends after a set time has one. Change what ends the run, or remove it")
	}
	if kind != "energy" && s.has("energy_kwh") {
		s.r.add(s.vals["energy_kwh"], join(s.path, "energy_kwh"), "only a run bounded by energy has one: set bound to energy, or remove it")
		s.r.owner("only a run that ends after a set amount of energy has one. Change what ends the run, or remove it")
	}
}

// readOneOff reads the standing policy's bounds on one-off requests, each
// against the load it names: whether forced runs and stop requests are
// allowed, and the most a forced run may draw. A setting left out constrains
// nothing, and a load is listed once (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
func (f *file) readOneOff(s *section) map[string]OneOffLimits {
	n := s.vals["one_off_requests"]
	if n == nil {
		return nil
	}
	if n.Kind != yaml.SequenceNode {
		s.r.add(n, join(s.path, "one_off_requests"), "must be a list (each entry starting with \"- \"), not %s", describe(n))
		s.r.owner("must be a list, not %s", describe(n))
		return nil
	}
	out, repeated := map[string]OneOffLimits{}, map[string]bool{}
	for i, item := range n.Content {
		es := s.r.section(item, item, fmt.Sprintf("%s[%d]", join(s.path, "one_off_requests"), i), oneOffKeys)
		var l OneOffLimits
		load, _ := es.text("load")
		switch {
		case !es.has("load"):
			es.missing("load", "the controlled load these bounds on one-off requests are for")
		case load != "" && f.loadIndex(load) < 0:
			es.r.add(es.vals["load"], join(es.path, "load"), "%q is not a load in this file. The loads are %s", load, f.loadNames())
			es.r.owner("%q is not one of the site's loads. The loads are %s", load, f.loadNames())
		case load != "":
			if _, dup := out[load]; dup && !repeated[load] {
				repeated[load] = true
				es.r.add(es.vals["load"], join(es.path, "load"), "%q is listed more than once. Give each load one entry", load)
			}
		}
		l.ForcedRuns, l.ForcedRunsSet = es.flag("forced_runs_allowed")
		l.Stops, l.StopsSet = es.flag("stops_allowed")
		if w, ok := es.atLeast("forced_run_max_w", 0, true); ok {
			l.MaxForcedRunW = w
			// JRN-SET-POLICY-001.C3: the bound can never promise more than
			// the load may be commanded to. The ceiling is read from the
			// load directly, so another problem in the policy does not
			// silence this one.
			if i := f.loadIndex(load); i >= 0 && f.loadJudgeable(i) {
				if _, ceil := f.in.PowerLimits(i); w > ceil {
					es.r.add(es.vals["forced_run_max_w"], join(es.path, "forced_run_max_w"), "the forced-run limit %g W for %q is above the load's hard limit of %g W. The most a one-off forced run of it may draw is %g W", w, load, ceil, ceil)
				}
			}
		}
		if load != "" {
			out[load] = l
		}
	}
	return out
}

// loadJudgeable reports whether load i was read whole enough to give its
// limits: a load or tuning the file refused has none, and a bound on it is
// judged once they are fixed.
func (f *file) loadJudgeable(i int) bool {
	l := f.in.loads[i]
	return l.HardLimitA > 0 && f.in.site.HardLimitA > 0 && l.Variant.NominalV > 0 && l.Declaration.Max > 0
}

// PowerLimits are the lowest power load i runs at and the most it may be
// commanded to, in watts at its nominal voltage: what a one-off request of the
// load is judged against, as a standing demand's values are
// (OBL-SAFETY-001.C3).
func (in *Installation) PowerLimits(i int) (floorW, ceilingW float64) {
	c := in.coreAt(i, in.loads[i].Variant.NominalV)
	return c.Load.FloorW, c.CeilingW()
}
