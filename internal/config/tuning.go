package config

import "time"

// Tuning is the control tuning: values that shape automatic behaviour and
// bound no safety, so a file may leave any of them out
// (DEC-INSTALLATION-CONFIG-STRICT-YAML). Values written in amps are turned
// into watts at the voltage of each decision, as the hard limits are.
type Tuning struct {
	SmoothWindow, MaxGap time.Duration

	ExportMarginW float64
	// BatteryDischargingW is the power in watts a site battery must exceed
	// into the site to count as discharging; a reading exactly at it does
	// not (DEF-BATTERY-DISCHARGING).
	BatteryDischargingW float64
	HysteresisA         float64
	StartTime           time.Duration

	EvidencePerA, EvidenceMin, EvidenceFull time.Duration

	ToleranceA    float64
	UnderdrawTime time.Duration
	HeadroomA     float64

	CycleCuts       int
	CycleInterval   time.Duration
	CycleTolerance  float64
	CycleWindow     time.Duration
	CycleSwingShare float64

	CapInterval time.Duration

	FloorHoldImportWh float64
	FloorHoldTime     time.Duration
	// LearnRuns is how many runs of an on/off load must agree before its
	// draw is learned, and LearnTolerance how far apart they may be, as a
	// share of their mean (REQ-DISCRETE-ON-DRAW-001.C2).
	LearnRuns      int
	LearnTolerance float64

	MinOffHold    time.Duration
	LossBound     time.Duration
	RetryInterval time.Duration
	RetryCount    int
	// SelfStopCount is how many self-stops of a load within SelfStopPeriod are
	// a load that keeps stopping by itself (REQ-SELF-STOPPED-LOAD-001.C3).
	SelfStopCount  int
	SelfStopPeriod time.Duration
	// NoProgressTime is how long a load drawing as commanded may report no
	// advance of its commissioned progress before it is alerted as making none
	// (REQ-NO-PROGRESS-001.C1). It must exceed the time one step of the
	// reported progress takes at the load's slowest draw.
	NoProgressTime time.Duration
	ReportInterval time.Duration

	// DecisionBound is how soon after a new site measurement, or a
	// time-dependent condition falling due, a decision is taken; a longer gap
	// in deciding is a stall (REQ-DECISION-TIMING-001).
	DecisionBound time.Duration

	// AnswerTime is how soon after a one-off request reaches the program its
	// answer, accepted or refused, is published (REQ-HA-REQUEST-ANSWER-001.C3).
	AnswerTime time.Duration

	// CallTimeout is how long a charger has to answer each call sent to it,
	// and LinkTimeout how long its link may stay silent before it is
	// dropped, so the charger reconnects (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
	CallTimeout, LinkTimeout time.Duration

	// ClockSkewShare is the clock skew a charger's clock is tolerated to have
	// from the system's, as a share of its declared fail-safe time: every
	// limit is sent to lapse that much early, and a charger whose clock is
	// further off has its fail-safe reported unconfirmed
	// (DEC-CHARGER-ADMISSION-AND-PAUSE). Below one, so a limit still lasts.
	ClockSkewShare float64

	// CommissionSiteToleranceW is how far, in watts, the change in a load's
	// reported draw may differ from the change at the site's grid measurement
	// when the commissioning check commands a change, and
	// CommissionEnergyTolerance how far, as a share of the larger of the two,
	// the increase in its reported cumulative energy may differ from its
	// measured draw integrated over the check, a difference of exactly that
	// share agreeing (REQ-COMMISSIONING-CHECK-001.C7, .C10).
	CommissionSiteToleranceW, CommissionEnergyTolerance float64

	// StateWriteInterval is how often the energy totals are written to the
	// state file, so a restart loses at most this much accounting
	// (REQ-RECORDS-PERSIST-001.C1), and UnaccountedListLen how many of the
	// latest intervals no device meter could cover are kept for reporting
	// (REQ-UNOBSERVED-ENERGY-001.C3).
	StateWriteInterval time.Duration
	UnaccountedListLen int
	// SessionHistoryLen is how many ended sessions of each load are kept,
	// the oldest dropped first (REQ-SESSION-RECORD-001.C1).
	SessionHistoryLen int
	// AlertTime is the longest an alert may take to be presented after its
	// condition is detected, and AlertHistoryLen how many cleared alerts are
	// kept readable, the oldest dropped first (REQ-HA-ALERTS-001). The alert
	// time is refused below the decision bound, since the slowest route to the
	// view is one publisher tick.
	AlertTime       time.Duration
	AlertHistoryLen int
	// SessionAbsence is how long a load must be unavailable before its
	// session has ended, so a brief gap keeps the session's targets and energy
	// (REQ-ONE-OFF-LIFETIME-001.C1); zero ends it at once. The default is the
	// predecessor's.
	SessionAbsence time.Duration

	// DeadlineMargin brings every deadline demand's latest start forward, so
	// grid draw begins that long before the latest moment that still reaches
	// the target (DEF-LATEST-START); zero is no margin. DeadlineRuns is how
	// many runs of a load must complete before its own rate replaces the
	// cautious default, DeadlineMinRun how long a run must last to count
	// (REQ-TIME-TO-TARGET-001.C1), and DeadlineRecordLen how many ended
	// occurrences' records of each load are kept (REQ-DEADLINE-OUTCOME-001.C1).
	DeadlineMargin    time.Duration
	DeadlineRuns      int
	DeadlineMinRun    time.Duration
	DeadlineRecordLen int

	// HouseLoadMeanTime is the recent time the mean house load is taken over
	// for the room an import cap leaves a latest start
	// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
	HouseLoadMeanTime time.Duration

	// BrokerKeepAlive is how often the broker link proves itself alive to the
	// broker; the broker publishes the system's last-will, marking the site
	// and every load unavailable, once it has heard nothing for 1.5 times
	// this (REQ-HA-UNAVAILABLE-001.C1).
	BrokerKeepAlive time.Duration

	// RecordingReorderWindow is how long the recorder holds lines so a reading
	// that reaches it slightly out of receipt order is still written in its
	// place; zero holds none, so receipt order is strict
	// (REQ-SITE-RECORDER-001.C2).
	RecordingReorderWindow time.Duration
}

// tuningEntry is one row of the tuning record: the key a file sets it by, its
// built-in default, and the field it fills. Every value, whatever its kind, is
// at least zero and must be above zero unless zeroOK: a row that refuses zero
// is one where zero would leave the load never started or never confirmed, or
// the rule it tunes unable to act (REQ-CONFIG-REFUSED-001.C4). A row allows
// zero only where zero has a meaning, such as no margin or never.
type tuningEntry struct {
	key    string
	def    any // time.Duration, float64 or int, the field's type
	zeroOK bool
	field  func(*Tuning) any
}

// tuningRecord is the tuning record: every tuning value with its built-in
// default. The defaults are the predecessor's own defaults, mapped as the
// parity comparison maps them (DEC-REBUILD-WITH-PREDECESSOR-PARITY); the loss
// bound, the retry interval and the retry count are the core's own; the
// decision bound is the predecessor's decision interval; the charger's call
// and link timeouts are the predecessor's, and its tolerated clock skew the
// fifth of the fail-safe time the first build used. A test
// keeps the commented example in step with this table.
var tuningRecord = []tuningEntry{
	{"smooth_window", 30 * time.Second, false, func(t *Tuning) any { return &t.SmoothWindow }},
	{"max_gap", 60 * time.Second, false, func(t *Tuning) any { return &t.MaxGap }},
	{"export_margin_w", 100.0, true, func(t *Tuning) any { return &t.ExportMarginW }},
	{"battery_discharging_w", 100.0, true, func(t *Tuning) any { return &t.BatteryDischargingW }},
	{"hysteresis_a", 0.4, true, func(t *Tuning) any { return &t.HysteresisA }},
	{"start_time", 2 * time.Minute, false, func(t *Tuning) any { return &t.StartTime }},
	{"evidence_per_a", 2 * time.Second, false, func(t *Tuning) any { return &t.EvidencePerA }},
	{"evidence_min", 10 * time.Second, false, func(t *Tuning) any { return &t.EvidenceMin }},
	{"evidence_full", 2 * time.Minute, false, func(t *Tuning) any { return &t.EvidenceFull }},
	{"tolerance_a", 1.5, false, func(t *Tuning) any { return &t.ToleranceA }},
	{"underdraw_time", 45 * time.Second, false, func(t *Tuning) any { return &t.UnderdrawTime }},
	{"headroom_a", 2.0, true, func(t *Tuning) any { return &t.HeadroomA }},
	{"cycle_cuts", 3, true, func(t *Tuning) any { return &t.CycleCuts }},
	{"cycle_interval", 10 * time.Minute, false, func(t *Tuning) any { return &t.CycleInterval }},
	{"cycle_tolerance", 0.35, true, func(t *Tuning) any { return &t.CycleTolerance }},
	{"cycle_window", 3 * time.Minute, false, func(t *Tuning) any { return &t.CycleWindow }},
	{"cycle_swing_share", 0.5, true, func(t *Tuning) any { return &t.CycleSwingShare }},
	{"cap_interval", 30 * time.Second, false, func(t *Tuning) any { return &t.CapInterval }},
	{"floor_hold_import_wh", 20.0, true, func(t *Tuning) any { return &t.FloorHoldImportWh }},
	{"floor_hold_time", 10 * time.Minute, false, func(t *Tuning) any { return &t.FloorHoldTime }},
	{"learn_runs", 3, false, func(t *Tuning) any { return &t.LearnRuns }},
	{"learn_tolerance", 0.1, false, func(t *Tuning) any { return &t.LearnTolerance }},
	{"min_off_hold", 5 * time.Minute, true, func(t *Tuning) any { return &t.MinOffHold }},
	{"loss_bound", time.Minute, false, func(t *Tuning) any { return &t.LossBound }},
	{"retry_interval", 5 * time.Minute, false, func(t *Tuning) any { return &t.RetryInterval }},
	{"retry_count", 1, true, func(t *Tuning) any { return &t.RetryCount }},
	{"self_stop_count", 3, false, func(t *Tuning) any { return &t.SelfStopCount }},
	{"self_stop_period", time.Hour, false, func(t *Tuning) any { return &t.SelfStopPeriod }},
	{"no_progress_time", 2 * time.Hour, false, func(t *Tuning) any { return &t.NoProgressTime }},
	{"report_interval", 10 * time.Second, false, func(t *Tuning) any { return &t.ReportInterval }},
	{"decision_bound", 5 * time.Second, false, func(t *Tuning) any { return &t.DecisionBound }},
	{"answer_time", 5 * time.Second, false, func(t *Tuning) any { return &t.AnswerTime }},
	{"call_timeout", 10 * time.Second, false, func(t *Tuning) any { return &t.CallTimeout }},
	{"link_timeout", 90 * time.Second, false, func(t *Tuning) any { return &t.LinkTimeout }},
	{"clock_skew_share", 0.2, false, func(t *Tuning) any { return &t.ClockSkewShare }},
	{"commission_site_tolerance_w", 300.0, false, func(t *Tuning) any { return &t.CommissionSiteToleranceW }},
	{"commission_energy_tolerance", 0.1, false, func(t *Tuning) any { return &t.CommissionEnergyTolerance }},
	{"state_write_interval", time.Minute, false, func(t *Tuning) any { return &t.StateWriteInterval }},
	{"unaccounted_list_len", 20, false, func(t *Tuning) any { return &t.UnaccountedListLen }},
	{"session_history_len", 20, false, func(t *Tuning) any { return &t.SessionHistoryLen }},
	{"alert_time", 30 * time.Second, false, func(t *Tuning) any { return &t.AlertTime }},
	{"alert_history_len", 20, false, func(t *Tuning) any { return &t.AlertHistoryLen }},
	{"session_absence", 30 * time.Second, true, func(t *Tuning) any { return &t.SessionAbsence }},
	{"deadline_margin", 15 * time.Minute, true, func(t *Tuning) any { return &t.DeadlineMargin }},
	{"deadline_runs", 3, false, func(t *Tuning) any { return &t.DeadlineRuns }},
	{"deadline_min_run", 5 * time.Minute, false, func(t *Tuning) any { return &t.DeadlineMinRun }},
	{"house_load_mean_time", 30 * time.Minute, false, func(t *Tuning) any { return &t.HouseLoadMeanTime }},
	{"deadline_record_len", 20, false, func(t *Tuning) any { return &t.DeadlineRecordLen }},
	{"broker_keepalive", 30 * time.Second, false, func(t *Tuning) any { return &t.BrokerKeepAlive }},
	{"recording_reorder_window", 100 * time.Millisecond, true, func(t *Tuning) any { return &t.RecordingReorderWindow }},
}

// TuningKeys are the keys of every tuning value, in the record's order.
func TuningKeys() []string {
	keys := make([]string, len(tuningRecord))
	for i, e := range tuningRecord {
		keys[i] = e.key
	}
	return keys
}

// PublishInterval is how often the home-automation view is published again with
// no decision to observe, the slowest route to it for a condition that arises
// with none (a stall): never longer than the configured alert time
// (REQ-HA-ALERTS-001.C1).
func (t Tuning) PublishInterval() time.Duration { return min(t.DecisionBound, t.AlertTime) }

// DefaultTuning is every tuning value at its built-in default.
func DefaultTuning() Tuning {
	var t Tuning
	for _, e := range tuningRecord {
		set(e.field(&t), e.def)
	}
	return t
}

func set(field, v any) {
	switch f := field.(type) {
	case *time.Duration:
		*f = v.(time.Duration)
	case *float64:
		*f = v.(float64)
	case *int:
		*f = v.(int)
	}
}

// readTuning reads the tuning section over the defaults.
func readTuning(s *section) Tuning {
	t := DefaultTuning()
	for _, e := range tuningRecord {
		if !s.has(e.key) {
			continue
		}
		var v any
		var ok bool
		switch e.def.(type) {
		case time.Duration:
			v, ok = s.duration(e.key, e.zeroOK)
		case float64:
			v, ok = s.atLeast(e.key, 0, !e.zeroOK)
		case int:
			v, ok = s.count(e.key, e.zeroOK)
		}
		if ok {
			set(e.field(&t), v)
		}
	}
	// A skew of the whole fail-safe time or more would leave every limit
	// lapsing as it is sent (DEC-CHARGER-ADMISSION-AND-PAUSE).
	if t.ClockSkewShare >= 1 {
		s.r.add(s.vals["clock_skew_share"], join(s.path, "clock_skew_share"), "%v is out of range: it must be below 1, or every limit would lapse as it is sent", t.ClockSkewShare)
		t.ClockSkewShare = DefaultTuning().ClockSkewShare
	}
	// The slowest route from a condition to the home-automation view is one
	// publisher tick, which is the decision bound, so a shorter alert time could
	// never be met (REQ-HA-ALERTS-001.C1).
	if t.AlertTime < t.DecisionBound {
		key := "alert_time"
		if !s.has(key) {
			key = "decision_bound"
		}
		s.r.add(s.vals[key], join(s.path, key), "alert_time %v is out of range: it must be at least the decision bound (%v), the slowest route to the home-automation view", t.AlertTime, t.DecisionBound)
		t.AlertTime = DefaultTuning().AlertTime
	}
	return t
}
