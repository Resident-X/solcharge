package oracle

import (
	"math"
	"time"
)

// A session is one plug-in: it starts with the first transaction after the
// car is plugged in and ends when the charger reports the car gone. It spans
// transactions, because Stop (mode off, target reached), remote_stop pauses
// and wake attempts end the OCPP transaction while the car stays plugged in;
// targets and boost energy must not restart from zero when that happens.

// solarShareW is the part of the EV draw covered by solar (DESIGN §5.5):
// min(ev, max(0, ev - max(0, grid))). Unknown grid counts as all-grid.
func solarShareW(evW, gridW float64, gridFresh bool) float64 {
	if !gridFresh || evW <= 0 {
		return 0
	}
	return math.Min(evW, math.Max(0, evW-math.Max(0, gridW)))
}

// definitelyUnplugged: only a positive report counts towards ending a session
// (Unknown right after a reconnect does not).
func definitelyUnplugged(c ChargerState) bool {
	return c.Connected && !c.TxActive && (c.Status == StatusAvailable || c.Status == StatusUnavailable)
}

// updateSession advances the session accumulator. It returns the finished
// record once the car has been reported gone for UnplugConfirm (gone).
func updateSession(p Params, acc SessionAcc, c ChargerState, evW, gridW float64, gridFresh, gone bool, now time.Time) (SessionAcc, *SessionRecord) {
	if !c.Connected {
		// Unknown: keep the session open, but do not integrate across the gap.
		acc.LastAt = time.Time{}
		return acc, nil
	}
	if acc.Active && gone {
		acc.foldTx()
		rec := sessionRecord(p, acc, now)
		return SessionAcc{}, &rec
	}
	if !acc.Active && !c.TxActive {
		return acc, nil
	}
	if !acc.Active {
		start := c.TxStart
		if start.IsZero() {
			start = now
		}
		acc = SessionAcc{Active: true, Start: start}
	}
	// Transaction boundaries inside the session.
	if acc.TxID != 0 && (!c.TxActive || c.TxID != acc.TxID) {
		acc.foldTx()
	}
	if c.TxActive && acc.TxID == 0 {
		acc.TxID, acc.TxStartTotalWh, acc.TxRegStartWh = c.TxID, acc.TotalWh, c.TxStartWh
	}
	if !acc.LastAt.IsZero() {
		if dt := now.Sub(acc.LastAt); dt > 0 && dt <= maxIntegrateDt {
			h := dt.Hours()
			acc.TotalWh += evW * h
			acc.SolarWh += solarShareW(evW, gridW, gridFresh) * h
		}
	}
	acc.LastAt = now
	// Prefer the charger's register for the running transaction.
	if c.TxActive && c.TxID == acc.TxID && c.MeterWh > 0 && c.MeterWh >= acc.TxRegStartWh {
		acc.RegisterWh = c.MeterWh - acc.TxRegStartWh
	}
	return acc, nil
}

// txWh is the running transaction's energy: register, else integrated.
func (acc SessionAcc) txWh() float64 {
	if acc.TxID == 0 {
		return 0
	}
	if acc.RegisterWh > 0 {
		return acc.RegisterWh
	}
	return math.Max(0, acc.TotalWh-acc.TxStartTotalWh)
}

// foldTx closes the running transaction into DoneWh.
func (acc *SessionAcc) foldTx() {
	acc.DoneWh += acc.txWh()
	acc.TxID, acc.RegisterWh, acc.TxStartTotalWh, acc.TxRegStartWh = 0, 0, 0, 0
}

// kwh is the energy delivered in this plug-in session.
func (acc SessionAcc) kwh() float64 { return (acc.DoneWh + acc.txWh()) / 1000 }

func sessionStatus(p Params, acc SessionAcc) SessionStatus {
	if !acc.Active {
		return SessionStatus{}
	}
	kwh := acc.kwh()
	solar := math.Min(acc.SolarWh/1000, kwh)
	grid := math.Max(0, kwh-solar)
	return SessionStatus{
		Active:   true,
		Start:    acc.Start,
		KWh:      kwh,
		SolarKWh: solar,
		GridKWh:  grid,
		// Grid energy at the import tariff plus the feed-in forgone on solar.
		Cost: grid*p.TariffImport + solar*p.TariffFeedIn,
	}
}

func sessionRecord(p Params, acc SessionAcc, now time.Time) SessionRecord {
	s := sessionStatus(p, acc)
	return SessionRecord{
		Start:     acc.Start,
		End:       now,
		DurationS: int64(now.Sub(acc.Start) / time.Second),
		KWh:       s.KWh,
		SolarKWh:  s.SolarKWh,
		GridKWh:   s.GridKWh,
		Cost:      s.Cost,
	}
}
