package realdays

import (
	"fmt"
	"math"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// skipper stands in for a test so a skip can be observed.
type skipper struct {
	testing.TB
	skipped string
}

func (s *skipper) Helper() {}
func (s *skipper) Skipf(format string, args ...any) {
	s.skipped = fmt.Sprintf(format, args...)
	runtime.Goexit()
}

func dir(t *testing.T) (string, string) {
	s := &skipper{}
	got := make(chan string, 1)
	go func() {
		defer close(got)
		got <- Dir(s)
	}()
	return <-got, s.skipped
}

// DEC-SYNTHETIC-SCENARIOS-ARE-PRIMARY-TEST-DATA: a test that needs recorded days reads them only
// from the directory SOLCHARGE_REAL_DAYS names, and skips when it is unset.
func TestRecordedDaysOnlyFromEnv(t *testing.T) {
	t.Setenv(Env, "")
	if d, skipped := dir(t); d != "" || skipped == "" {
		t.Errorf("unset: dir %q, skip %q", d, skipped)
	}
	t.Setenv(Env, "/private/days")
	if d, skipped := dir(t); d != "/private/days" || skipped != "" {
		t.Errorf("set: dir %q, skip %q", d, skipped)
	}
}

// writeFile writes a file under dir, making its folder.
func writeFile(t *testing.T, dir, name, content string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

const exportHead = "time,epoch_s,grid_w,pv_w,home_w,meter_w,voltage_v\n"

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: every feed* file in each day folder is one
// recorded day, overlapping files of the same day included, read into samples
// at their epoch seconds; a blank cell is a missing reading (NaN), never zero;
// other files in a day folder are not recorded days.
func TestDaysReadsEveryFeedFile(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "2026-01-02/feed.csv", exportHead+
		"2026-01-02T06:00:00.000+11:00,1767294000.000,191,,,189,\n"+
		"2026-01-02T06:00:05.250+11:00,1767294005.250,-120.5,800,640,0,236.1\n")
	writeFile(t, dir, "2026-01-02/feed_full.csv", exportHead+
		"2026-01-02T06:00:00.000+11:00,1767294000.000,191,0,191,189,235\n")
	writeFile(t, dir, "2026-01-02/README.md", "notes")
	writeFile(t, dir, "2026-01-02/sensor.grid_power.json", "{}")
	writeFile(t, dir, "2026-01-03/feed.csv", exportHead+
		"2026-01-03T06:00:00.000+11:00,1767380400.000,50,0,50,0,230\n")

	days, err := Days(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, d := range days {
		names = append(names, d.Name)
	}
	if want := []string{"2026-01-02/feed.csv", "2026-01-02/feed_full.csv", "2026-01-03/feed.csv"}; !slices.Equal(names, want) {
		t.Fatalf("days %q, want %q", names, want)
	}
	s, err := days[0].Samples()
	if err != nil {
		t.Fatal(err)
	}
	if len(s) != 2 {
		t.Fatalf("%d samples, want 2", len(s))
	}
	if !s[0].At.Equal(time.Unix(1767294000, 0)) || !s[1].At.Equal(time.Unix(1767294005, 250*int64(time.Millisecond))) {
		t.Errorf("times %v, %v", s[0].At, s[1].At)
	}
	if s[0].GridW != 191 || !math.IsNaN(s[0].SolarW) || !math.IsNaN(s[0].HomeW) || !math.IsNaN(s[0].VoltageV) {
		t.Errorf("first sample %+v: want grid 191 W and solar, home and voltage missing", s[0])
	}
	if s[1] != (Sample{At: s[1].At, GridW: -120.5, SolarW: 800, HomeW: 640, VoltageV: 236.1}) {
		t.Errorf("second sample %+v", s[1])
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a feed file in any other format fails,
// naming the file, rather than being skipped; and so does a location that is
// set but holds no feed file, or a feed file that cannot be read whole.
func TestDaysRefusesWhatItCannotRead(t *testing.T) {
	for _, c := range []struct {
		name  string
		files map[string]string
		want  string
	}{
		{"predecessor recorder lines, not the recording format", map[string]string{
			"2026-01-02/feed.csv":   exportHead + "2026-01-02T06:00:00+11:00,1767294000,191,0,191,189,235\n",
			"2026-01-02/feed.jsonl": `{"t":"2026-01-02T06:00:00+11:00","topic":"energy/growatt","payload":"{}"}` + "\n",
		}, "recorded day 2026-01-02/feed.jsonl: line 1: json: unknown field"},
		{"missing column", map[string]string{
			"2026-01-02/feed.csv": "time,epoch_s,grid_w\n2026-01-02T06:00:00+11:00,1767294000,191\n",
		}, "recorded day 2026-01-02/feed.csv: not in the home-automation export format: the header lacks pv_w, home_w, meter_w, voltage_v"},
		{"empty feed", map[string]string{"2026-01-02/feed.csv": ""}, "recorded day 2026-01-02/feed.csv: not in the home-automation export format"},
		{"header only", map[string]string{"2026-01-02/feed.csv": exportHead}, "recorded day 2026-01-02/feed.csv: no sample"},
		{"not a number", map[string]string{
			"2026-01-02/feed.csv": exportHead + "2026-01-02T06:00:00+11:00,1767294000,unavailable,0,191,189,235\n",
		}, `recorded day 2026-01-02/feed.csv: line 2: grid_w "unavailable" is not a number`},
		{"no time", map[string]string{
			"2026-01-02/feed.csv": exportHead + "2026-01-02T06:00:00+11:00,,191,0,191,189,235\n",
		}, "recorded day 2026-01-02/feed.csv: line 2: no epoch_s"},
		{"out of order", map[string]string{
			"2026-01-02/feed.csv": exportHead + "x,1767294010,1,0,1,0,230\nx,1767294000,1,0,1,0,230\n",
		}, "recorded day 2026-01-02/feed.csv: line 3: sample at"},
		{"no feed file", map[string]string{"2026-01-02/README.md": "notes", "feed.csv": exportHead}, "holds no recorded day"},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			for n, content := range c.files {
				writeFile(t, dir, n, content)
			}
			days, err := Days(dir)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("Days: %d days, error %v; want an error containing %q", len(days), err, c.want)
			}
		})
	}
	if _, err := Days(filepath.Join(t.TempDir(), "nowhere")); err == nil {
		t.Error("a location that does not exist gave no error")
	}
}

// JRN-TUNE-CONTROL-001.C4: a day's measurements come in either form: an
// export-form sample is one real grid measurement received at its own time, a
// missing grid sample is no measurement, and a recording's are as recorded.
func TestDayMeasurementsInEitherForm(t *testing.T) {
	t0 := time.Unix(1798761600, 0)
	d := NewDay("d/feed", []Sample{{At: t0, GridW: -100}, {At: t0.Add(time.Minute), GridW: math.NaN(), SolarW: 5},
		{At: t0.Add(2 * time.Minute), GridW: 50}})
	ms := d.Measurements()
	if len(ms) != 2 {
		t.Fatalf("%d measurements, want the two with grid power", len(ms))
	}
	m := ms[1]
	if !m.Received.Equal(t0.Add(2*time.Minute)) || !m.Source.Equal(m.Received) || m.Role != RoleSite || m.Name != NameGrid || m.Origin != OriginReal || m.Value != 50 {
		t.Errorf("export sample as a measurement: %+v", m)
	}
	rec := []Measurement{{Received: t0, Role: RoleLoad, Name: "car", Origin: OriginSimulated, Value: 3}}
	if got := (Day{Name: "r", Recording: rec}).Measurements(); len(got) != 1 || got[0] != rec[0] {
		t.Errorf("recording as recorded: %+v", got)
	}
}
