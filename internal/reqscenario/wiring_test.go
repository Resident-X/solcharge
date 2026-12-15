// harness-internal test
package reqscenario

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// recorder is a test that records the failures the safety check reports
// instead of failing.
type recorder struct {
	testing.TB
	errs []string
}

func (r *recorder) Errorf(string, ...any) { r.errs = append(r.errs, "error") }
func (r *recorder) Fatalf(string, ...any) { r.errs = append(r.errs, "fatal") }
func (r *recorder) Helper()               {}

// DEC-REQUIREMENT-SCENARIO-HARNESS: the safety check wired into the rig is
// gated and fails the test on a command that is not the passed command of a
// decision just taken, and on a decision whose passed command is never
// judged: a regression that unwired it would leave these silent.
func TestTheSafetyCheckFailsABadCommand(t *testing.T) {
	rec := &recorder{TB: t}
	r := newRig(t, rec, Setup{})
	r.SetSurplus(3000)
	r.Run(2 * time.Minute)
	if len(rec.errs) != 0 {
		t.Fatalf("a well-behaved run was failed by the check: %v", rec.errs)
	}
	cfg := r.inst.CoreConfig(0, site.Reading{}, start)
	now := r.clk.Now()
	r.st.Passed(cfg, core.Inputs{}, now, core.Command{W: 1e6}, false) // no decision awaits it
	if len(rec.errs) == 0 {
		t.Errorf("a command passed with no decision awaiting it was not failed")
	}
	rec.errs = nil
	r.st.Decide(cfg, core.Inputs{}, core.State{}, now)
	r.st.Decide(cfg, core.Inputs{}, core.State{}, now.Add(time.Second)) // the first decision's command never judged
	if len(rec.errs) == 0 {
		t.Errorf("a decision whose passed command was never judged was not failed: the check is not gated")
	}
}
