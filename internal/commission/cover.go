package commission

import (
	"fmt"
	"slices"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/state"
)

// Coverage is the load interface's [load.Coverage] for the passes a state file
// kept: a load is covered at a decision only while it has a passed check whose
// device type and reported identity are those the load has now and whose
// configuration entry is equal to the load's now or changed only in the
// tightening direction. Until the device reports its identity the load is
// uncovered (REQ-COMMISSIONING-VALIDITY-001.C2).
type Coverage struct {
	// amu serialises an adoption with every other replacement of a load's kept
	// check, held for the whole adoption; it is taken before mu, never after.
	amu     sync.Mutex
	mu      sync.RWMutex
	sec     Section
	entries map[string]Entry
	types   map[string]string
}

// NewCoverage is the coverage of the loads of inst by the passes in sec.
func NewCoverage(inst *config.Installation, sec Section) *Coverage {
	c := &Coverage{sec: sec, entries: map[string]Entry{}, types: map[string]string{}}
	for _, l := range inst.Loads() {
		c.entries[l.Name], c.types[l.Name] = EntryOf(l), l.Declaration.Type
	}
	return c
}

// Covers is whether the named load's current device and configuration are
// covered by a pass, and why not where they are not.
func (c *Coverage) Covers(name string, rep load.Report) (bool, string) {
	c.mu.RLock()
	r, ok := c.sec.Loads[name]
	c.mu.RUnlock()
	switch {
	case !ok:
		return false, "it has not been commissioned"
	case !r.Passed:
		return false, "its latest commissioning check did not pass"
	case r.DeviceType != c.types[name]:
		return false, "its device type changed since it was commissioned"
	}
	// A change to the configuration, or to the profile the load selects, is
	// known before the device reports its identity, so it is named first.
	if what := r.Entry.ChangedFrom(c.entries[name]); what != "" {
		return false, fmt.Sprintf("its configuration changed since it was commissioned: %s", what)
	}
	switch {
	case rep.Identity == "":
		return false, "its device has not reported its identity yet"
	case rep.Identity != r.Identity:
		return false, "its device is not the one that was commissioned"
	}
	return true, ""
}

// ProgressTrusted is whether the named load's reported progress passed the
// commissioning check: the load is covered by a passed check recorded with a
// progress unit the load's device type still declares, and no limit held the
// sweep short of the top of the range, where the progress check is held
// (REQ-NO-PROGRESS-001.C1, REQ-COMMISSIONING-CHECK-001.C9).
func (c *Coverage) ProgressTrusted(name string, rep load.Report) bool {
	if covered, _ := c.Covers(name, rep); !covered {
		return false
	}
	c.mu.RLock()
	defer c.mu.RUnlock()
	r := c.sec.Loads[name]
	unit := r.Entry.Declared.ProgressUnit
	return r.Unreached == nil && unit != "" && unit == c.entries[name].Declared.ProgressUnit
}

// Record takes the latest check of the named load in place of the one before,
// so the load is covered from the next decision only if this check passed, and
// gives the whole section as it now stands, for the state record
// (REQ-COMMISSIONING-VALIDITY-001.C1).
func (c *Coverage) Record(name string, r Record) Section {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sec.Loads == nil {
		c.sec.Loads = map[string]Record{}
	}
	c.sec.Loads[name] = r
	out := Section{Loads: make(map[string]Record, len(c.sec.Loads))}
	for k, v := range c.sec.Loads {
		out.Loads[k] = v
	}
	return out
}

// Get is the latest check of the named load, with its own copy of the steps
// and findings.
func (c *Coverage) Get(name string) (Record, bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	r, ok := c.sec.Loads[name]
	r.Steps, r.Findings = append([]Step{}, r.Steps...), append([]Finding{}, r.Findings...)
	return r, ok
}

// Update replaces the named load's latest check with what change makes of it,
// in one step, so a check that ended meanwhile is never overwritten: change
// is given the record as it stands and says whether to keep its result. It
// gives the whole section as it now stands, for the state record, and whether
// the record was replaced.
func (c *Coverage) Update(name string, change func(Record) (Record, bool)) (Section, bool) {
	c.amu.Lock()
	defer c.amu.Unlock()
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.sec.Loads[name]
	if !ok {
		return Section{}, false
	}
	r, ok = change(r)
	if !ok {
		return Section{}, false
	}
	c.sec.Loads[name] = r
	out := Section{Loads: make(map[string]Record, len(c.sec.Loads))}
	for k, v := range c.sec.Loads {
		out.Loads[k] = v
	}
	return out, true
}

// Read reads the commissioning section from the state file in dir. A missing,
// unreadable or newer-versioned file, or an unreadable section, gives an
// empty section and the reason as the error, which the caller reports once.
// Where only the commissioning section is unreadable the file returned still
// holds every other section, so a rewrite keeps them:
// the system then starts with no passes, so no load is started or raised
// (DEC-STATE-IN-ONE-ATOMIC-FILE).
func Read(dir string) (Section, state.File, error) {
	f, err := state.Read(dir)
	if err != nil {
		return Section{Loads: map[string]Record{}}, f, err
	}
	var s Section
	if _, err := f.Get(SectionName, &s); err != nil {
		return Section{Loads: map[string]Record{}}, f, err
	}
	if s.Loads == nil {
		s.Loads = map[string]Record{}
	}
	return s, f, nil
}

// BeginAdopt starts an adoption: until the returned end is called no result of
// a check or measurement replaces a load's kept check, so the proposal an
// adoption judged is the one it ends. It never holds the lock a decision
// reads coverage under.
func (c *Coverage) BeginAdopt() (end func()) {
	c.amu.Lock()
	return c.amu.Unlock
}

// Replace takes the entries and device types of the loads of inst as the
// configuration in force, so a load whose entry changed other than by
// tightening is no longer covered by its pass
// (REQ-COMMISSIONING-VALIDITY-001.C2).
func (c *Coverage) Replace(inst *config.Installation) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.entries, c.types = map[string]Entry{}, map[string]string{}
	for _, l := range inst.Loads() {
		c.entries[l.Name], c.types[l.Name] = EntryOf(l), l.Declaration.Type
	}
}

// Pending is the loads' pending proposals, by load, as kept now.
func (c *Coverage) Pending() map[string]Proposal {
	c.mu.RLock()
	defer c.mu.RUnlock()
	out := map[string]Proposal{}
	for n, r := range c.sec.Loads {
		if r.Proposal != nil {
			out[n] = *r.Proposal
		}
	}
	return out
}

// EndProposal ends the named load's pending proposal id as adopted, recording
// the outcome, and gives the whole section as it now stands, for the state
// record. It is for an adoption begun with [Coverage.BeginAdopt].
func (c *Coverage) EndProposal(name, id string, at time.Time) (Section, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	r, ok := c.sec.Loads[name]
	if !ok || r.Proposal == nil || r.Proposal.ID != id {
		return Section{}, false
	}
	r.Adopted = &Adopted{Proposal: id, At: at, Changes: slices.Clone(r.Proposal.Changes)}
	r.Proposal = nil
	c.sec.Loads[name] = r
	out := Section{Loads: make(map[string]Record, len(c.sec.Loads))}
	for k, v := range c.sec.Loads {
		out.Loads[k] = v
	}
	return out, true
}
