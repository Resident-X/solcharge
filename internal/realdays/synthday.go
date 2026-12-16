package realdays

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"time"
)

// A synthetic day is the released artefact's simulated day recorded as what
// it took in, what it sent and what it counted: one JSON line per decision
// instant after a first line that carries the tuning the day ran with. It is
// written and read here so the artefact's release tests and the predecessor
// comparison both read one format (DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS).
// The recording holds simulated data only: readings, times and totals, never a
// name, address or identifier.

// DayTuning is the tuning the day ran with, as plain numbers, so the
// predecessor's parameters can be mapped from it field by field.
type DayTuning struct {
	GridFreshness     time.Duration `json:"grid_freshness"`
	DrawFreshness     time.Duration `json:"draw_freshness"`
	SmoothWindow      time.Duration `json:"smooth_window"`
	MaxGap            time.Duration `json:"max_gap"`
	ExportMarginW     float64       `json:"export_margin_w"`
	HysteresisA       float64       `json:"hysteresis_a"`
	StartTime         time.Duration `json:"start_time"`
	EvidencePerA      time.Duration `json:"evidence_per_a"`
	EvidenceMin       time.Duration `json:"evidence_min"`
	EvidenceFull      time.Duration `json:"evidence_full"`
	FloorHoldImportWh float64       `json:"floor_hold_import_wh"`
	FloorHoldTime     time.Duration `json:"floor_hold_time"`
	MinOffHold        time.Duration `json:"min_off_hold"`
	DecisionBound     time.Duration `json:"decision_bound"`
	FloorW            float64       `json:"floor_w"`
	MaxW              float64       `json:"max_w"`
	VoltageV          float64       `json:"voltage_v"`
}

// DayTotals are the load's cumulative energy totals over the day, in
// watt-hours: from solar, from import, and in all.
type DayTotals struct {
	SolarWh  float64 `json:"solar_wh"`
	ImportWh float64 `json:"import_wh"`
	EnergyWh float64 `json:"energy_wh"`
}

// DayTick is one decision instant of the day.
type DayTick struct {
	At time.Time `json:"at"`
	// The site reading the decision rested on, and when it was received
	// (absent: none yet).
	GridW        float64    `json:"grid_w"`
	GridReceived *time.Time `json:"grid_received,omitempty"`
	// The load's own report: its measured draw and when it was received, and
	// whether it could take power, whether it ran, whether its link was up
	// (its link established at Link) and whether it had confirmed its
	// fail-safe.
	DrawW        float64    `json:"draw_w"`
	DrawReceived *time.Time `json:"draw_received,omitempty"`
	Available    bool       `json:"available"`
	Running      string     `json:"running"`
	Link         *time.Time `json:"link,omitempty"`
	FailSafe     bool       `json:"fail_safe"`
	// Restart marks the first decision after the artefact restarted.
	Restart bool `json:"restart,omitempty"`
	// The command sent: its power, whether it left the run state unchanged,
	// whether none was sent, the constraint that bound it and its reason.
	CommandW float64 `json:"command_w"`
	Keep     bool    `json:"keep,omitempty"`
	None     bool    `json:"none,omitempty"`
	Binding  string  `json:"binding"`
	Reason   string  `json:"reason,omitempty"`
	// Totals are the cumulative energy totals, given at the last decision
	// before the restart and at the last of the day.
	Totals *DayTotals `json:"totals,omitempty"`
}

// SyntheticDay is one recorded synthetic day.
type SyntheticDay struct {
	Tuning DayTuning
	Ticks  []DayTick
}

type dayLine struct {
	Tuning *DayTuning `json:"tuning,omitempty"`
	Tick   *DayTick   `json:"tick,omitempty"`
}

// WriteSyntheticDay writes the day as JSON lines: the tuning, then each decision.
func WriteSyntheticDay(w io.Writer, d SyntheticDay) error {
	enc := json.NewEncoder(w)
	if err := enc.Encode(dayLine{Tuning: &d.Tuning}); err != nil {
		return err
	}
	for i := range d.Ticks {
		if err := enc.Encode(dayLine{Tick: &d.Ticks[i]}); err != nil {
			return err
		}
	}
	return nil
}

// ReadSyntheticDay reads a day. An unknown member, a line with neither the tuning nor
// a decision, a second tuning, decisions out of time order, a non-finite
// number and a day with no decision are errors naming the line.
func ReadSyntheticDay(r io.Reader) (SyntheticDay, error) {
	var d SyntheticDay
	br := bufio.NewReader(r)
	haveTuning := false
	for line := 1; ; line++ {
		raw, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(raw)) > 0 {
			var l dayLine
			dec := json.NewDecoder(bytes.NewReader(raw))
			dec.DisallowUnknownFields()
			if derr := dec.Decode(&l); derr != nil {
				return SyntheticDay{}, fmt.Errorf("line %d: %w", line, derr)
			}
			switch {
			case l.Tuning != nil && l.Tick == nil:
				if haveTuning {
					return SyntheticDay{}, fmt.Errorf("line %d: a second tuning", line)
				}
				d.Tuning, haveTuning = *l.Tuning, true
			case l.Tick != nil && l.Tuning == nil:
				if !haveTuning {
					return SyntheticDay{}, fmt.Errorf("line %d: a decision before the tuning", line)
				}
				t := *l.Tick
				for _, v := range []float64{t.GridW, t.DrawW, t.CommandW} {
					if math.IsNaN(v) || math.IsInf(v, 0) {
						return SyntheticDay{}, fmt.Errorf("line %d: a value is not a number", line)
					}
				}
				if n := len(d.Ticks); n > 0 && t.At.Before(d.Ticks[n-1].At) {
					return SyntheticDay{}, fmt.Errorf("line %d: decision at %s is before the line above it", line, t.At.UTC().Format(time.RFC3339Nano))
				}
				d.Ticks = append(d.Ticks, t)
			default:
				return SyntheticDay{}, fmt.Errorf("line %d: neither the tuning nor one decision", line)
			}
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return SyntheticDay{}, err
		}
	}
	if len(d.Ticks) == 0 {
		return SyntheticDay{}, errors.New("no decision")
	}
	return d, nil
}

// FirstDifference names the first way two days differ, as the tick it is at
// (counting from one), its time, the member and both values, or "" when they
// are the same. A day that is a prefix of the other differs at the first tick
// it lacks.
func FirstDifference(want, got SyntheticDay) string {
	if want.Tuning != got.Tuning {
		return fmt.Sprintf("the tuning differs: recorded %+v, played %+v", want.Tuning, got.Tuning)
	}
	for i := 0; i < max(len(want.Ticks), len(got.Ticks)); i++ {
		switch {
		case i >= len(want.Ticks):
			return fmt.Sprintf("tick %d at %s: played, not in the recording", i+1, got.Ticks[i].At.UTC().Format(time.RFC3339Nano))
		case i >= len(got.Ticks):
			return fmt.Sprintf("tick %d at %s: recorded, not played", i+1, want.Ticks[i].At.UTC().Format(time.RFC3339Nano))
		}
		w, g := dayTickJSON(want.Ticks[i]), dayTickJSON(got.Ticks[i])
		if w != g && !sameTickWithinRounding(want.Ticks[i], got.Ticks[i]) {
			return fmt.Sprintf("tick %d at %s: recorded %s, played %s", i+1, want.Ticks[i].At.UTC().Format(time.RFC3339Nano), w, g)
		}
	}
	return ""
}

// totalsToleranceWh is how far apart two recordings of the same energy total may
// be and still agree: the last digits a platform's float arithmetic (fused
// multiply-add on arm64, not on amd64) decides, far under any energy the day
// accounts for (PER-MAINTAINER-001.C2).
const totalsToleranceWh = 1e-6

// sameTickWithinRounding reports whether two ticks are the same but for the
// platform's rounding of their energy totals; every other field must be equal.
func sameTickWithinRounding(a, b DayTick) bool {
	if (a.Totals == nil) != (b.Totals == nil) {
		return false
	}
	if a.Totals != nil {
		x, y := *a.Totals, *b.Totals
		if math.Abs(x.SolarWh-y.SolarWh) > totalsToleranceWh || math.Abs(x.ImportWh-y.ImportWh) > totalsToleranceWh || math.Abs(x.EnergyWh-y.EnergyWh) > totalsToleranceWh {
			return false
		}
	}
	a.Totals, b.Totals = nil, nil
	return dayTickJSON(a) == dayTickJSON(b)
}

func dayTickJSON(t DayTick) string {
	b, _ := json.Marshal(t) // numbers, times and words: cannot fail
	return string(b)
}
