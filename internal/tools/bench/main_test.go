package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/realdays"
)

const window = "-scenarios=clear-summer/2 -from=6h30m -to=11h"

// shortWindow is a one-hour slice for tests that run the tool many times and
// assert on stored-file handling, not on the control.
const shortWindow = "-scenarios=clear-summer/2 -from=9h -to=10h"

// play runs the tool over the one-scenario morning window.
func play(t *testing.T, extra ...string) (code int, out, errs string) {
	t.Helper()
	t.Setenv(realdays.Env, "") // generated days only, whatever the machine holds
	var o, e bytes.Buffer
	code = run(append(strings.Fields(window), extra...), &o, &e)
	return code, o.String(), e.String()
}

// playShort is play over the one-hour slice.
func playShort(t *testing.T, extra ...string) (code int, out, errs string) {
	t.Helper()
	t.Setenv(realdays.Env, "")
	var o, e bytes.Buffer
	code = run(append(strings.Fields(shortWindow), extra...), &o, &e)
	return code, o.String(), e.String()
}

// verdicts are the fixed set of words a row's verdict is one of.
var verdicts = map[string]bool{"change": true, "no change": true, "ranking differs": true}

// REQ-BENCH-COMPARE-001.C1: a candidate given as tuning values is run without
// a code change and reported against the baseline, per scenario and in total.
// A tuning value that changes the control shows as a change; the table gives
// every row its identifier, score, both values, the difference and one verdict.
func TestTuningSetsAreComparedAndEveryRowIsComplete(t *testing.T) {
	code, out, errs := play(t, "-candidate-set=export_margin_w=2000,hysteresis_a=3")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d: %s", code, errs)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if lines[0] != "scenario\tscore\tbaseline\tcandidate\tdifference\tverdict" {
		t.Fatalf("header %q", lines[0])
	}
	seen := map[string]bool{}
	for _, l := range lines[1:] {
		if strings.HasPrefix(l, "recorded days\tskipped\t") {
			continue
		}
		f := strings.Split(l, "\t")
		if len(f) != 6 || !verdicts[f[5]] || f[0] == "" || f[1] == "" || f[2] == "" || f[3] == "" || f[4] == "" {
			t.Errorf("row %q lacks a value or carries a verdict outside the fixed set", l)
		}
		seen[f[0]+" "+f[1]] = true
	}
	for _, s := range []string{"clear-summer/2", "total"} {
		for _, n := range []string{"unintended-import-wh", "intended-import-wh", "solar-used-wh", "missed-surplus-wh", "net-cost"} {
			if !seen[s+" "+n] {
				t.Errorf("no row for %s %s", s, n)
			}
		}
	}
	if !strings.Contains(out, "clear-summer/2\tsolar-used-wh\t") || !strings.Contains(out, "\tchange\n") {
		t.Errorf("a control change should show as a change:\n%s", out)
	}
}

// REQ-BENCH-COMPARE-001.C2: a candidate whose tuning equals the baseline's
// moves nothing, so every row is no change.
func TestUnchangedTuningIsNoChangeEverywhere(t *testing.T) {
	code, out, _ := play(t, "-candidate-set=export_margin_w=100")
	if code != 0 || strings.Contains(out, "\tchange\n") || strings.Contains(out, "ranking differs") {
		t.Errorf("exit %d, a run against itself reports a change:\n%s", code, out)
	}
}

// REQ-BENCH-COMPARE-001.C1: a stored score file stands as the baseline, and a
// file taken from other conditions is stale: reported and exit 1, never
// compared.
func TestStoredBaselineAndStaleBaseline(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "scores.json")
	if code, _, errs := play(t, "-write="+f); code != 0 {
		t.Fatalf("write: %d %s", code, errs)
	}
	code, out, _ := play(t, "-baseline-file="+f, "-candidate-set=export_margin_w=100")
	if code != 0 || strings.Contains(out, "\tchange\n") {
		t.Errorf("a stored baseline of the same tuning: exit %d\n%s", code, out)
	}
	b, _ := os.ReadFile(f)
	i := strings.Index(string(b), `"digest": "`) + len(`"digest": "`)
	stale := string(b[:i]) + "x" + string(b[i+1:])
	if err := os.WriteFile(f, []byte(stale), 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, _ = play(t, "-baseline-file="+f)
	if code != 1 || !strings.Contains(out, "stale baseline\tclear-summer/2") || strings.Contains(out, "clear-summer/2\tnet-cost") {
		t.Errorf("a stale baseline: exit %d\n%s", code, out)
	}
}

// A stored baseline taken over another window or at other reference values is
// stale on the same path as a digest mismatch: reported, exit 1, never compared.
// A matching one is compared; a duplicate id in the file is a bad input.
func TestStoredBaselineConditionsAndDuplicates(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "scores.json")
	if code, _, errs := playShort(t, "-write="+f); code != 0 {
		t.Fatalf("write: %d %s", code, errs)
	}
	// wrong window: the file was written over 9h-10h
	var o, e bytes.Buffer
	code := run([]string{"-scenarios=clear-summer/2", "-from=9h", "-to=9h30m", "-baseline-file=" + f}, &o, &e)
	if code != 1 || !strings.Contains(o.String(), "stale baseline\tclear-summer/2") || strings.Contains(o.String(), "clear-summer/2\tnet-cost") {
		t.Errorf("wrong window: exit %d\n%s", code, o.String())
	}
	cfg := filepath.Join(dir, "c.json")
	for name, body := range map[string]string{"import": `{"import_value":0.4}`, "export": `{"export_value":0.1}`} {
		if err := os.WriteFile(cfg, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		code, out, _ := playShort(t, "-baseline-file="+f, "-config="+cfg)
		if code != 1 || !strings.Contains(out, "stale baseline\tclear-summer/2") || strings.Contains(out, "clear-summer/2\tnet-cost") {
			t.Errorf("wrong %s value: exit %d\n%s", name, code, out)
		}
	}
	if code, out, _ := playShort(t, "-baseline-file="+f); code != 0 || !strings.Contains(out, "clear-summer/2\tnet-cost") {
		t.Errorf("matching conditions: exit %d\n%s", code, out)
	}
	// a baseline day absent from the candidate is reported, exit 1
	code, out, _ := playShort(t, "-baseline-file="+f, "-candidate-set=export_margin_w=100")
	if code != 0 {
		t.Fatalf("same day set: exit %d\n%s", code, out)
	}
	code = run([]string{"-scenarios=clear-summer/3", "-from=9h", "-to=10h", "-baseline-file=" + f}, &o, &e)
	if code != 1 || !strings.Contains(o.String(), "stale baseline\tclear-summer/2\tthe candidate holds no such scenario") {
		t.Errorf("missing candidate day: exit %d\n%s", code, o.String())
	}
	// duplicate id in the file
	b, _ := os.ReadFile(f)
	var doc struct{ Scenarios []json.RawMessage }
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	dup, _ := json.Marshal(map[string]any{"scenarios": append(doc.Scenarios, doc.Scenarios...)})
	if err := os.WriteFile(f, dup, 0o644); err != nil {
		t.Fatal(err)
	}
	if code, _, errs := playShort(t, "-baseline-file="+f); code != 1 || !strings.Contains(errs, "more than once") {
		t.Errorf("duplicate id: exit %d %q", code, errs)
	}
}

func TestBadUsageAndBadInputExitCodes(t *testing.T) {
	var o, e bytes.Buffer
	if c := run(nil, &o, &e); c != 2 {
		t.Errorf("no scenarios: exit %d", c)
	}
	if c, _, _ := play(t, "-baseline-set=a=1", "-baseline-file=x"); c != 2 {
		t.Errorf("both baseline forms: exit %d", c)
	}
	if c, _, errs := play(t, "-candidate-set=no_such_key=1"); c != 1 || errs == "" {
		t.Errorf("unknown tuning key: exit %d %q", c, errs)
	}
	if c, _, _ := play(t, "-baseline-file="+filepath.Join(t.TempDir(), "absent.json")); c != 1 {
		t.Errorf("unreadable baseline: exit %d", c)
	}
	bad := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(bad, []byte(`{"ratio_step":0}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if c, _, _ := play(t, "-config="+bad); c != 1 {
		t.Errorf("bad configuration: exit %d", c)
	}
}

// REQ-BENCH-COMPARE-001.C2, JRN-TUNE-CONTROL-001.C6: the full sweep over every
// condition class and a whole day: a candidate equal to the baseline is no
// change and flips no ranking anywhere. It is slow, so it runs in the daily
// full run and on demand, not in the fast suite.
func TestFullSweepOfUnchangedTuningIsNoChange(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: every class, a whole day each; runs in the daily full run and on demand")
	}
	var o, e bytes.Buffer
	if code := run([]string{"-scenarios=all", "-candidate-set=export_margin_w=100"}, &o, &e); code != 0 {
		t.Fatalf("exit %d: %s", code, e.String())
	}
	if strings.Contains(o.String(), "\tchange\n") || strings.Contains(o.String(), "ranking differs") {
		t.Errorf("an unchanged candidate reported a difference:\n%s", o.String())
	}
}

// recordedDir writes one synthetic recorded day in the export form (three
// hours of export from the roof with a house load step) to a temporary
// location.
func recordedDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "2027-01-01"), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	b.WriteString("time,epoch_s,grid_w,pv_w,home_w,meter_w,voltage_v\n")
	for i := 0; i <= 3*360; i++ {
		grid := -4000
		if i > 400 && i < 700 {
			grid = 300
		}
		fmt.Fprintf(&b, ",%d,%d,,,,\n", 1798761600+10*i, grid)
	}
	if err := os.WriteFile(filepath.Join(dir, "2027-01-01", "feed.csv"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// REQ-RECORDED-DATA-PRIVATE-001.C1: with no location the generated
// comparison runs in full, the recorded runs are reported as skipped, and the
// exit is 0.
func TestWithoutALocationRecordedRunsAreSkippedAndReported(t *testing.T) {
	code, out, errs := play(t, "-candidate-set=export_margin_w=2000")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d: %s", code, errs)
	}
	if !strings.Contains(out, "recorded days\tskipped\tSOLCHARGE_REAL_DAYS is unset\n") {
		t.Errorf("no skip line:\n%s", out)
	}
	if !strings.Contains(out, "total\tnet-cost\t") || strings.Contains(out, "recorded:") || strings.Contains(out, "recorded total") {
		t.Errorf("the generated comparison should be in full and no recorded row present:\n%s", out)
	}
}

// JRN-TUNE-CONTROL-001.C4, REQ-RECORDED-DATA-PRIVATE-001.C1: with a location
// the recorded days are compared apart from the generated ones, under their
// own total, followed by the agreement line.
func TestRecordedDaysAreComparedApartWithAnAgreementLine(t *testing.T) {
	t.Setenv(realdays.Env, recordedDir(t))
	var o, e bytes.Buffer
	code := run(append(strings.Fields(window), "-candidate-set=export_margin_w=2000,hysteresis_a=3"), &o, &e)
	out := o.String()
	if code != 0 || e.Len() != 0 {
		t.Fatalf("exit %d: %s", code, e.String())
	}
	for _, want := range []string{"\ntotal\tnet-cost\t", "\nrecorded:2027-01-01/feed.csv\tnet-cost\t", "\nrecorded total\tnet-cost\t", "\nreal and generated days\t"} {
		if !strings.Contains(out, want) {
			t.Errorf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(out, "skipped") {
		t.Errorf("a run with a location reported a skip:\n%s", out)
	}
	if i, j := strings.Index(out, "total\tnet-cost"), strings.Index(out, "recorded total\tnet-cost"); i < 0 || j < i {
		t.Errorf("the recorded comparison should follow the generated one:\n%s", out)
	}
}

// A location that is set but holds no recorded day exits 1, never passing
// silently.
func TestLocationWithNoRecordedDayFails(t *testing.T) {
	t.Setenv(realdays.Env, t.TempDir())
	var o, e bytes.Buffer
	if code := run(strings.Fields(window), &o, &e); code != 1 || !strings.Contains(e.String(), "no recorded day") {
		t.Errorf("exit %d: %s", code, e.String())
	}
}

// JRN-TUNE-CONTROL-001.C4: the recorded rows of a stored score file are kept
// apart: a written file holds them under the recorded prefix and reads back
// as a baseline of both sets.
func TestStoredScoresKeepRecordedRowsApart(t *testing.T) {
	t.Setenv(realdays.Env, recordedDir(t))
	f := filepath.Join(t.TempDir(), "scores.json")
	var o, e bytes.Buffer
	if code := run(append(strings.Fields(shortWindow), "-write="+f), &o, &e); code != 0 {
		t.Fatalf("write: %d %s", code, e.String())
	}
	b, _ := os.ReadFile(f)
	if !strings.Contains(string(b), `"id": "recorded:2027-01-01/feed.csv"`) {
		t.Fatalf("the score file lacks the recorded row:\n%s", b)
	}
	o.Reset()
	if code := run(append(strings.Fields(shortWindow), "-baseline-file="+f), &o, &e); code != 0 || strings.Contains(o.String(), "stale baseline") {
		t.Errorf("a stored baseline of both sets: exit %d\n%s", code, o.String())
	}
}

// REQ-RECORDED-DATA-PRIVATE-001.C1: the recorded-day run on a real location
// is slow; it runs in the daily full run and on demand, and skips with no
// location.
func TestRealDaysComparison(t *testing.T) {
	dir := realdays.Dir(t)
	if testing.Short() {
		t.Skip("slow: whole recorded days; runs in the daily full run and on demand")
	}
	t.Setenv(realdays.Env, dir)
	var o, e bytes.Buffer
	if code := run([]string{"-scenarios=all", "-candidate-set=export_margin_w=100"}, &o, &e); code != 0 {
		t.Fatalf("exit %d: %s", code, e.String())
	}
	if !strings.Contains(o.String(), "real and generated days\tagree") {
		t.Errorf("an unchanged candidate should agree:\n%s", o.String())
	}
}

// JRN-TUNE-CONTROL-001.C3: a stored file written before the per-binding scores
// is read, reported stale with its reason and exit 1, never compared; a fresh
// run's report lists each class's binding rows.
func TestStoredFileWithoutBindingScoresIsStale(t *testing.T) {
	f := filepath.Join(t.TempDir(), "scores.json")
	if code, _, errs := playShort(t, "-write="+f); code != 0 {
		t.Fatalf("write: %d %s", code, errs)
	}
	b, _ := os.ReadFile(f)
	var doc map[string][]map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, sc := range doc["scenarios"] {
		scores := sc["scores"].(map[string]any)
		for k := range scores {
			if strings.Contains(k, "/") {
				delete(scores, k)
			}
		}
	}
	old, _ := json.Marshal(doc)
	if err := os.WriteFile(f, old, 0o644); err != nil {
		t.Fatal(err)
	}
	code, out, errs := playShort(t, "-baseline-file="+f)
	if code != 1 || !strings.Contains(out, "stale baseline\tclear-summer/2\tthe baseline lacks the per-binding scores") || strings.Contains(out, "clear-summer/2\tnet-cost") {
		t.Errorf("an old stored file: exit %d %s\n%s", code, errs, out)
	}
	code, out, _ = playShort(t, "-candidate-set=export_margin_w=100")
	if code != 0 || !strings.Contains(out, "clear-summer/2\tunintended-import-wh/import-cap\t") || !strings.Contains(out, "total\tmissed-surplus-wh/lost-link\t") {
		t.Errorf("binding rows missing: exit %d\n%s", code, out)
	}
}
