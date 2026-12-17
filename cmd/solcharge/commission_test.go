package main

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ctlchan"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// stateSite writes the example with its state directory set to a new
// directory, and gives the file and the directory.
func stateSite(t *testing.T) (path, dir string) {
	t.Helper()
	dir = shortDir(t)
	return writeEdited(t, "state_dir: /var/lib/solcharge", "state_dir: "+dir), dir
}

// shortDir is a new directory whose path leaves room for the control channel's
// socket under it, which a test's own long temporary directory does not on
// every host.
func shortDir(t *testing.T) string {
	t.Helper()
	d, err := os.MkdirTemp("", "sc")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	return d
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

// inSystem is what a test of the commission command gets back from a system it
// started, asked for a check, and stopped.
type inSystem struct {
	code        int    // the commission command's exit code
	out, errOut string // what it printed
	runCode     int    // the system's own exit code
	runLog      string // the system's log
}

// commissionRunning starts the system as run does and, once it serves its
// control channel, runs the commission command with args as a client of it,
// then stops the system; the system keeps the result as it stops
// (DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM).
func commissionRunning(t *testing.T, path string, args ...string) inSystem {
	t.Helper()
	var r inSystem
	var out, errOut safeBuf
	was := stopped
	t.Cleanup(func() { stopped = was })
	stopped = func() {
		r.code = run(append([]string{"commission", path}, args...), &out, &errOut)
	}
	var sysOut bytes.Buffer
	log := &safeBuf{}
	r.runCode = run([]string{"run", path}, &sysOut, log)
	r.out, r.errOut, r.runLog = out.String(), errOut.String(), log.String()
	return r
}

// REQ-COMMISSIONING-CHECK-001.C5, REQ-COMMISSIONING-VALIDITY-001.C1: the
// commission command, a client of the running system, prints a human report,
// the running system keeps the structured result in the one state file in the
// configured state directory, and the command exits 0 on a pass and 1
// otherwise; the kept pass is read back as the system starts.
func TestCommissionCommandReportsKeepsAndExits(t *testing.T) {
	for _, c := range []struct {
		ok   bool
		code int
		word string
	}{{true, exitOK, "PASSED"}, {false, exitRefused, "FAILED"}} {
		commissionRig(t, passed(c.ok))
		path, dir := stateSite(t)
		r := commissionRunning(t, path)
		if r.code != c.code || r.runCode != exitOK {
			t.Fatalf("exit %d (system %d), want %d: %s%s", r.code, r.runCode, c.code, r.errOut, r.runLog)
		}
		if !strings.Contains(r.out, "load charger is under commissioning") {
			t.Errorf("the output does not say the load is under commissioning:\n%s", r.out)
		}
		if !strings.Contains(r.out, "load charger: commissioning check "+c.word) {
			t.Errorf("the report does not give the verdict %s:\n%s", c.word, r.out)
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

// JRN-CONFIGURE-SITE-001.C7, DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM:
// the commission command is only a client: with no system running on the
// installation it checks nothing, writes nothing, and says how to start one.
func TestCommissionCommandNeedsTheRunningSystem(t *testing.T) {
	commissionRig(t, func(context.Context, commission.Env) commission.Record {
		t.Error("a check ran with no system running")
		return commission.Record{}
	})
	path, dir := stateSite(t)
	var out, errOut bytes.Buffer
	if code := run([]string{"commission", path}, &out, &errOut); code != exitRefused {
		t.Fatalf("exit %d, want refused", code)
	}
	if !strings.Contains(errOut.String(), "not running") || !strings.Contains(errOut.String(), "solcharge run "+path) {
		t.Errorf("the refusal does not say how to start the system: %s", errOut.String())
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 0 {
		t.Errorf("the command wrote to the state directory: %v", entries)
	}
}

// Near-miss, DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: a caller that
// cannot read the channel's proof of the installer's access is refused and no
// check runs; the same request from the installer is served.
func TestCommissionCommandRefusesACallerWithoutTheInstallersAccess(t *testing.T) {
	if os.Getuid() == 0 {
		t.Skip("a superuser reads every file")
	}
	ran := 0
	commissionRig(t, func(ctx context.Context, e commission.Env) commission.Record {
		ran++
		return passed(true)(ctx, e)
	})
	path, dir := stateSite(t)
	was := stopped
	t.Cleanup(func() { stopped = was })
	var denied, allowed int
	var errOut safeBuf
	stopped = func() {
		tok := filepath.Join(dir, "control", "token")
		if err := os.Chmod(tok, 0); err != nil {
			t.Error(err)
		}
		denied = run([]string{"commission", path}, io.Discard, &errOut)
		if err := os.Chmod(tok, 0o600); err != nil {
			t.Error(err)
		}
		allowed = run([]string{"commission", path}, io.Discard, &errOut)
	}
	if code := run([]string{"run", path}, io.Discard, &safeBuf{}); code != exitOK {
		t.Fatal(code)
	}
	if denied != exitRefused || !strings.Contains(errOut.String(), "installer's access") {
		t.Errorf("a caller without access: exit %d, %q", denied, errOut.String())
	}
	if allowed != exitOK || ran != 1 {
		t.Errorf("the installer: exit %d, %d checks ran, want 1", allowed, ran)
	}
}

// blocking is a check that runs until it is ended, as one of several steps in
// a sweep does, and then gives the record of a check ended early.
func blocking(started chan<- struct{}) func(context.Context, commission.Env) commission.Record {
	return func(ctx context.Context, e commission.Env) commission.Record {
		started <- struct{}{}
		<-ctx.Done()
		return commission.Record{Passed: false, DeviceType: "ocpp-charger", Identity: "X", Steps: []commission.Step{},
			Findings: []commission.Finding{{Kind: commission.KindInterrupted, Message: "the check was ended before it finished"}}}
	}
}

// Boundary, REQ-COMMISSIONING-CHECK-001.C3, JRN-CONFIGURE-SITE-001.C7: a client
// that disconnects mid-check, or is told to stop, ends the check as a failed
// one; the running system keeps the failure and its reason in the state record
// and no pass comes of it.
func TestCommissionCheckEndsAsFailedWhenItsClientGoes(t *testing.T) {
	started := make(chan struct{}, 1)
	commissionRig(t, blocking(started))
	path, dir := stateSite(t)
	wasInt, wasStop := interrupted, stopped
	t.Cleanup(func() { interrupted, stopped = wasInt, wasStop })
	ctx, cancel := context.WithCancel(context.Background())
	interrupted = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	var code int
	var out, errOut safeBuf
	stopped = func() {
		go func() { <-started; cancel() }()
		code = run([]string{"commission", path}, &out, &errOut)
		// the check ends and is kept as the system goes on running
		until(t, "the failure is kept", func() bool {
			sec, _, err := commission.Read(dir)
			return err == nil && len(sec.Loads["charger"].Findings) == 1
		})
	}
	log := &safeBuf{}
	if r := run([]string{"run", path}, io.Discard, log); r != exitOK {
		t.Fatalf("the system exited %d: %s", r, log.String())
	}
	if code != exitRefused {
		t.Errorf("the client exited %d, want refused", code)
	}
	sec, _, err := commission.Read(dir)
	rec := sec.Loads["charger"]
	if err != nil || rec.Passed || len(rec.Findings) != 1 || rec.Findings[0].Kind != commission.KindInterrupted {
		t.Errorf("the failed check is not in the state record: %+v, %v", rec, err)
	}
}

// Boundary, REQ-COMMISSIONING-CHECK-001.C3: the system stopping mid-check ends
// the check as a failed one before the system's links and writer close; the
// failure is in the state record and the client is told it ended.
func TestCommissionCheckEndsAsFailedWhenTheSystemStops(t *testing.T) {
	started := make(chan struct{}, 1)
	commissionRig(t, blocking(started))
	path, dir := stateSite(t)
	was := stopped
	t.Cleanup(func() { stopped = was })
	var code int
	var out, errOut safeBuf
	done := make(chan struct{})
	stopped = func() {
		go func() {
			code = run([]string{"commission", path}, &out, &errOut)
			close(done)
		}()
		<-started // the check is under way; the system is told to stop
	}
	log := &safeBuf{}
	if r := run([]string{"run", path}, io.Discard, log); r != exitOK {
		t.Fatalf("the system exited %d: %s", r, log.String())
	}
	<-done
	if code != exitRefused || !strings.Contains(out.String(), "commissioning check FAILED") {
		t.Errorf("the client: exit %d, %q %q", code, out.String(), errOut.String())
	}
	sec, _, err := commission.Read(dir)
	if rec := sec.Loads["charger"]; err != nil || rec.Passed || len(rec.Findings) != 1 {
		t.Errorf("the failure is not in the state record: %+v, %v", rec, err)
	}
}

// REQ-COMMISSIONING-CHECK-001.C6: a request for a load already under a check is
// refused with the reason, and the check under way is not disturbed.
func TestCommissionRefusesALoadAlreadyUnderACheck(t *testing.T) {
	started := make(chan struct{}, 2)
	release := make(chan struct{})
	commissionRig(t, func(ctx context.Context, e commission.Env) commission.Record {
		started <- struct{}{}
		<-release
		return passed(true)(ctx, e)
	})
	path, _ := stateSite(t)
	was := stopped
	t.Cleanup(func() { stopped = was })
	var first, second int
	var out2, err2 safeBuf
	stopped = func() {
		done := make(chan struct{})
		go func() { first = run([]string{"commission", path, "charger"}, io.Discard, io.Discard); close(done) }()
		<-started
		second = run([]string{"commission", path, "charger"}, &out2, &err2)
		close(release)
		<-done
	}
	if r := run([]string{"run", path}, io.Discard, &safeBuf{}); r != exitOK {
		t.Fatal(r)
	}
	if second != exitRefused || !strings.Contains(err2.String(), "already under a commissioning check") {
		t.Errorf("the second request: exit %d, %q", second, err2.String())
	}
	if first != exitOK {
		t.Errorf("the check under way was disturbed: exit %d", first)
	}
	if len(started) != 0 {
		t.Error("a second check started")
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
	if r := commissionRunning(t, path); r.code != exitRefused {
		t.Fatalf("exit %d: %s", r.code, r.errOut)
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
	r := commissionRunning(t, path)
	if r.code != exitRefused {
		t.Fatalf("exit %d: %s", r.code, r.errOut)
	}
	if fi, err := os.Stat(state.Path(dir)); err != nil || !fi.IsDir() {
		t.Errorf("the unreadable state file was replaced: %v", err)
	}
	if !strings.Contains(r.errOut, "not overwritten") {
		t.Errorf("the refusal does not say the file is kept: %s", r.errOut)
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
	was, wasSim, wasClock, wasStop := startSimulators, simulated, runClock, stopped
	defer func() {
		startSimulators, simulated, runClock, stopped = was, wasSim, wasClock, wasStop
	}()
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

// keep writes the commissioning section into the state file in dir, as a test
// does to give the system passes an earlier run earned.
func keep(dir string, file state.File, sec commission.Section) error {
	f, err := file.With(commission.SectionName, sec)
	if err != nil {
		return err
	}
	w := state.NewWriter(dir)
	w.Put(f)
	return w.Close()
}

// secondLoad is a second charger entry for the example's loads list.
const secondLoad = `  - name: van
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 32
    fail_safe_confirm_time: 2m
    charge_point_id: cp-van
    pause_method: zero-limit
    draw:
      freshness: 30s
      plausible:
        min_w: -50
        max_w: 10800
`

// Boundary, REQ-COMMISSIONING-CHECK-001.C3: a caller that goes away while one
// load of several is checked ends only that load's check as failed; the loads
// not reached are not checked and keep the passes they had.
func TestCommissionAbandonedBatchRevokesOnlyTheLoadBeingChecked(t *testing.T) {
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(b), "        max_w: 10800\n", "        max_w: 10800\n"+secondLoad, 1)
	inst, rep := config.Parse([]byte(text), device.Compiled())
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	if n := len(inst.Loads()); n != 2 {
		t.Fatalf("the installation has %d loads, want 2", n)
	}
	clk := simsite.NewVirtual(time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC))
	site := simsite.New(clk)
	loads, err := load.New(inst, clk, site, map[string]load.Driver{"charger": loadtest.New(load.Report{}), "van": loadtest.New(load.Report{})})
	if err != nil {
		t.Fatal(err)
	}
	earlier := map[string]commission.Record{}
	for _, l := range inst.Loads() {
		earlier[l.Name] = commission.Record{Passed: true, DeviceType: "ocpp-charger", Identity: "X", Entry: commission.EntryOf(l)}
	}
	passes := commission.NewCoverage(inst, commission.Section{Loads: earlier})
	l := loop.New(loop.Options{Clock: clk, Loads: loads.Control, Log: io.Discard})
	was := checkLoad
	t.Cleanup(func() { checkLoad = was })
	ctx, cancel := context.WithCancel(context.Background())
	var checked []string
	checkLoad = func(ctx context.Context, e commission.Env) commission.Record {
		checked = append(checked, e.Load)
		cancel() // the caller goes away during the first load's check
		<-ctx.Done()
		return commission.Record{Passed: false, DeviceType: "ocpp-charger", Identity: "X",
			Findings: []commission.Finding{{Kind: commission.KindInterrupted, Message: "the check was ended before it finished"}}}
	}
	c := &commissioner{inst: inst, loads: loads, passes: passes, loop: l, sleep: func(time.Duration) {}}
	end := c.commission(ctx, ctlchan.Request{Kind: commissionKind}, func(ctlchan.Message) {})
	if end.Passed || len(checked) != 1 {
		t.Fatalf("passed %v, checked %v: want one load checked and no pass", end.Passed, checked)
	}
	first, other := checked[0], "van"
	if first == "van" {
		other = "charger"
	}
	if ok, _ := passes.Covers(first, load.Report{Identity: "X"}); ok {
		t.Errorf("the load being checked, %s, is still covered after its check was interrupted", first)
	}
	if ok, why := passes.Covers(other, load.Report{Identity: "X"}); !ok {
		t.Errorf("the load %s, never reached, lost its earlier pass: %s", other, why)
	}
	if _, err := loads.Commissioning.Claim(other); err != nil {
		t.Errorf("the load never reached is still held: %v", err)
	}
}
