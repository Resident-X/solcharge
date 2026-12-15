package realdays

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"strings"
	"time"
)

// The recording format is a file of JSON Lines, optionally gzip-compressed
// (a name ending .jsonl or .jsonl.gz), one measurement per line, in the order
// received. A line is a JSON object with exactly these members:
//
//	received  the time the system received the measurement, RFC 3339, required
//	source    the time the source stamped on it, RFC 3339, or null when it has none
//	role      "site" for a measurement of the site, "load" for a controlled load's draw
//	name      the site measurement ("grid", "pv", "battery" or "voltage") or the load's name
//	origin    "real" for a measurement taken at the site, "simulated" for the draw of a simulated load
//	value     the reading in watts (volts for "voltage"), or null when it is missing
//
// A missing value is null, never zero; a line with no value member is a missing value too, as null. A site measurement is always real: a
// simulated device's draw is a load line with origin "simulated", kept apart
// from what the site measured. An unknown member, a value of another type, a
// role, name or origin not listed, lines out of order of receipt and a file
// with no line are errors naming the line.
const (
	RoleSite = "site"
	RoleLoad = "load"

	OriginReal      = "real"
	OriginSimulated = "simulated"

	NameGrid    = "grid"
	NamePV      = "pv"
	NameBattery = "battery"
	NameVoltage = "voltage"
)

// Measurement is one line of a recording. A missing value is NaN, and a
// source time the recording lacks is the zero time.
type Measurement struct {
	Received, Source time.Time
	Role, Name       string
	Origin           string
	Value            float64
}

type recordingLine struct {
	Received *time.Time `json:"received"`
	Source   *time.Time `json:"source"`
	Role     string     `json:"role"`
	Name     string     `json:"name"`
	Origin   string     `json:"origin"`
	Value    *float64   `json:"value"`
}

// ReadRecording reads one recording, gzip-compressed or not.
func ReadRecording(r io.Reader) ([]Measurement, error) {
	br := bufio.NewReader(r)
	if magic, _ := br.Peek(2); bytes.Equal(magic, []byte{0x1f, 0x8b}) {
		zr, err := gzip.NewReader(br)
		if err != nil {
			return nil, fmt.Errorf("not a readable recording: %w", err)
		}
		defer func() { _ = zr.Close() }() // read-only reader: nothing to flush
		br = bufio.NewReader(zr)
	}
	var out []Measurement
	for line := 1; ; line++ {
		raw, err := br.ReadBytes('\n')
		if len(bytes.TrimSpace(raw)) > 0 {
			m, perr := parseLine(raw)
			if perr != nil {
				return nil, fmt.Errorf("line %d: %w", line, perr)
			}
			if n := len(out); n > 0 && m.Received.Before(out[n-1].Received) {
				return nil, fmt.Errorf("line %d: received %s is before the line above it", line, m.Received.UTC().Format(time.RFC3339Nano))
			}
			out = append(out, m)
		}
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
	}
	if len(out) == 0 {
		return nil, errors.New("no measurement")
	}
	return out, nil
}

// ValidPrefix is the length of the longest prefix of data made only of whole
// newline-terminated lines that [ReadRecording] accepts (each line parses and
// none is received before the one above it), and whether the prefix holds a
// real grid measurement. A last line with no newline is not whole, however
// well it parses, so a later append can never fuse two lines
// (REQ-SITE-RECORDER-001.C1).
func ValidPrefix(data []byte) (keep int, hasGrid bool) {
	var prev time.Time
	n := 0
	for {
		i := bytes.IndexByte(data[n:], '\n')
		if i < 0 {
			return keep, hasGrid
		}
		raw := data[n : n+i+1]
		n += i + 1
		if len(bytes.TrimSpace(raw)) > 0 {
			m, err := parseLine(raw)
			if err != nil || m.Received.Before(prev) {
				return keep, hasGrid
			}
			prev = m.Received
			if m.Role == RoleSite && m.Name == NameGrid {
				hasGrid = true
			}
		}
		keep = n
	}
}

func parseLine(raw []byte) (Measurement, error) {
	var l recordingLine
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&l); err != nil {
		return Measurement{}, err
	}
	if dec.More() {
		return Measurement{}, errors.New("more than one object")
	}
	if l.Received == nil {
		return Measurement{}, errors.New("no received time")
	}
	m := Measurement{Received: *l.Received, Role: l.Role, Name: l.Name, Origin: l.Origin, Value: math.NaN()}
	if l.Source != nil {
		m.Source = *l.Source
	}
	if l.Value != nil {
		if math.IsNaN(*l.Value) || math.IsInf(*l.Value, 0) {
			return Measurement{}, errors.New("value is not a number")
		}
		m.Value = *l.Value
	}
	switch m.Origin {
	case OriginReal, OriginSimulated:
	default:
		return Measurement{}, fmt.Errorf("origin %q is neither %s nor %s", m.Origin, OriginReal, OriginSimulated)
	}
	switch m.Role {
	case RoleSite:
		switch m.Name {
		case NameGrid, NamePV, NameBattery, NameVoltage:
		default:
			return Measurement{}, fmt.Errorf("site measurement %q is not one of grid, pv, battery, voltage", m.Name)
		}
		if m.Origin != OriginReal {
			return Measurement{}, errors.New("a site measurement is always real: simulated draw is a load line")
		}
	case RoleLoad:
		if strings.TrimSpace(m.Name) == "" {
			return Measurement{}, errors.New("a load line has no load name")
		}
	default:
		return Measurement{}, fmt.Errorf("role %q is neither %s nor %s", m.Role, RoleSite, RoleLoad)
	}
	return m, nil
}

// Uncontrolled is the site's uncontrolled power at one grid measurement.
type Uncontrolled struct {
	Received, Source time.Time
	// GridW is the grid measurement; PowerW the grid power net of each real
	// load's latest draw at or before it, NaN (missing, never zero) when the
	// grid reading is missing or a real load named in the recording had not
	// reported a draw by then, or its latest draw is missing.
	GridW, PowerW float64
}

// UncontrolledPower derives the site's uncontrolled power at each real grid
// measurement, independently of the control recorded: the grid reading less
// each real load's latest draw at or before it (lines at the same time count
// in file order). A simulated load's draw never entered the site's meter, so
// it is not netted, and a real load with no draw yet leaves the power missing.
func UncontrolledPower(ms []Measurement) []Uncontrolled {
	loads := map[string]bool{}
	for _, m := range ms {
		if m.Role == RoleLoad && m.Origin == OriginReal {
			loads[m.Name] = true
		}
	}
	latest := map[string]float64{}
	var out []Uncontrolled
	for _, m := range ms {
		switch {
		case m.Role == RoleLoad && m.Origin == OriginReal:
			latest[m.Name] = m.Value
		case m.Role == RoleSite && m.Name == NameGrid:
			p := m.Value
			for name := range loads {
				d, ok := latest[name]
				if !ok {
					d = math.NaN()
				}
				p -= d
			}
			out = append(out, Uncontrolled{Received: m.Received, Source: m.Source, GridW: m.Value, PowerW: p})
		}
	}
	return out
}

// hasGrid reports whether the recording holds a real grid measurement.
func hasGrid(ms []Measurement) bool {
	for _, m := range ms {
		if m.Role == RoleSite && m.Name == NameGrid {
			return true
		}
	}
	return false
}

// EncodeLine is one measurement as one line of a recording, newline included:
// the inverse of what [ReadRecording] reads. A NaN or infinite value is
// written as a missing one, null, never zero, and a zero source time as null
// (REQ-SITE-RECORDER-001.C1). A line the reader would refuse is an error here.
func EncodeLine(m Measurement) ([]byte, error) {
	if m.Received.IsZero() {
		return nil, errors.New("no received time")
	}
	l := recordingLine{Received: &m.Received, Role: m.Role, Name: m.Name, Origin: m.Origin}
	if !m.Source.IsZero() {
		l.Source = &m.Source
	}
	if !math.IsNaN(m.Value) && !math.IsInf(m.Value, 0) {
		l.Value = &m.Value
	}
	b, err := json.Marshal(struct {
		Received time.Time  `json:"received"`
		Source   *time.Time `json:"source"`
		Role     string     `json:"role"`
		Name     string     `json:"name"`
		Origin   string     `json:"origin"`
		Value    *float64   `json:"value"`
	}{m.Received, l.Source, l.Role, l.Name, l.Origin, l.Value})
	if err != nil {
		return nil, err
	}
	b = append(b, '\n')
	if _, err := parseLine(b); err != nil {
		return nil, err
	}
	return b, nil
}
