// Package realdays gives tests the recorded site days. They are private and
// never kept in this repository: a test reads them only from the directory
// SOLCHARGE_REAL_DAYS names, and skips when it is unset, as it always is in
// CI and in the scheduled full run.
//
// A recorded day is one feed file in a day folder of that directory: every
// file named feed* in each folder is one, overlapping files of the same day
// included. [Days] lists them and reads each into a format-neutral stream of
// [Sample]s. A feed file in the home-automation export format is read, and so
// is one in the recording format (a name ending .jsonl or .jsonl.gz, see
// [ReadRecording]), which keeps each load's draw apart from the site's
// measurements; a feed file in any other format is an error naming it, and so is a directory that
// holds no feed file, so a wrong path or an unread format never passes
// silently. Other files in a day folder are not recorded days.
// (REQ-RECORDED-DATA-PRIVATE-001.C1).
package realdays

import (
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Env names the directory that holds the recorded days.
const Env = "SOLCHARGE_REAL_DAYS"

// Dir returns the recorded days' directory, or skips the test when Env is
// unset or empty.
func Dir(tb testing.TB) string {
	tb.Helper()
	dir := os.Getenv(Env)
	if dir == "" {
		tb.Skipf("recorded days not available: %s is unset", Env)
	}
	return dir
}

// Sample is one recorded reading of the site: grid power (positive for
// import), solar generation and house consumption in watts, and the grid
// voltage. A value the recording does not hold is NaN, a missing reading,
// never zero.
type Sample struct {
	At                   time.Time
	GridW, SolarW, HomeW float64
	VoltageV             float64
}

// Day is one recorded day: one feed file, named by its day folder and file
// name, and its samples in the order recorded.
type Day struct {
	Name    string
	samples []Sample
	// Recording is the day's measurements when it is a recording; nil
	// otherwise. A recording day holds no sample stream: its grid power
	// carries the recorded control's draw, so it is used only through
	// [UncontrolledPower] and the replay, never as a stream of site samples,
	// and [Day.Samples] refuses it.
	Recording []Measurement
}

// NewDay is a day in the export form, with the given samples.
func NewDay(name string, samples []Sample) Day { return Day{Name: name, samples: samples} }

// Samples is the day's stream of site samples. It is an error, naming the
// day and its recording form, for a recording day: its grid power carries the
// recorded control's draw, so reading it as a plain stream would hand a
// consumer control-contaminated data as if it were the site's.
func (d Day) Samples() ([]Sample, error) {
	if d.Recording != nil {
		return nil, fmt.Errorf("recorded day %s is in the recording form: its grid power carries the recorded control's draw, so it is no stream of site samples; use UncontrolledPower or the replay", d.Name)
	}
	return d.samples, nil
}

// Measurements is the day's measurements in either form, in order of receipt:
// a recording day's as recorded, an export-form day's as one real grid
// measurement per sample that holds grid power, received at the sample's own
// time and stamped with it. A sample with no grid power is no measurement,
// never a zero.
func (d Day) Measurements() []Measurement {
	if d.Recording != nil {
		return d.Recording
	}
	var out []Measurement
	for _, s := range d.samples {
		if math.IsNaN(s.GridW) {
			continue
		}
		out = append(out, Measurement{Received: s.At, Source: s.At, Role: RoleSite, Name: NameGrid, Origin: OriginReal, Value: s.GridW})
	}
	return out
}

// Days lists and reads every recorded day in dir, in name order. It is an
// error, naming the file, when a feed file is not in the home-automation
// export format or cannot be read, and an error when dir holds no feed file.
func Days(dir string) ([]Day, error) {
	paths, err := filepath.Glob(filepath.Join(dir, "*", "feed*"))
	if err != nil {
		return nil, err
	}
	sort.Strings(paths)
	var days []Day
	for _, p := range paths {
		if fi, err := os.Stat(p); err != nil || fi.IsDir() {
			if err != nil {
				return nil, err
			}
			continue
		}
		name := filepath.Base(filepath.Dir(p)) + "/" + filepath.Base(p)
		f, err := os.Open(p)
		if err != nil {
			return nil, err
		}
		day := Day{Name: name}
		if strings.HasSuffix(p, ".jsonl") || strings.HasSuffix(p, ".jsonl.gz") {
			day.Recording, err = ReadRecording(f)
			if err == nil {
				if !hasGrid(day.Recording) {
					err = errors.New("no grid measurement")
				}
			}
		} else {
			day.samples, err = Read(f)
		}
		err = errors.Join(err, f.Close())
		if err != nil {
			return nil, fmt.Errorf("recorded day %s: %w", name, err)
		}
		days = append(days, day)
	}
	if len(days) == 0 {
		return nil, fmt.Errorf("%s holds no recorded day: no file named feed* in any day folder of %s", Env, dir)
	}
	return days, nil
}

// exportColumns are the columns of the home-automation export format.
var exportColumns = []string{"time", "epoch_s", "grid_w", "pv_w", "home_w", "meter_w", "voltage_v"}

// Read reads one feed file in the home-automation export format: a CSV file
// whose header holds the columns time, epoch_s, grid_w, pv_w, home_w, meter_w
// and voltage_v. Each row is one sample, at its epoch seconds; a blank cell is
// a missing reading. Any other format, a row without its time, a cell that is
// not a number, samples out of time order and a file with no sample are
// errors.
func Read(r io.Reader) ([]Sample, error) {
	cr := csv.NewReader(r)
	head, err := cr.Read()
	if err != nil {
		return nil, fmt.Errorf("not in the home-automation export format: no CSV header (%v)", err)
	}
	col := map[string]int{}
	for i, h := range head {
		col[strings.TrimSpace(h)] = i
	}
	var missing []string
	for _, c := range exportColumns {
		if _, ok := col[c]; !ok {
			missing = append(missing, c)
		}
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("not in the home-automation export format: the header lacks %s", strings.Join(missing, ", "))
	}
	var out []Sample
	for line := 2; ; line++ {
		rec, err := cr.Read()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, err
		}
		cell := func(name string) (float64, error) {
			s := strings.TrimSpace(rec[col[name]])
			if s == "" {
				return math.NaN(), nil
			}
			v, err := strconv.ParseFloat(s, 64)
			if err != nil || math.IsNaN(v) || math.IsInf(v, 0) {
				return 0, fmt.Errorf("line %d: %s %q is not a number", line, name, s)
			}
			return v, nil
		}
		var v [5]float64
		for i, name := range []string{"epoch_s", "grid_w", "pv_w", "home_w", "voltage_v"} {
			if v[i], err = cell(name); err != nil {
				return nil, err
			}
		}
		if math.IsNaN(v[0]) {
			return nil, fmt.Errorf("line %d: no epoch_s", line)
		}
		sec, frac := math.Modf(v[0])
		at := time.Unix(int64(sec), int64(math.Round(frac*1e3))*int64(time.Millisecond))
		if n := len(out); n > 0 && at.Before(out[n-1].At) {
			return nil, fmt.Errorf("line %d: sample at %s is before the one above it", line, at.UTC().Format(time.RFC3339Nano))
		}
		out = append(out, Sample{At: at, GridW: v[1], SolarW: v[2], HomeW: v[3], VoltageV: v[4]})
	}
	if len(out) == 0 {
		return nil, errors.New("no sample")
	}
	return out, nil
}
