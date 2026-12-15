package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/realdays"
)

// withRecording is the example with a recording section at loc, inserted after
// the OCPP listen line, and any extra text.
func withRecording(t *testing.T, loc, extra string) string {
	t.Helper()
	return writeEdited(t, `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`+"\n\nrecording:\n  location: "+loc+extra)
}

// recorded reads the measurements recorded under loc with the existing reader.
func recorded(t *testing.T, loc string) []realdays.Measurement {
	t.Helper()
	days, err := realdays.Days(loc)
	if err != nil {
		t.Fatalf("the recording does not read back: %v", err)
	}
	var out []realdays.Measurement
	for _, d := range days {
		out = append(out, d.Measurements()...)
	}
	return out
}

// REQ-SITE-RECORDER-001.C1, REQ-LIVE-SIMULATION-001.C6: a control run on
// synthetic broker readings records the grid reading as real and the load's
// measured draw as real, readable by the existing reader, so the site's
// uncontrolled power is the grid less the draw.
func TestRunRecordsTheSiteWithTheLoadDrawMarkedReal(t *testing.T) {
	loc := filepath.Join(t.TempDir(), "recordings")
	path := withRecording(t, loc, "")
	m := loadtest.New(load.Report{Draw: site.Reading{Value: 1500, Received: time.Now(), SourceAvailable: true}})
	stubDriver(t, func() load.Driver { return m })
	var deliver func(broker.Message)
	fakeBroker(t, func(h func(broker.Message)) { deliver = h })
	passwordSet(t)
	wasStopped := stopped
	t.Cleanup(func() { stopped = wasStopped })
	stopped = func() {
		deliver(broker.Message{Topic: "site/grid", Payload: []byte(`{"power": -500}`)})
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"run", path}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	ms := recorded(t, loc)
	var grid, draw *realdays.Measurement
	for i := range ms {
		switch {
		case ms[i].Role == realdays.RoleSite && ms[i].Name == realdays.NameGrid:
			grid = &ms[i]
		case ms[i].Role == realdays.RoleLoad:
			draw = &ms[i]
		}
	}
	if grid == nil || grid.Origin != realdays.OriginReal || grid.Value != -500 {
		t.Errorf("grid line %+v, want real -500", grid)
	}
	if draw == nil || draw.Origin != realdays.OriginReal || draw.Value != 1500 {
		t.Errorf("load line %+v, want real 1500", draw)
	}
	if up := realdays.UncontrolledPower(ms); len(up) == 0 || up[len(up)-1].PowerW != -2000 {
		t.Errorf("uncontrolled power %+v, want the grid -500 less the real draw 1500", up)
	}
}

// REQ-SITE-RECORDER-001.C1: a run with no recording location writes nothing.
func TestRunWithNoRecordingLocationWritesNothing(t *testing.T) {
	abs, err := filepath.Abs(example)
	if err != nil {
		t.Fatal(err)
	}
	t.Chdir(t.TempDir())
	m := loadtest.New(load.Report{Draw: site.Reading{Value: 1500, Received: time.Now()}})
	stubDriver(t, func() load.Driver { return m })
	var deliver func(broker.Message)
	fakeBroker(t, func(h func(broker.Message)) { deliver = h })
	passwordSet(t)
	wasStopped := stopped
	t.Cleanup(func() { stopped = wasStopped })
	stopped = func() { deliver(broker.Message{Topic: "site/grid", Payload: []byte(`{"power": -500}`)}) }
	var out, errOut bytes.Buffer
	if code := run([]string{"run", abs}, &out, &errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if strings.Contains(errOut.String(), "recording") {
		t.Errorf("a run with no location mentions recording: %s", errOut.String())
	}
	if ents, _ := os.ReadDir("."); len(ents) != 0 {
		t.Errorf("a run with no location wrote %v", ents)
	}
}

// REQ-LIVE-SIMULATION-001.C6, DEC-RECORD-ONLY-SITE-MEASUREMENTS: a simulation
// on the scripted site, with a location set, records nothing and says once at
// start that recording is off because its measurements are scripted.
func TestScriptedSimulationRecordsNothingAndSaysSo(t *testing.T) {
	loc := filepath.Join(t.TempDir(), "recordings")
	path := withRecording(t, loc, fastMeter)
	passwordSet(t)
	checkWas, stopWas := checkLoad, stopped
	t.Cleanup(func() { checkLoad, stopped = checkWas, stopWas })
	checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
	stopped = func() { time.Sleep(200 * time.Millisecond) }
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if n := strings.Count(errOut.String(), "recording is off: the simulation runs on scripted measurements"); n != 1 {
		t.Errorf("said %d times that recording is off:\n%s", n, errOut.String())
	}
	if _, err := os.Stat(loc); err == nil {
		ents, _ := os.ReadDir(loc)
		t.Errorf("a scripted simulation wrote %v", ents)
	}
}

// REQ-LIVE-SIMULATION-001.C6, REQ-SITE-RECORDER-001.C1: a live simulation on
// synthetic readings published to a broker records the real grid reading as
// real and the simulated charger's draw as simulated; read back with the
// existing reader and replayed in recorded order, the uncontrolled power is the
// real reading alone, never netted by the simulated draw.
func TestLiveSimulationRecordsRealReadingsApartFromSimulatedDraw(t *testing.T) {
	b := brokertest.Start(t)
	loc := filepath.Join(t.TempDir(), "recordings")
	path, _ := liveSite(t, b, "\n  meter_interval: 20ms\nrecording:\n  location: "+loc)
	passwordSet(t)
	getenvWas := getenv
	getenv = func(k string) (string, bool) { return "pw", k == config.PasswordEnv }
	t.Cleanup(func() { getenv = getenvWas })
	checkWas, stopWas := checkLoad, stopped
	t.Cleanup(func() { checkLoad, stopped = checkWas, stopWas })
	checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
	stopped = func() {
		until(t, "the live run records the real reading and the simulated draw", func() bool {
			b.Publish(t, "site/grid", []byte(`{"power": -3000}`), false)
			days, err := realdays.Days(loc)
			if err != nil {
				return false
			}
			var grid, load bool
			for _, m := range days[0].Measurements() {
				grid = grid || m.Role == realdays.RoleSite
				load = load || m.Role == realdays.RoleLoad
			}
			return grid && load
		})
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	ms := recorded(t, loc)
	for _, m := range ms {
		switch m.Role {
		case realdays.RoleSite:
			if m.Origin != realdays.OriginReal || m.Name == realdays.NameGrid && m.Value != -3000 {
				t.Errorf("site line %+v, want the real broker reading -3000", m)
			}
		case realdays.RoleLoad:
			if m.Origin != realdays.OriginSimulated {
				t.Errorf("load line %+v, want simulated", m)
			}
		}
	}
	for _, u := range realdays.UncontrolledPower(ms) {
		if u.PowerW != -3000 {
			t.Errorf("replayed uncontrolled power %v, want the real reading -3000 alone", u.PowerW)
		}
	}
}

// REQ-SITE-RECORDER-001.C1, REQ-CONFIG-REFUSED-001: a location inside a directory
// holding a version-control entry is refused by validate and by run at start,
// naming the problem, and one just outside it is accepted.
func TestRecordingInsideARepositoryIsRefused(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "repo", ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	passwordSet(t)
	inside := withRecording(t, filepath.Join(root, "repo", "days"), "")
	for _, cmd := range []string{"validate", "run"} {
		var out, errOut bytes.Buffer
		code := run([]string{cmd, inside}, &out, &errOut)
		if code != exitRefused || !strings.Contains(out.String()+errOut.String(), "recording.location") ||
			!strings.Contains(out.String()+errOut.String(), "inside a repository") {
			t.Errorf("%s: exit %d, %q %q", cmd, code, out.String(), errOut.String())
		}
	}
	outside := withRecording(t, filepath.Join(root, "days"), "")
	var out, errOut bytes.Buffer
	if code := run([]string{"validate", outside}, &out, &errOut); code != exitOK {
		t.Errorf("a location just outside the repository: exit %d, %q %q", code, out.String(), errOut.String())
	}
}
