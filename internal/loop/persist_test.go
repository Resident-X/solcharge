package loop_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

const writeEvery = time.Minute

// persistRig is a rig whose loop keeps its energy totals in the state file in
// dir, with the writes it made counted.
func persistRig(t *testing.T, start time.Time, dir string) (*rig, *atomic.Int32) {
	t.Helper()
	var writes atomic.Int32
	r := newRigAt(t, start, fixture, load.Passes{"car": true}, nil, func(o *loop.Options) {
		o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, writeEvery, 4, 3
		o.OnWrite = func(error) { writes.Add(1) }
	})
	r.site.SetHouse(simsite.Constant(500))
	r.site.SetSolar(simsite.Constant(4000))
	return r, &writes
}

// run starts the loop, meters the site every second for d and stops it, which
// writes whatever is waiting.
func (r *rig) run(d time.Duration) {
	r.loop.Start()
	stop := r.meter(time.Second)
	r.clock.Advance(d)
	stop()
	r.loop.Stop()
}

func saved(t *testing.T, dir string) core.Ledger {
	t.Helper()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var l core.Ledger
	if ok, err := f.Get(loop.EnergySection, &l); !ok || err != nil {
		t.Fatalf("the state file holds no energy section: %v %v", ok, err)
	}
	return l
}

// REQ-RECORDS-PERSIST-001.C1: the energy totals
// are written to the state file at least once and at most once per write
// interval, and after a restart the totals reflect all energy accounted up to
// no more than that interval before the stop; a day with a restart in it
// gives per-load totals before and after that agree within the interval.
func TestRestartLosesAtMostTheWriteInterval(t *testing.T) {
	dir := t.TempDir()
	r, writes := persistRig(t, t0, dir)
	r.run(10 * time.Minute)
	before := r.loop.Ledger()
	if n := writes.Load(); n < 1 || n > 11 {
		t.Errorf("%d writes in ten minutes at one a minute, want at least one and at most eleven", n)
	}
	file := saved(t, dir)
	if lag := before.At.Sub(file.At); lag < 0 || lag > writeEvery+r.loop.Bound() {
		t.Errorf("the record is %s behind the last decision, want within the %s interval", lag, writeEvery)
	}
	lostWh := before.Loads["car"].Total.Sum() - file.Loads["car"].Total.Sum()
	if maxWh := 7400 * (writeEvery + r.loop.Bound()).Hours(); lostWh < 0 || lostWh > maxWh {
		t.Errorf("the record lost %.2f Wh of the load's energy, want at most %.2f Wh (the interval at its highest draw)", lostWh, maxWh)
	}

	r2, _ := persistRig(t, t0.Add(30*time.Minute), dir)
	if got := r2.loop.Ledger().Loads["car"].Total; got != file.Loads["car"].Total {
		t.Errorf("after the restart the totals are %+v, want those written %+v", got, file.Loads["car"].Total)
	}
	if !r2.loop.Ledger().RestartedAt.IsZero() {
		t.Error("a restart from a readable record reports counting restarted")
	}
	r2.run(10 * time.Minute)
	after := r2.loop.Ledger()
	if after.Loads["car"].Total.Sum() <= file.Loads["car"].Total.Sum() {
		t.Errorf("totals after the restart %+v did not carry on from %+v", after.Loads["car"].Total, file.Loads["car"].Total)
	}
	// The device here reports no cumulative energy, so the restart gap is
	// reported as an interval no meter covered, with its start and end.
	if len(after.Unaccounted) == 0 || !after.Unaccounted[0].Start.Equal(file.Meters["car"].LastSeen) {
		t.Errorf("the restart gap is not reported from where the load was last seen: %+v", after.Unaccounted)
	}
}

// REQ-SESSION-RECORD-001.C1: the session in progress is kept in the energy
// section with the totals, so after a restart it is still the same session,
// carrying on with the energy it had; the history length is the configured one.
func TestSessionInProgressSurvivesARestart(t *testing.T) {
	dir := t.TempDir()
	r, _ := persistRig(t, t0, dir)
	r.run(10 * time.Minute)
	file := saved(t, dir)
	open, ok := file.Open["car"]
	if !ok || open.EnergyWh() <= 0 || open.EnergyWh() > file.Loads["car"].Total.Sum()+1e-6 || open.Start.IsZero() {
		t.Fatalf("the state file holds no session in progress with its energy: %+v", file.Open)
	}
	if got := r.loop.Ledger().MaxSessions; got != 3 {
		t.Errorf("history length %d, want the configured 3", got)
	}

	r2, _ := persistRig(t, t0.Add(30*time.Minute), dir)
	if got := r2.loop.Ledger().Open["car"]; got.EnergyWh() != open.EnergyWh() || !got.Start.Equal(open.Start) {
		t.Errorf("after the restart the session is %+v, want that written %+v", got, open)
	}
	r2.run(10 * time.Minute)
	after := r2.loop.Ledger()
	if got := after.Open["car"]; !got.Start.Equal(open.Start) || got.EnergyWh() <= open.EnergyWh() || len(after.Sessions) != 0 {
		t.Errorf("the session did not carry on across the restart: %+v, %d ended", got, len(after.Sessions))
	}
}

// REQ-RECORDS-PERSIST-001.C2: a missing or
// unreadable record restarts counting from zero, reports when counting
// restarted where the totals are read together with one log line, control
// carries on, and the condition ends with the next successful write.
func TestLostRecordRestartsCountingVisibly(t *testing.T) {
	for name, content := range map[string]string{"missing": "", "unreadable": "{not json", "no energy section": `{"schema_version":1,"sections":{}}`} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if content != "" {
				if err := os.WriteFile(state.Path(dir), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			r, _ := persistRig(t, t0, dir)
			if got := r.loop.Ledger().RestartedAt; !got.Equal(t0) {
				t.Errorf("counting restarted at %v, want %v reported with the totals", got, t0)
			}
			// a load with no entry has a total of zero, so any total carried
			// over from the lost record fails here
			for n, ld := range r.loop.Ledger().Loads {
				if s := ld.Total.Sum(); s != 0 {
					t.Errorf("load %s resumed at %.3f Wh from a lost record, want counting restarted from zero", n, s)
				}
			}
			if s := r.loop.Ledger().Site.Total.Sum(); s != 0 {
				t.Errorf("the site resumed at %.3f Wh from a lost record, want zero", s)
			}
			r.run(5 * time.Minute)
			if n := len(r.rec.decisions()); n < 10 {
				t.Errorf("only %d decisions were taken: control did not proceed", n)
			}
			if r.loop.Ledger().Loads["car"].Total.Sum() <= 0 {
				t.Error("nothing was counted after counting restarted")
			}
			var said int
			for _, line := range strings.Split(r.log.String(), "\n") {
				if strings.Contains(line, "restart from zero") {
					said++
				}
			}
			if said != 1 {
				t.Errorf("%d log lines report the restart, want one:\n%s", said, r.log.String())
			}
			if !r.loop.Ledger().RestartedAt.IsZero() {
				t.Error("the restart is still reported after a successful write")
			}
		})
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE: the write replaces only the energy section and
// keeps every other section as read, beside a sibling for session records.
func TestEnergyWriteKeepsOtherSectionsAsRead(t *testing.T) {
	dir := t.TempDir()
	f, _ := state.Empty().With("commissioning", map[string]any{"loads": map[string]any{"car": map[string]any{"passed": true}}})
	f, _ = f.With("sessions", []string{"s1"})
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	r, _ := persistRig(t, t0, dir)
	r.run(3 * time.Minute)
	got, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, sec := range []string{"commissioning", "sessions"} {
		var a, b any
		_ = json.Unmarshal(f.Sections[sec], &a)
		_ = json.Unmarshal(got.Sections[sec], &b)
		aj, _ := json.Marshal(a)
		bj, _ := json.Marshal(b)
		if string(aj) != string(bj) {
			t.Errorf("section %s changed: %s, was %s", sec, bj, aj)
		}
	}
	if _, ok := got.Sections[loop.EnergySection]; !ok {
		t.Error("the energy section was not written")
	}
}

// REQ-RECORDS-PERSIST-001.C1: a failed write is reported once and never
// affects control.
func TestFailedWriteReportedOnceAndNeverAffectsControl(t *testing.T) {
	file := filepath.Join(t.TempDir(), "plain")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	r, _ := persistRig(t, t0, filepath.Join(file, "state")) // a directory cannot be made under a file
	r.run(10 * time.Minute)
	var said int
	for _, line := range strings.Split(r.log.String(), "\n") {
		if strings.Contains(line, "cannot be written") {
			said++
		}
	}
	if said != 1 {
		t.Errorf("%d lines report the failed writes, want one:\n%s", said, r.log.String())
	}
	if n := len(r.rec.decisions()); n < 20 || r.loop.Ledger().Loads["car"].Total.Sum() <= 0 {
		t.Errorf("control was affected: %d decisions, totals %+v", n, r.loop.Ledger().Loads["car"].Total)
	}
}

// meteredCar is a following load that also reports cumulative energy: what it
// drew over time, plus base, as the device's own meter would.
type meteredCar struct {
	*loadtest.Memory
	now  func() time.Time
	base float64
	wh   float64
	last time.Time
}

func (m *meteredCar) Report() load.Report {
	rep := m.Memory.Report()
	t := m.now()
	if !m.last.IsZero() {
		m.wh += rep.Draw.Value * t.Sub(m.last).Hours()
	}
	m.last = t
	rep.Energy = site.Reading{Value: m.base + m.wh, Received: t}
	return rep
}

// REQ-UNOBSERVED-ENERGY-001.C1, REQ-RECORDS-PERSIST-001.C1,
// REQ-RECORDS-PERSIST-001.C1, .C2 and REQ-UNOBSERVED-ENERGY-001.C1: with a device that meters its energy, the
// ledger is written to the state file with its meter baseline, and after a
// restart the energy the device metered while the system was down is taken
// into the totals as import from that persisted baseline, with no interval
// reported as unmetered. A regression in what is persisted (the meter
// baseline, the totals) fails it.
func TestRestartWithMeteredDeviceTakesGapEnergyFromTheMeter(t *testing.T) {
	dir := t.TempDir()
	metered := func(start time.Time, base float64) (*rig, *meteredCar) {
		var car *meteredCar
		r := newRigAt(t, start, fixture, load.Passes{"car": true}, func(m *loadtest.Memory) load.Driver {
			car = &meteredCar{Memory: m, base: base}
			return car
		}, func(o *loop.Options) {
			o.StateDir, o.WriteInterval, o.MaxUnaccounted, o.MaxSessions = dir, writeEvery, 4, 3
		})
		car.now = r.clock.Now
		r.site.SetHouse(simsite.Constant(500))
		r.site.SetSolar(simsite.Constant(4000))
		return r, car
	}
	r1, _ := metered(t0, 1000)
	r1.run(10 * time.Minute)
	file := saved(t, dir)
	m1 := file.Meters["car"]
	if !m1.Valid || m1.Wh < 1000 {
		t.Fatalf("the written record holds no meter baseline: %+v", m1)
	}

	const downWh = 800 // metered while the system was not running
	r2, car2 := metered(t0.Add(30*time.Minute), m1.Wh+downWh)
	r2.run(10 * time.Minute)
	after := r2.loop.Ledger()
	if len(after.Unaccounted) != 0 {
		t.Errorf("the gap was reported though the device's meter covers it: %+v", after.Unaccounted)
	}
	grew := after.Loads["car"].Total.Sum() - file.Loads["car"].Total.Sum()
	meterGrew := car2.base + car2.wh - m1.Wh
	if d := grew - meterGrew; d < -1 || d > 1 {
		t.Errorf("totals grew %.1f Wh over the restart, the device's meter %.1f Wh: the gap import is missing or doubled", grew, meterGrew)
	}
}
