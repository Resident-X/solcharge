package oracle

import (
	"math"
	"testing"
	"time"
)

func TestSolarShare(t *testing.T) {
	cases := []struct {
		ev, grid float64
		fresh    bool
		want     float64
	}{
		{2300, -500, true, 2300}, // exporting: all solar
		{2300, 300, true, 2000},  // importing 300 W: rest solar
		{2300, 3000, true, 0},    // importing more than the car
		{2300, -500, false, 0},   // unknown grid counts as grid
		{0, -500, true, 0},
	}
	for _, c := range cases {
		if got := parityShare(t, c.ev, c.grid, c.fresh); got != c.want {
			t.Errorf("ev %v grid %v fresh %v: %v want %v", c.ev, c.grid, c.fresh, got, c.want)
		}
	}
}

func TestSessionAccounting(t *testing.T) {
	p := testParams()
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, sydney)
	c := ChargerState{Connected: true, Status: StatusCharging, TxActive: true, TxID: 7, TxStart: t0, TxStartWh: 1000, MeterWh: 1000}
	var acc SessionAcc
	acc, fin := parityUpdateSession(t, "session", p, acc, c, 2300, 300, true, false, t0)
	if fin != nil || !acc.Active || acc.TxID != 7 || !acc.Start.Equal(t0) {
		t.Fatalf("start: %+v", acc)
	}
	// One hour at 2.3 kW with 300 W import, ticks every 5 s.
	now := t0
	for range 720 {
		now = now.Add(5 * time.Second)
		c.MeterWh += 2300.0 / 720
		acc, _ = parityUpdateSession(t, "session", p, acc, c, 2300, 300, true, false, now)
	}
	st := sessionStatus(p, acc)
	if math.Abs(st.KWh-2.3) > 1e-6 || math.Abs(st.SolarKWh-2.0) > 1e-6 || math.Abs(st.GridKWh-0.3) > 1e-6 {
		t.Fatalf("status %+v", st)
	}
	wantCost := 0.3*p.TariffImport + 2.0*p.TariffFeedIn
	if math.Abs(st.Cost-wantCost) > 1e-9 {
		t.Fatalf("cost %v want %v", st.Cost, wantCost)
	}
	// A gap (offline / restart) is not integrated.
	acc2, _ := parityUpdateSession(t, "session", p, acc, c, 2300, 300, true, false, now.Add(10*time.Minute))
	if acc2.SolarWh != acc.SolarWh {
		t.Fatal("integrated across a gap")
	}
	// The transaction ends (Stop) but the car stays plugged in: the session
	// continues and keeps its energy.
	c.TxActive, c.Status = false, StatusFinishing
	acc, fin = parityUpdateSession(t, "session", p, acc2, c, 0, 0, true, false, now.Add(11*time.Minute))
	if fin != nil || !acc.Active || math.Abs(sessionStatus(p, acc).KWh-2.3) > 1e-6 {
		t.Fatalf("tx end while plugged: fin=%v %+v", fin, acc)
	}
	// A new transaction in the same plug-in adds to it.
	c = ChargerState{Connected: true, Status: StatusCharging, TxActive: true, TxID: 8, TxStartWh: 5000, MeterWh: 5000}
	acc, _ = parityUpdateSession(t, "session", p, acc, c, 2300, 0, true, false, now.Add(12*time.Minute))
	c.MeterWh = 6000
	acc, _ = parityUpdateSession(t, "session", p, acc, c, 2300, 0, true, false, now.Add(12*time.Minute+5*time.Second))
	if got := sessionStatus(p, acc).KWh; math.Abs(got-3.3) > 1e-6 {
		t.Fatalf("second tx: %v kWh, want 3.3", got)
	}
	// Unknown status after a reconnect does not end it.
	acc, fin = parityUpdateSession(t, "session", p, acc, ChargerState{Connected: true, Status: StatusUnknown}, 0, 0, true, false, now.Add(13*time.Minute))
	if fin != nil || !acc.Active {
		t.Fatal("Unknown status ended the session")
	}
	// Offline keeps it open too.
	acc, fin = parityUpdateSession(t, "session", p, acc, ChargerState{}, 0, 0, true, false, now.Add(14*time.Minute))
	if fin != nil || !acc.Active {
		t.Fatal("offline ended the session")
	}
	// Unplug ends it with the whole plug-in's energy.
	end := now.Add(20 * time.Minute)
	acc, fin = parityUpdateSession(t, "session", p, acc, ChargerState{Connected: true, Status: StatusAvailable}, 0, 0, true, true, end)
	if fin == nil || acc.Active || math.Abs(fin.KWh-3.3) > 1e-6 || fin.DurationS != int64(end.Sub(t0)/time.Second) {
		t.Fatalf("record %+v", fin)
	}
}

func TestSessionSurvivesCentralSystemRestart(t *testing.T) {
	p := testParams()
	t0 := time.Date(2026, 12, 7, 12, 0, 0, 0, sydney)
	c := ChargerState{Connected: true, Status: StatusCharging, TxActive: true, TxID: 1, TxStartWh: 1000, MeterWh: 1000}
	acc, _ := parityUpdateSession(t, "session", p, SessionAcc{}, c, 0, 0, true, false, t0)
	c.MeterWh = 3000
	acc, _ = parityUpdateSession(t, "session", p, acc, c, 0, 0, true, false, t0.Add(time.Minute))
	// Restart: the new central system reports the first register it sees as
	// the transaction start.
	acc.LastAt = time.Time{}
	c.TxStartWh, c.MeterWh = 3000, 3100
	acc, _ = parityUpdateSession(t, "session", p, acc, c, 0, 0, true, false, t0.Add(2*time.Minute))
	if got := sessionStatus(p, acc).KWh; math.Abs(got-2.1) > 1e-9 {
		t.Fatalf("after restart: %v kWh, want 2.1", got)
	}
}

func TestRelayLogPrune(t *testing.T) {
	now := time.Date(2026, 12, 7, 0, 30, 0, 0, sydney)
	var l RelayLog
	l = l.record(now.Add(-50*time.Minute), sydney) // yesterday 23:40, within the hour
	l = l.record(now.Add(-2*time.Hour), sydney)    // out of order on purpose: pruned
	l = l.record(now, sydney)
	h, d := l.counts(now, sydney)
	if h != 2 || d != 1 || l.Total != 3 {
		t.Fatalf("hour %d day %d total %d", h, d, l.Total)
	}
}
