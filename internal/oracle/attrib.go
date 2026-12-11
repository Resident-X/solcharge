package oracle

// Hold is the binding constraint of a decision: why the limit is where it is
// (or why the car is paused). The ledger attributes each tick's energy to
// the hold of the decision in force while it was measured (DESIGN §5.5), so
// missed solar and import can be split by cause on recorded days.
type Hold string

const (
	HoldNone Hold = ""
	// Charging in a solar mode, limit above the floor.
	HoldMax        Hold = "max"         // at the effective maximum
	HoldCarLimited Hold = "car_limited" // the car takes less than offered (car-limited parking, calibrated car max)
	HoldGap        Hold = "gap"         // steady state: the latest sample supports no more (export margin, step quantisation)
	HoldHyst       Hold = "hysteresis"  // the latest sample supports more; the 30 s mean with up hysteresis does not
	HoldEvidence   Hold = "evidence"    // the surplus has not lasted long enough for the step (evidence rule)
	HoldConfirm    Hold = "confirm"     // waiting for a charger reading showing the car followed / min change interval
	HoldCycle      Hold = "cycle_load"  // cycling-load rule holds pre-step − S
	HoldProfileCap Hold = "profile_cap" // SetChargingProfile soft cap
	HoldCeiling    Hold = "ceiling"     // import ceiling
	HoldCut        Hold = "cut"         // the limit was just reduced on real import
	HoldStart      Hold = "start"       // just (re)started
	// At the floor (solar modes).
	HoldFloorDip  Hold = "floor_dip"    // at the floor on the latest sample; the 30 s mean still sustains it
	HoldStopDelay Hold = "stop_delay"   // holding the floor inside stop_delay
	HoldMinOn     Hold = "min_on"       // stop_delay over, min_on dwell not yet
	HoldRelay     Hold = "relay_budget" // pause budget spent: holding the floor
	HoldMinSolar  Hold = "min_solar"    // min_solar below the floor
	HoldStale     Hold = "stale"        // no fresh grid data
	// Paused (solar).
	HoldBelowFloor Hold = "below_floor" // surplus does not sustain the floor
	HoldStartDelay Hold = "start_delay" // surplus sustains it, start_delay not over
	HoldMinOff     Hold = "min_off"     // min_off dwell after a pause
	// Other modes and states.
	HoldFast  Hold = "fast" // fast, boost, fast schedule rule
	HoldOff   Hold = "off"
	HoldOther Hold = "other" // unplugged, offline, fault, target, calibration
)

// TickEnergy is one tick's contribution to the import ledger (Wh), with the
// hold of the decision that was in force while it was measured.
type TickEnergy struct {
	Hold                                          Hold
	SolarWh, MissedWh, LagWh, FloorWh, IntendedWh float64
	// LagEvent is set on the tick a counted lag event closed.
	LagEvent *LagEvent
}
