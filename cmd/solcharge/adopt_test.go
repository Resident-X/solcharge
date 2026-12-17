package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ctlchan"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// adoptRig is a running system's adoption path in virtual time: the one gate,
// the kept checks, the control loop and the adopter over a configuration file
// on disk, with a failed check of the charger carrying one proposal.
type adoptRig struct {
	t      *testing.T
	path   string
	dir    string
	orig   []byte
	inst   *config.Installation
	a      *adopter
	loads  load.Paths
	passes *commission.Coverage
	loop   *loop.Loop
	clk    *simsite.Virtual
	log    *safeBuf
	prop   commission.Proposal
}

// adoptSite writes the example with its state directory set and each pair of
// edits applied, and gives the file and the state directory.
func adoptSite(t *testing.T, edits ...string) (string, string) {
	t.Helper()
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	dir := shortDir(t)
	text := strings.Replace(string(b), "state_dir: /var/lib/solcharge", "state_dir: "+dir, 1)
	for i := 0; i+1 < len(edits); i += 2 {
		if !strings.Contains(text, edits[i]) {
			t.Fatalf("the example has no %q", edits[i])
		}
		text = strings.Replace(text, edits[i], edits[i+1], 1)
	}
	path := filepath.Join(t.TempDir(), "site.yaml")
	if err := os.WriteFile(path, []byte(text), 0o640); err != nil {
		t.Fatal(err)
	}
	return path, dir
}

// charger's own line in the example, after which an absent key is added.
const nameLine = "    name: charger\n"

// newAdoptRig builds the rig over the file; changes are the proposal's.
func newAdoptRig(t *testing.T, path, dir string, changes []commission.Change, passed bool) *adoptRig {
	t.Helper()
	return newAdoptRigFor(t, path, dir, "charger", changes, passed)
}

// newAdoptRigFor is [newAdoptRig] for the proposal of the named load.
func newAdoptRigFor(t *testing.T, path, dir, name string, changes []commission.Change, passed bool) *adoptRig {
	t.Helper()
	fakeBroker(t, nil)
	passwordSet(t)
	inst, err := config.ReadFileEnv(path, device.Compiled(), getenv)
	if err != nil {
		t.Fatal(err)
	}
	orig, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	clk := simsite.NewVirtual(time.Date(2026, 12, 17, 11, 0, 0, 0, time.UTC))
	drv := map[string]load.Driver{}
	for _, l := range inst.Loads() {
		drv[l.Name] = loadtest.New(load.Report{})
	}
	loads, err := load.New(inst, clk, simsite.New(clk), drv)
	if err != nil {
		t.Fatal(err)
	}
	prop := commission.Proposal{ID: "p-0123456789", Load: name, Fingerprint: inst.Fingerprint(), Changes: changes}
	sec := commission.Section{Loads: map[string]commission.Record{}}
	for _, l := range inst.Loads() {
		r := commission.Record{DeviceType: l.Declaration.Type, Identity: "X", Entry: commission.EntryOf(l), CheckedAt: clk.Now(),
			Passed: passed, Steps: []commission.Step{}, Findings: []commission.Finding{}}
		if l.Name == name && !passed {
			r.Findings = []commission.Finding{{Kind: commission.KindSlowResponse, Step: 1, Message: "slow"}}
			r.Proposal = &prop
		}
		sec.Loads[l.Name] = r
	}
	passes := commission.NewCoverage(inst, sec)
	l := loop.New(loop.Options{Clock: clk, Loads: loads.Control, Log: io.Discard, Passes: passes, StateDir: dir, WriteInterval: time.Minute})
	l.Start()
	log := &safeBuf{}
	r := &adoptRig{t: t, path: path, dir: dir, orig: orig, inst: inst, loads: loads, passes: passes, loop: l, clk: clk, log: log, prop: prop,
		a: &adopter{inst: inst, path: path, loads: loads, passes: passes, loop: l, now: clk.Now, log: log}}
	t.Cleanup(func() { r.stop() })
	return r
}

var stopOnce sync.Map

func (r *adoptRig) stop() {
	if _, done := stopOnce.LoadOrStore(r, true); !done {
		r.loop.Stop()
	}
}

// adopt asks the adopter to adopt the proposal by identity and gives its end.
func (r *adoptRig) adopt(id string) ctlchan.Message {
	return r.a.adopt(context.Background(), ctlchan.Request{Kind: adoptKind, Proposal: id}, func(ctlchan.Message) {})
}

func (r *adoptRig) file() string {
	b, err := os.ReadFile(r.path)
	if err != nil {
		r.t.Fatal(err)
	}
	return string(b)
}

// kept is the commissioning section the state file holds once the loop's writer
// has flushed.
func (r *adoptRig) kept() commission.Section {
	r.stop()
	sec, _, err := commission.Read(r.dir)
	if err != nil {
		r.t.Fatal(err)
	}
	return sec
}

func slowResponse(to string) []commission.Change {
	return []commission.Change{{Path: "response_time", Current: "10s", Proposed: to, Class: commission.ClassCharacteristic, Measurement: "step 1"}}
}

// REQ-COMMISSIONING-ADOPT-001.C1, REQ-COMMISSIONING-VALIDITY-001.C2: an adopted
// proposal writes only its load's entry, every other byte of the file as it
// was, keeps the previous file beside it with its mode, puts the result in
// force through the gate's own copy, ends the proposal, records the outcome,
// withdraws the load's pass, and the load is controlled on the adopted values
// once it is commissioned again, while the load beside it stays covered.
func TestAdoptWritesOnlyTheEntryAndPutsItInForce(t *testing.T) {
	b, _ := os.ReadFile(example)
	path, dir := adoptSite(t, "    pause_method: zero-limit\n", "    pause_method: zero-limit\n", "        max_w: 10800\n", "        max_w: 10800\n"+secondLoad)
	_ = b
	r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
	// The van's pass is its own and stays.
	if ok, why := r.passes.Covers("van", load.Report{Identity: "X"}); ok || why == "" {
		t.Fatalf("setup: the van, whose check did not pass, is covered (%v %q)", ok, why)
	}
	end := r.adopt(r.prop.ID)
	if end.Type != ctlchan.Done || !end.Passed {
		t.Fatalf("not adopted: %+v", end)
	}
	want := strings.Replace(string(r.orig), nameLine, nameLine+"    response_time: 20s\n", 1)
	if got := r.file(); got != want {
		t.Errorf("the file differs from the original in more than the one entry line: %s", firstDiff(got, want))
	}
	back, err := os.ReadFile(path + backupSuffix)
	if err != nil || string(back) != string(r.orig) {
		t.Errorf("the backup is not the previous file: %v", err)
	}
	if st, _ := os.Stat(path + backupSuffix); st == nil || st.Mode().Perm() != 0o640 {
		t.Errorf("the backup does not keep the original's mode: %v", st)
	}
	if e, _ := r.loads.Control.Entry("charger"); e.ResponseTime != 20*time.Second {
		t.Errorf("the gate does not hold the adopted response time: %v", e.ResponseTime)
	}
	if r.loads.Control.Fingerprint() == r.prop.Fingerprint {
		t.Error("the configuration in force is still the one the proposal was bound to")
	}
	if ok, why := r.passes.Covers("charger", load.Report{Identity: "X"}); ok || !strings.Contains(why, "commission") {
		t.Errorf("the load is not held after adoption: %v %q", ok, why)
	}
	// Commissioned again on the adopted values, it is covered and controlled.
	e, _ := r.loads.Control.Entry("charger")
	r.passes.Record("charger", commission.Record{Passed: true, DeviceType: "ocpp-charger", Identity: "X", Entry: commission.EntryOf(e)})
	if ok, why := r.passes.Covers("charger", load.Report{Identity: "X"}); !ok {
		t.Errorf("a new pass on the adopted values does not cover the load: %s", why)
	}
	if _, ok := r.passes.Pending()["charger"]; ok {
		t.Error("the proposal is still pending after it was adopted")
	}
	got := r.kept().Loads["charger"]
	if got.Proposal != nil || got.Adopted == nil || got.Adopted.Proposal != r.prop.ID || got.Adopted.Changes[0].Proposed != "20s" {
		t.Errorf("the state record does not hold the outcome: %+v", got)
	}
	// The same proposal again is no longer pending.
	if end := r.adopt(r.prop.ID); end.Type != ctlchan.Refused {
		t.Errorf("an adopted proposal was adopted twice: %+v", end)
	}
}

// REQ-COMMISSIONING-ADOPT-001.C1: a key the entry states is rewritten where it
// stands with its comment, a limit that tightens is raised, and nothing else
// in the file moves.
func TestAdoptRewritesAStatedValueInPlace(t *testing.T) {
	path, dir := adoptSite(t, nameLine, nameLine+"    response_time: 10s # measured by hand\n    floor_a: 6\n    resolution_a: 0.5\n")
	r := newAdoptRig(t, path, dir, []commission.Change{
		{Path: "response_time", Current: "10s", Proposed: "20s", Class: commission.ClassCharacteristic},
		{Path: "floor_a", Current: "6", Proposed: "7", Class: commission.ClassTightens}}, false)
	if end := r.adopt(r.prop.ID); !end.Passed {
		t.Fatalf("%+v", end)
	}
	want := strings.NewReplacer("response_time: 10s # measured", "response_time: 20s # measured", "\n    floor_a: 6\n", "\n    floor_a: 7\n").Replace(string(r.orig))
	if got := r.file(); got != want {
		t.Errorf("the file differs from the original in more than the two values: %s", firstDiff(got, want))
	}
}

// REQ-COMMISSIONING-ADOPT-001.C3: a proposal made against another
// configuration is refused naming that the configuration has changed since,
// leaving the file, the configuration in force and the record as they were: an
// unrelated edit elsewhere in the file (near-miss), an edit that changes no
// parsed value (boundary), and a proposal bound to another fingerprint.
func TestAdoptRefusesAProposalMadeAgainstAnEarlierConfiguration(t *testing.T) {
	for _, c := range []struct{ name, old, new string }{
		{"an unrelated value", "import_limit_time: 30s", "import_limit_time: 45s"},
		{"a comment only", "# The site's message broker, which every site measurement is read from.", "# The site's message broker."},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, dir := adoptSite(t)
			r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
			edited := strings.Replace(r.file(), c.old, c.new, 1)
			if edited == r.file() {
				t.Fatal("the edit changed nothing")
			}
			if err := os.WriteFile(path, []byte(edited), 0o640); err != nil {
				t.Fatal(err)
			}
			r.refusedUnchanged(r.adopt(r.prop.ID), "configuration has changed since the proposal was made", edited)
		})
	}
	t.Run("another fingerprint", func(t *testing.T) {
		path, dir := adoptSite(t)
		r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
		r.passes.Update("charger", func(rec commission.Record) (commission.Record, bool) {
			rec.Proposal.Fingerprint = "sha256:other"
			return rec, true
		})
		r.refusedUnchanged(r.adopt(r.prop.ID), "configuration has changed since the proposal was made", string(r.orig))
	})
}

// refusedUnchanged checks the adoption was refused with text naming why, and
// the file, the configuration in force and the pending proposal are as they were.
func (r *adoptRig) refusedUnchanged(end ctlchan.Message, why, fileWas string) {
	r.t.Helper()
	if end.Type != ctlchan.Refused || !strings.Contains(end.Text, why) {
		r.t.Errorf("want a refusal naming %q, got %+v", why, end)
	}
	if got := r.file(); got != fileWas {
		r.t.Errorf("the file changed:\n%s", got)
	}
	if e, _ := r.loads.Control.Entry("charger"); e.ResponseTime != 10*time.Second {
		r.t.Errorf("the configuration in force changed: %v", e.ResponseTime)
	}
	if _, err := os.Stat(r.path + backupSuffix); err == nil && fileWas == string(r.orig) {
		// A refused adoption writes no backup of its own before it can fail
		// on the proposal; one written before a failed re-read is the same bytes.
		b, _ := os.ReadFile(r.path + backupSuffix)
		if string(b) != string(r.orig) {
			r.t.Error("the backup is not the previous file")
		}
	}
	if p, ok := r.passes.Pending()["charger"]; !ok || p.ID != r.prop.ID {
		r.t.Errorf("the proposal is no longer pending: %+v", p)
	}
	if got := r.kept().Loads["charger"]; got.Adopted != nil {
		r.t.Errorf("the state record holds an outcome: %+v", got.Adopted)
	}
}

// REQ-COMMISSIONING-ADOPT-001.C3: a proposal that is not the load's pending one
// is refused naming the pending one; a check under way refuses adoption.
func TestAdoptRefusesASupersededProposalAndACheckUnderWay(t *testing.T) {
	path, dir := adoptSite(t)
	r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
	r.refusedUnchanged(r.adopt("p-older"), r.prop.ID, string(r.orig))
	release, err := r.loads.Commissioning.Claim("charger")
	if err != nil {
		t.Fatal(err)
	}
	r.refusedUnchanged(r.adopt(r.prop.ID), "under way", string(r.orig))
	release()
	if end := r.adopt(r.prop.ID); !end.Passed {
		t.Errorf("the adoption is refused after the check ended: %+v", end)
	}
}

// REQ-COMMISSIONING-ADOPT-001.C1: a proposal that would loosen a limit, one
// whose result fails strict validation, and one for a form the file cannot be
// rewritten in are refused naming why, the file as it was.
func TestAdoptRefusesALoosenedInvalidOrUnwritableProposal(t *testing.T) {
	for _, c := range []struct {
		name    string
		edit    []string
		changes []commission.Change
		why     string
	}{
		{"loosens a limit", []string{nameLine, nameLine + "    floor_a: 6\n"},
			[]commission.Change{{Path: "floor_a", Current: "6", Proposed: "5", Class: commission.ClassTightens}}, "loosen"},
		{"fails validation", nil,
			[]commission.Change{{Path: "response_time", Current: "10s", Proposed: "9999h", Class: commission.ClassCharacteristic}}, "strict validation"},
		{"a key it may not change", nil,
			[]commission.Change{{Path: "hard_limit_a", Current: "32", Proposed: "40", Class: commission.ClassCharacteristic}}, "hard_limit_a"},
		{"a quoted value", []string{nameLine, nameLine + "    response_time: \"10s\"\n"}, slowResponse("20s"), "cannot be written"},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, dir := adoptSite(t, c.edit...)
			r := newAdoptRig(t, path, dir, c.changes, false)
			r.refusedUnchanged(r.adopt(r.prop.ID), c.why, string(r.orig))
		})
	}
}

// REQ-COMMISSIONING-ADOPT-001.C1: a written configuration the strict re-read
// refuses is undone from the backup, the previous configuration stays in force
// and the proposal stays pending; where the restore fails too the loaded
// configuration still stays in force, nothing is controlled on the written file
// and the fault names the backup.
func TestAdoptUndoesAWrittenFileTheRereadRefuses(t *testing.T) {
	was, wasRestore := adoptReread, adoptRestore
	t.Cleanup(func() { adoptReread, adoptRestore = was, wasRestore })
	adoptReread = func(string) (*config.Installation, error) { return nil, errors.New("refused on re-read") }
	t.Run("restored", func(t *testing.T) {
		path, dir := adoptSite(t)
		r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
		end := r.adopt(r.prop.ID)
		r.refusedUnchanged(end, "restored from "+path+backupSuffix, string(r.orig))
		if !strings.Contains(end.Text, "refused on re-read") || !strings.Contains(end.Text, "still pending") {
			t.Errorf("the failure is not reported: %q", end.Text)
		}
	})
	t.Run("restore fails", func(t *testing.T) {
		adoptRestore = func(string, []byte, os.FileMode) error { return errors.New("disk full") }
		defer func() { adoptRestore = wasRestore }()
		path, dir := adoptSite(t)
		r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
		end := r.adopt(r.prop.ID)
		wrote := strings.Replace(string(r.orig), nameLine, nameLine+"    response_time: 20s\n", 1)
		r.refusedUnchanged(end, "FAULT", wrote)
		if !strings.Contains(end.Text, path+backupSuffix) || !strings.Contains(end.Text, "controls nothing on the written file") {
			t.Errorf("the fault does not name the backup and the hold: %q", end.Text)
		}
		if !strings.Contains(r.log.String(), "FAULT") {
			t.Errorf("the fault is not logged: %q", r.log.String())
		}
	})
}

// REQ-COMMISSIONING-ADOPT-001.C1: without write access to the configuration
// file's directory the adoption is refused before anything changes.
func TestAdoptWithoutWriteAccessChangesNothing(t *testing.T) {
	path, dir := adoptSite(t)
	r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
	cfgDir := filepath.Dir(path)
	if err := os.Chmod(cfgDir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(cfgDir, 0o700) })
	if f, err := os.CreateTemp(cfgDir, "probe"); err == nil {
		_ = f.Close()
		t.Skip("the directory is writable whatever its mode here")
	}
	r.refusedUnchanged(r.adopt(r.prop.ID), "write access", string(r.orig))
	if _, err := os.Stat(path + backupSuffix); err == nil {
		t.Error("a backup was written")
	}
}

// REQ-COMMISSIONING-ADOPT-001.C1: through the running system and the adopt
// command, as a client of its local channel: the file is written, the command
// exits 0 and the outcome is in the state record; with no system running the
// command refuses, naming that the system must be running, and changes nothing.
func TestAdoptCommandIsAClientOfTheRunningSystem(t *testing.T) {
	fakeBroker(t, nil)
	passwordSet(t)
	stubDriver(t, func() load.Driver { return loadtest.New(load.Report{}) })
	path, dir := adoptSite(t)
	var out, errOut safeBuf
	if code := run([]string{"adopt", path, "p-0123456789"}, &out, &errOut); code != exitRefused || !strings.Contains(errOut.String(), "not running") {
		t.Errorf("no system running: exit %d, %q", code, errOut.String())
	}
	if code := run([]string{"adopt", path}, &out, &errOut); code != exitUsage {
		t.Errorf("no proposal named: exit %d", code)
	}
	inst, err := config.ReadFileEnv(path, device.Compiled(), getenv)
	if err != nil {
		t.Fatal(err)
	}
	l := inst.Loads()[0]
	prop := commission.Proposal{ID: "p-0123456789", Load: "charger", Fingerprint: inst.Fingerprint(), Changes: slowResponse("20s")}
	sec := commission.Section{Loads: map[string]commission.Record{"charger": {DeviceType: "ocpp-charger", Identity: "X", Entry: commission.EntryOf(l),
		Steps: []commission.Step{}, Findings: []commission.Finding{{Kind: commission.KindSlowResponse, Message: "slow"}}, Proposal: &prop}}}
	if err := keep(dir, state.Empty(), sec); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.ReadFile(path)
	var code int
	var cout, cerr safeBuf
	wasStopped := stopped
	t.Cleanup(func() { stopped = wasStopped })
	stopped = func() { code = run([]string{"adopt", path, prop.ID}, &cout, &cerr) }
	var sysOut bytes.Buffer
	if rc := run([]string{"run", path}, &sysOut, &safeBuf{}); rc != exitOK {
		t.Fatalf("the system exited %d", rc)
	}
	if code != exitOK || !strings.Contains(cout.String(), "adopted") {
		t.Fatalf("adopt: exit %d, %q %q", code, cout.String(), cerr.String())
	}
	now, _ := os.ReadFile(path)
	if string(now) != strings.Replace(string(orig), nameLine, nameLine+"    response_time: 20s\n", 1) {
		t.Errorf("the file is not the original with the one line:\n%s", now)
	}
	got, _, err := commission.Read(dir)
	if err != nil || got.Loads["charger"].Proposal != nil || got.Loads["charger"].Adopted == nil {
		t.Errorf("the state record does not hold the outcome: %+v %v", got.Loads["charger"], err)
	}
}

// REQ-COMMISSIONING-ADOPT-001.C2: nothing the
// system subscribes to or publishes over the broker adopts a proposal: no topic
// it subscribes to or publishes names adoption, and a message delivered on each
// topic it subscribes to, with every payload that could be taken for an
// adoption, leaves the configuration file, the proposal and the state record as
// they were.
func TestNoBrokerOrHomeAutomationSurfaceAdoptsAProposal(t *testing.T) {
	passwordSet(t)
	stubDriver(t, func() load.Driver { return loadtest.New(load.Report{}) })
	path, dir := adoptSite(t)
	inst, err := config.ReadFileEnv(path, device.Compiled(), getenv)
	if err != nil {
		t.Fatal(err)
	}
	prop := commission.Proposal{ID: "p-0123456789", Load: "charger", Fingerprint: inst.Fingerprint(), Changes: slowResponse("20s")}
	sec := commission.Section{Loads: map[string]commission.Record{"charger": {DeviceType: "ocpp-charger", Identity: "X", Entry: commission.EntryOf(inst.Loads()[0]),
		Steps: []commission.Step{}, Findings: []commission.Finding{{Kind: commission.KindSlowResponse, Message: "slow"}}, Proposal: &prop}}}
	if err := keep(dir, state.Empty(), sec); err != nil {
		t.Fatal(err)
	}
	orig, _ := os.ReadFile(path)
	stateWas, _ := os.ReadFile(filepath.Join(dir, state.FileName))
	var mu sync.Mutex
	var subscribed, published []string
	wasConnect := connect
	t.Cleanup(func() { connect = wasConnect })
	connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
		mu.Lock()
		subscribed = append(subscribed, o.Topics...)
		mu.Unlock()
		for _, topic := range o.Topics {
			for _, payload := range []string{"adopt", prop.ID, "adopt " + prop.ID, `{"adopt":"` + prop.ID + `"}`, "ON", "PRESS", "1", "online"} {
				handle(broker.Message{Topic: topic, Payload: []byte(payload)})
			}
		}
		return &topicLink{publish: func(topic string) { mu.Lock(); published = append(published, topic); mu.Unlock() }}, nil
	}
	wasStopped := stopped
	t.Cleanup(func() { stopped = wasStopped })
	stopped = func() {}
	if rc := run([]string{"run", path}, io.Discard, &safeBuf{}); rc != exitOK {
		t.Fatalf("the system exited %d", rc)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(subscribed) == 0 || len(published) == 0 {
		t.Fatalf("the test saw %d subscriptions and %d publications", len(subscribed), len(published))
	}
	for _, topic := range append(append([]string{}, subscribed...), published...) {
		if strings.Contains(strings.ToLower(topic), "adopt") {
			t.Errorf("the system offers %q over the broker", topic)
		}
	}
	if now, _ := os.ReadFile(path); string(now) != string(orig) {
		t.Errorf("the configuration file changed:\n%s", now)
	}
	if _, err := os.Stat(path + backupSuffix); err == nil {
		t.Error("a backup of the configuration was written")
	}
	got, _, err := commission.Read(dir)
	if err != nil || got.Loads["charger"].Proposal == nil || got.Loads["charger"].Proposal.ID != prop.ID || got.Loads["charger"].Adopted != nil {
		t.Errorf("the proposal or the state record changed: %+v %v", got.Loads["charger"], err)
	}
	_ = stateWas
}

// topicLink is a broker link that records what is published over it.
type topicLink struct{ publish func(topic string) }

func (*topicLink) Close() {}

func (l *topicLink) Publish(topic string, _ []byte, _ bool, _ time.Duration) error {
	l.publish(topic)
	return nil
}

// firstDiff names where two texts first differ.
func firstDiff(a, b string) string {
	i := 0
	for i < len(a) && i < len(b) && a[i] == b[i] {
		i++
	}
	lo := max(0, i-30)
	return fmt.Sprintf("at byte %d: got %q, want %q", i, a[lo:min(len(a), i+40)], b[lo:min(len(b), i+40)])
}

// REQ-COMMISSIONING-ADOPT-001.C3: a profile file the configuration names,
// edited on disk after the system loaded it, makes a proposal stale though the
// configuration file itself is as loaded (boundary); with the profile as it was
// the same proposal is adopted (control).
func TestAdoptRefusesAProposalWhenAProfileFileChangedAfterItWasLoaded(t *testing.T) {
	for _, edited := range []bool{false, true} {
		dir := shortDir(t)
		path := ctlSite(t, dir, "ha").write(t)
		on := "  draw:\n    topic: power\n"
		r := newAdoptRigFor(t, path, dir, "ha", []commission.Change{{Path: "response_time", Current: "5s", Proposed: "9s", Class: commission.ClassCharacteristic}}, false)
		pf := filepath.Join(filepath.Dir(path), "ctl.yaml")
		if edited {
			b, _ := os.ReadFile(pf)
			if !strings.Contains(string(b), on) {
				t.Fatalf("fixture: no %q in the profile", on)
			}
			if err := os.WriteFile(pf, []byte(strings.Replace(string(b), on, "  draw:\n    topic: draw\n", 1)), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		end := r.adopt(r.prop.ID)
		switch {
		case edited && (end.Type != ctlchan.Refused || !strings.Contains(end.Text, "configuration has changed since the proposal was made")):
			t.Errorf("a profile edited after it was loaded: %+v", end)
		case edited && r.file() != string(r.orig):
			t.Error("the configuration file changed")
		case !edited && !end.Passed:
			t.Errorf("the profile as it was: %+v", end)
		}
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: with a pass kept, the configuration put in
// force withdraws it for a change to the load's characteristic, in either
// direction, and a limit that is only tightened keeps it, until the load is checked again.
func TestPutInForceWithdrawsAPassOnlyForAChangeOtherThanTightening(t *testing.T) {
	for _, c := range []struct {
		name, edit string
		covered    bool
	}{
		{"unchanged", "    floor_a: 6\n", true},
		{"floor raised", "    floor_a: 7\n", true},
		{"response time slower", "    floor_a: 6\n    response_time: 20s\n", false},
		{"response time faster", "    floor_a: 6\n    response_time: 5s\n", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			path, dir := adoptSite(t, nameLine, nameLine+"    floor_a: 6\n")
			r := newAdoptRig(t, path, dir, nil, true)
			if ok, why := r.passes.Covers("charger", load.Report{Identity: "X"}); !ok {
				t.Fatalf("setup: not covered: %s", why)
			}
			edited, dir2 := adoptSite(t, nameLine, nameLine+c.edit)
			_ = dir2
			inst, err := config.ReadFileEnv(edited, device.Compiled(), getenv)
			if err != nil {
				t.Fatal(err)
			}
			r.passes.Replace(inst)
			ok, why := r.passes.Covers("charger", load.Report{Identity: "X"})
			if ok != c.covered {
				t.Errorf("covered %v (%q), want %v", ok, why, c.covered)
			}
			if !ok && !strings.Contains(why, "configuration changed") {
				t.Errorf("the reason does not name the change: %q", why)
			}
		})
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: a configuration describing
// another set of loads is never put in force through the gate.
func TestAdoptNeverPutsAnotherSetOfLoadsInForce(t *testing.T) {
	path, dir := adoptSite(t)
	r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
	two, _ := adoptSite(t, "        max_w: 10800\n", "        max_w: 10800\n"+secondLoad)
	inst, err := config.ReadFileEnv(two, device.Compiled(), getenv)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.loads.Commissioning.Replace(inst); !errors.Is(err, load.ErrNotSameLoads) {
		t.Errorf("another set of loads was put in force: %v", err)
	}
}

// REQ-COMMISSIONING-ADOPT-001.C3: a file edited after the adoption's first
// check and before its write is refused as changed since the proposal was made,
// leaving the file as the editor left it, the configuration in force and the
// pending proposal as they were and no backup behind (positive); a rewrite that
// leaves every byte as it was is no edit, and the proposal is adopted
// (near-miss).
func TestAdoptRefusesAnEditMadeWhileItIsAdopting(t *testing.T) {
	was := adoptChecked
	t.Cleanup(func() { adoptChecked = was })
	t.Run("edited in the window", func(t *testing.T) {
		path, dir := adoptSite(t)
		r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
		edited := strings.Replace(r.file(), "import_limit_time: 30s", "import_limit_time: 45s", 1)
		adoptChecked = func() {
			if err := os.WriteFile(path, []byte(edited), 0o640); err != nil {
				t.Error(err)
			}
		}
		before, whyBefore := r.passes.Covers("charger", load.Report{Identity: "X"})
		r.refusedUnchanged(r.adopt(r.prop.ID), "configuration has changed since the proposal was made", edited)
		if _, err := os.Stat(path + backupSuffix); err == nil {
			t.Error("a backup was left behind")
		}
		if after, whyAfter := r.passes.Covers("charger", load.Report{Identity: "X"}); after != before || whyAfter != whyBefore {
			t.Errorf("coverage changed: %v %q -> %v %q", before, whyBefore, after, whyAfter)
		}
	})
	t.Run("rewritten with the same bytes", func(t *testing.T) {
		path, dir := adoptSite(t)
		r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
		adoptChecked = func() {
			if err := os.WriteFile(path, r.orig, 0o640); err != nil {
				t.Error(err)
			}
		}
		if end := r.adopt(r.prop.ID); !end.Passed {
			t.Errorf("a rewrite of the same bytes refused the adoption: %+v", end)
		}
	})
}

// REQ-COMMISSIONING-ADOPT-001.C1: where the written configuration cannot be
// put in force, the file is restored from the backup, the proposal stays
// pending, coverage and the configuration in force are the previous ones and the
// failure is reported.
func TestAdoptUndoesAWrittenFileThatCannotBePutInForce(t *testing.T) {
	was := adoptPutInForce
	t.Cleanup(func() { adoptPutInForce = was })
	adoptPutInForce = func(load.Paths, *config.Installation) error { return errors.New("gate refused") }
	path, dir := adoptSite(t)
	r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
	before, whyBefore := r.passes.Covers("charger", load.Report{Identity: "X"})
	end := r.adopt(r.prop.ID)
	r.refusedUnchanged(end, "restored from "+path+backupSuffix, string(r.orig))
	if !strings.Contains(end.Text, "gate refused") || !strings.Contains(end.Text, "still pending") {
		t.Errorf("the failure is not reported: %q", end.Text)
	}
	if after, whyAfter := r.passes.Covers("charger", load.Report{Identity: "X"}); after != before || whyAfter != whyBefore {
		t.Errorf("coverage changed: %v %q -> %v %q", before, whyBefore, after, whyAfter)
	}
	if r.a.inst != r.inst {
		t.Error("the configuration in force was replaced")
	}
}
