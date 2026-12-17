package commission

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
)

// The classes of a change a proposal carries.
const (
	// ClassCharacteristic is a value that says how the installed device
	// behaves: a response time, a resolution or an on draw.
	ClassCharacteristic = "characteristic"
	// ClassTightens is a limit the proposal raises, only ever in the
	// tightening direction, so the new resolution leaves it a whole multiple.
	ClassTightens = "limit-tightens"
)

// Proposal is the one change to a load's entry in the installation
// configuration that a check's or a deferred measurement's characteristic
// mismatches resolve together. It is bound to a fingerprint of the
// configuration, and the profiles it names, that its measurement ran against,
// and it never loosens a limit or protection
// (REQ-COMMISSIONING-CHECK-001.C4, DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH).
type Proposal struct {
	// ID is the proposal's identity, which the adopt command takes.
	ID string `json:"id"`
	// Load is the load whose entry it changes.
	Load string `json:"load"`
	// Fingerprint is that of the configuration it was measured against.
	Fingerprint string `json:"fingerprint"`
	// Changes are the values it would change.
	Changes []Change `json:"changes"`
}

// Change is one value of a load's entry a proposal would change.
type Change struct {
	// Path is the key of the value in the load's entry.
	Path string `json:"path"`
	// Current and Proposed are the value as the entry states it now, or as
	// its device type declares it where it does not, and as proposed, each
	// written as the configuration writes it.
	Current  string `json:"current"`
	Proposed string `json:"proposed"`
	// Class is whether the value is a characteristic or a limit it only
	// tightens.
	Class string `json:"class"`
	// Measurement says in words the measurement that supports it.
	Measurement string `json:"measurement"`
}

// Fault is a mismatch that no change to the configuration resolves: the device
// or its wiring must be fixed (REQ-COMMISSIONING-CHECK-001.C4).
type Fault struct {
	// Kind is the kind of the finding it is about and Step the step, from 1,
	// or zero where it is about none.
	Kind string `json:"kind"`
	Step int    `json:"step,omitempty"`
	// Statement says that no configuration change resolves it.
	Statement string `json:"statement"`
}

// Basis is what a proposal is judged against beyond the record: the
// configuration it is bound to and the limits a valid configuration holds.
type Basis struct {
	// Fingerprint is that of the configuration the check ran against.
	Fingerprint string
	// Watts is whether the load is commanded in watts, OnOff whether it has
	// one level, its on draw.
	Watts, OnOff bool
	// WPerUnit is how many watts one unit of the load's command is: one for
	// a load commanded in watts, the voltage the check judged at for amps.
	WPerUnit float64
	// Ceiling is the most the load can be commanded in its command unit
	// before it is rounded down to a whole step.
	Ceiling float64
	// Refusal is why the configuration's own strict validation would refuse
	// the load's entry with the candidate values set, or "" where it would
	// pass: the one judge of every value proposed, so no rule is restated
	// here (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH). Nil judges
	// nothing.
	Refusal func(Candidate) string
}

// Candidate is the values a proposal would set on the load's entry; a zero
// value leaves the entry's own.
type Candidate struct {
	ResponseTime             time.Duration
	Resolution, StepA, Floor float64
}

// RefusalFrom is the judge of a candidate for the named load: the
// configuration's strict validation of its entry with the candidate's values
// set (judge is [load.Interface.RefusalOf]
// of the installation).
func RefusalFrom(judge func(name string, edit func(*config.Load)) string, name string) func(Candidate) string {
	return func(c Candidate) string {
		return judge(name, func(e *config.Load) {
			if c.ResponseTime > 0 {
				e.ResponseTime = c.ResponseTime
			}
			if c.Resolution > 0 {
				e.Resolution = c.Resolution
			}
			if c.StepA > 0 {
				e.StepA = c.StepA
			}
			if c.Floor > 0 {
				e.Floor = c.Floor
			}
		})
	}
}

// basisOf is the basis of a proposal for the named load, as the check or the
// finisher judged it at cfg.
func basisOf(p *load.Path, name string, l config.Load, cfg core.Config) Basis {
	b := Basis{Fingerprint: p.Fingerprint(), Watts: l.Declaration.Unit == device.Watts, OnOff: cfg.Kind == core.KindOnOff,
		WPerUnit: 1,
		Refusal:  RefusalFrom(p.RefusalOf, name)}
	if !b.Watts && l.StepA > 0 {
		b.WPerUnit = cfg.StepW() / l.StepA
	}
	b.Ceiling, _ = p.CommandCeiling(name)
	return b
}

// refused is the reason the configuration's strict validation would refuse c.
func (b Basis) refused(c Candidate) string {
	if b.Refusal == nil {
		return ""
	}
	return b.Refusal(c)
}

const noConfigChange = "no change to the installation configuration resolves it without loosening a limit or protection: the device or its wiring must be fixed"

// Propose classifies each finding of the record: a response time, a resolution
// or (for an on/off load) an on draw the device does not meet is resolved by
// the one proposal that joins them, each value the most demanding measured,
// rounded up, with no margin; every other kind of finding is a fault. A check
// that did not complete (not ready, or interrupted) is an incomplete check and
// carries neither. A resolution or on draw no valid configuration can hold
// under the hard limit is a fault too.
func Propose(name string, rec Record, b Basis) (*Proposal, []Fault) {
	for _, f := range rec.Findings {
		if f.Kind == KindNotReady || f.Kind == KindInterrupted {
			return nil, nil
		}
	}
	var (
		faults   []Fault
		slowest  time.Duration
		gap      float64 // the largest, in the load's command unit
		onDrawW  float64
		coarse   []Finding
		slowStep int
		slowSeen bool
	)
	for _, f := range rec.Findings {
		switch f.Kind {
		case KindSlowResponse:
			if !slowSeen {
				slowSeen, slowStep = true, f.Step
			}
			if f.ReachedAfter > Duration(slowest) {
				slowest, slowStep = time.Duration(f.ReachedAfter), f.Step
			}
		case KindCoarseResolution:
			coarse = append(coarse, f)
			if b.OnOff {
				onDrawW = math.Max(onDrawW, f.MeasuredW)
			} else if exp, ok := expectedAt(rec, f.Step); ok && b.WPerUnit > 0 {
				gap = math.Max(gap, math.Abs(exp-f.MeasuredW)/b.WPerUnit)
			}
		default:
			faults = append(faults, Fault{Kind: f.Kind, Step: f.Step, Statement: noConfigChange})
		}
	}
	var changes []Change
	slowChanged := false
	if slowSeen && !(slowest > time.Duration(rec.Entry.ResponseTime)) {
		// No slow finding exceeds the response time the entry states, so none
		// has a change that resolves it: a mismatch left without proposal is a
		// fault (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH).
		faults = append(faults, Fault{Kind: KindSlowResponse, Step: slowStep, Statement: "the response time measured is no longer than the entry's, so the finding has no change that resolves it; " + noConfigChange})
	} else if slowSeen {
		if why := b.refused(Candidate{ResponseTime: slowest}); why != "" {
			faults = append(faults, Fault{Kind: KindSlowResponse, Step: slowStep, Statement: "a response time of " + slowest.String() + " would be refused by validation: " + why + "; " + noConfigChange})
		} else {
			slowChanged = true
			changes = append(changes, Change{Path: "response_time", Current: time.Duration(rec.Entry.ResponseTime).String(), Proposed: slowest.String(),
				Class: ClassCharacteristic, Measurement: fmt.Sprintf("step %d: the load reached the commanded level only %s after the command", slowStep, slowest)})
		}
	}
	if len(coarse) > 0 {
		cs, fs, cand := resolutionChanges(rec, b, coarse, gap, onDrawW)
		if slowChanged && len(cs) > 0 {
			// Each value passed alone; the entry they make together is judged
			// too, so a rule coupling them cannot let a proposal through that
			// adoption would refuse (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH).
			cand.ResponseTime = slowest
			if why := b.refused(cand); why != "" {
				st := "the response time and the resolution or on draw proposed together would be refused by validation: " + why + "; " + noConfigChange
				faults = append(faults, Fault{Kind: KindSlowResponse, Step: slowStep, Statement: st},
					Fault{Kind: coarse[0].Kind, Step: coarse[0].Step, Statement: st})
				changes, cs = nil, nil
			}
		}
		changes, faults = append(changes, cs...), append(faults, fs...)
	}
	if len(changes) == 0 {
		return nil, faults
	}
	return &Proposal{ID: proposalID(name, rec, b.Fingerprint, changes), Load: name, Fingerprint: b.Fingerprint, Changes: changes}, faults
}

// expectedAt is the level the step numbered n was to settle at.
func expectedAt(rec Record, n int) (float64, bool) {
	if n < 1 || n > len(rec.Steps) {
		return 0, false
	}
	return rec.Steps[n-1].ExpectedW, true
}

// resolutionChanges is what the coarse findings resolve, or the faults they
// are where no valid configuration can hold the value measured.
func resolutionChanges(rec Record, b Basis, coarse []Finding, gap, onDrawW float64) ([]Change, []Fault, Candidate) {
	fail := func(why string) ([]Change, []Fault, Candidate) {
		// One fault says it for every coarse finding: they are one mismatch of
		// the device.
		return nil, []Fault{{Kind: coarse[0].Kind, Step: coarse[0].Step, Statement: why + "; " + noConfigChange}}, Candidate{}
	}
	if b.OnOff {
		w := math.Ceil(onDrawW - eps)
		switch {
		case !(w > 0):
			return fail("the load drew no power when commanded on")
		case math.Abs(w-rec.Entry.Floor) <= eps:
			return fail("the on draw measured is the one the entry already states, so the finding has no change that resolves it")
		}
		if why := b.refused(Candidate{Floor: w}); why != "" {
			return fail(fmt.Sprintf("an on draw of %s W would be refused by validation: %s", num(w), why))
		}
		return []Change{{Path: "on_draw_w", Current: num(rec.Entry.Floor), Proposed: num(w), Class: ClassCharacteristic,
			Measurement: fmt.Sprintf("the load drew %s W when commanded on", num(onDrawW))}}, nil, Candidate{Floor: w}
	}
	suffix, grain := "_a", 0.01
	if b.Watts {
		suffix, grain = "_w", 1
	}
	res := roundUp(gap, grain)
	if !(res > rec.Entry.Resolution+eps) {
		// Findings the entry's resolution already covers are still a mismatch
		// the proposal rules leave unresolved: none is reported silently
		// (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH).
		return fail("the settled levels are no coarser than the entry's resolution, so the finding has no change that resolves it")
	}
	step, floor := rec.Entry.StepA, rec.Entry.Floor
	newStep := step
	if b.Watts {
		step, newStep = rec.Entry.Resolution, res
	} else if !multipleOf(step, res) {
		newStep = ceilMultiple(step, res)
	}
	newFloor := floor
	if !multipleOf(floor, newStep) {
		newFloor = ceilMultiple(floor, newStep)
	}
	top := math.Floor(b.Ceiling/newStep+eps) * newStep
	if newFloor > b.Ceiling+eps || newFloor+newStep > top+eps {
		return fail(fmt.Sprintf("a resolution of %s%s leaves no whole step above the floor within the load's hard limit", num(res), unitOf(b)))
	}
	if why := b.refused(Candidate{Resolution: res, StepA: newStep, Floor: newFloor}); why != "" {
		return fail(fmt.Sprintf("a resolution of %s%s would be refused by validation: %s", num(res), unitOf(b), why))
	}
	cs := []Change{{Path: "resolution" + suffix, Current: num(rec.Entry.Resolution), Proposed: num(res), Class: ClassCharacteristic,
		Measurement: fmt.Sprintf("the load settled up to %s%s from the commanded level", num(gap), unitOf(b))}}
	why := fmt.Sprintf("a whole multiple of the proposed resolution of %s%s", num(res), unitOf(b))
	if !b.Watts && newStep != step {
		cs = append(cs, Change{Path: "step_a", Current: num(step), Proposed: num(newStep), Class: ClassTightens, Measurement: "the step raised to the next multiple: " + why})
	}
	if newFloor != floor {
		cs = append(cs, Change{Path: "floor" + suffix, Current: num(floor), Proposed: num(newFloor), Class: ClassTightens, Measurement: "the floor raised to the next multiple: " + why})
	}
	return cs, nil, Candidate{Resolution: res, StepA: newStep, Floor: newFloor}
}

func unitOf(b Basis) string {
	if b.Watts {
		return " W"
	}
	return " A"
}

// roundUp is x rounded up to a whole multiple of grain, a figure that is
// already one within rounding error staying as it is.
func roundUp(x, grain float64) float64 {
	return round6(math.Ceil(x/grain-1e-9) * grain)
}

func multipleOf(x, of float64) bool {
	k := x / of
	return math.Abs(k-math.Round(k)) <= 1e-9
}

func ceilMultiple(x, of float64) float64 { return round6(math.Ceil(x/of-1e-9) * of) }

func round6(x float64) float64 { return math.Round(x*1e6) / 1e6 }

func num(x float64) string { return strconv.FormatFloat(round6(x), 'f', -1, 64) }

// proposalID is a short identity a person can type, one for the load, the
// configuration it is bound to, the check it was made from and what it
// changes, so a replacement made of other findings has another.
func proposalID(name string, rec Record, fingerprint string, cs []Change) string {
	h := sha256.New()
	h.Write([]byte(fmt.Sprintf("%s\x00%s\x00%d", name, fingerprint, rec.CheckedAt.UnixNano())))
	for _, c := range cs {
		h.Write([]byte(fmt.Sprintf("\x00%s=%s", c.Path, c.Proposed)))
	}
	return "p-" + hex.EncodeToString(h.Sum(nil))[:10]
}

// AdoptCommand is the command that adopts a proposal on the configuration
// file at path.
func AdoptCommand(path, id string) string { return "solcharge adopt " + path + " " + id }

// Notice names the proposal, with what it changes and the command that adopts
// it.
func (p Proposal) Notice(path string) string {
	var keys []string
	for _, c := range p.Changes {
		keys = append(keys, c.Path)
	}
	return fmt.Sprintf("proposal %s would change %s; to adopt it run: %s", p.ID, strings.Join(keys, ", "), AdoptCommand(path, p.ID))
}
