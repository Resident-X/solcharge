package realdays

import (
	"bytes"
	"compress/gzip"
	"math"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func line(received, source, role, name, origin, value string) string {
	return `{"received":"` + received + `","source":` + source + `,"role":"` + role + `","name":"` + name + `","origin":"` + origin + `","value":` + value + `}`
}

func at(sec int) string {
	return time.Date(2026, 1, 2, 3, 4, sec, 0, time.UTC).Format(time.RFC3339Nano)
}

func read(t *testing.T, lines ...string) []Measurement {
	t.Helper()
	ms, err := ReadRecording(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatalf("ReadRecording: %v", err)
	}
	return ms
}

// REQ-SITE-RECORDER-001.C1: a recording keeps each controlled load's draw apart from the
// site measurements, so the site's uncontrolled power is the same whatever
// the recorded control drew.
func TestRecordingDerivesUncontrolledPowerIndependentlyOfControl(t *testing.T) {
	// The same house (1000 W) under two controls: the grid differs by what the load drew.
	a := read(t,
		line(at(1), `null`, "load", "ev", "real", "2000"),
		line(at(2), `"`+at(1)+`"`, "site", "grid", "real", "3000"))
	b := read(t,
		line(at(1), `null`, "load", "ev", "real", "500"),
		line(at(2), `"`+at(1)+`"`, "site", "grid", "real", "1500"))
	ua, ub := UncontrolledPower(a), UncontrolledPower(b)
	if len(ua) != 1 || len(ub) != 1 || ua[0].PowerW != 1000 || ub[0].PowerW != 1000 {
		t.Fatalf("uncontrolled power %+v and %+v, want 1000 W both", ua, ub)
	}
	if ua[0].GridW != 3000 || ua[0].Source.IsZero() {
		t.Errorf("grid and source time not kept: %+v", ua[0])
	}
}

// REQ-SITE-RECORDER-001.C1: the latest draw at or before the grid reading is
// the one netted; a load that never reported, or whose latest draw is
// missing, leaves the power missing, never zero.
func TestUncontrolledPowerIsMissingNotZeroWithoutALoadsDraw(t *testing.T) {
	ms := read(t,
		line(at(1), `null`, "site", "grid", "real", "3000"),
		line(at(2), `null`, "load", "ev", "real", "2000"),
		line(at(3), `null`, "site", "grid", "real", "3500"),
		line(at(4), `null`, "load", "ev", "real", "1000"),
		line(at(4), `null`, "site", "grid", "real", "2000"),
		line(at(5), `null`, "load", "ev", "real", "null"),
		line(at(6), `null`, "site", "grid", "real", "2000"),
		line(at(7), `null`, "site", "grid", "real", "null"))
	u := UncontrolledPower(ms)
	want := []float64{math.NaN(), 1500, 1000, math.NaN(), math.NaN()}
	if len(u) != len(want) {
		t.Fatalf("%d results, want %d", len(u), len(want))
	}
	for i, w := range want {
		if math.IsNaN(w) != math.IsNaN(u[i].PowerW) || !math.IsNaN(w) && w != u[i].PowerW {
			t.Errorf("grid %d: %v, want %v", i, u[i].PowerW, w)
		}
	}
}

// REQ-LIVE-SIMULATION-001.C6: simulated draw is kept apart from the site's
// measurements: it is never netted from the real grid reading, and no site
// measurement can be marked simulated.
func TestSimulatedDrawIsNeverSiteMeasurement(t *testing.T) {
	ms := read(t,
		line(at(1), `null`, "load", "ev", "simulated", "7000"),
		line(at(2), `null`, "site", "grid", "real", "1200"))
	u := UncontrolledPower(ms)
	if len(u) != 1 || u[0].PowerW != 1200 {
		t.Fatalf("uncontrolled power %+v, want the grid reading 1200 W untouched by simulated draw", u)
	}
	_, err := ReadRecording(strings.NewReader(line(at(1), `null`, "site", "grid", "simulated", "7000") + "\n"))
	if err == nil || !strings.Contains(err.Error(), "line 1") || !strings.Contains(err.Error(), "always real") {
		t.Errorf("simulated site measurement: %v, want a refusal naming line 1", err)
	}
}

// REQ-SITE-RECORDER-001.C1: the format is strict, read with the standard
// library, and also read compressed.
func TestReadRecordingRefusesWhatItDoesNotKnow(t *testing.T) {
	good := line(at(1), `null`, "site", "grid", "real", "1")
	for name, body := range map[string]string{
		"empty":         "",
		"unknown field": strings.Replace(good, `"value"`, `"extra":1,"value"`, 1),
		"origin":        strings.Replace(good, `"real"`, `"made-up"`, 1),
		"role":          strings.Replace(good, `"site"`, `"cloud"`, 1),
		"site name":     strings.Replace(good, `"grid"`, `"fridge"`, 1),
		"no received":   `{"role":"site","name":"grid","origin":"real","value":1}`,
		"string value":  strings.Replace(good, `"value":1`, `"value":"1"`, 1),
		"not json":      "a,b,c",
		"out of order":  line(at(5), `null`, "site", "grid", "real", "1") + "\n" + good,
		"load no name":  line(at(1), `null`, "load", " ", "real", "1"),
	} {
		if _, err := ReadRecording(strings.NewReader(body + "\n")); err == nil {
			t.Errorf("%s: read without error", name)
		}
	}
	var zb bytes.Buffer
	zw := gzip.NewWriter(&zb)
	_, _ = zw.Write([]byte(good + "\n"))
	_ = zw.Close()
	ms, err := ReadRecording(&zb)
	if err != nil || len(ms) != 1 || ms[0].Value != 1 || !ms[0].Source.IsZero() {
		t.Errorf("compressed recording: %+v, %v", ms, err)
	}
}

// DEC-SYNTHETIC-SCENARIOS-ARE-PRIMARY-TEST-DATA: Days reads a recording by its
// name beside the home-automation export, and a feed file of any other format
// still fails naming itself.
func TestDaysReadsRecordingsAndNamesAnUnknownFormat(t *testing.T) {
	dir := t.TempDir()
	write := func(day, name, body string) {
		if err := os.MkdirAll(filepath.Join(dir, day), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, day, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	write("d1", "feed.csv", "time,epoch_s,grid_w,pv_w,home_w,meter_w,voltage_v\nx,1000,5,6,7,8,230\n")
	write("d1", "feed2.jsonl", strings.Join([]string{
		line(at(1), `null`, "site", "pv", "real", "400"),
		line(at(1), `null`, "site", "voltage", "real", "231"),
		line(at(2), `null`, "site", "grid", "real", "-100"),
	}, "\n")+"\n")
	days, err := Days(dir)
	if err != nil || len(days) != 2 {
		t.Fatalf("Days: %v, %d days", err, len(days))
	}
	d := days[1]
	if len(d.Recording) != 3 {
		t.Errorf("recording day %+v", d)
	}
	// REQ-LIVE-SIMULATION-001.C6: a recording day is no sample stream.
	if s, err := d.Samples(); err == nil || s != nil || !strings.Contains(err.Error(), "recording form") {
		t.Errorf("recording day Samples: %v, %v; want an error naming the recording form", s, err)
	}
	if s, err := days[0].Samples(); days[0].Recording != nil || err != nil || len(s) == 0 || s[0].GridW != 5 {
		t.Errorf("export day changed: %+v, %v", days[0], err)
	}
	write("d2", "feed.bin", "\x00\x01")
	if _, err := Days(dir); err == nil || !strings.Contains(err.Error(), "d2/feed.bin") {
		t.Errorf("unknown format: %v, want an error naming d2/feed.bin", err)
	}
}

// REQ-SITE-RECORDER-001.C1: a line the encoder writes is read back by the
// existing reader as the same measurement, a missing value as null (never
// zero) and a missing source time as null; a line the reader would refuse is
// refused by the encoder.
func TestEncodeLineRoundTripsThroughTheReader(t *testing.T) {
	rt := time.Date(2026, 1, 2, 3, 4, 5, 6000, time.UTC)
	in := []Measurement{
		{Received: rt, Source: rt.Add(-time.Second), Role: RoleSite, Name: NameGrid, Origin: OriginReal, Value: -1234.5},
		{Received: rt, Role: RoleLoad, Name: "ev", Origin: OriginSimulated, Value: 0},
		{Received: rt.Add(time.Second), Role: RoleSite, Name: NamePV, Origin: OriginReal, Value: math.NaN()},
	}
	var buf bytes.Buffer
	for _, m := range in {
		b, err := EncodeLine(m)
		if err != nil {
			t.Fatalf("EncodeLine(%+v): %v", m, err)
		}
		buf.Write(b)
	}
	out, err := ReadRecording(&buf)
	if err != nil {
		t.Fatalf("the reader refuses what the encoder wrote: %v", err)
	}
	if len(out) != 3 {
		t.Fatalf("read %d lines, want 3", len(out))
	}
	for i, want := range in {
		got := out[i]
		same := got.Received.Equal(want.Received) && got.Source.Equal(want.Source) && got.Role == want.Role &&
			got.Name == want.Name && got.Origin == want.Origin &&
			(got.Value == want.Value || math.IsNaN(got.Value) && math.IsNaN(want.Value))
		if !same {
			t.Errorf("line %d read back as %+v, want %+v", i, got, want)
		}
	}
	for _, bad := range []Measurement{
		{Role: RoleSite, Name: NameGrid, Origin: OriginReal, Value: 1},                    // no received time
		{Received: rt, Role: RoleSite, Name: NameGrid, Origin: OriginSimulated, Value: 1}, // simulated site line
		{Received: rt, Role: RoleSite, Name: "other", Origin: OriginReal, Value: 1},       // unknown measurement
	} {
		if _, err := EncodeLine(bad); err == nil {
			t.Errorf("EncodeLine(%+v) wrote a line the reader refuses", bad)
		}
	}
}

// REQ-SITE-RECORDER-001.C1: the valid prefix is the whole lines the reader
// accepts; a final line without its newline, an unparseable line and a line
// received before the one above it end it, and it says whether a grid line is held.
func TestValidPrefixKeepsWholeLinesTheReaderAccepts(t *testing.T) {
	ln := func(sec int, name string) string { return line(at(sec), "null", "site", name, "real", "1") + "\n" }
	g1, g2, pv, early := ln(1, "grid"), ln(2, "grid"), ln(3, "pv"), ln(1, "pv")
	for _, c := range []struct {
		name string
		in   string
		keep int
		grid bool
	}{
		{"whole", g1 + g2, len(g1 + g2), true},
		{"final line lacks newline", g1 + strings.TrimSuffix(g2, "\n"), len(g1), true},
		{"unparseable last line", g1 + "{\"x\":1}\n", len(g1), true},
		{"out of order", g1 + g2 + early, len(g1 + g2), true},
		{"no grid line", pv, len(pv), false},
		{"empty", "", 0, false},
		{"half line", g1[:10], 0, false},
	} {
		keep, grid := ValidPrefix([]byte(c.in))
		if keep != c.keep || grid != c.grid {
			t.Errorf("%s: ValidPrefix = %d, %v; want %d, %v", c.name, keep, grid, c.keep, c.grid)
		}
	}
}
