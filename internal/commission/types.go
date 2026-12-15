// Package commission is the commissioning check and the pass it earns. The
// check commands a load across its configured range through the one gate at the
// load interface, compares each response with the load's device type
// declaration, the load's reported draw with the site's grid measurement and its
// reported energy with its measured draw integrated, lets the load's own device
// fail-safe engage by stopping the refresh, and however it ends leaves the load
// at no more than its floor (REQ-COMMISSIONING-CHECK-001). A pass is kept in the
// one state file and covers a load only while its device type, its reported
// device identity and its configuration entry are as they were at pass time, or
// changed only in the tightening direction (REQ-COMMISSIONING-VALIDITY-001).
// The check holds no clock of its own: time is the injected clock's and waiting
// is the caller's (DEC-LAYERED-PURE-DECISION-CORE).
package commission

import (
	"encoding/json"
	"fmt"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
)

// SectionName is the name of the commissioning section of the state file.
const SectionName = "commissioning"

// Duration is a length of time written in the state file as text such as
// "30s".
type Duration time.Duration

// MarshalJSON writes the duration as text.
func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

// UnmarshalJSON reads a duration written as text.
func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	if err != nil {
		return err
	}
	*d = Duration(v)
	return nil
}

// Section is the commissioning section of the state file: the latest check of
// each load, by the load's name.
type Section struct {
	Loads map[string]Record `json:"loads"`
}

// Record is the latest commissioning check of one load.
type Record struct {
	// DeviceType and Identity are the load's device type and the identity its
	// device reported when it was checked; Entry is the load's validated
	// configuration entry at that time.
	DeviceType string `json:"device_type"`
	Identity   string `json:"identity"`
	Entry      Entry  `json:"entry"`
	// CheckedAt is when the check ended and Passed whether it passed; only a
	// passed check covers the load.
	CheckedAt time.Time `json:"checked_at"`
	Passed    bool      `json:"passed"`
	// Steps are the steps the check commanded, in order.
	Steps []Step `json:"steps"`
	// FailSafe is what the check saw of the device's own fail-safe.
	FailSafe FailSafe `json:"fail_safe"`
	// Energy is the comparison of the load's reported energy with its
	// measured draw integrated over the check.
	Energy Energy `json:"energy"`
	// Unreached is set when a limit stopped the sweep short of the top of the
	// configured range.
	Unreached *Unreached `json:"unreached,omitempty"`
	// Findings are every mismatch or fault the check found, none for a clean
	// pass.
	Findings []Finding `json:"findings"`
}

// Step is one step the check commanded.
type Step struct {
	// RequestedW is the level the check asked the gate for and CommandedW the
	// level the gate passed; ExpectedW the draw the load should settle at.
	RequestedW float64 `json:"requested_w"`
	CommandedW float64 `json:"commanded_w"`
	ExpectedW  float64 `json:"expected_w"`
	// HeldBackBy names the limit that held the step below the level asked
	// for; empty where none did.
	HeldBackBy string `json:"held_back_by,omitempty"`
	// MeasuredW is the load's draw at the first reading taken once the
	// declared response time had passed, and Followed whether it was within
	// the declared resolution of ExpectedW.
	MeasuredW float64 `json:"measured_w"`
	Followed  bool    `json:"followed"`
	// LoadChangeW is the change in the load's reported draw across the step
	// and SiteChangeW the change at the site's grid measurement; SiteAgrees
	// whether they agree within the configured tolerance.
	LoadChangeW float64 `json:"load_change_w"`
	SiteChangeW float64 `json:"site_change_w"`
	SiteAgrees  bool    `json:"site_agrees"`
}

// FailSafe is what the check saw of the device's own fail-safe.
type FailSafe struct {
	// Observed is whether the load reached its device fail-safe within the
	// declared time after refreshing stopped; 	// DrawW the draw it fell to.
	Observed bool     `json:"observed"`
	After    Duration `json:"after"`
	DrawW    float64  `json:"draw_w"`
}

// Energy is the comparison of reported energy with integrated draw.
type Energy struct {
	// ReportedWh is the increase in the load's reported cumulative energy
	// over the check and IntegratedWh its measured draw integrated over the
	// same time; Agrees whether they are within the configured tolerance.
	ReportedWh   float64 `json:"reported_wh"`
	IntegratedWh float64 `json:"integrated_wh"`
	Agrees       bool    `json:"agrees"`
}

// Unreached is the part of the configured range a sweep did not reach.
type Unreached struct {
	FromW float64 `json:"from_w"`
	ToW   float64 `json:"to_w"`
	// Limit is the limit that held the sweep back.
	Limit string `json:"limit"`
}

// The kinds of finding.
const (
	KindNotReady         = "not-ready"
	KindInterrupted      = "interrupted"
	KindSlowResponse     = "slow-response"
	KindCoarseResolution = "coarse-resolution"
	KindNoReading        = "no-reading"
	KindSiteDisagrees    = "site-draw-disagrees"
	KindEnergyDisagrees  = "energy-disagrees"
	KindFailSafe         = "fail-safe-not-engaged"
	KindNoStep           = "no-step-above-floor"
)

// Finding is one mismatch or fault the check found.
type Finding struct {
	// Kind is the kind of finding, one of the kinds the state documentation
	// lists, and Step the number of the step it is about, from 1; zero where
	// it is not about one step.
	Kind string `json:"kind"`
	Step int    `json:"step,omitempty"`
	// MeasuredW is the measured value the finding names, in watts, where it
	// is about a draw.
	MeasuredW float64 `json:"measured_w,omitempty"`
	// Message says it in plain words.
	Message string `json:"message"`
}

// Entry is a load's validated configuration entry at the time of a check:
// everything about the load the installation configuration sets, and what its
// device type declares, in a form that is kept and compared.
type Entry struct {
	Variant             string   `json:"variant"`
	HardLimitA          float64  `json:"hard_limit_a"`
	FailSafeAfter       Duration `json:"fail_safe_after"`
	FailSafeConfirmTime Duration `json:"fail_safe_confirm_time"`
	StepA               float64  `json:"step_a"`
	// ResponseTime, Resolution and Floor are the characteristics the load is
	// judged and commanded by: the ones its entry states, else its device
	// type's declared ones. Resolution and Floor are in the unit the load is
	// commanded in.
	ResponseTime  Duration `json:"response_time"`
	Resolution    float64  `json:"resolution"`
	Floor         float64  `json:"floor"`
	DrawFreshness Duration `json:"draw_freshness"`
	DrawMinW      float64  `json:"draw_min_w"`
	DrawMaxW      float64  `json:"draw_max_w"`
	// Protections are the device protections in force: a minimum on time and
	// off time, and at most MaxStops stops within StopPeriod (zero for no
	// limit).
	MinOn      Duration `json:"min_on"`
	MinOff     Duration `json:"min_off"`
	MaxStops   int      `json:"max_stops"`
	StopPeriod Duration `json:"stop_period"`
	// ChargePointID identifies the charger the load admits. Its credentials
	// are never recorded, nor anything derived from them: a pass covers how
	// the device behaves, not how it authenticates
	// (DEC-STATE-HOLDS-NO-CREDENTIALS).
	ChargePointID string `json:"charge_point_id"`
	PauseMethod   string `json:"pause_method"`
	// Declared is what the device type declares of the load's range and
	// response.
	Declared Declared `json:"declared"`
}

// Declared is what a device type declares that a check compares against.
type Declared struct {
	Min          float64  `json:"min"`
	Max          float64  `json:"max"`
	Resolution   float64  `json:"resolution"`
	ResponseTime Duration `json:"response_time"`
	FailSafeTime Duration `json:"fail_safe_time"`
	FailSafeMax  float64  `json:"fail_safe_max"`
}

// EntryOf is the entry of a load as the installation configuration describes
// it.
func EntryOf(l config.Load) Entry {
	e := Entry{
		Variant: l.Variant.Name, HardLimitA: l.HardLimitA, FailSafeAfter: Duration(l.FailSafeAfter),
		FailSafeConfirmTime: Duration(l.FailSafeConfirmTime), StepA: l.StepA,
		ResponseTime: Duration(l.ResponseTime), Resolution: l.Resolution, Floor: l.Floor,
		DrawFreshness: Duration(l.Draw.Freshness), DrawMinW: l.Draw.MinW, DrawMaxW: l.Draw.MaxW,
		MinOn: Duration(l.Protections.MinOn), MinOff: Duration(l.Protections.MinOff),
		MaxStops: l.Protections.MaxStops, StopPeriod: Duration(l.Protections.StopPeriod),
		ChargePointID: l.ChargePointID, PauseMethod: string(l.PauseMethod),
		Declared: Declared{Min: l.Declaration.Min, Max: l.Declaration.Max, Resolution: l.Declaration.Resolution,
			ResponseTime: Duration(l.Declaration.ResponseTime)},
	}
	if f := l.Declaration.FailSafe; f != nil {
		e.Declared.FailSafeTime, e.Declared.FailSafeMax = Duration(f.After), f.MaxLevel
	}
	return e
}

// ChangedFrom says, in plain words, what in now is a change from e other than
// tightening, or "" where every field of e is equal in now or changed only in
// the tightening direction: a lower hard limit, a shorter fail-safe time, a
// raised floor, and tighter protections. A response time or resolution changed
// in either direction is a change: it is what the pass saw the device follow. The comparison is always against e, the values at pass
// time (REQ-COMMISSIONING-VALIDITY-001.C2).
func (e Entry) ChangedFrom(now Entry) string {
	switch {
	case now.Variant != e.Variant:
		return "its variant"
	case now.HardLimitA > e.HardLimitA:
		return fmt.Sprintf("its hard limit, raised from %g A to %g A", e.HardLimitA, now.HardLimitA)
	case now.FailSafeAfter > e.FailSafeAfter:
		return fmt.Sprintf("its fail-safe time, lengthened from %s to %s", time.Duration(e.FailSafeAfter), time.Duration(now.FailSafeAfter))
	case now.FailSafeConfirmTime != e.FailSafeConfirmTime:
		return "its time to confirm the fail-safe"
	case now.StepA != e.StepA:
		return "its step"
	case now.ResponseTime != e.ResponseTime:
		return fmt.Sprintf("its response time, changed from %s to %s", time.Duration(e.ResponseTime), time.Duration(now.ResponseTime))
	case now.Resolution != e.Resolution:
		return fmt.Sprintf("its resolution, changed from %g to %g", e.Resolution, now.Resolution)
	case now.Floor < e.Floor:
		return fmt.Sprintf("its floor, lowered from %g to %g", e.Floor, now.Floor)
	case now.DrawFreshness != e.DrawFreshness || now.DrawMinW != e.DrawMinW || now.DrawMaxW != e.DrawMaxW:
		return "how its draw reading is judged"
	case now.MinOn < e.MinOn:
		return "its minimum on time, shortened"
	case now.MinOff < e.MinOff:
		return "its minimum off time, shortened"
	case !stopsTighter(e, now):
		return "its limit on stops, loosened"
	case now.ChargePointID != e.ChargePointID:
		return "the charge point id it admits"
	case now.PauseMethod != e.PauseMethod:
		return "its pause method"
	case now.Declared != e.Declared:
		return "what its device type declares"
	}
	return ""
}

// stopsTighter reports whether now limits stops at least as tightly as was
// does: no limit is the loosest, and a limit allows no more stops in no
// shorter a period.
func stopsTighter(was, now Entry) bool {
	switch {
	case was.MaxStops == 0:
		return true
	case now.MaxStops == 0:
		return false
	}
	return now.MaxStops <= was.MaxStops && now.StopPeriod >= was.StopPeriod
}
