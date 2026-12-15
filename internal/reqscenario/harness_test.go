package reqscenario_test

import (
	"reflect"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// DEC-REQUIREMENT-SCENARIO-HARNESS: every threshold is read from the
// configuration built through the real path, so a tuning value placed in the
// synthetic installation is the one the rig reports.
func TestThresholdsAreReadFromTheConfiguration(t *testing.T) {
	r := rs.New(t, rs.Setup{Tuning: map[string]string{"start_time": "3m", "max_gap": "20s"}})
	p := r.Params()
	if p.StartTime != 3*time.Minute || p.GapBound != 20*time.Second {
		t.Errorf("start time %v, gap bound %v: not the tuning placed in the installation", p.StartTime, p.GapBound)
	}
	if p.FloorW <= 0 || p.MaxW <= p.FloorW || p.SiteFreshness <= 0 {
		t.Errorf("params %+v do not describe a configured load", p)
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a scenario's commands out are
// what the load receives after the gate, so a load that refuses them still
// has received them, and a load that is unavailable is sent none above off.
func TestCommandsOutAreWhatTheLoadReceives(t *testing.T) {
	r := rs.New(t, rs.Setup{Unplugged: true})
	r.SetSurplus(3000)
	r.Run(300 * time.Second)
	if r.LevelW() != 0 || len(r.Changes()) != 0 {
		t.Errorf("an unavailable load was commanded %v W", r.LevelW())
	}
	r.Plug(true)
	r.Run(30 * time.Second)
	if r.LevelW() <= 0 || r.DrawW() != r.LevelW() {
		t.Errorf("level %v W, draw %v W: the load did not follow the command it received", r.LevelW(), r.DrawW())
	}
	if r.Binding() == "" || len(r.Decisions()) == 0 {
		t.Errorf("no binding reported for the decisions taken")
	}
	held := r.DrawW()
	r.Refuse(true)
	r.SetSurplus(5000)
	r.Run(300 * time.Second)
	if r.DrawW() != held {
		t.Errorf("a load that refuses commands drew %v W, want it held at %v W", r.DrawW(), held)
	}
}

// DEC-REQUIREMENT-SCENARIO-HARNESS: the closed-loop load follows with a lag, caps, ignores, refuses and stops
// by itself on request.
func TestClosedLoopLoadBehaviours(t *testing.T) {
	lag := 20 * time.Second
	r := rs.New(t, rs.Setup{Load: rs.LoadModel{FollowLag: lag}})
	r.SetSurplus(3000)
	r.Run(r.Params().StartTime + every)
	start := r.LevelW()
	if start == 0 || r.DrawW() != 0 {
		t.Fatalf("level %v W, draw %v W: want a command not yet followed", start, r.DrawW())
	}
	r.Run(lag)
	if r.DrawW() != start {
		t.Errorf("after its lag the load draws %v W, want %v W", r.DrawW(), start)
	}
	r.Cap(1000)
	if r.DrawW() != 1000 {
		t.Errorf("capped load draws %v W", r.DrawW())
	}
	r.Cap(0)
	r.Ignore(1500)
	if r.DrawW() != 1500 {
		t.Errorf("a load ignoring its command draws %v W", r.DrawW())
	}
	r.Ignore(0)
	r.StopByItself()
	if r.DrawW() != 0 {
		t.Errorf("a load that stopped by itself draws %v W", r.DrawW())
	}
}

// DEC-REQUIREMENT-SCENARIO-HARNESS: a restart passes through the same gate and
// safety check, its state lost or persisted as the installation declares:
// the record written before it exists only where a state directory is
// declared, and the system comes back on no new evidence either way.
func TestRestartPassesThroughTheSameGate(t *testing.T) {
	saved := map[bool]bool{}
	for _, persist := range []bool{false, true} {
		r := rs.New(t, rs.Setup{Persist: persist})
		r.SetSurplus(3000)
		r.Run(300 * time.Second)
		level := r.LevelW()
		if level == 0 {
			t.Fatalf("persist=%v: the load never started", persist)
		}
		saved[persist] = r.StateSaved()
		energy := r.EnergyWh()
		if energy == 0 {
			t.Fatalf("persist=%v: no energy accounted before the restart", persist)
		}
		before := len(r.Delivered())
		r.Restart()
		r.Run(60 * time.Second)
		if len(r.Delivered()) <= before {
			t.Errorf("persist=%v: nothing delivered after the restart", persist)
		}
		if r.LevelW() > level {
			t.Errorf("persist=%v: restarted to %v W, above the %v W it was at, on no new evidence", persist, r.LevelW(), level)
		}
		// What survives is what the installation declares: the totals carry on
		// where a state directory is declared and count again from zero where
		// it is not.
		kept := r.EnergyWh()
		if persist && kept < energy || !persist && kept >= energy {
			t.Errorf("persist=%v: %v Wh accounted after the restart, %v Wh before: a persisted state must differ from a lost one", persist, kept, energy)
		}
	}
	if saved[false] || !saved[true] {
		t.Errorf("a state record written: %v without a state directory, %v with one; want none and one", saved[false], saved[true])
	}
}

// DEC-REQUIREMENT-SCENARIO-HARNESS: the generator gives the same sequence for
// the same seed, and every step of a run on each seeded sequence passes the
// independent safety check, which fails the test on a command it refuses.
func TestSeededSequencesPassTheSafetyCheck(t *testing.T) {
	p := rs.New(t, rs.Setup{}).Params()
	if !reflect.DeepEqual(rs.Sequence(7, 10, p.MaxW), rs.Sequence(7, 10, p.MaxW)) || reflect.DeepEqual(rs.Sequence(7, 10, p.MaxW), rs.Sequence(8, 10, p.MaxW)) {
		t.Errorf("the generator is not a function of its seed")
	}
	for seed := int64(1); seed <= 6; seed++ {
		r := rs.New(t, rs.Setup{})
		r.Play(rs.Sequence(seed, 12, p.MaxW))
		if len(r.Decisions()) == 0 {
			t.Fatalf("seed %d: no decision taken", seed)
		}
	}
}
