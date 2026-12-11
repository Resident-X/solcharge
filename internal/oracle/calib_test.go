package oracle

import (
	"testing"
	"time"
)

// Bring-up calibration input and calibrated parameters (DESIGN §12).

func TestCalibrateHoldsLimitCappedAtHardMax(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.pvW, s.houseW = 300, 400 // no surplus: solar alone would wait
	s.p.HardMaxCurrent = 20
	s.in.CalibrateA = 24
	r := s.run(10 * time.Second)
	if r.Phase != PhaseCalibrating || r.Action.Kind != ActCharge || r.Action.Amps != 20 {
		t.Fatalf("phase %s action %+v, want calibrating at the 20 A hard max", r.Phase, r.Action)
	}
	s.in.CalibrateA = 6.5
	if r = s.run(5 * time.Second); r.Action.Amps != 6.5 {
		t.Fatalf("sub-amp calibration limit %v", r.Action.Amps)
	}
	if r.PausesLastHour != 0 {
		t.Error("calibration counted a pause")
	}
}

func TestCalibrateOverruledBySafety(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(s *site)
		want Phase
	}{
		{"offline", func(s *site) { s.in.Charger.Connected = false }, PhaseChargerOffline},
		{"fault", func(s *site) { s.in.Charger.Status = StatusFaulted }, PhaseFault},
		{"unplugged", func(s *site) {
			s.in.Charger.TxActive, s.in.Charger.Status = false, StatusAvailable
		}, PhaseUnplugged},
		{"target", func(s *site) { s.s.SessionTargetKWh = 0.001; s.advance = true }, PhaseTargetReached},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := newSite(t, ModeFast)
			s.in.CalibrateA = 16
			if r := s.run(20 * time.Second); r.Phase != PhaseCalibrating {
				t.Fatalf("phase %s", r.Phase)
			}
			tc.set(s)
			r := s.run(40 * time.Second)
			if r.Phase != tc.want {
				t.Fatalf("phase %s, want %s", r.Phase, tc.want)
			}
			if r.Action.Kind == ActCharge && r.Action.Amps > s.p.HardMaxCurrent {
				t.Fatalf("action %+v", r.Action)
			}
		})
	}
}

func TestAfterCalibrationRestartsAtFloor(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.pvW, s.houseW = 8000, 400
	s.run(5 * time.Minute)
	s.in.CalibrateA = 24
	s.run(30 * time.Second)
	s.in.CalibrateA = 0
	if r := s.run(5 * time.Second); r.Phase == PhaseCalibrating || r.Action.Amps != 6 {
		t.Fatalf("after calibration: phase %s action %+v, want the 6 A floor", r.Phase, r.Action)
	}
}

func TestMeterScaleParam(t *testing.T) {
	p := testParams()
	c := ChargerState{Connected: true, Status: StatusCharging, PowerW: 1000, MeterAt: time.Unix(100, 0)}
	now := time.Unix(105, 0)
	for _, tc := range []struct{ scale, want float64 }{{0, 1000}, {1.05, 1050}, {0.95, 950}, {0.7, 1000}, {1.3, 1000}} {
		p.MeterScale = tc.scale
		if got := evPowerW(p, c, 0, 230, now); got < tc.want-1e-6 || got > tc.want+1e-6 {
			t.Errorf("scale %v: ev %v, want %v", tc.scale, got, tc.want)
		}
	}
}

func TestApplyAllowanceParam(t *testing.T) {
	p := testParams()
	if p.allowance() != ApplyAllowance {
		t.Fatal("zero must mean the 10 s default")
	}
	p.ApplyAllowance = 4 * time.Second
	if p.allowance() != 4*time.Second {
		t.Fatal("calibrated allowance ignored")
	}
}

// The calibrated car maximum stops the solar ramp at hint + headroom, and
// lifts once the car draws more than the hint.
func TestCarMaxHint(t *testing.T) {
	s := newSite(t, ModeSolar)
	s.pvW, s.houseW, s.carMaxA = 9000, 400, 13
	s.p.CarMaxHintA = 13
	r := s.run(10 * time.Minute)
	if r.Action.Amps > 15 {
		t.Fatalf("limit %v above hint 13 + 2 A headroom", r.Action.Amps)
	}
	s.carMaxA = 32 // a different car / setting: it draws what it is offered
	s.st.Session.CarMaxSeenA = 20
	r = s.run(5 * time.Minute)
	if r.Action.Amps <= 15 {
		t.Fatalf("limit %v: hint should lift once the car drew above it", r.Action.Amps)
	}
}
