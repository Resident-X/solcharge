package commission

import (
	"fmt"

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
	r, ok := c.sec.Loads[name]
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
