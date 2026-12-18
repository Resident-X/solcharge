package reqscenario_test

import (
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// sessionRig is a rig whose load meters its energy and draws a forced run at
// runW, so a session holds energy in a known mix.
func sessionRig(t *testing.T, tuning map[string]string) *rs.Rig {
	t.Helper()
	return rs.New(t, rs.Setup{Tuning: tuning, ImportValue: "0.40", ExportValue: "0.10",
		Load: rs.LoadModel{EnergyMeter: true}, ScheduledRuns: []rs.Window{forcedRunAllDay(runW)}})
}

// oneSession is a session of the load: it draws for the given time, then is
// away for longer than the configured absence, which ends the session.
func oneSession(r *rs.Rig, drawFor time.Duration) {
	r.Plug(true)
	r.Run(drawFor)
	r.Plug(false)
	r.Run(r.Params().SessionAbsence + 2*every)
}

// JRN-SESSION-TARGET-001.C3: when a session ends the system records its
// energy, the share from solar and its grid cost, and keeps a bounded history
// of sessions.
//   - Positive: an ended session holds the energy the load drew, a solar share
//     between none and all of it, and the cost of each class at its value.
//   - Near-miss: a session drawing all from the grid has a solar share of zero
//     and no solar cost.
//   - Boundary: with a history of L sessions, L ended sessions are all kept and
//     L plus one drops the oldest; with the length unset the configured default
//     applies, and one session more than it drops the oldest.
func TestEndedSessionRecordsEnergySolarShareAndGridCostAndHistoryIsBounded(t *testing.T) {
	t.Run("positive: an ended session records its energy, solar share and grid cost", func(t *testing.T) {
		r := sessionRig(t, nil)
		r.SetSurplus(1000)
		r.Run(5 * time.Minute)
		drawn := r.RegisterWh()
		oneSession(r, 0)
		a := r.Accounts()
		if len(a.Ended) != 1 {
			t.Fatalf("%d ended sessions, want one", len(a.Ended))
		}
		s := a.Ended[0]
		share := s.Energy.SolarWh / s.Energy.Sum()
		if !near(s.Energy.Sum(), drawn, 1) || !(share > 0 && share < 1) || !costNear(s.Cost, priced(s.Energy, 0.40, 0.10), 1e-9) || s.Cost.IntendedImport <= 0 || s.Cost.Solar <= 0 {
			t.Errorf("session %+v: want the %v Wh drawn, a solar share between none and all (%v) and its classes priced", s, drawn, share)
		}
	})
	t.Run("near-miss: a session drawing all from the grid takes no solar once its draw is seen", func(t *testing.T) {
		r := sessionRig(t, nil)
		r.SetSurplus(-2000) // the house imports before the load starts, so none of the load's draw is covered by solar
		r.Run(time.Minute)
		// Until the site meter has shown the load's own import, one reading
		// interval, its draw cannot be told from solar; after that none is.
		settled := r.Accounts().Open
		if settled == nil || settled.Energy.SolarWh > r.Params().MaxW*2*every.Hours() {
			t.Fatalf("setup: the session in progress %+v, want at most the first readings' energy as solar", settled)
		}
		r.Run(4 * time.Minute)
		oneSession(r, 0)
		a := r.Accounts()
		if len(a.Ended) != 1 || a.Ended[0].Energy.SolarWh != settled.Energy.SolarWh || a.Ended[0].Energy.Sum() <= 4*settled.Energy.Sum() {
			t.Errorf("sessions %+v, want one that took no solar after the first minute (%+v) and drew the rest from the grid", a.Ended, settled.Energy)
		}
		if a.Ended[0].Energy.SolarWh/a.Ended[0].Energy.Sum() > 0.01 {
			t.Errorf("solar share %v, want none to speak of for a session drawn from the grid", a.Ended[0].Energy.SolarWh/a.Ended[0].Energy.Sum())
		}
	})
	history := func(t *testing.T, tuning map[string]string, length int) {
		r := sessionRig(t, tuning)
		if got := r.Params().SessionHistoryLen; length > 0 && got != length {
			t.Fatalf("the configured history is %d, want %d", got, length)
		}
		l := r.Params().SessionHistoryLen
		var starts []time.Time
		for i := 1; i <= l+1; i++ {
			// Each session draws a minute longer than the one before, so the
			// sessions differ and the oldest is known.
			r.Plug(true)
			r.Run(time.Minute + 2*every)
			if o := r.Accounts().Open; o != nil {
				starts = append(starts, o.Start)
			}
			oneSession(r, time.Duration(i)*time.Second)
			ended := r.Accounts().Ended
			want := min(i, l)
			if len(ended) != want {
				t.Fatalf("after %d sessions %d are kept, want %d", i, len(ended), want)
			}
			if i >= l && ended[0].Start != starts[i-l] {
				t.Fatalf("after %d sessions the oldest kept began at %v, want the one at %v", i, ended[0].Start, starts[i-l])
			}
		}
		if len(starts) != l+1 {
			t.Fatalf("saw %d session starts, want %d", len(starts), l+1)
		}
		for _, s := range r.Accounts().Ended {
			if s.Start == starts[0] {
				t.Errorf("the oldest session, begun at %v, is still kept", starts[0])
			}
		}
	}
	t.Run("boundary: a configured history keeps that many sessions and drops the oldest after one more", func(t *testing.T) {
		history(t, map[string]string{"session_history_len": "3"}, 3)
	})
	t.Run("boundary: with the length unset the default applies", func(t *testing.T) {
		if l := sessionRig(t, nil).Params().SessionHistoryLen; l <= 0 {
			t.Fatalf("the default history length is %d, want a positive one", l)
		}
		history(t, nil, 0)
	})
}
