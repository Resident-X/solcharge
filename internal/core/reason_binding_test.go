package core_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/allocate"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// atCeiling runs a load whose own control wants its maximum (7400 W in 100 W
// steps) under a plain allocator ceiling of ceilW, and returns it.
func atCeiling(t *testing.T, ceilW float64) *coretest.Loop {
	t.Helper()
	l := coretest.NewLoop(t, coretest.Cfg)
	l.SurplusW = 20000
	l.In.Alloc = grant(ceilW, allocate.WaitNone, "", true)
	l.Run(15 * time.Minute)
	return l
}

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT: at the decision boundary, a
// load whose command is exactly its maximum, with the allocator's plain
// ceiling at that same level, names its maximum and reads the full draw
// (boundary); a ceiling one step under it holds the command there and the
// allocator's ceiling is named, not the maximum (near-miss), as is one a step
// under with the load's own control not at its maximum; the command is the
// same either way.
func TestLoadAtItsMaximumUnderAPlainCeilingNamesItsMaximum(t *testing.T) {
	at := atCeiling(t, 7400)
	if at.D.Command.W() != 7400 || at.D.Binding != core.BindingMaximum || at.D.Reason != core.BindingWords(core.BindingMaximum) {
		t.Errorf("at its maximum under a ceiling at it: %+v, want 7400 W naming the maximum", at.D)
	}
	under := atCeiling(t, 7300)
	if under.D.Command.W() != 7300 || under.D.Binding != core.BindingLatest || under.D.Reason != core.BindingWords(core.BindingLatest) {
		t.Errorf("one step under its maximum: %+v, want 7300 W naming the allocator's ceiling", under.D)
	}
	// Without an allocator the load names its maximum too: the same command.
	free := coretest.NewLoop(t, coretest.Cfg)
	free.SurplusW = 20000
	free.Run(15 * time.Minute)
	if free.D.Command != at.D.Command || free.D.Binding != core.BindingMaximum {
		t.Errorf("with no allocator: %+v, want the command %v naming the maximum", free.D, at.D.Command)
	}
}

// holdLoop runs a load that was stopped at the stop tick under a declared
// minimum off time of twenty minutes, with surplus to start it, to the tick
// before the hold ends, the allocator marking it with wait at ceiling zero. It
// returns the load and when it stopped.
func holdLoop(t *testing.T, wait allocate.Wait) (*coretest.Loop, time.Time) {
	t.Helper()
	l := coretest.Steady(t, coretest.Cfg)
	l.Cfg.Load.Protections = protect.Declared{MinOff: 20 * time.Minute}
	l.In.Alloc = grant(0, allocate.WaitNone, "", true)
	l.Tick()
	if l.D.Command.W() != 0 {
		t.Fatalf("setup: asked to give way: %+v, want it stopped", l.D)
	}
	stopped := l.Now
	l.SurplusW = 6000
	l.In.Alloc = grant(0, wait, "", false)
	return l, stopped
}

// JRN-REVIEW-ENERGY-001.C1, DEF-BINDING-CONSTRAINT, OBL-SAFETY-001.C15: at the
// decision boundary, an off load the allocator marks as held by a protection
// names the protection and when it ends at every decision of the hold (the last
// one before it ends included), the command being what it is without the mark;
// at the end of the hold it names neither; and stale data keeps the binding
// with the protection said beside it.
func TestOffLoadMarkedHeldByAProtectionNamesItAndWhenItEnds(t *testing.T) {
	marked, stopped := holdLoop(t, allocate.WaitProtection)
	plain, _ := holdLoop(t, allocate.WaitNone)
	end := stopped.Add(20 * time.Minute)
	for marked.Now.Add(5 * time.Second).Before(end) {
		m, p := marked.Tick(), plain.Tick()
		if m.Command != p.Command {
			t.Fatalf("at %s the mark changes the command: %v against %v", marked.Now.Sub(stopped), m.Command, p.Command)
		}
		if m.Binding != core.BindingProtection || m.Hold == nil || !m.Hold.Ends.Equal(end) || !strings.Contains(m.Reason, "minimum off time") ||
			!strings.Contains(m.Reason, "This lasts until") {
			t.Fatalf("at %s the marked load reads %+v, want the protection and its end %s", marked.Now.Sub(stopped), m, end)
		}
		if p.Binding == core.BindingProtection {
			t.Fatalf("at %s the load not marked names the protection: %+v", marked.Now.Sub(stopped), p)
		}
	}
	if !marked.Now.Equal(end.Add(-5 * time.Second)) {
		t.Fatalf("the last decision of the hold is at %s, want %s", marked.Now, end.Add(-5*time.Second))
	}
	if d := marked.Tick(); d.Binding == core.BindingProtection || d.Hold != nil {
		t.Errorf("at the end of the hold the marked load reads %+v, want no protection", d)
	}
	// Stale data keeps precedence, with the protection said beside it.
	stale, _ := holdLoop(t, allocate.WaitProtection)
	stale.GridOff = true
	stale.Run(3 * time.Minute)
	if d := stale.D; d.Binding != core.BindingStale || d.Hold == nil || !strings.Contains(d.Reason, "also holds") {
		t.Errorf("with the grid reading stale the marked load reads %+v, want stale data with the protection beside it", d)
	}
}
