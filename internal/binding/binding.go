// Package binding maps one broker message onto a measurement, as the
// installation configuration's binding for it describes: the field that holds
// the value, its unit, scale and sign (DEC-SITE-MEASUREMENTS-FROM-THE-BROKER).
// It is the one value-binding mechanism: the site's measurements are read
// through it, and broker device profiles read their own measurements through
// it too. A binding only locates and labels a value; it computes nothing else
// (REQ-DEVICE-PROFILE-001.C4).
//
// It judges nothing: whether a reading is fresh is the decision core's rule
// alone ([site.Bounds.Fresh]). A payload with no usable value gives a reading
// whose value is not a number, which that rule judges stale
// (DEF-STALE-MEASUREMENT), so it replaces the previous reading and never reads
// as zero.
package binding

import (
	"bytes"
	"encoding/json"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// TimeFields are the fields of a message, beside its value, that carry the
// time its source stamped on it, in the order they are looked for: an RFC 3339
// time, or seconds since the Unix epoch.
var TimeFields = []string{"time", "timestamp"}

// Read is the measurement one message carries under binding b: received is
// when it arrived, by the clock the decision step is given, and replayed
// whether the broker marked it retained or redelivered. A message with no
// usable value gives a value that is not a number. A value outside the
// plausible range is kept as it is, and judged stale where freshness is
// judged. The time the message itself carries, if any, is recorded as its
// source time and never judged (REQ-FRESHNESS-001.C1).
func Read(b config.Binding, payload []byte, received time.Time, replayed bool) site.Reading {
	r := site.Reading{Value: math.NaN(), Received: received, Replayed: replayed}
	v, src, ok := locate(b.Field, payload)
	r.SourceTime = src
	if !ok {
		return r
	}
	if b.Unit == "kW" {
		v *= 1000
	}
	if b.Scale != 0 {
		v *= b.Scale
	}
	if b.Inverted {
		v = -v
	}
	r.Value = v
	return r
}

// locate finds the value at field (a dotted path into nested objects; empty
// for a message that is the bare number) and the source time beside it.
func locate(field string, payload []byte) (v float64, src time.Time, ok bool) {
	payload = bytes.TrimSpace(payload)
	if field == "" {
		var raw any
		if json.Unmarshal(payload, &raw) != nil {
			// A bare number written as plain text, not JSON.
			raw = string(payload)
		}
		v, ok = number(raw)
		return v, time.Time{}, ok
	}
	var obj map[string]any
	if json.Unmarshal(payload, &obj) != nil {
		return 0, time.Time{}, false
	}
	path := strings.Split(field, ".")
	for _, k := range path[:len(path)-1] {
		next, isObj := obj[k].(map[string]any)
		if !isObj {
			return 0, time.Time{}, false
		}
		obj = next
	}
	src = stamp(obj)
	v, ok = number(obj[path[len(path)-1]])
	return v, src, ok
}

// number is x as a finite number: a JSON number, or text holding one.
func number(x any) (float64, bool) {
	var v float64
	switch t := x.(type) {
	case float64:
		v = t
	case string:
		f, err := strconv.ParseFloat(strings.TrimSpace(t), 64)
		if err != nil {
			return 0, false
		}
		v = f
	default:
		return 0, false
	}
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return 0, false
	}
	return v, true
}

// stamp is the source time the object carries, zero for none.
func stamp(obj map[string]any) time.Time {
	for _, k := range TimeFields {
		switch t := obj[k].(type) {
		case string:
			if at, err := time.Parse(time.RFC3339Nano, t); err == nil {
				return at
			}
		case float64:
			if !math.IsNaN(t) && !math.IsInf(t, 0) {
				sec, frac := math.Modf(t)
				return time.Unix(int64(sec), int64(frac*1e9)).UTC()
			}
		}
	}
	return time.Time{}
}

// Text is the text one message carries under field: the whole payload where
// field is empty (a JSON string is unquoted), else the text or number at the
// dotted path into the payload's nested objects. It is how a value that
// labels rather than measures, such as a device's identity, is read through
// the same location rules as a measurement (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
// Empty text, an absent field, and a value that is neither text nor a number
// give no text.
func Text(field string, payload []byte) (string, bool) {
	payload = bytes.TrimSpace(payload)
	if field == "" {
		var s string
		if json.Unmarshal(payload, &s) == nil {
			s = strings.TrimSpace(s)
			return s, s != ""
		}
		s = string(payload)
		return s, s != ""
	}
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.UseNumber()
	var obj map[string]any
	if dec.Decode(&obj) != nil {
		return "", false
	}
	path := strings.Split(field, ".")
	for _, k := range path[:len(path)-1] {
		next, isObj := obj[k].(map[string]any)
		if !isObj {
			return "", false
		}
		obj = next
	}
	switch t := obj[path[len(path)-1]].(type) {
	case string:
		t = strings.TrimSpace(t)
		return t, t != ""
	case json.Number:
		return t.String(), true
	}
	return "", false
}

// State is the payload value a message carries under field, as the text a
// profile's state role maps to a meaning: the same location rules as [Text],
// with a JSON boolean at the field given as true or false.
func State(field string, payload []byte) (string, bool) {
	if s, ok := Text(field, payload); ok || field == "" {
		return s, ok
	}
	var obj map[string]any
	if json.Unmarshal(bytes.TrimSpace(payload), &obj) != nil {
		return "", false
	}
	path := strings.Split(field, ".")
	for _, k := range path[:len(path)-1] {
		next, isObj := obj[k].(map[string]any)
		if !isObj {
			return "", false
		}
		obj = next
	}
	if b, ok := obj[path[len(path)-1]].(bool); ok {
		return strconv.FormatBool(b), true
	}
	return "", false
}
