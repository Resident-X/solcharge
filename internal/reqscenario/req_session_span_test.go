package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// spanRig is a rig whose load meters its energy and draws steadily, asked for a
// one-off target far beyond reach, so the session has a target to keep and
// energy that grows.
func spanRig(t *testing.T) *rs.Rig {
	t.Helper()
	r := rs.New(t, rs.Setup{Load: rs.LoadModel{EnergyMeter: true}})
	r.Cap(dlCapW)
	r.Run(time.Minute)
	if err := r.RequestTarget(100000, r.Epoch().Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	r.Run(time.Minute)
	if p := r.Progress(); !p.HasTarget || p.Demand == "" {
		t.Fatalf("progress %+v, want the one-off target served", p)
	}
	return r
}

// awayFor makes the load unavailable and returns it to availability once the
// decisions that saw it unavailable span the given time, counted from the first
// of them: the absence the program counts. The rig is run on a decision step
// past the return, so the first decision that sees it available has been taken.
func awayFor(t *testing.T, r *rs.Rig, span time.Duration) {
	t.Helper()
	before := len(r.Decisions())
	r.Plug(false)
	r.Run(decisionEvery)
	ds := r.Decisions()
	if len(ds) <= before {
		t.Fatal("no decision saw the load unavailable")
	}
	first := ds[before].At
	for r.Epoch().Add(r.Elapsed()).Before(first.Add(span)) {
		r.Run(decisionEvery)
	}
	r.Plug(true)
	r.Run(2 * decisionEvery)
}

// JRN-SESSION-TARGET-001.C2: a session spans the load's availability, not the
// device's transactions. A target set for a session survives an absence shorter
// than the configured absence time and is gone once the absence reaches it,
// absence being timed from the first decision that sees the load unavailable.
//   - Positive: a load away for a few decisions keeps its target and its session,
//     the target still served and the session's energy carried on.
//   - Near-miss: a load away until the decisions that saw it unavailable span one
//     decision step less than the absence time keeps both.
//   - Boundary: the decisions spanning exactly the absence time end the session
//     and with it the target, a new session beginning on return; one decision
//     step more does the same.
func TestATargetSurvivesAnAbsenceShorterThanTheConfiguredAbsenceAndIsGoneAtIt(t *testing.T) {
	absence := rs.New(t, rs.Setup{}).Params().SessionAbsence
	if absence < 3*decisionEvery {
		t.Fatalf("the absence time %v leaves no decision step inside it", absence)
	}
	for _, c := range []struct {
		name string
		span time.Duration
		kept bool
	}{
		{"positive: away for a few decisions", 2 * decisionEvery, true},
		{"near-miss: away one decision step short of the absence time", absence - decisionEvery, true},
		{"boundary: away exactly the absence time", absence, false},
		{"boundary: away one decision step more than the absence time", absence + decisionEvery, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := spanRig(t)
			startedAt := r.Accounts().Open.Start
			awayFor(t, r, c.span)
			p := r.Progress()
			open := r.Accounts().Open
			if open == nil {
				t.Fatalf("no session is open after the load returned")
			}
			if c.kept {
				if !p.HasTarget || p.Demand == "" || !open.Start.Equal(startedAt) || len(r.Accounts().Ended) != 0 {
					t.Errorf("after an absence of %v: progress %+v, session begun %v (was %v), %d ended, want the target and the session kept", c.span, p, open.Start, startedAt, len(r.Accounts().Ended))
				}
				return
			}
			if p.HasTarget || open.Start.Equal(startedAt) || len(r.Accounts().Ended) != 1 {
				t.Errorf("after an absence of %v: progress %+v, session begun %v (was %v), %d ended, want the target gone and a new session", c.span, p, open.Start, startedAt, len(r.Accounts().Ended))
			}
		})
	}
}

// JRN-SESSION-TARGET-001.C2: a new device transaction while the load stays
// available carries the target and the session's energy over; the same target
// does not carry to a new session after the configured absence. A new
// transaction is invisible above the driver except as the device's energy
// register restarting while the load stays available.
//   - Positive: the register restarting while the load is available leaves the
//     target served, the session open since it began, and its energy and the
//     progress toward the target carried on and growing.
//   - Near-miss: the register restarting leaves no ended session and no record.
//   - Boundary: after the load was away for the configured absence and the
//     register restarted too, the new session has no target.
func TestANewDeviceTransactionWhileAvailableCarriesTheTargetAndEnergyOver(t *testing.T) {
	r := spanRig(t)
	r.Run(3 * time.Minute)
	started, before, progress := r.Accounts().Open.Start, r.Accounts().Open.Energy.Sum(), r.Progress()
	if before <= 0 || progress.DeliveredWh <= 0 {
		t.Fatalf("session energy %v Wh and progress %+v before the transaction, want energy delivered", before, progress)
	}
	r.RestartRegister()
	r.Run(3 * time.Minute)
	open, after := r.Accounts().Open, r.Progress()
	if open == nil || !open.Start.Equal(started) {
		t.Fatalf("session %+v after the transaction, want the one begun at %v still open", open, started)
	}
	if open.Energy.Sum() <= before {
		t.Errorf("session energy %v Wh after the transaction, want it carried over and grown beyond the %v Wh before", open.Energy.Sum(), before)
	}
	if !after.HasTarget || after.Demand != progress.Demand || after.DeliveredWh <= progress.DeliveredWh {
		t.Errorf("progress %+v after the transaction, want the target %q still served with its progress carried on beyond %v Wh", after, progress.Demand, progress.DeliveredWh)
	}
	if len(r.Accounts().Ended) != 0 || len(r.Outcomes()) != 0 {
		t.Errorf("%d sessions ended and outcomes %+v after the transaction, want none", len(r.Accounts().Ended), r.Outcomes())
	}
	t.Run("boundary: the same target does not carry to a new session after the configured absence", func(t *testing.T) {
		r := spanRig(t)
		awayFor(t, r, r.Params().SessionAbsence)
		r.RestartRegister()
		r.Run(decisionEvery)
		if p := r.Progress(); p.HasTarget {
			t.Errorf("progress %+v in the session after the absence, want the target gone", p)
		}
	})
}
