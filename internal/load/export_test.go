package load

import (
	"github.com/Resident-X/solcharge/internal/clock"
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
