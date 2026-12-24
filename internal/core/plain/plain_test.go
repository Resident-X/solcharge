package plain

import (
	"strings"
	"testing"
	"time"
)

// The unit rule's boundary: kW from 1000 W up, watts below, each exact
// (OBL-USABILITY-001.C2).
func TestPowerUnitBoundary(t *testing.T) {
	for w, want := range map[float64]string{
		0: "0 W", 999: "999 W", 1000: "1 kW", 1001: "1.001 kW", 1399: "1.399 kW", 1400: "1.4 kW",
		7400: "7.4 kW", 9000: "9 kW", 1500.5: "1.5005 kW", 999.5: "999.5 W",
	} {
		if got := Power(w); got != want {
			t.Errorf("Power(%v) = %q, want %q", w, got, want)
		}
	}
	if Power(1399) == Power(1400) {
		t.Error("1399 W and 1400 W read the same")
	}
}

// OBL-USABILITY-001.C2: an energy figure is written in the one form every
// surface uses.
func TestEnergy(t *testing.T) {
	for wh, want := range map[float64]string{12000: "12 kWh", 40000: "40 kWh", 7250: "7.25 kWh"} {
		if got := Energy(wh); got != want {
			t.Errorf("Energy(%v) = %q, want %q", wh, got, want)
		}
	}
}

// The guard catches each fault, at each boundary, and passes a clean message
// (OBL-USABILITY-001.C1).
func TestFaultsCatchEachBreakAtItsBoundary(t *testing.T) {
	long := "Runs " + strings.Repeat("x", MaxSentence-5) + "."
	for msg, want := range map[string]int{
		"Runs at 7.4 kW for 45 min, until 11:40.": 0,
		"Runs at 999 W.":                      0,
		"Runs at 1000 W.":                     1,
		"Runs at 1 kW.":                       0,
		"Runs at 0.999 kW.":                   1,
		"Will miss its deadline; needs grid.": 1,
		"Charger will miss its deadline of 2026-12-19 18:00.": 1,
		"Will miss the 07:00 deadline":                        1,
		long[:len(long)-2] + ".":                              0,
		long:                                                  1,
		"Met. 8 kWh reached at 06:10 on 20 Dec.":              0,
	} {
		if got := Faults(msg); len(got) != want {
			t.Errorf("Faults(%q) = %q, want %d", msg, got, want)
		}
	}
}

// OBL-USABILITY-001.C1: a duration reads in plain words, never as a Go
// duration, with the unit agreeing in number.
func TestDurationReadsInPlainWords(t *testing.T) {
	for d, want := range map[time.Duration]string{
		5 * time.Minute: "5 minutes", time.Minute: "1 minute", 90 * time.Second: "90 seconds",
		time.Second: "1 second", 30 * time.Second: "30 seconds", 59 * time.Second: "59 seconds",
	} {
		if got := Duration(d); got != want {
			t.Errorf("Duration(%v) = %q, want %q", d, got, want)
		}
	}
}
