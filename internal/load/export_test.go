package load

import "github.com/Resident-X/solcharge/internal/core/protect"

// ProtectionOf is the gate's one protection record of the named load, for
// tests that compare it with the decision core's.
func ProtectionOf(p Paths, name string) protect.State {
	f := p.Control.Interface
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.gate[f.byKey[name]].rec.Protect
}
