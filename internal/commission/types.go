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
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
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
	// Proposal is the one change to the load's entry that the findings a
	// device characteristic resolves call for, bound to the configuration the
	// check ran against; absent where there is none, and replaced by each later
	// check or deferred measurement of the load.
	Proposal *Proposal `json:"proposal,omitempty"`
	// Faults are the findings no configuration change resolves, each with a
	// statement saying so; none for an incomplete check.
	Faults []Fault `json:"faults,omitempty"`
	// Adopted is the outcome of the latest adoption of a proposal of the load:
	// the proposal is then no longer pending, and the load is checked again
	// before it is controlled on the adopted values; replaced by the next
	// adoption.
	Adopted *Adopted `json:"adopted,omitempty"`
}

// Adopted is the outcome of an adopted proposal.
type Adopted struct {
	// Proposal is the identity of the proposal adopted and At when it was.
	Proposal string    `json:"proposal"`
	At       time.Time `json:"at"`
	// Changes are the values written to the load's entry.
	Changes []Change `json:"changes"`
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
	// whether they agree within the configured tolerance. SiteCompared is
	// whether the two were compared at all: a step that changed nothing to
	// compare, or whose grid measurement never arrived, was not, and
	// SiteAgrees then says nothing.
	LoadChangeW  float64 `json:"load_change_w"`
	SiteChangeW  float64 `json:"site_change_w"`
	SiteCompared bool    `json:"site_compared"`
	SiteAgrees   bool    `json:"site_agrees"`
	// MeasuredAt is when the reading MeasuredW is was taken, set only on a
	// step the running system observed after the check ended; the check's own
	// steps carry the record's checked time instead.
	MeasuredAt time.Time `json:"measured_at,omitzero"`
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
	// Compared is whether the two were compared: a load whose declaration
	// says it reports no energy, or whose draw was not measured for long
	// enough to integrate, was not, and Agrees then says nothing.
	ReportedWh   float64 `json:"reported_wh"`
	IntegratedWh float64 `json:"integrated_wh"`
	Compared     bool    `json:"compared"`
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
	KindNotStopped       = "not-stopped"
	KindRunState         = "run-state-disagrees"
	KindProgress         = "progress-disagrees"
	KindProgressStuck    = "progress-did-not-move"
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
	// ReachedAfter, for a slow response, is how long after the command the
	// load reached the commanded level, rounded up to the second.
	ReachedAfter Duration `json:"reached_after,omitempty"`
	// Message says it in plain words.
	Message string `json:"message"`
	// advice is the end of Message that says what to change for the finding,
	// empty for none. A simulation's report leaves it out.
	advice string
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
	// Profile is the content of the device profile the load selects, nil for
	// a load of a compiled driver. A pass covers what the profile says, so an
	// edit to it is a change to every load that selects it
	// (REQ-COMMISSIONING-VALIDITY-001.C2, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
	Profile *Profile `json:"profile,omitempty"`
}

// Profile is the parsed content of a device profile as one load selects it: its
// declaration's items, where each value is found, its unit and scale, what each
// state means, and how the device is commanded and its fail-safe refreshed. It
// is the content as parsed, so an edit that leaves it unchanged, such as to a
// comment, does not change it.
type Profile struct {
	Name      string `json:"name"`
	BaseTopic string `json:"base_topic,omitempty"`
	// Declaration is what the profile's declaration says that an edit may only
	// tighten; the rest of the declaration and the roles are compared whole.
	Declaration     ProfileDeclaration `json:"declaration"`
	Shape           string             `json:"shape"`
	Unit            string             `json:"unit"`
	Reports         []string           `json:"reports,omitempty"`
	ProgressUnit    string             `json:"progress_unit,omitempty"`
	AlwaysAvailable bool               `json:"always_available,omitempty"`
	Alternative     bool               `json:"alternative,omitempty"`
	Variants        []ProfileVariant   `json:"variants,omitempty"`
	Roles           []ProfileRole      `json:"roles,omitempty"`
}

// ProfileDeclaration is the part of a profile's declaration whose items may
// change in the tightening direction without withdrawing a pass: a lower
// maximum, a higher minimum, a shorter fail-safe time, a lower fail-safe level
// and longer protections (REQ-COMMISSIONING-VALIDITY-001.C2). A response time
// or resolution changed in either direction is a change.
type ProfileDeclaration struct {
	Min          float64  `json:"min"`
	Max          float64  `json:"max"`
	Resolution   float64  `json:"resolution"`
	ResponseTime Duration `json:"response_time"`
	FailSafeTime Duration `json:"fail_safe_time"`
	FailSafeMax  float64  `json:"fail_safe_max"`
	MinOn        Duration `json:"min_on"`
	MinOff       Duration `json:"min_off"`
	MaxStops     int      `json:"max_stops"`
	StopPeriod   Duration `json:"stop_period"`
}

// ProfileVariant is one variant of a profile's declaration.
type ProfileVariant struct {
	Name     string  `json:"name"`
	NominalV float64 `json:"nominal_v"`
	MinV     float64 `json:"min_v"`
	MaxV     float64 `json:"max_v"`
}

// ProfileRole is where one value of a profile is found and how it is read or
// sent.
type ProfileRole struct {
	Role       string         `json:"role"`
	Topic      string         `json:"topic"`
	Field      string         `json:"field,omitempty"`
	Unit       string         `json:"unit,omitempty"`
	Scale      float64        `json:"scale,omitempty"`
	States     []ProfileState `json:"states,omitempty"`
	OnPayload  string         `json:"on_payload,omitempty"`
	OffPayload string         `json:"off_payload,omitempty"`
	Payload    string         `json:"payload,omitempty"`
}

// ProfileState is what one payload value of a state role means.
type ProfileState struct {
	Value   string `json:"value"`
	Meaning string `json:"meaning"`
}

// profileOf is the content of the profile load l selects, nil for a load that
// selects none.
func profileOf(l config.Load) *Profile {
	if l.Profile == "" {
		return nil
	}
	d := l.Declaration
	p := &Profile{Name: l.Profile, BaseTopic: l.BaseTopic, Shape: string(d.Shape), Unit: string(d.Unit),
		ProgressUnit: d.ProgressUnit, AlwaysAvailable: d.AlwaysAvailable, Alternative: d.Alternative,
		Declaration: ProfileDeclaration{Min: d.Min, Max: d.Max, Resolution: d.Resolution, ResponseTime: Duration(d.ResponseTime)}}
	if f := d.FailSafe; f != nil {
		p.Declaration.FailSafeTime, p.Declaration.FailSafeMax = Duration(f.After), f.MaxLevel
	}
	if pr := d.Protections; pr != nil {
		p.Declaration.MinOn, p.Declaration.MinOff = Duration(pr.MinOn), Duration(pr.MinOff)
		p.Declaration.MaxStops, p.Declaration.StopPeriod = pr.MaxStops, Duration(pr.StopPeriod)
	}
	for _, rs := range [][]device.Report{d.States, d.Measurements} {
		for _, r := range rs {
			p.Reports = append(p.Reports, fmt.Sprintf("%s=%t", r.Name, r.Reported))
		}
	}
	sort.Strings(p.Reports)
	for _, v := range d.Variants {
		p.Variants = append(p.Variants, ProfileVariant{Name: v.Name, NominalV: v.NominalV, MinV: v.MinV, MaxV: v.MaxV})
	}
	for role, r := range l.Roles {
		pr := ProfileRole{Role: role, Topic: r.Topic, Field: r.Field, Unit: r.Unit, Scale: r.Scale,
			OnPayload: r.OnPayload, OffPayload: r.OffPayload, Payload: r.Payload}
		for v, m := range r.States {
			pr.States = append(pr.States, ProfileState{Value: v, Meaning: m})
		}
		sort.Slice(pr.States, func(i, j int) bool { return pr.States[i].Value < pr.States[j].Value })
		p.Roles = append(p.Roles, pr)
	}
	sort.Slice(p.Roles, func(i, j int) bool { return p.Roles[i].Role < p.Roles[j].Role })
	return p
}

// changedTo says, in plain words, what in now is a change from p other than
// tightening the declaration, or "" where the content is the same, or differs
// only in the declaration's tightening direction. A profile and none, or one
// profile and another, is a change.
func (p *Profile) changedTo(now *Profile) string {
	const lead = "the device profile it selects changed"
	switch {
	case p == nil && now == nil:
		return ""
	case p == nil || now == nil:
		return lead
	}
	if what := p.Declaration.loosenedBy(now.Declaration); what != "" {
		return lead + ": " + what
	}
	a, b := *p, *now
	a.Declaration, b.Declaration = ProfileDeclaration{}, ProfileDeclaration{}
	x, errX := json.Marshal(a)
	y, errY := json.Marshal(b)
	if errX != nil || errY != nil || !bytes.Equal(x, y) {
		return lead
	}
	return ""
}

// loosenedBy says what in now is a change from d other than tightening.
func (d ProfileDeclaration) loosenedBy(now ProfileDeclaration) string {
	switch {
	case now.Max > d.Max:
		return fmt.Sprintf("its maximum, raised from %g to %g", d.Max, now.Max)
	case now.Min < d.Min:
		return fmt.Sprintf("its minimum, lowered from %g to %g", d.Min, now.Min)
	case protectionRemoved(float64(d.FailSafeTime), float64(now.FailSafeTime)):
		return "its fail-safe time, removed"
	case now.FailSafeTime > d.FailSafeTime && d.FailSafeTime != 0:
		return fmt.Sprintf("its fail-safe time, lengthened from %s to %s", time.Duration(d.FailSafeTime), time.Duration(now.FailSafeTime))
	case failSafeLevelRaised(d.FailSafeTime, d.FailSafeMax, now.FailSafeMax):
		return fmt.Sprintf("its fail-safe level, raised from %g to %g", d.FailSafeMax, now.FailSafeMax)
	case now.MinOn < d.MinOn:
		return "its minimum on time, shortened"
	case now.MinOff < d.MinOff:
		return "its minimum off time, shortened"
	case !stopsTighter(Entry{MaxStops: d.MaxStops, StopPeriod: d.StopPeriod}, Entry{MaxStops: now.MaxStops, StopPeriod: now.StopPeriod}):
		return "its limit on stops, loosened"
	case now.Resolution != d.Resolution:
		return fmt.Sprintf("its resolution, changed from %g to %g", d.Resolution, now.Resolution)
	case now.ResponseTime != d.ResponseTime:
		return fmt.Sprintf("its response time, changed from %s to %s", time.Duration(d.ResponseTime), time.Duration(now.ResponseTime))
	}
	return ""
}

// Declared is what a device type declares that a check compares against.
type Declared struct {
	Min          float64  `json:"min"`
	Max          float64  `json:"max"`
	Resolution   float64  `json:"resolution"`
	ResponseTime Duration `json:"response_time"`
	FailSafeTime Duration `json:"fail_safe_time"`
	FailSafeMax  float64  `json:"fail_safe_max"`
	// ProgressUnit is the unit of the progress the device type declares it
	// reports, empty for a device that reports none.
	ProgressUnit string `json:"progress_unit,omitempty"`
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
			ResponseTime: Duration(l.Declaration.ResponseTime), ProgressUnit: l.Declaration.ProgressUnit},
		Profile: profileOf(l),
	}
	if f := l.Declaration.FailSafe; f != nil {
		e.Declared.FailSafeTime, e.Declared.FailSafeMax = Duration(f.After), f.MaxLevel
	}
	return e
}

// ChangedFrom says, in plain words, what in now is a change from e other than
// tightening, or "" where every field of e is equal in now or changed only in
// the tightening direction: a lower hard limit, a shorter fail-safe time, a
// raised floor, and tighter protections, and, of what its device type declares,
// a lower maximum, a higher minimum, a shorter fail-safe time and a lower
// fail-safe level. A response time or resolution changed in either direction
// is a change: it is what the pass saw the device follow. So is any change to
// the content of the device profile the load selects, other than those of its
// declaration that only tighten it. The comparison is always against e, the
// values at pass time (REQ-COMMISSIONING-VALIDITY-001.C2).
func (e Entry) ChangedFrom(now Entry) string {
	// An edit to the device profile the load selects is a change to the load
	// whichever item of its entry it moves, so it is named first.
	if what := e.Profile.changedTo(now.Profile); what != "" {
		return what
	}
	switch {
	case now.Variant != e.Variant:
		return "its variant"
	case now.HardLimitA > e.HardLimitA:
		return fmt.Sprintf("its hard limit, raised from %g A to %g A", e.HardLimitA, now.HardLimitA)
	case protectionRemoved(float64(e.FailSafeAfter), float64(now.FailSafeAfter)):
		return "its fail-safe time, removed"
	case now.FailSafeAfter > e.FailSafeAfter && e.FailSafeAfter != 0:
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
	}
	if what := e.Declared.loosenedBy(now.Declared); what != "" {
		return what
	}
	return ""
}

// loosenedBy says in plain words what in now is a change from d other than
// tightening, or "" where every item is equal or changed only in the
// tightening direction: a lower maximum, a higher minimum, a shorter fail-safe
// time and a lower fail-safe level tighten. A response time or resolution
// changed in either direction is a change, as it is what the pass saw the
// device follow (REQ-COMMISSIONING-VALIDITY-001.C2).
func (d Declared) loosenedBy(now Declared) string {
	switch {
	case now.Max > d.Max:
		return fmt.Sprintf("what its device type declares: its maximum, raised from %g to %g", d.Max, now.Max)
	case now.Min < d.Min:
		return fmt.Sprintf("what its device type declares: its minimum, lowered from %g to %g", d.Min, now.Min)
	case protectionRemoved(float64(d.FailSafeTime), float64(now.FailSafeTime)):
		return "what its device type declares: its fail-safe time, removed"
	case now.FailSafeTime > d.FailSafeTime && d.FailSafeTime != 0:
		return fmt.Sprintf("what its device type declares: its fail-safe time, lengthened from %s to %s", time.Duration(d.FailSafeTime), time.Duration(now.FailSafeTime))
	case failSafeLevelRaised(d.FailSafeTime, d.FailSafeMax, now.FailSafeMax):
		return fmt.Sprintf("what its device type declares: its fail-safe level, raised from %g to %g", d.FailSafeMax, now.FailSafeMax)
	case now.Resolution != d.Resolution:
		return fmt.Sprintf("what its device type declares: its resolution, changed from %g to %g", d.Resolution, now.Resolution)
	case now.ResponseTime != d.ResponseTime:
		return fmt.Sprintf("what its device type declares: its response time, changed from %s to %s", time.Duration(d.ResponseTime), time.Duration(now.ResponseTime))
	}
	return ""
}

// protectionRemoved reports whether a protection item the declaration held (a
// non-zero time or stop limit: zero is "none declared", never the tightest) is
// absent in now. It is not used for the fail-safe level, whose zero is the
// tightest level. Removing a protection is a loosening whichever way the number moves, and
// adding one is tightening (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
func protectionRemoved(was, now float64) bool { return was != 0 && now == 0 }

// failSafeLevelRaised reports whether the fail-safe level rose while the
// declaration held a fail-safe. The fail-safe's presence is its time, so a level
// of 0 (the tightest, device off) is a level like any other: any rise loosens,
// any fall tightens, and with no fail-safe held the level is not judged (adding
// one is tightening, removing its time is caught as a removed protection;
// REQ-COMMISSIONING-VALIDITY-001.C2, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
func failSafeLevelRaised(wasTime Duration, was, now float64) bool {
	return wasTime != 0 && now > was
}

// stopsTighter reports whether now limits stops at least as tightly as was
// does: no limit is the loosest, and a limit allows no more stops in no
// shorter a period.
func stopsTighter(was, now Entry) bool {
	switch {
	case was.MaxStops == 0:
		return true
	case protectionRemoved(float64(was.MaxStops), float64(now.MaxStops)):
		return false
	}
	return now.MaxStops <= was.MaxStops && now.StopPeriod >= was.StopPeriod
}
