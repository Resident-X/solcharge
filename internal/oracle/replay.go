package oracle

import "time"

// Replay is the predecessor's energy accounting fed readings one decision at
// a time, for the whole-day comparison in the daemon's package
// (DEC-ACCOUNTING-REPLAY-ADMITTED-BY-ORACLE-GUARD). It gives back the
// predecessor's totals only, never its commands, and reaches its decision
// step in one function, replayAccounting, which the oracle-import guard
// pins.
type Replay struct {
	p  Params
	st State
	// last is the predecessor's cumulative accounting after the latest
	// reading.
	last EnergyCounters
}

// ReplayReading is what the daemon decided on at one decision: whether the
// load was observed, its measured draw and when it was received, and the
// site's grid power and when it was received.
type ReplayReading struct {
	At        time.Time
	Observed  bool
	DrawW     float64
	DrawAt    time.Time
	GridW     float64
	GridAt    time.Time
	GridFresh time.Duration // how old a grid reading may be and count
	DrawFresh time.Duration // how old a draw reading may be and count
}

// NewReplay is a replay of the predecessor in its solar mode on its daemon
// defaults, its accounting only. The totals depend only on the freshness
// bounds Feed sets (StaleAfter, MeterInterval) and on solar mode with no grid
// budget; the other parameters shape its commands, not the accounted energy
// (REQ-UNOBSERVED-ENERGY-001.C2).
func NewReplay(loc *time.Location) *Replay {
	return &Replay{p: Params{
		Location: loc, HardMaxCurrent: 32, StepA: 0.5, PauseMethod: PauseZeroLimit,
		StaleAfter: time.Minute, MeterInterval: 10 * time.Second, ExportMarginW: 100,
		SmoothWindow: 30 * time.Second, AdjustInterval: 8 * time.Second, RampUpA: 2,
		StartDelay: 120 * time.Second, StopDelay: 600 * time.Second, StopImportWh: 20,
		MinOn: 300 * time.Second, MinOff: 300 * time.Second, StaleGrace: 120 * time.Second,
		ProvenWindow: 120 * time.Second, EvidenceSPerA: 2, EvidenceMin: 10 * time.Second,
		MinChangeInterval: 8 * time.Second,
	}}
}

// Break forgets when the predecessor last accounted, as a restart does: the
// next reading integrates nothing, so energy across the break is not
// compared (energy-from-device-meter).
func (r *Replay) Break() { r.st.Ledger.LastAt = time.Time{} }

// Feed gives the predecessor one decision's readings.
func (r *Replay) Feed(rd ReplayReading) {
	p := r.p
	if rd.GridFresh > 0 {
		p.StaleAfter = rd.GridFresh
	}
	if rd.DrawFresh > 0 {
		p.MeterInterval = rd.DrawFresh / 3
	}
	in := Inputs{
		Charger: ChargerState{Connected: rd.Observed, LastSeen: rd.At, Status: StatusCharging, TxActive: rd.Observed,
			PowerW: rd.DrawW, MeterAt: rd.DrawAt, MeterInterval: p.MeterInterval, VoltageV: DefaultVoltage},
		Solar: SolarInput{GridW: rd.GridW, GridAt: rd.GridAt},
	}
	s := Settings{Mode: ModeSolar, MinCurrent: MinSafeCurrent, MaxCurrent: 32, FastCurrent: 32}
	_, r.st = replayAccounting(p, s, in, r.st, rd.At)
	r.last = r.st.Ledger.Total
}

// Totals are the predecessor's cumulative figures in watt-hours: all the
// energy its load drew, the part drawn from solar and the load-caused
// import, its lag, floor and intended classes together.
func (r *Replay) Totals() (energyWh, solarWh, importWh float64) {
	l := r.last
	imp := l.LagWh + l.FloorWh + l.IntendedWh
	return l.SolarWh + imp, l.SolarWh, imp
}

// replayAccounting is the one place the replay reaches the predecessor's
// decision step.
func replayAccounting(p Params, s Settings, in Inputs, st State, now time.Time) (Result, State) {
	return Step(p, s, in, st, now)
}
