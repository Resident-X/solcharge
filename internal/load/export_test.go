package load

import (
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// ProtectionOf is the gate's one protection record of the named load, for
// tests that compare it with the decision core's.
func ProtectionOf(p Paths, name string) protect.State {
	f := p.Control.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gate[f.byKey[name]].rec.Protect
}

// ClockOf is the one clock the load interface judges by, for tests that set
// the time a pass is judged at.
func ClockOf(p Paths) clock.Clock { return p.Control.clock }

// SourceOf is the one site source the load interface reads, for tests that
// set the site's measurements a snapshot reads.
func SourceOf(p Paths) SiteSource { return p.Control.site }

// BindAnother binds d to the load interface of p as the driver of a load
// named name that its configuration does not describe, for tests of a command
// passed for one load reaching another load's driver: the configuration
// admits one load.
func BindAnother(p Paths, name string, d Driver) bool {
	return d.Bound().bind(p.Control.Interface, name)
}

// ShapeAs makes the load interface of p judge each load by the configuration
// shape gives, for tests of a kind the installation configuration cannot yet
// describe.
func ShapeAs(p Paths, shape func(core.Config) core.Config) { p.Control.Interface.shaped = shape }

// CountedWOf is the draw the gate last counted the named load at against the
// site's hard limit, for tests that compare it with the decision core's count.
func CountedWOf(p Paths, name string) float64 {
	f := p.Control.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gate[f.byKey[name]].countedW
}
