package realdays

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func sampleDay() SyntheticDay {
	at := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	g := at.Add(-time.Second)
	return SyntheticDay{Tuning: DayTuning{GridFreshness: 30 * time.Second, DrawFreshness: 60 * time.Second, VoltageV: 230},
		Ticks: []DayTick{
			{At: at, GridW: 120, GridReceived: &g, Available: true, Running: "stopped", Binding: "floor"},
			{At: at.Add(2 * time.Second), GridW: -900, GridReceived: &g, DrawW: 1380, DrawReceived: &g, Available: true, Running: "running", CommandW: 1840, Binding: "latest",
				Totals: &DayTotals{SolarWh: 1, ImportWh: 2, EnergyWh: 3}},
		}}
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS:
// a recorded day is read back as it was written, the same twice over
// (positive); a change of one command by one step is named at its tick
// (near-miss); a day that lacks its last tick is named at that tick
// (boundary).
func TestSyntheticDayRoundTripsAndNamesTheFirstDifferingTick(t *testing.T) {
	d := sampleDay()
	var a, b bytes.Buffer
	if err := WriteSyntheticDay(&a, d); err != nil {
		t.Fatal(err)
	}
	if err := WriteSyntheticDay(&b, d); err != nil || a.String() != b.String() {
		t.Fatalf("two writes of one day differ: %v", err)
	}
	back, err := ReadSyntheticDay(&a)
	if err != nil {
		t.Fatal(err)
	}
	if diff := FirstDifference(d, back); diff != "" {
		t.Fatalf("the day read back differs: %s", diff)
	}
	moved := sampleDay()
	moved.Ticks[1].CommandW -= 115 // one step of 0.5 A at 230 V
	if diff := FirstDifference(d, moved); !strings.HasPrefix(diff, "tick 2 at 2026-12-14T09:00:02Z") || !strings.Contains(diff, `"command_w":1840`) || !strings.Contains(diff, `"command_w":1725`) {
		t.Errorf("a command one step off was named %q", diff)
	}
	short := sampleDay()
	short.Ticks = short.Ticks[:1]
	if diff := FirstDifference(d, short); !strings.HasPrefix(diff, "tick 2 ") || !strings.Contains(diff, "recorded, not played") {
		t.Errorf("a missing last tick was named %q", diff)
	}
}

// PER-MAINTAINER-001.C2: a recording that is not a day is refused naming its
// line: an unknown member, a decision before the tuning, a second tuning,
// decisions out of order and no decision at all.
func TestReadSyntheticDayRefusesWhatIsNotADay(t *testing.T) {
	var ok bytes.Buffer
	if err := WriteSyntheticDay(&ok, sampleDay()); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimRight(ok.String(), "\n"), "\n")
	for _, c := range []struct{ name, in, want string }{
		{"unknown member", lines[0] + "\n" + strings.Replace(lines[1], `"grid_w"`, `"site"`, 1), "line 2"},
		{"decision first", lines[1] + "\n", "line 1"},
		{"second tuning", lines[0] + "\n" + lines[0] + "\n", "line 2"},
		{"out of order", lines[0] + "\n" + lines[2] + "\n" + lines[1] + "\n", "line 3"},
		{"no decision", lines[0] + "\n", "no decision"},
		{"neither", lines[0] + "\n{}\n", "line 2"},
	} {
		if _, err := ReadSyntheticDay(strings.NewReader(c.in)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: error %v, want one naming %q", c.name, err, c.want)
		}
	}
}
