package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// stateSite writes the example with its state directory set to a new
// directory, and gives the file and the directory.
func stateSite(t *testing.T) (path, dir string) {
	t.Helper()
	dir = t.TempDir()
	return writeEdited(t, "state_dir: /var/lib/solcharge", "state_dir: "+dir), dir
}

func passed(ok bool) func(context.Context, commission.Env) commission.Record {
	return func(_ context.Context, e commission.Env) commission.Record {
		return commission.Record{Passed: ok, DeviceType: "ocpp-charger", Identity: "X", Steps: []commission.Step{}, Findings: []commission.Finding{}}
	}
}

func commissionRig(t *testing.T, check func(context.Context, commission.Env) commission.Record) {
	t.Helper()
	fakeBroker(t, nil)
	passwordSet(t)
	stubDriver(t, func() load.Driver { return loadtest.New(load.Report{}) })
	was := checkLoad
	t.Cleanup(func() { checkLoad = was })
	checkLoad = check
}

// REQ-COMMISSIONING-CHECK-001.C5, REQ-COMMISSIONING-VALIDITY-001.C1: the
// commission command prints a human report, keeps the structured result in the
// one state file in the configured state directory, and exits 0 on a pass and 1
// otherwise; the kept pass is read back as the system starts.
func TestCommissionCommandReportsKeepsAndExits(t *testing.T) {
	for _, c := range []struct {
		ok   bool
		code int
		word string
	}{{true, exitOK, "PASSED"}, {false, exitRefused, "FAILED"}} {
		commissionRig(t, passed(c.ok))
		path, dir := stateSite(t)
		var out, errOut bytes.Buffer
		if code := run([]string{"commission", path}, &out, &errOut); code != c.code {
			t.Fatalf("exit %d, want %d: %s", code, c.code, errOut.String())
		}
		if !strings.Contains(out.String(), "load charger: commissioning check "+c.word) {
			t.Errorf("the report does not give the verdict %s:\n%s", c.word, out.String())
		}
		sec, _, err := commission.Read(dir)
		if err != nil || sec.Loads["charger"].Passed != c.ok || sec.Loads["charger"].Identity != "X" {
			t.Errorf("the state file does not hold the result: %+v, %v", sec, err)
		}
		if _, err := os.Stat(filepath.Join(dir, state.FileName)); err != nil {
			t.Error(err)
		}
	}
}

// REQ-COMMISSIONING-CHECK-001.C3: the commission command refuses a
// configuration the validate command refuses, with the same report, and an
// unknown load, and checks nothing.
func TestCommissionCommandRefusesWhatValidateRefuses(t *testing.T) {
	commissionRig(t, func(context.Context, commission.Env) commission.Record {
		t.Error("a check ran")
		return commission.Record{}
	})
	path := writeEdited(t, "  hard_limit_a: 63\n", "  hard_limt_a: 63\n")
	var v, vErr, c, cErr bytes.Buffer
	run([]string{"validate", path}, &v, &vErr)
	if code := run([]string{"commission", path}, &c, &cErr); code != exitRefused || c.String() != v.String() || cErr.String() != vErr.String() {
		t.Errorf("commission: exit %d, %q %q; validate: %q %q", code, c.String(), cErr.String(), v.String(), vErr.String())
	}
	good, _ := stateSite(t)
	cErr.Reset()
	if code := run([]string{"commission", good, "nosuchload"}, &c, &cErr); code != exitRefused || !strings.Contains(cErr.String(), "no load nosuchload") {
		t.Errorf("an unknown load: exit %d, %q", code, cErr.String())
	}
	if code := run([]string{"run", good, "charger"}, &c, &cErr); code != exitUsage {
		t.Errorf("a load named to run: exit %d, want usage", code)
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE: a state file of a newer version is never
// overwritten by the commission command.
func TestCommissionCommandKeepsANewerStateFile(t *testing.T) {
	commissionRig(t, passed(true))
	path, dir := stateSite(t)
	newer := `{"schema_version": 99, "sections": {}}`
	if err := os.WriteFile(state.Path(dir), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"commission", path}, &out, &errOut); code != exitRefused {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if b, _ := os.ReadFile(state.Path(dir)); string(b) != newer {
		t.Errorf("the newer state file was overwritten: %s", b)
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE: a state file that is present but cannot be
// read (here a directory in its place) is not replaced by the commission
// command, which exits refused.
func TestCommissionCommandKeepsAnUnreadableStateFile(t *testing.T) {
	commissionRig(t, passed(true))
	path, dir := stateSite(t)
	if err := os.Mkdir(state.Path(dir), 0o700); err != nil {
		t.Fatal(err)
	}
	var out, errOut bytes.Buffer
	if code := run([]string{"commission", path}, &out, &errOut); code != exitRefused {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if fi, err := os.Stat(state.Path(dir)); err != nil || !fi.IsDir() {
		t.Errorf("the unreadable state file was replaced: %v", err)
	}
	if !strings.Contains(errOut.String(), "not overwritten") {
		t.Errorf("the refusal does not say the file is kept: %s", errOut.String())
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C1, DEC-STATE-IN-ONE-ATOMIC-FILE: the control
// mode reads the kept passes as it starts; a missing, corrupt or newer state
// file is reported once and nothing is started or raised.
func TestRunReportsAnUnreadableStateFileOnce(t *testing.T) {
	for name, content := range map[string]string{"missing": "", "corrupt": "{not json", "newer": `{"schema_version": 7, "sections": {}}`} {
		t.Run(name, func(t *testing.T) {
			fakeBroker(t, nil)
			passwordSet(t)
			m := loadtest.New(load.Report{})
			stubDriver(t, func() load.Driver { return m })
			path, dir := stateSite(t)
			if content != "" {
				if err := os.WriteFile(state.Path(dir), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			wait := stopped
			defer func() { stopped = wait }()
			stopped = func() {}
			var out bytes.Buffer
			errOut := &safeBuf{}
			if code := run([]string{"run", path}, &out, errOut); code != exitOK {
				t.Fatalf("exit %d: %s", code, errOut.String())
			}
			if n := strings.Count(errOut.String(), "starting with no commissioning passes"); n != 1 {
				t.Errorf("the state file's fault is reported %d times, want once:\n%s", n, errOut.String())
			}
			if !strings.Contains(errOut.String(), "uncommissioned") {
				t.Errorf("the uncovered load is not logged as uncommissioned:\n%s", errOut.String())
			}
			for _, p := range m.Sent() {
				if p.Command().W > 0 {
					t.Errorf("a load with no pass was sent %+v", p.Command())
				}
			}
		})
	}
}

// REQ-DEVICE-SIMULATOR-001.C1, DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE:
// in the simulation mode the real check runs on each simulated charger before
// it is controlled, in virtual time, and the charger is then covered as a real
// one would be: the control loop raises it, and the site's state file is not
// written.
func TestSimulateCommissionsEachSimulatedCharger(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: commissions a simulated charger over a real OCPP link end to end, over 1s on a CI runner; runs in the daily full run and on demand")
	}
	passwordSet(t)
	path, dir := stateSite(t)
	port := freePort(t)
	b, _ := os.ReadFile(path)
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), `listen: ":8887"`, `listen: ":`+port+`"`, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	vclk := simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	var cp *simcp.ChargePoint
	settle := func() {
		if cp == nil {
			time.Sleep(5 * time.Millisecond)
			return
		}
		// The test reaches only the charge point: settled is every call it
		// sent answered, on three polls running, over a link that is up.
		sent, recv := cp.Frames()
		last, stable := [2]int{-1, -1}, 0
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); {
			time.Sleep(50 * time.Microsecond)
			sent, recv = cp.Frames()
			if cp.Awaiting() == 0 && [2]int{sent, recv} == last {
				if stable++; stable >= 3 {
					return
				}
			} else {
				stable = 0
			}
			last = [2]int{sent, recv}
		}
		t.Errorf("the charge point never settled: sent %d received %d awaiting %d", sent, recv, cp.Awaiting())
	}
	advance := func(d time.Duration) {
		for done := time.Duration(0); done < d; done += time.Second {
			vclk.Advance(time.Second)
			settle()
		}
	}
	was, wasSim, wasClock, wasEvery, wasStop := startSimulators, simulated, runClock, meterEvery, stopped
	defer func() {
		startSimulators, simulated, runClock, meterEvery, stopped = was, wasSim, wasClock, wasEvery, wasStop
	}()
	meterEvery = 5 * time.Second
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, advance }
	simulated = func(c *simcp.ChargePoint) { cp = c }
	stopped = func() { advance(10 * time.Minute) }
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	log := errOut.String()
	if !strings.Contains(log, "load charger: commissioning check PASSED") {
		t.Fatalf("the simulated charger was not commissioned by a passing check:\n%s", log)
	}
	if strings.Contains(log, "uncommissioned") {
		t.Errorf("the covered simulated charger was reported uncommissioned:\n%s", log)
	}
	if got := cp.LimitA(); got <= 6 {
		t.Errorf("the control loop left the commissioned simulated charger at %v A, want it raised\n%s", got, log)
	}
	if _, err := os.Stat(state.Path(dir)); err == nil {
		t.Error("the simulation mode wrote the site's state file")
	}
}

var _ = config.PasswordEnv
