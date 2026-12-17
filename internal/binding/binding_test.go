package binding

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
)

var t0 = time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)

// DEC-SITE-MEASUREMENTS-FROM-THE-BROKER: a message is read as its binding
// describes it (the field holding the value, its unit, scale and sign), with
// the arrival time and the broker's replay mark carried as given.
func TestReadAsBindingDescribes(t *testing.T) {
	for _, c := range []struct {
		name    string
		b       config.Binding
		payload string
		want    float64
	}{
		{"bare number", config.Binding{Unit: "W"}, "1234.5", 1234.5},
		{"bare JSON text", config.Binding{Unit: "W"}, `"-250"`, -250},
		{"field", config.Binding{Field: "power", Unit: "W"}, `{"power": 800}`, 800},
		{"nested field", config.Binding{Field: "meter.grid.p", Unit: "W"}, `{"meter": {"grid": {"p": 42}}}`, 42},
		{"numeric text field", config.Binding{Field: "state", Unit: "W"}, `{"state": " 17 "}`, 17},
		{"kilowatts", config.Binding{Unit: "kW"}, "1.5", 1500},
		{"scale", config.Binding{Unit: "W", Scale: 0.1}, "1000", 100},
		{"inverted sign", config.Binding{Unit: "kW", Inverted: true}, "2", -2000},
		{"out of range kept as it is", config.Binding{Unit: "W"}, "9e9", 9e9},
	} {
		r := Read(c.b, []byte(c.payload), t0, c.name == "bare number")
		if math.Abs(r.Value-c.want) > 1e-9 {
			t.Errorf("%s: %q read as %v, want %v", c.name, c.payload, r.Value, c.want)
		}
		if !r.Received.Equal(t0) || r.Replayed != (c.name == "bare number") {
			t.Errorf("%s: received %v replayed %v, not as the intake gave them", c.name, r.Received, r.Replayed)
		}
	}
}

// DEF-STALE-MEASUREMENT: a message with no
// usable value is recorded as a stale measurement that replaces the previous
// one and never reads as zero; one outside the plausible range is stale by
// the core's own rule.
func TestUnusablePayloadIsStaleNeverZero(t *testing.T) {
	bounds := site.Bounds{MaxAge: time.Minute, Min: -10000, Max: 10000}
	for _, c := range []struct {
		field, payload string
	}{
		{"", ""}, {"", "unavailable"}, {"", "NaN"}, {"", "Infinity"}, {"", "null"}, {"", "true"},
		{"power", `{"other": 1}`}, {"power", `{"power": "abc"}`}, {"power", `{"power": null}`},
		{"power", `{"power": [1]}`}, {"power", "1200"}, {"a.power", `{"a": 3}`}, {"power", "{not json"},
		{"", "20000"},
	} {
		r := Read(config.Binding{Field: c.field, Unit: "W"}, []byte(c.payload), t0, false)
		if r.Value == 0 {
			t.Errorf("%q at %q reads as zero", c.payload, c.field)
		}
		if bounds.Fresh(r, t0.Add(time.Second)) {
			t.Errorf("%q at %q is fresh: %+v", c.payload, c.field, r)
		}
		if !r.Received.Equal(t0) {
			t.Errorf("%q at %q was not recorded as received, so it would not replace the previous reading", c.payload, c.field)
		}
	}
}

// REQ-FRESHNESS-001.C1: the time a message carries is recorded as its source
// time, and never moves its arrival time, which alone its age runs from.
func TestSourceTimeRecordedNotJudged(t *testing.T) {
	ahead := t0.Add(time.Hour)
	for _, payload := range []string{
		`{"power": 5, "time": "` + ahead.Format(time.RFC3339Nano) + `"}`,
		`{"power": 5, "timestamp": ` + "1780311600" + `}`,
	} {
		r := Read(config.Binding{Field: "power", Unit: "W"}, []byte(payload), t0, false)
		if r.SourceTime.IsZero() || !r.Received.Equal(t0) {
			t.Errorf("%s: source time %v, received %v", payload, r.SourceTime, r.Received)
		}
	}
	if r := Read(config.Binding{Field: "power", Unit: "W"}, []byte(`{"power": 5, "time": "`+ahead.Format(time.RFC3339)+`"}`), t0, false); !r.SourceTime.Equal(ahead) {
		t.Errorf("source time %v, want %v", r.SourceTime, ahead)
	}
}

// DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES: a value that labels rather than
// measures is read through the same location rules as a measurement.
func TestTextAndStateAreLocatedLikeAMeasurement(t *testing.T) {
	for _, c := range []struct {
		field, payload string
		text, state    string
		ok             bool
	}{
		{"", "SN-1", "SN-1", "SN-1", true},
		{"", `"SN-1"`, "SN-1", "SN-1", true},
		{"", "  SN-1\n", "SN-1", "SN-1", true},
		{"", "", "", "", false},
		{"id", `{"id":"SN-1"}`, "SN-1", "SN-1", true},
		{"id", `{"id":12345678901234567890}`, "12345678901234567890", "12345678901234567890", true},
		{"a.id", `{"a":{"id":"x"}}`, "x", "x", true},
		{"id", `{"id":true}`, "", "true", true},
		{"id", `{"id":""}`, "", "", false},
		{"id", `{"other":"x"}`, "", "", false},
		{"id", `{"id":{"x":1}}`, "", "", false},
		{"a.id", `{"a":"flat"}`, "", "", false},
		{"id", "not json", "", "", false},
	} {
		text, tok := Text(c.field, []byte(c.payload))
		state, sok := State(c.field, []byte(c.payload))
		wantText := c.text != ""
		if tok != wantText || text != c.text {
			t.Errorf("Text(%q, %q) = %q, %v", c.field, c.payload, text, tok)
		}
		if sok != c.ok || state != c.state {
			t.Errorf("State(%q, %q) = %q, %v, want %q, %v", c.field, c.payload, state, sok, c.state, c.ok)
		}
	}
}
