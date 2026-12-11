// Package engine is the pure decision logic of solcharge (DESIGN §5): given
// settings, inputs, the previous engine state and the current time it decides
// what current to offer the charger and explains why. No I/O, no clock.
package oracle

import "time"

// Mode is a charging mode (DESIGN §5.1).
type Mode string

const (
	ModeOff      Mode = "off"
	ModeSolar    Mode = "solar"
	ModeMinSolar Mode = "min_solar"
	ModeFast     Mode = "fast"
)

// Valid reports whether m is one of the four modes.
func (m Mode) Valid() bool {
	switch m {
	case ModeOff, ModeSolar, ModeMinSolar, ModeFast:
		return true
	}
	return false
}

// Phase is the engine phase reported as `phase` (DESIGN §5.4).
type Phase string

const (
	PhaseChargerOffline  Phase = "charger_offline"
	PhaseUnplugged       Phase = "unplugged"
	PhaseOff             Phase = "off"
	PhaseWaitingSolar    Phase = "waiting_solar"
	PhaseStarting        Phase = "starting"
	PhaseCharging        Phase = "charging"
	PhaseHoldingMin      Phase = "holding_min"
	PhasePausedLowSolar  Phase = "paused_low_solar"
	PhasePausedStaleData Phase = "paused_stale_data"
	PhaseTargetReached   Phase = "target_reached"
	PhaseCarIdle         Phase = "car_idle"
	PhaseCarNotResuming  Phase = "car_not_resuming"
	PhaseFault           Phase = "fault"
	PhaseCalibrating     Phase = "calibrating" // §12: bring-up calibration holds the limit
)

// Mode sources for `mode_source`.
const (
	SourceBase     = "base"
	SourceSchedule = "schedule"
	SourceBoost    = "boost"
)

// PauseMethod mirrors charger.pause_method (DESIGN §4).
type PauseMethod string

const (
	PauseZeroLimit  PauseMethod = "zero_limit"
	PauseRemoteStop PauseMethod = "remote_stop"
	PauseNone       PauseMethod = "none"
)

// ChargerStatus mirrors ocpp.Status.
type ChargerStatus string

const (
	StatusAvailable     ChargerStatus = "Available"
	StatusPreparing     ChargerStatus = "Preparing"
	StatusCharging      ChargerStatus = "Charging"
	StatusSuspendedEV   ChargerStatus = "SuspendedEV"
	StatusSuspendedEVSE ChargerStatus = "SuspendedEVSE"
	StatusFinishing     ChargerStatus = "Finishing"
	StatusFaulted       ChargerStatus = "Faulted"
	StatusUnavailable   ChargerStatus = "Unavailable"
	StatusUnknown       ChargerStatus = "Unknown"
)

// ChargerState mirrors ocpp.State (DESIGN §4) field for field, so the daemon
// can copy one into the other without the engine importing internal/ocpp.
type ChargerState struct {
	Connected bool
	LastSeen  time.Time
	Status    ChargerStatus
	ErrorCode string
	TxActive  bool
	TxID      int
	TxStart   time.Time
	PowerW    float64 // measured, 0 if none
	CurrentA  float64
	VoltageV  float64
	OfferedA  float64 // as reported by charger, 0 if not reported
	MeterWh   float64 // energy register
	TxStartWh float64
	MeterAt   time.Time // time of last MeterValues

	Vendor, Model, Firmware, Serial string

	MeterInterval time.Duration // interval the charger accepted (0: unknown)
	LastError     string        // setup/profile rejections

	FailsafeInstalled bool      // the TxDefault failsafe profile is on the charger
	Connection        int       // increments on every (re)connect
	ConnectedSince    time.Time // time of the current connection

	ProfilesLastHour, ProfilesToday int       // SetChargingProfile messages sent
	StepAEffective                  float64   // limit resolution in use (0: unknown)
	TxSeenStart                     bool      // the transaction started while we watched (not inherited)
	LastNotice                      string    // one-off diagnostic (recent_errors)
	NoticeAt                        time.Time // changes with each new notice
}

// Plugged reports whether a car is (very likely) connected.
func (c ChargerState) Plugged() bool {
	if c.TxActive {
		return true
	}
	switch c.Status {
	case StatusPreparing, StatusCharging, StatusSuspendedEV, StatusSuspendedEVSE, StatusFinishing:
		return true
	}
	return false
}

// SolarInput is the latest grid/PV reading. Times are local receive times; a
// zero time means "never received".
type SolarInput struct {
	GridW    float64 // +import, -export
	GridAt   time.Time
	PVW      float64
	PVAt     time.Time // receive time of the inverter record PVW came from (zero: none)
	VoltageV float64   // grid meter voltage, 0 if unknown or not fresh
}

// Inputs are everything the engine observes on a tick.
type Inputs struct {
	Charger ChargerState
	Solar   SolarInput
	// CalibrateA > 0: a bring-up calibration (§12) wants this limit. Normal
	// control is suspended, but offline, fault, unplug and targets still win
	// (the phase is then not `calibrating`, which tells the caller to abort).
	// Capped at the hard maximum.
	CalibrateA float64
}

// Rule is a weekly schedule rule (DESIGN §5.1). Days are "mon".."sun"; times
// are local "HH:MM"; End <= Start wraps past midnight (days = start day).
type Rule struct {
	ID          string   `json:"id"`
	Name        string   `json:"name"`
	Enabled     bool     `json:"enabled"`
	Days        []string `json:"days"`
	Start       string   `json:"start"`
	End         string   `json:"end"`
	Mode        Mode     `json:"mode"`
	MaxCurrent  *float64 `json:"max_current,omitempty"` // fast rule: its rate; other modes: a cap
	GridBudgetW *float64 `json:"grid_budget_w,omitempty"`
	TargetKWh   *float64 `json:"target_kwh,omitempty"` // stop after this much inside the window (§5.2b)
}

// Boost runs the charger as fast until Until passes or KWhTarget has been
// delivered since boost start (StartKWh = session kWh when the boost began).
// Zero Until / zero KWhTarget mean "no limit of that kind"; at least one is set.
type Boost struct {
	Until     time.Time `json:"until,omitzero"`
	KWhTarget float64   `json:"kwh_target,omitempty"`
	StartKWh  float64   `json:"start_kwh"`
	Amps      float64   `json:"amps,omitempty"` // 0: use fast_current (§5.2b)
}

// Settings are the user-adjustable, persisted settings.
type Settings struct {
	Mode             Mode    `json:"mode"`
	MinCurrent       float64 `json:"min_current"`
	MaxCurrent       float64 `json:"max_current"`  // ceiling for the solar modes
	FastCurrent      float64 `json:"fast_current"` // fixed rate for fast (§5.2b)
	GridBudgetW      float64 `json:"grid_budget_w"`
	SessionTargetKWh float64 `json:"session_target_kwh"`
	Schedule         []Rule  `json:"schedule"`
	Boost            *Boost  `json:"boost,omitempty"`
	// SOC is the charge-to anchor (§5.2b). Not read by the engine: it only
	// sees the SessionTargetKWh derived from it.
	SOC *SOCAnchor `json:"soc,omitempty"`
}

// SOCAnchor records a user-entered (or fed) state of charge for the running
// plug-in. Dropped at unplug, restoring PrevTargetKWh.
type SOCAnchor struct {
	AnchorPct     float64 `json:"anchor_pct"`
	TargetPct     float64 `json:"target_pct"` // 0: no percent target
	Source        string  `json:"source"`     // "manual" | "feed"
	AnchorKWh     float64 `json:"anchor_kwh"` // session energy when anchored
	PrevTargetKWh float64 `json:"prev_target_kwh"`
}

// Params are the config-file parameters (DESIGN §9) the engine needs.
type Params struct {
	Location       *time.Location
	HardMaxCurrent float64
	StepA          float64
	PauseMethod    PauseMethod
	StaleAfter     time.Duration // solar.stale_after
	MeterInterval  time.Duration // charger.meter_interval
	ExportMarginW  float64
	SmoothWindow   time.Duration
	AdjustInterval time.Duration
	RampUpA        float64
	StartDelay     time.Duration
	StopDelay      time.Duration
	MinOn          time.Duration
	MinOff         time.Duration
	StaleGrace     time.Duration
	ImportCeilingW float64
	TariffImport   float64 // per kWh
	TariffFeedIn   float64 // per kWh
	// Relay budget (§5.2a): solar-driven pauses allowed per rolling hour and
	// per local calendar day. 0 means no automatic pauses at all.
	MaxPausesPerHour int
	MaxPausesPerDay  int
	// StopImportWh > 0: also pause (solar) once the car-caused import while
	// holding the floor in the current dull spell reaches this (§5.2), before
	// stop_delay; dwell and the relay budget still apply.
	StopImportWh float64

	// Calibrated values (§12); zero = the conservative default.
	ApplyAllowance time.Duration // settle allowance after a limit change (0: 10 s)
	MeterScale     float64       // charger power × this = grid-meter watts (0: 1)
	CarMaxHintA    float64       // calibrated car maximum: solar ramp stops at this + headroom (0: none)

	// ProvenWindow (§5.2): the longest evidence any increase needs (and the
	// history kept for it). 0 disables the evidence rule's jumps and the
	// fast/boost jump.
	ProvenWindow time.Duration

	// Evidence-proportional up rule (§5.2): an increase of Δ amps needs the
	// surplus to have supported the new level for clamp(Δ × EvidenceSPerA s,
	// EvidenceMin, ProvenWindow). EvidenceSPerA 0 keeps the old creep
	// (RampUpA per AdjustInterval).
	EvidenceSPerA float64
	EvidenceMin   time.Duration
	// Post-drop backoff (§5.2): after an import-triggered reduction of
	// ≥ 2 A, levels above the level dropped to need at least DropBackoff of
	// evidence (and EvidenceSPerA × DropBackoffMult, decaying linearly to ×1)
	// for DropBackoffWindow. Zero values disable each part.
	DropBackoff       time.Duration
	DropBackoffWindow time.Duration
	DropBackoffMult   float64
	// DropBackoffRepeat: arm the backoff only on a second import-triggered
	// drop within DropBackoffWindow (a cycling load), not on the first.
	DropBackoffRepeat bool
	// LoadAware (§5.2, B3): after an import drop of step S, re-rise to the
	// pre-step level at once when the available power recovers by ≈ S (the
	// load went away); otherwise cap at pre-step − S; and hold that cap while
	// drops of similar size repeat (a cycling load).
	LoadAware bool
	// LoadAwareCycleOnly (B4): only the cycle part — a first drop re-rises
	// by the normal evidence rule; repeats of a similar step are not chased.
	LoadAwareCycleOnly bool
	// LoadAwarePV: tell a house load from a cloud by the PV reading; only
	// load steps count toward a cycle (§5.2; off by default: on the real day
	// the cycle rule's hold on repeated cloud dips saves import).
	LoadAwarePV bool

	// MinChangeInterval is informational here: AdjustInterval already holds
	// the minimum interval between increases (config resolves it).
	MinChangeInterval time.Duration
	// MaxProfilesPerHour: beyond it trims under 1 A are suppressed.
	MaxProfilesPerHour int
	// UpHysteresisA: a step up needs the mean to support the next level
	// plus this (0: UpHysteresisA). With 0.5 A steps the config default is
	// 0.5 A so the deadband (margin + this × V ≈ 220 W) exceeds typical
	// ±100 W sample noise (§5.2a).
	UpHysteresisA float64
}

func (p Params) hyst() float64 {
	if p.UpHysteresisA > 0 {
		return p.UpHysteresisA
	}
	return UpHysteresisA
}

// ApplyAllowanceOrDefault is the settle allowance in force (calibrated, or
// the 10 s default).
func (p Params) ApplyAllowanceOrDefault() time.Duration { return p.allowance() }

// allowance is the settle allowance in force.
func (p Params) allowance() time.Duration {
	if p.ApplyAllowance > 0 {
		return p.ApplyAllowance
	}
	return ApplyAllowance
}

// Fixed timings from the design text.
const (
	CeilingHold    = 30 * time.Second // import over ceiling this long → step down (§5.3.5)
	CarIdleAfter   = 5 * time.Minute  // offering but not drawing → car_idle (§5.4)
	DefaultVoltage = 230.0
	idleBelowW     = 100.0 // EV draw below this counts as "not drawing"
	maxIntegrateDt = 60 * time.Second

	// §5.2a
	CarLimitedMarginA = 1.5              // measured < limit - this → car-limited candidate
	CarLimitedAfter   = 45 * time.Second // ... continuously, after the last limit change
	CarHeadroomA      = 2.0              // car-limited limit = ceil(measured) + this
	UpHysteresisA     = 0.3              // step up only if mean supports next amp + this
	ApplyAllowance    = 10 * time.Second // default: a charger may apply a new limit this late
	UnplugConfirm     = 30 * time.Second // Available this long = car gone, session over
	ResumeWatchdog    = 5 * time.Minute  // no draw this long after a resume → car_not_resuming
	resumeDrawA       = 1.0              // "drawing" for the watchdog
)

// ActionKind says what to do with the charger this tick.
type ActionKind int

const (
	// ActNone: send nothing (charger offline or faulted).
	ActNone ActionKind = iota
	// ActPause: solar-driven pause (Charger.Pause; honours pause_method).
	ActPause
	// ActStop: hard stop for off, target reached and faults (Charger.Stop).
	ActStop
	// ActCharge: offer Amps (Charger.SetLimit, or Resume if paused).
	ActCharge
)

func (k ActionKind) String() string {
	switch k {
	case ActPause:
		return "pause"
	case ActStop:
		return "stop"
	case ActCharge:
		return "charge"
	}
	return "none"
}

// Action is the engine's command for this tick.
type Action struct {
	Kind ActionKind
	Amps float64 // ActCharge only
}

// BoostStatus is the published view of a boost.
type BoostStatus struct {
	Active    bool
	Until     time.Time // zero if no time limit
	KWhTarget float64   // 0 if no energy limit
	KWhDone   float64
	Amps      float64 // the boost's rate (its own amps, else fast_current, capped)
}

// SessionStatus is the published view of the running session.
type SessionStatus struct {
	Active   bool
	Start    time.Time
	KWh      float64
	SolarKWh float64
	GridKWh  float64
	Cost     float64
}

// SessionRecord is a finished session (DESIGN §5.5).
type SessionRecord struct {
	Start     time.Time `json:"start"`
	End       time.Time `json:"end"`
	DurationS int64     `json:"duration_s"`
	KWh       float64   `json:"kwh"`
	SolarKWh  float64   `json:"solar_kwh"`
	GridKWh   float64   `json:"grid_kwh"`
	Cost      float64   `json:"cost"`
}

// Result is everything a tick decided.
type Result struct {
	Action         Action
	Phase          Phase
	Reason         string
	EffectiveMode  Mode
	ModeSource     string
	ActiveRule     *Rule
	EffectiveMax   float64
	MinCurrent     float64 // effective floor (min of setting and EffectiveMax)
	LimitA         float64 // offered amps, 0 when paused / not commanding
	GridBudgetW    float64 // effective budget (rule overrides setting)
	EVPowerW       float64
	SurplusW       float64 // smoothed available_w; 0 if grid data not fresh
	SolarFresh     bool
	VoltageV       float64
	Boost          BoostStatus
	RuleKWh        float64 // delivered inside the active rule's window
	CarLimited     bool
	CarMaxSeenA    float64
	PausesLastHour int
	PausesToday    int
	// Unplugged: the charger has reported no car for UnplugConfirm (the
	// session, boost and charge-to anchor end).
	Unplugged bool
	// Wake asks the caller to make one wake attempt (Charger.Wake) now.
	Wake bool
	// WantMeter: an increase waits only on a charger reading newer than the
	// latest grid sample; the caller should request one (TriggerMessage).
	WantMeter bool
	// Alert is a problem the user should be told about (published as
	// last_error), e.g. a car that does not resume. Empty when none.
	Alert string
	// BoostEnded is non-empty when the persisted boost must be cleared; it
	// holds the reason ("time", "energy", "unplugged").
	BoostEnded string
	Session    SessionStatus
	// Finished is set on the tick a session ended; the caller stores it.
	Finished *SessionRecord
	// Hold is this decision's binding constraint (attribution, §5.5).
	Hold Hold
	// Energy is this tick's ledger contribution, attributed to the hold in
	// force while it was measured.
	Energy TickEnergy
}

// sample is one smoothed available_w input.
type sample struct {
	At      time.Time
	W       float64
	Bridged bool // car power was the expected value, not a measurement
}

// State is the engine's memory between ticks. The zero value is the correct
// start-up state: not charging, limit 0, so a restart begins at min_current
// (§5.3.6). Only Session is worth persisting across restarts.
type State struct {
	Charging    bool      // engine is offering current
	LimitA      float64   // last offered amps (0 when paused)
	LastChange  time.Time // last time LimitA changed
	StartedAt   time.Time // last start (zero: dwell does not apply)
	PausedAt    time.Time // last automatic pause (zero: dwell does not apply)
	EverStarted bool      // started at least once since plug-in

	AboveSince       time.Time // raw target >= min continuously since
	BelowSince       time.Time // raw target < min continuously since
	FloorImpWh       float64   // car-caused import at the floor since BelowSince (energy stop)
	StaleSince       time.Time // grid data not fresh since
	OverCeilingSince time.Time
	IdleSince        time.Time

	Samples    []sample
	LastGridAt time.Time

	PrevMode   Mode
	PrevSource string

	Initialized    bool      // first connected tick seen (initFromCharger)
	Connection     int       // charger connection the limit was commanded on
	AvailableSince time.Time // charger reporting no car since (UnplugConfirm)

	CarLimited  bool      // §5.2a car-limited tracking active
	CarLimSince time.Time // car-limited condition held continuously since
	WatchSince  time.Time // resume watchdog armed at (zero: disarmed)
	WakeTried   bool      // one wake attempt per plug-in
	CalibHeld   bool      // the limit was set by a calibration (§12): restart at the floor after it

	// Proven holds the site_net samples of the proven window (§5.2); any
	// stale data, reconnect or restart empties it.
	Proven []sample
	// DropAt / DropToA: the last import-triggered reduction of ≥ 2 A and the
	// level it dropped to (post-drop backoff, §5.2).
	LastChangeDown bool // the last limit change was a reduction (bridging, §5.2a)

	DropAt   time.Time
	DropToA  float64
	PrevDrop time.Time // the drop before DropAt (repeat detection)
	Armed    bool      // backoff armed for the current DropAt
	// Load-signature episode (LoadAware): the limit and available power
	// before the step, its size, the previous step, and whether it repeats.
	DropPreA, DropPreW, DropS float64
	PrevDropS                 float64
	SimilarN                  int // consecutive similar steps within cycleWindow
	Cycling                   bool
	EpisodeOn                 bool
	// TrimGridAt is the grid sample the last up decision used: one decision
	// per fresh grid sample (§5.2).
	TrimGridAt time.Time
	// FloorFirst: after a daemon restart or reconnect with a transaction
	// running, the first limit is the floor and no jump is made until a step
	// up has been confirmed (§5.3.6).
	FloorFirst bool

	// Persist Relay, Session and RuleProgress across restarts; the rest may
	// start at zero.
	Relay        RelayLog
	Session      SessionAcc
	RuleProgress RuleProgress
	Ledger       Ledger // import ledger (§5.5), persisted

	// Hold is the last decision's binding constraint (attribution, §5.5).
	Hold Hold
	// PV is the recent inverter output (PVW at PVAt), for telling a house
	// load from a cloud (§5.2 cycling-load rule). Pruned like Proven.
	PV []sample
	// Pending is an import-triggered drop waiting for the PV reading that
	// tells a load from a cloud (zero At: none).
	Pending loadStep
	// LoadAt / PrevLoadAt: the last two drops classified as a house load
	// (cycle detection and period, §5.2).
	LoadAt, PrevLoadAt time.Time
	// Steps counts drops by class (diagnostics, tests): load, cloud, unknown.
	Steps [3]int
}

// loadStep is one import-triggered drop of ≥ 2 A.
type loadStep struct {
	At, PreAt  time.Time // the grid sample showing the step and the one before it
	S          float64   // drop in available power (W)
	PreA, PreW float64   // limit and available power before it
	At0        time.Time // when the drop was decided
}

// RuleProgress is the energy delivered inside the current window of the
// active schedule rule, for its target_kwh (§5.2b).
type RuleProgress struct {
	ID      string    `json:"id"`
	Start   time.Time `json:"start"` // window start; a new window resets KWh
	KWh     float64   `json:"kwh"`
	Session time.Time `json:"session"` // session start the delta is taken against
	LastKWh float64   `json:"last_kwh"`
}

// RelayLog counts contactor openings (pauses, unplugs, faults) for the relay
// budget (§5.2a). Pauses holds only what the hour/day windows still need.
type RelayLog struct {
	Pauses []time.Time `json:"pauses"`
	Total  int         `json:"total"`
}

// SessionAcc accumulates the running plug-in session (see session.go).
// Exported so the daemon can persist it and restore it after a restart.
type SessionAcc struct {
	Active  bool      `json:"active"`
	Start   time.Time `json:"start"`
	SolarWh float64   `json:"solar_wh"`
	TotalWh float64   `json:"total_wh"` // integrated EV energy, fallback when no register
	DoneWh  float64   `json:"done_wh"`  // energy of finished transactions in this session

	TxID           int     `json:"tx_id"`             // running transaction (0: none)
	RegisterWh     float64 `json:"register_wh"`       // its MeterWh - TxStartWh
	TxStartTotalWh float64 `json:"tx_start_total_wh"` // TotalWh when it started
	// TxRegStartWh is the charger register at its start, captured once. A
	// restarted central system does not know the real start and reports the
	// first register it sees as TxStartWh; the persisted value wins.
	TxRegStartWh float64 `json:"tx_reg_start_wh"`

	CarMaxSeenA float64   `json:"car_max_seen_a"`
	LastAt      time.Time `json:"last_at"`
}
