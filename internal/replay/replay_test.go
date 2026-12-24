package replay

import (
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/realdays"
	"github.com/Resident-X/solcharge/internal/simsite"
)

func ms(t *testing.T, lines ...string) []realdays.Measurement {
	t.Helper()
	out, err := realdays.ReadRecording(strings.NewReader(strings.Join(lines, "\n") + "\n"))
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func l(sec int, role, name, origin, value string) string {
	ts := time.Date(2026, 1, 2, 3, 4, sec, 0, time.UTC).Format(time.RFC3339)
	return `{"received":"` + ts + `","source":"` + time.Date(2026, 1, 2, 3, 4, sec-1, 0, time.UTC).Format(time.RFC3339) + `","role":"` + role + `","name":"` + name + `","origin":"` + origin + `","value":` + value + `}`
}

type seenAt struct {
	at   time.Time
	name string
	grid float64
}

type fixedDevice float64

func (d fixedDevice) DrawW(time.Time) float64 { return float64(d) }

func run(t *testing.T, rec []realdays.Measurement, dev simsite.Device) ([]seenAt, *simsite.Site, *simsite.Virtual) {
	t.Helper()
	start := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
	c := simsite.NewVirtual(start)
	s := simsite.New(c)
	if dev != nil {
		s.Register(dev)
	}
	var seen []seenAt
	Schedule(c, s, rec, func(m realdays.Measurement) {
		seen = append(seen, seenAt{c.Now(), m.Role + "/" + m.Name, s.Grid().Value})
	})
	c.Advance(time.Minute)
	return seen, s, c
}

// REQ-SITE-RECORDER-001.C2: every measurement, loads' and site's, is presented
// at its recorded time (from the first one's) and, at equal times, in file
// order; a grid reading shows the uncontrolled power at its own time.
func TestReplayPresentsEachMeasurementAtItsRecordedTimeAndOrder(t *testing.T) {
	rec := ms(t,
		l(1, "load", "ev", "real", "1000"),
		l(1, "site", "grid", "real", "1500"),
		l(1, "site", "grid", "real", "1700"),
		l(4, "load", "ev", "real", "0"),
		l(9, "site", "grid", "real", "800"))
	seen, _, _ := run(t, rec, nil)
	start := time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC)
	want := []seenAt{
		{start, "load/ev", math.NaN()},
		{start, "site/grid", 500},
		{start, "site/grid", 700},
		{start.Add(3 * time.Second), "load/ev", 700},
		{start.Add(8 * time.Second), "site/grid", 800},
	}
	if len(seen) != len(want) {
		t.Fatalf("%d measurements presented, want %d: %+v", len(seen), len(want), seen)
	}
	for i, w := range want {
		g := seen[i]
		same := g.grid == w.grid || math.IsNaN(g.grid) && math.IsNaN(w.grid)
		if !g.at.Equal(w.at) || g.name != w.name || !same && !(i == 0) {
			t.Errorf("presented %d: %+v, want %+v", i, g, w)
		}
	}
}

// DEC-ONE-SIMULATED-SITE: the replay drives the one simulated site, whose
// meter adds each simulated device's draw to the recorded uncontrolled power,
// keeps the source time, and is never marked a retained or replayed reading.
func TestReplayDrivesTheSimulatedSiteWithSourceTimeKept(t *testing.T) {
	rec := ms(t,
		l(2, "load", "ev", "real", "2000"),
		l(3, "site", "grid", "real", "2600"))
	_, s, _ := run(t, rec, fixedDevice(3000))
	g := s.Grid()
	if g.Value != 3600 {
		t.Errorf("grid %v W, want the uncontrolled 600 W plus the device's 3000 W", g.Value)
	}
	if want := time.Date(2026, 1, 2, 3, 4, 2, 0, time.UTC); !g.SourceTime.Equal(want) {
		t.Errorf("source time %v, want %v kept", g.SourceTime, want)
	}
	if g.Replayed || !g.SourceAvailable {
		t.Errorf("replayed reading marked retained or unavailable: %+v", g)
	}
	if want := time.Date(2030, 6, 1, 0, 0, 1, 0, time.UTC); !g.Received.Equal(want) {
		t.Errorf("received %v, want the recorded offset %v", g.Received, want)
	}
}

// REQ-LIVE-SIMULATION-001.C6, REQ-SITE-RECORDER-001.C1: a grid reading whose
// uncontrolled power is missing is not presented, never presented as zero.
func TestReplayDoesNotPresentMissingUncontrolledPower(t *testing.T) {
	rec := ms(t,
		l(1, "site", "grid", "real", "900"),
		l(2, "load", "ev", "real", "100"))
	_, s, _ := run(t, rec, nil)
	if g := s.Grid(); !g.Received.IsZero() {
		t.Errorf("a reading was presented with a load not yet reported: %+v", g)
	}
}

// REQ-LIVE-SIMULATION-001.C6: with simulated loads the real grid reading is
// presented as measured, and the simulated draw is not netted from it.
func TestReplayNeverGivesSimulatedDrawAsSiteData(t *testing.T) {
	rec := ms(t,
		l(1, "load", "ev", "simulated", "7000"),
		l(2, "site", "grid", "real", "1200"))
	_, s, _ := run(t, rec, nil)
	if g := s.Grid(); g.Value != 1200 {
		t.Errorf("grid %v W, want the real 1200 W", g.Value)
	}
}

// REQ-SITE-RECORDER-001.C2: a grid line with no source time is presented as
// not source-stamped, never as a reading stamped with the zero time.
func TestReplayPresentsNoSourceTimeAsNotStamped(t *testing.T) {
	rec := ms(t,
		`{"received":"2026-01-02T03:04:05Z","source":null,"role":"site","name":"grid","origin":"real","value":900}`)
	_, s, _ := run(t, rec, nil)
	g := s.Grid()
	if g.Received.IsZero() || g.SourceAvailable || !g.SourceTime.IsZero() {
		t.Errorf("reading with no source time: %+v, want received and not source-available", g)
	}
}

// REQ-SITE-RECORDER-001.C1: a grid reading whose uncontrolled power goes
// missing after a good one is not presented; the site keeps the earlier
// reading, which ages, and never gets zero.
func TestReplayKeepsEarlierReadingWhenUncontrolledPowerGoesMissing(t *testing.T) {
	rec := ms(t,
		l(1, "load", "ev", "real", "100"),
		l(2, "site", "grid", "real", "900"),
		l(3, "load", "ev", "real", "null"),
		l(4, "site", "grid", "real", "950"))
	_, s, _ := run(t, rec, nil)
	g := s.Grid()
	if g.Value != 800 || !g.Received.Equal(time.Date(2030, 6, 1, 0, 0, 1, 0, time.UTC)) {
		t.Errorf("grid %+v, want the earlier 800 W reading received at +1 s", g)
	}
}

// REQ-SITE-RECORDER-001.C2: recorded solar, battery and voltage lines are each
// presented at their recorded time, with their recorded value, among grid and
// load-draw lines: not a nanosecond before it, and at equal times in the order
// of the file, whichever comes first.
func TestReplayPresentsSolarBatteryAndVoltageAtTheirTimesAndInOrder(t *testing.T) {
	for _, name := range []string{realdays.NamePV, realdays.NameBattery, realdays.NameVoltage} {
		t.Run(name, func(t *testing.T) {
			rec := ms(t,
				l(1, "site", "grid", "real", "1500"),
				l(3, "site", name, "real", "11"),
				l(5, "load", "ev", "real", "1000"),
				l(7, "site", name, "real", "12"),
				l(7, "site", "grid", "real", "1700"),
				l(7, "site", name, "real", "null"),
				l(7, "load", "ev", "real", "900"),
				l(7, "site", name, "real", "13"),
				l(9, "site", name, "real", "14"))
			c := simsite.NewVirtual(time.Date(2030, 6, 1, 0, 0, 0, 0, time.UTC))
			start := c.Now()
			var got []string
			Schedule(c, simsite.New(c), rec, func(m realdays.Measurement) {
				v := "null" // a missing value is NaN
				if !math.IsNaN(m.Value) {
					v = strconv.FormatFloat(m.Value, 'g', -1, 64)
				}
				got = append(got, fmt.Sprintf("%v %s %s", c.Now().Sub(start), m.Name, v))
			})
			want := []string{
				"0s grid 1500",
				"2s " + name + " 11",
				"4s ev 1000",
				"6s " + name + " 12",
				"6s grid 1700",
				"6s " + name + " null",
				"6s ev 900",
				"6s " + name + " 13",
				"8s " + name + " 14",
			}
			// Each offset is reached from a nanosecond short of it.
			before := 0
			for _, at := range []time.Duration{2 * time.Second, 4 * time.Second, 6 * time.Second, 8 * time.Second} {
				c.Advance(start.Add(at - time.Nanosecond).Sub(c.Now()))
				for before < len(want) && !strings.HasPrefix(want[before], at.String()+" ") {
					before++
				}
				if !slices.Equal(got, want[:before]) {
					t.Fatalf("a nanosecond before %v: presented %q, want %q", at, got, want[:before])
				}
				c.Advance(time.Nanosecond)
			}
			if !slices.Equal(got, want) {
				t.Errorf("presented %q, want %q", got, want)
			}
		})
	}
}
