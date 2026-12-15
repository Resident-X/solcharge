package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
)

// failRecorder is the handle the replay's independent safety check reports
// to in this test: it keeps what the check refuses and raises nothing.
type failRecorder struct {
	testing.TB
	errs []string
}

func (f *failRecorder) Helper() {}
func (f *failRecorder) Errorf(format string, a ...any) {
	f.errs = append(f.errs, fmt.Sprintf(format, a...))
}
func (f *failRecorder) Error(a ...any) { f.errs = append(f.errs, fmt.Sprint(a...)) }
func (f *failRecorder) Fatalf(format string, a ...any) {
	f.errs = append(f.errs, fmt.Sprintf(format, a...))
}
func (f *failRecorder) Fatal(a ...any)      { f.errs = append(f.errs, fmt.Sprint(a...)) }
func (f *failRecorder) Logf(string, ...any) {}
func (f *failRecorder) Log(...any)          {}

// nearMissSite is an installation read from the example, and a commissioning
// pass for its one load, for a replay of a synthetic tap.
func nearMissSite(t *testing.T) (*config.Installation, commission.Section, string) {
	t.Helper()
	passwordSet(t)
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	cfg := string(b)
	for _, e := range [][2]string{
		{"state_dir: /var/lib/solcharge", "state_dir: " + t.TempDir()},
		{"Required.\n    unit: W\n", "Required.\n    unit: kW\n"},
		{"  import_limit_w: 0\n", "  import_limit_w: 500\n"},
	} {
		if !strings.Contains(cfg, e[0]) {
			t.Fatalf("the example has no %q", e[0])
		}
		cfg = strings.Replace(cfg, e[0], e[1], 1)
	}
	path := t.TempDir() + "/site.yaml"
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, code := read(path, os.Stderr, os.Stderr)
	if inst == nil {
		t.Fatalf("the file is refused: %d", code)
	}
	l := inst.Loads()[0]
	sec := commission.Section{Loads: map[string]commission.Record{l.Name: {
		DeviceType: l.Declaration.Type, Identity: "unit-1", Entry: commission.EntryOf(l), Passed: true}}}
	return inst, sec, l.Name
}

func gridMsg(at time.Time, w float64) relEvent {
	return relEvent{kind: "msg", at: at, msg: broker.Message{Topic: "site/grid",
		Payload: []byte(fmt.Sprintf(`{"power": %v, "time": %q}`, w/1000, at.Format(time.RFC3339Nano)))}}
}

// tapOverLimit is a synthetic tap of a load drawing above its floor while the
// site's import stays above the import limit from the start, a decision every
// five seconds for ninety.
func tapOverLimit(t0 time.Time) []relEvent {
	var ev []relEvent
	for s := 0; s <= 90; s += 5 {
		at := t0.Add(time.Duration(s) * time.Second)
		ev = append(ev, gridMsg(at, 1800),
			relEvent{kind: "report", at: at, rep: load.Report{Available: true, Identity: "unit-1", Device: "sim", RunState: protect.Running,
				Draw: site.Reading{Value: 2000, Received: at}, Link: t0.Add(-time.Hour), FailSafeArmed: t0.Add(-time.Hour), LastReport: at}},
			relEvent{kind: "send", at: at})
	}
	return ev
}

// REQ-CAP-REDUCTION-001.C1: the replay's independent safety check refuses a
// decision that keeps the load above its floor once the import has stayed
// above the limit for the cap time (the load is held at the level it was at
// where the decision cuts it), and refuses nothing where the load is cut in
// time. The recorder takes the check's refusals, so the test sees them in
// place of failing.
func TestReplayRefusesLoadKeptPastTheCapTime(t *testing.T) {
	inst, sec, _ := nearMissSite(t)
	t0 := time.Date(2026, 12, 14, 9, 0, 0, 0, time.UTC)
	capTime := inst.Site().ImportLimitTime

	rec := &failRecorder{}
	r := &relRig{t: t, checkTB: rec}
	if got := r.replay(inst, tapOverLimit(t0), sec); len(got) != 19 {
		t.Fatalf("the replay took %d decisions, want 19", len(got))
	}
	if len(rec.errs) != 0 {
		t.Fatalf("the load was cut at the cap time and the check refused it: %v", rec.errs)
	}

	rec = &failRecorder{}
	r = &relRig{t: t, checkTB: rec, kept: func(cmd core.Command) core.Command {
		if cmd.W() == 0 {
			cmd = core.Level(relFloorW)
		}
		return cmd
	}}
	r.replay(inst, tapOverLimit(t0), sec)
	if len(rec.errs) == 0 {
		t.Fatalf("a load kept above its floor past the %v cap time was not refused", capTime)
	}
	if !strings.Contains(rec.errs[0], "import limit") || !strings.Contains(rec.errs[0], "cap time") {
		t.Errorf("the refusal is not the cap-time one: %v", rec.errs[0])
	}
}
