package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/bench"
	"github.com/Resident-X/solcharge/internal/realdays"
	"github.com/Resident-X/solcharge/internal/scenario"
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
	if !strings.HasPrefix(lines[0], "reference\timport_value\t") {
		t.Fatalf("reference line %q", lines[0])
	}
	lines = lines[1:]
	if lines[0] != "scenario\tscore\tbaseline\tcandidate\tdifference\tverdict" {
		t.Fatalf("header %q", lines[0])
	}
	seen := map[string]bool{}
	for _, l := range lines[1:] {
		if strings.HasPrefix(l, "recorded days\tskipped\t") || strings.HasPrefix(l, "reference\t") {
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

// REQ-BENCH-COMPARE-001.C1:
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

// REQ-BENCH-COMPARE-001.C1: bad usage and bad input of the comparison tool
// exit apart from a result.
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

// JRN-TUNE-CONTROL-001.C4:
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

// rowOf is the report's row for one scenario and score, split into its
// tab-separated fields.
func rowOf(t *testing.T, out, id, score string) []string {
	t.Helper()
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Split(l, "\t"); len(f) == 6 && f[0] == id && f[1] == score {
			return f
		}
	}
	t.Fatalf("no row for %s %s in\n%s", id, score, out)
	return nil
}

// edited writes a score file taken from a run of the tool, with the scores of
// its one scenario set as set gives them.
func edited(t *testing.T, scores map[string]float64) string {
	t.Helper()
	f := filepath.Join(t.TempDir(), "scores.json")
	if code, _, errs := playShort(t, "-write="+f); code != 0 {
		t.Fatalf("write: %d %s", code, errs)
	}
	b, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string][]map[string]any
	if err := json.Unmarshal(b, &doc); err != nil {
		t.Fatal(err)
	}
	for _, sc := range doc["scenarios"] {
		for k, v := range scores {
			sc["scores"].(map[string]any)[k] = v
		}
	}
	b, _ = json.Marshal(doc)
	if err := os.WriteFile(f, b, 0o644); err != nil {
		t.Fatal(err)
	}
	return f
}

const (
	bindA = "missed-surplus-wh/rise-hysteresis"
	bindB = "missed-surplus-wh/no-sustained-surplus"
	bindC = "missed-surplus-wh/import-cut"
	bindD = "missed-surplus-wh/lost-link"
	class = "missed-surplus-wh"
)

// JRN-TUNE-CONTROL-001.C3: a run of the tool over tuning sets reports lost
// energy per binding constraint, and names the constraint under which the
// candidate loses: a hysteresis that holds a rise back loses surplus under
// rise-hysteresis, which no other binding of the class does.
func TestTuningSetsReportWhereTheCandidateLosesByBindingConstraint(t *testing.T) {
	code, out, errs := play(t, "-candidate-set=export_margin_w=2000,hysteresis_a=3")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d: %s", code, errs)
	}
	r := rowOf(t, out, "clear-summer/2", bindA)
	if r[5] != "change" || !strings.HasPrefix(r[4], "30") || r[2] != "0.000" {
		t.Errorf("the candidate lost surplus to the hysteresis, but the row reads %q", r)
	}
	if c := rowOf(t, out, "clear-summer/2", class); c[5] != "change" {
		t.Errorf("the class row should change when a binding's does: %q", c)
	}
	for _, b := range []string{"unavailable", "lost-link", "fault", "load-maximum"} {
		if r := rowOf(t, out, "clear-summer/2", class+"/"+b); r[5] != "no change" {
			t.Errorf("%s did not move but reads %q", b, r)
		}
	}
	if rowOf(t, out, "total", bindA)[5] != "change" {
		t.Errorf("the total should name the binding too:\n%s", out)
	}
}

// JRN-TUNE-CONTROL-001.C3 near-miss: a candidate that moves energy between two
// bindings with the class total unchanged shows the change under each binding
// while the class reads no change.
func TestEnergyMovedBetweenBindingsShowsPerBindingAndNotInTheClass(t *testing.T) {
	base := edited(t, map[string]float64{bindA: 1000, bindB: 0})
	cand := edited(t, map[string]float64{bindA: 0, bindB: 1000})
	code, out, errs := playShort(t, "-baseline-file="+base, "-candidate-file="+cand)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, errs, out)
	}
	a, b := rowOf(t, out, "clear-summer/2", bindA), rowOf(t, out, "clear-summer/2", bindB)
	if a[5] != "change" || a[4] != "-1000.000" || b[5] != "change" || b[4] != "1000.000" {
		t.Errorf("the move should show under both bindings: %q %q", a, b)
	}
	if c := rowOf(t, out, "clear-summer/2", class); c[5] != "no change" || c[4] != "0.000" {
		t.Errorf("the class total did not move but reads %q", c)
	}
}

// JRN-TUNE-CONTROL-001.C3, REQ-BENCH-COMPARE-001.C2 (a scenario row of an
// energy class: at, over and under its tolerance) boundary: a per-binding
// difference exactly at the
// class's configured tolerance (200 Wh for energy) reads no change; one just
// above it reads change, one just below no change.
func TestPerBindingDifferenceAtTheClassToleranceReadsNoChange(t *testing.T) {
	base := edited(t, map[string]float64{bindA: 100, bindB: 100, bindC: 100, bindD: 300})
	cand := edited(t, map[string]float64{bindA: 300, bindB: 301, bindC: 299, bindD: 99})
	code, out, errs := playShort(t, "-baseline-file="+base, "-candidate-file="+cand)
	if code != 0 {
		t.Fatalf("exit %d: %s\n%s", code, errs, out)
	}
	for b, want := range map[string]string{bindA: "no change", bindB: "change", bindC: "no change", bindD: "change"} {
		if r := rowOf(t, out, "clear-summer/2", b); r[5] != want {
			t.Errorf("%s: %q, want %s (the tolerance is 200 Wh)", b, r, want)
		}
	}
	if r := rowOf(t, out, "clear-summer/2", bindA); r[4] != "200.000" {
		t.Errorf("the boundary row's difference is %q, want exactly 200", r[4])
	}
}

// JRN-TUNE-CONTROL-001.C3: a second candidate, whose loss falls under a
// different binding constraint than the hysteresis candidate's (a maximum gap
// too short for the site measurements to be counted as sustained), is named
// under its own constraint, while rise-hysteresis and every other constraint
// it does not touch read no change.
func TestSecondCandidateIsNamedUnderItsOwnBindingConstraint(t *testing.T) {
	code, out, errs := play(t, "-candidate-set=max_gap=5s")
	if code != 0 || errs != "" {
		t.Fatalf("exit %d: %s", code, errs)
	}
	r := rowOf(t, out, "clear-summer/2", bindB)
	if r[5] != "change" || r[2] == r[3] {
		t.Errorf("the candidate loses surplus under no-sustained-surplus, but the row reads %q", r)
	}
	if c := rowOf(t, out, "clear-summer/2", class); c[5] != "change" {
		t.Errorf("the class row should change when a binding's does: %q", c)
	}
	for _, b := range []string{"rise-hysteresis", "unavailable", "lost-link", "fault", "load-maximum", "import-cut"} {
		if r := rowOf(t, out, "clear-summer/2", class+"/"+b); r[5] != "no change" {
			t.Errorf("%s was not touched but reads %q", b, r)
		}
	}
	if rowOf(t, out, "total", bindB)[5] != "change" {
		t.Errorf("the total should name the binding too:\n%s", out)
	}
}

// recLine is one line of a synthetic site recording.
type recLine struct {
	at     time.Time
	role   string // "site" or "load"
	name   string
	origin string
	value  *float64 // nil is a missing value
}

func w(v float64) *float64 { return &v }

func (l recLine) json() string {
	v := "null"
	if l.value != nil {
		v = fmt.Sprintf("%g", *l.value)
	}
	return fmt.Sprintf(`{"received":%q,"source":null,"role":%q,"name":%q,"origin":%q,"value":%s}`,
		l.at.UTC().Format(time.RFC3339), l.role, l.name, l.origin, v)
}

var recStart = time.Date(2027, 1, 1, 8, 0, 0, 0, time.UTC)

const recStep = 30 * time.Second

// siteDay is a synthetic recording of one site: at each step the real load
// "wallbox" reports its draw (draw(i); nil means it reports a missing value),
// then the grid reading, which is the site's uncontrolled power (uncontrolled(i):
// export from the roof, then a stretch of house load) plus that draw.
func siteDay(draw func(i int) *float64) []recLine {
	var out []recLine
	for i := 0; i < 80; i++ {
		at := recStart.Add(time.Duration(i) * recStep)
		u := -3500.0
		if i >= 30 && i < 50 {
			u = 300
		}
		d := draw(i)
		out = append(out, recLine{at, "load", "wallbox", "real", d})
		g := u
		if d != nil {
			g += *d
		}
		out = append(out, recLine{at, "site", "grid", "real", w(g)})
	}
	return out
}

// recordedScores writes lines as one recorded day, runs the tool over it and
// returns the exit code, its error text and the recorded day's scores as the
// tool stored them.
func recordedScores(t *testing.T, lines []recLine) (code int, errs string, scores map[string]float64) {
	t.Helper()
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "2027-01-01"), 0o755); err != nil {
		t.Fatal(err)
	}
	var b strings.Builder
	for _, l := range lines {
		b.WriteString(l.json() + "\n")
	}
	if err := os.WriteFile(filepath.Join(dir, "2027-01-01", "feed.jsonl"), []byte(b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv(realdays.Env, dir)
	f := filepath.Join(t.TempDir(), "scores.json")
	var o, e bytes.Buffer
	code = run(append(strings.Fields(shortWindow), "-write="+f), &o, &e)
	if code != 0 {
		return code, e.String(), nil
	}
	raw, err := os.ReadFile(f)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := bench.Decode(raw)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if strings.HasPrefix(r.ID, bench.RecordedPrefix) {
			return code, e.String(), r.Scores
		}
	}
	t.Fatalf("no recorded row in the stored scores of %s", f)
	return
}

func mustScores(t *testing.T, lines []recLine) map[string]float64 {
	t.Helper()
	code, errs, s := recordedScores(t, lines)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errs)
	}
	return s
}

// REQ-SITE-RECORDER-001.C1 (replay half), positive: two recordings of the same
// site, whose recorded load draws differ but whose grid readings keep the same
// uncontrolled power, are scored identically when the tool runs them as
// recorded days.
func TestRecordedDaysOfOneSiteScoreAlikeWhateverTheLoadDrew(t *testing.T) {
	a := mustScores(t, siteDay(func(i int) *float64 { return w(0) }))
	b := mustScores(t, siteDay(func(i int) *float64 {
		if i%7 < 3 {
			return w(3000)
		}
		return w(1200)
	}))
	if !reflect.DeepEqual(a, b) {
		t.Errorf("same site, different recorded draws, different scores:\n%v\n%v", a, b)
	}
	if a["solar-used-wh"] <= 0 && a["intended-import-wh"] <= 0 && a["unintended-import-wh"] <= 0 {
		t.Errorf("the control did nothing on the day, so the comparison shows nothing: %v", a)
	}
}

// REQ-SITE-RECORDER-001.C1 (replay half), near-miss: recordings whose
// uncontrolled power differs by a single reading are scored differently, so
// the identical scores above are not the tool ignoring the recording.
func TestRecordedDaysWithADifferentUncontrolledPowerScoreDifferently(t *testing.T) {
	base := siteDay(func(i int) *float64 { return w(0) })
	a := mustScores(t, base)
	moved := append([]recLine(nil), base...)
	for i := range moved {
		if moved[i].role == "site" && moved[i].at.Equal(recStart.Add(35*recStep)) {
			moved[i].value = w(*moved[i].value - 3800) // the house load drops for the rest of the stretch
		}
	}
	if b := mustScores(t, moved); reflect.DeepEqual(a, b) {
		t.Errorf("a different uncontrolled power scored alike: %v", a)
	}
}

// REQ-SITE-RECORDER-001.C1 (replay half), boundary: a load that never reported
// a draw leaves the site's uncontrolled power missing, which is scored
// differently from a load that reported zero.
func TestLoadThatNeverReportedIsMissingNotZero(t *testing.T) {
	zero := mustScores(t, siteDay(func(i int) *float64 { return w(0) }))
	never := mustScores(t, siteDay(func(i int) *float64 { return nil }))
	if reflect.DeepEqual(zero, never) {
		t.Errorf("a load with no draw scored as one drawing zero: %v", never)
	}
	if never["solar-used-wh"] != 0 || never["intended-import-wh"] != 0 || never["unintended-import-wh"] != 0 {
		t.Errorf("with the uncontrolled power missing throughout nothing could be controlled, yet %v", never)
	}
}

// REQ-SITE-RECORDER-001.C2, positive: a grid line moved by one recording step
// changes the score.
func TestGridLineMovedByOneStepChangesTheScore(t *testing.T) {
	base := siteDay(func(i int) *float64 { return w(0) })
	a := mustScores(t, base)
	moved := append([]recLine(nil), base...)
	for i := range moved {
		if moved[i].role == "site" && moved[i].at.Equal(recStart.Add(30*recStep)) {
			moved[i].at = moved[i].at.Add(recStep) // the first reading of the house-load stretch comes a step late
		}
	}
	moved = inReceiptOrder(moved)
	if b := mustScores(t, moved); reflect.DeepEqual(a, b) {
		t.Errorf("a grid line a step later scored alike: %v", a)
	}
}

// inReceiptOrder is lines stably sorted by receipt time, so a moved line sits
// where its new time puts it and lines at one instant stay in their order.
func inReceiptOrder(lines []recLine) []recLine {
	out := append([]recLine(nil), lines...)
	sort.SliceStable(out, func(i, j int) bool { return out[i].at.Before(out[j].at) })
	return out
}

// REQ-SITE-RECORDER-001.C2, near-miss: a load-draw line moved later, but still
// before the grid line it nets against (and after the grid line before it),
// leaves the score unchanged.
func TestLoadLineMovedLaterBeforeTheSameGridLineLeavesTheScore(t *testing.T) {
	base := siteDay(func(i int) *float64 {
		if i >= 40 {
			return w(2500)
		}
		return w(0)
	})
	at := func(lead time.Duration) []recLine {
		var out []recLine
		for _, l := range base {
			if l.role == "load" && l.at.Equal(recStart.Add(40*recStep)) {
				l.at = l.at.Add(-lead) // received this long before the grid line it nets against
			}
			out = append(out, l)
		}
		return inReceiptOrder(out)
	}
	early, late := mustScores(t, at(25*time.Second)), mustScores(t, at(1*time.Second))
	if !reflect.DeepEqual(early, late) {
		t.Errorf("a load line moved later within its gap changed the score:\n%v\n%v", early, late)
	}
}

// REQ-SITE-RECORDER-001.C2, boundary: swapping a load line and a grid line
// received at the same instant changes the score, since lines at one instant
// count in file order.
func TestLoadAndGridLinesAtOneInstantCountInFileOrder(t *testing.T) {
	draw := func(i int) *float64 {
		if i >= 20 {
			return w(4000)
		}
		return w(0)
	}
	base := siteDay(draw)
	a := mustScores(t, base)
	var swapped []recLine
	for i := 0; i < len(base); i++ {
		if i+1 < len(base) && base[i].role == "load" && base[i].at.Equal(recStart.Add(20*recStep)) {
			swapped = append(swapped, base[i+1], base[i])
			i++
			continue
		}
		swapped = append(swapped, base[i])
	}
	if b := mustScores(t, swapped); reflect.DeepEqual(a, b) {
		t.Errorf("swapping a load line and a grid line at one instant left the score alone: %v", a)
	}
}

// REQ-SITE-RECORDER-001.C2: a recording whose lines are out of receipt order
// makes the tool fail and name the line.
func TestRecordingOutOfReceiptOrderIsRefusedNamingTheLine(t *testing.T) {
	lines := siteDay(func(i int) *float64 { return w(0) })
	lines[20].at = recStart // line 21 is received long before the line above it
	code, errs, _ := recordedScores(t, lines)
	if code == 0 || !strings.Contains(errs, "line 21") {
		t.Errorf("exit %d, %q: want a failure naming line 21", code, errs)
	}
}

// REQ-BENCH-COMPARE-001.C2 (a scenario row of the net-cost score class), positive,
// near-miss and boundary: run on edited stored scores, a net-cost difference
// exactly at its tolerance (0.05) and one under it read no change, and one
// just over it reads change.
func TestNetCostDifferenceAtItsToleranceReadsNoChange(t *testing.T) {
	base := edited(t, map[string]float64{"net-cost": 0})
	for cand, want := range map[float64]string{0.05: "no change", 0.04: "no change", 0.0501: "change", -0.05: "no change", -0.0501: "change"} {
		code, out, errs := playShort(t, "-baseline-file="+base, "-candidate-file="+edited(t, map[string]float64{"net-cost": cand}))
		if code != 0 {
			t.Fatalf("exit %d: %s\n%s", code, errs, out)
		}
		if r := rowOf(t, out, "clear-summer/2", "net-cost"); r[5] != want {
			t.Errorf("a net-cost difference of %v reads %q, want %s (the tolerance is 0.05)", cand, r, want)
		}
	}
}

// day is a day of a hand-built score set: the baseline's solar used and
// whether the candidate moves the score under test on it.
type day struct {
	solar   float64
	changed bool
}

// scoreSet writes score files, for the tool's baseline and candidate file
// options, of the given days copied from a run of the tool: the baseline's solar
// used set per day, and the named score moved by diff on each changed day.
func scoreSet(t *testing.T, days []day, score string, diff float64) (base, cand string) {
	t.Helper()
	b, err := os.ReadFile(edited(t, nil))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := bench.Decode(b)
	if err != nil || len(rows) != 1 {
		t.Fatalf("decode: %v (%d rows)", err, len(rows))
	}
	cp := func(m map[string]float64) map[string]float64 {
		o := map[string]float64{}
		for k, v := range m {
			o[k] = v
		}
		return o
	}
	var bs, cs []bench.Row
	for i, d := range days {
		r := rows[0]
		r.ID = fmt.Sprintf("day/%d", i+1)
		r.Scores = cp(rows[0].Scores)
		r.Scores[score] = 0 // so a difference is exact, with no rounding of its own
		r.Scores[bench.Solar] = d.solar
		if score == bench.Solar {
			r.Scores[score] = d.solar
		}
		c := r
		c.Scores = cp(r.Scores)
		if d.changed {
			c.Scores[score] += diff
		}
		bs, cs = append(bs, r), append(cs, c)
	}
	dir := t.TempDir()
	for name, rs := range map[string][]bench.Row{"base.json": bs, "cand.json": cs} {
		enc, err := bench.Encode(rs)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, name), enc, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return filepath.Join(dir, "base.json"), filepath.Join(dir, "cand.json")
}

// spread is n changed days of solar each, then rest days the candidate cannot change.
func spread(n int, solar float64, rest int) []day {
	var d []day
	for i := 0; i < n; i++ {
		d = append(d, day{solar, true})
	}
	for i := 0; i < rest; i++ {
		d = append(d, day{20000, false})
	}
	return d
}

// JRN-TUNE-CONTROL-001.C4, REQ-BENCH-COMPARE-001.C2: a candidate gets the same
// total verdict on sets whose difference is the same share of the baseline's
// solar used on the days it changes, whatever the days' number and size and
// however many it cannot change: just within, and exactly at, the allowance
// read no change; just over it, a change. Run through the tool's file options
// for an energy score (tolerance 200 Wh a reference day) and for net cost
// (0.25 from a configuration), at the default reference of 20 kWh: the three
// sets below each used 40 kWh on the days changed, an allowance of twice one
// day's.
func TestTotalVerdictFollowsTheShareOfSolarLost(t *testing.T) {
	cfg := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(cfg, []byte(`{"tolerance": {"net-cost": 0.25}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	sets := map[string][]day{
		"one day of 40 kWh":                  spread(1, 40000, 0),
		"eight days of 5 kWh":                spread(8, 5000, 0),
		"two days of 20 kWh among 32":        spread(2, 20000, 30),
		"one day of 40 kWh among sixty-four": spread(1, 40000, 63),
	}
	cases := []struct {
		score string
		unit  float64 // the allowance per reference day
	}{{bench.Unintended, 200}, {bench.NetCost, 0.25}}
	for _, tc := range cases {
		for name, days := range sets {
			for _, f := range []struct {
				share float64
				want  string
			}{{0.99, "no change"}, {1, "no change"}, {1.0001, "change"}, {-1, "no change"}, {-1.0001, "change"}} {
				changed := 0.0
				for _, d := range days {
					if d.changed {
						changed++
					}
				}
				allowance := tc.unit * 2 // 40 kWh shared, 20 kWh a reference day
				base, cand := scoreSet(t, days, tc.score, f.share*allowance/changed)
				code, out, errs := playShort(t, "-config="+cfg, "-baseline-file="+base, "-candidate-file="+cand)
				if code != 0 {
					t.Fatalf("exit %d: %s", code, errs)
				}
				if r := rowOf(t, out, "total", tc.score); r[5] != f.want {
					t.Errorf("%s, %s, %.4f of the allowance: total reads %q, want %q", tc.score, name, f.share, r[5], f.want)
				}
			}
		}
		// a candidate that changes no day reads no change, whatever the set
		base, cand := scoreSet(t, spread(0, 0, 8), tc.score, 1e9)
		if _, out, _ := playShort(t, "-config="+cfg, "-baseline-file="+base, "-candidate-file="+cand); rowOf(t, out, "total", tc.score)[5] != "no change" {
			t.Errorf("%s: a candidate that changes no day reads a change:\n%s", tc.score, out)
		}
		// floor: changed days that used less solar than the reference are held to one day's tolerance
		for _, f := range []struct {
			d    float64
			want string
		}{{tc.unit, "no change"}, {tc.unit * 1.0001, "change"}} {
			base, cand := scoreSet(t, spread(1, 5000, 3), tc.score, f.d)
			if _, out, _ := playShort(t, "-config="+cfg, "-baseline-file="+base, "-candidate-file="+cand); rowOf(t, out, "total", tc.score)[5] != f.want {
				t.Errorf("%s: dull-day floor at %v: want %q\n%s", tc.score, f.d, f.want, out)
			}
		}
		// the reference is configuration: a larger one turns the same difference into a change
		ref := filepath.Join(t.TempDir(), "ref.json")
		if err := os.WriteFile(ref, []byte(`{"reference_solar_wh": 40000, "tolerance": {"net-cost": 0.25}}`), 0o644); err != nil {
			t.Fatal(err)
		}
		base, cand = scoreSet(t, spread(1, 40000, 0), tc.score, 1.5*tc.unit)
		for c, want := range map[string]string{cfg: "no change", ref: "change"} {
			if _, out, _ := playShort(t, "-config="+c, "-baseline-file="+base, "-candidate-file="+cand); rowOf(t, out, "total", tc.score)[5] != want {
				t.Errorf("%s: 1.5 days' tolerance on 40 kWh with config %s: want %q\n%s", tc.score, filepath.Base(c), want, out)
			}
		}
	}
	// a reference that is not above zero is refused
	zero := filepath.Join(t.TempDir(), "zero.json")
	if err := os.WriteFile(zero, []byte(`{"reference_solar_wh": 0}`), 0o644); err != nil {
		t.Fatal(err)
	}
	base, cand := scoreSet(t, spread(1, 1, 0), bench.Unintended, 1)
	if code, _, _ := playShort(t, "-config="+zero, "-baseline-file="+base, "-candidate-file="+cand); code != 1 {
		t.Errorf("a zero reference exited %d, want 1", code)
	}
}

// rankingFixture is a synthetic recorded location, a binary-exact benchmark
// configuration and a baseline score file the tool wrote itself, with the
// unintended energy and solar of every row set to round values so a move's
// net-cost difference is exact. The reference solar is far above any day's, so
// a total's allowance is the one-day floor: the net-cost tolerance, 0.5, which
// a 1000 Wh move at the 0.5 reference import value meets exactly.
type rankingFixture struct {
	config, baseline string
	rows             []bench.Row
}

func newRankingFixture(t *testing.T) rankingFixture {
	t.Helper()
	t.Setenv(realdays.Env, recordedDir(t))
	dir := t.TempDir()
	f := rankingFixture{config: filepath.Join(dir, "bench.json"), baseline: filepath.Join(dir, "baseline.json")}
	cfg := `{"import_value":0.5,"export_value":0.25,"tolerance":{"net-cost":0.5},"reference_solar_wh":1e9}`
	if err := os.WriteFile(f.config, []byte(cfg), 0o644); err != nil {
		t.Fatal(err)
	}
	var o, e bytes.Buffer
	if code := run(append(strings.Fields(shortWindow), "-config="+f.config, "-write="+f.baseline), &o, &e); code != 0 {
		t.Fatalf("write: %d %s", code, e.String())
	}
	b, err := os.ReadFile(f.baseline)
	if err != nil {
		t.Fatal(err)
	}
	if f.rows, err = bench.Decode(b); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.rows {
		r.Scores[bench.Unintended], r.Scores[bench.Solar] = 4000, 8000
	}
	f.write(t, f.baseline, 0, 0)
	return f
}

// write stores the fixture's rows with the unintended energy of the generated
// rows and the recorded rows each moved by the given watt-hours.
func (f rankingFixture) write(t *testing.T, path string, generated, recorded float64) {
	t.Helper()
	var rows []bench.Row
	for _, r := range f.rows {
		c := r
		c.Scores = map[string]float64{}
		for k, v := range r.Scores {
			c.Scores[k] = v
		}
		if strings.HasPrefix(r.ID, bench.RecordedPrefix) {
			c.Scores[bench.Unintended] += recorded
		} else {
			c.Scores[bench.Unintended] += generated
		}
		rows = append(rows, c)
	}
	b, err := bench.Encode(rows)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, '\n'), 0o644); err != nil {
		t.Fatal(err)
	}
}

// agreementLine runs the tool on a candidate whose generated and recorded
// unintended energy moved by the given watt-hours and returns the whole
// `real and generated days` line (and only it: a bare "ranking differs" also
// begins the ratio sweep's lines).
func (f rankingFixture) agreementLine(t *testing.T, generated, recorded float64) string {
	t.Helper()
	cand := filepath.Join(t.TempDir(), "candidate.json")
	f.write(t, cand, generated, recorded)
	var o, e bytes.Buffer
	args := append(strings.Fields(shortWindow), "-config="+f.config, "-baseline-file="+f.baseline, "-candidate-file="+cand)
	if code := run(args, &o, &e); code != 0 || e.Len() != 0 {
		t.Fatalf("exit %d: %s\n%s", code, e.String(), o.String())
	}
	var lines []string
	for _, l := range strings.Split(o.String(), "\n") {
		if strings.HasPrefix(l, "real and generated days\t") {
			lines = append(lines, l)
		}
	}
	if len(lines) != 1 {
		t.Fatalf("want one agreement line, got %q in\n%s", lines, o.String())
	}
	return lines[0]
}

// JRN-TUNE-CONTROL-001.C4: a candidate both sets judge worse reads as agreeing,
// naming the shared verdict.
func TestAgreementLineAgreesWhenBothSetsJudgeWorse(t *testing.T) {
	f := newRankingFixture(t)
	if got, want := f.agreementLine(t, 5000, 5000), "real and generated days\tagree\tnet cost: worse"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// JRN-TUNE-CONTROL-001.C4: one set judging a candidate worse and the other a
// tie reads as the ranking differing, naming each set's verdict.
func TestAgreementLineDiffersWhenGeneratedWorseAndRecordedTie(t *testing.T) {
	f := newRankingFixture(t)
	if got, want := f.agreementLine(t, 5000, 0), "real and generated days\tranking differs\tgenerated: worse\trecorded: tie"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// JRN-TUNE-CONTROL-001.C4 near-miss: a candidate that moves the recorded set
// only reads as differing, with the sets' verdicts the other way round.
func TestAgreementLineDiffersWhenOnlyTheRecordedSetMoves(t *testing.T) {
	f := newRankingFixture(t)
	if got, want := f.agreementLine(t, 0, 5000), "real and generated days\tranking differs\tgenerated: tie\trecorded: worse"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// JRN-TUNE-CONTROL-001.C4 near-miss: a candidate both sets judge a tie reads as
// agreeing.
func TestAgreementLineAgreesWhenBothSetsJudgeATie(t *testing.T) {
	f := newRankingFixture(t)
	if got, want := f.agreementLine(t, 0, 0), "real and generated days\tagree\tnet cost: tie"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// JRN-TUNE-CONTROL-001.C4 boundary: a recorded difference exactly at the
// allowance reads as a tie on that set, and one just over it as worse.
func TestAgreementLineBoundaryIsExactlyAtTheAllowance(t *testing.T) {
	f := newRankingFixture(t)
	if got, want := f.agreementLine(t, 5000, 1000), "real and generated days\tranking differs\tgenerated: worse\trecorded: tie"; got != want {
		t.Errorf("exactly at the allowance: got %q, want %q", got, want)
	}
	if got, want := f.agreementLine(t, 5000, 1001), "real and generated days\tagree\tnet cost: worse"; got != want {
		t.Errorf("just over the allowance: got %q, want %q", got, want)
	}
}

// JRN-TUNE-CONTROL-001.C4: a candidate both sets judge better (less unintended
// energy; the baseline's 4000 Wh keeps every score non-negative) reads as
// agreeing, naming the shared verdict.
func TestAgreementLineAgreesWhenBothSetsJudgeBetter(t *testing.T) {
	f := newRankingFixture(t)
	if got, want := f.agreementLine(t, -3000, -3000), "real and generated days\tagree\tnet cost: better"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// JRN-TUNE-CONTROL-001.C4: the sets judging the candidate in opposite
// directions reads as the ranking differing, naming each set's verdict.
func TestAgreementLineDiffersWhenGeneratedBetterAndRecordedWorse(t *testing.T) {
	f := newRankingFixture(t)
	if got, want := f.agreementLine(t, -3000, 5000), "real and generated days\tranking differs\tgenerated: better\trecorded: worse"; got != want {
		t.Errorf("got %q, want %q", got, want)
	}
}

// JRN-TUNE-CONTROL-001.C4 boundary: a recorded decrease exactly at the
// allowance reads as a tie on that set, and one just over it as better.
func TestAgreementLineBoundaryIsExactlyAtTheAllowanceTowardBetter(t *testing.T) {
	f := newRankingFixture(t)
	if got, want := f.agreementLine(t, -3000, -1000), "real and generated days\tranking differs\tgenerated: better\trecorded: tie"; got != want {
		t.Errorf("exactly at the allowance: got %q, want %q", got, want)
	}
	if got, want := f.agreementLine(t, -3000, -1001), "real and generated days\tagree\tnet cost: better"; got != want {
		t.Errorf("just over the allowance: got %q, want %q", got, want)
	}
}

// REQ-SCENARIO-GENERATOR-001.C2: the tool prints each multi-load scenario's
// verdict and its causes in plain words after the score table, with the
// deadlines-met score on a day that carries a deadline demand, and exits 0
// whenever a report is produced.
func TestMultiLoadVerdictIsPrintedInPlainWordsAfterTheScores(t *testing.T) {
	t.Setenv(realdays.Env, "")
	var o, e bytes.Buffer
	code := run([]string{"-scenarios=multi-deadline-just-unachievable/1,clear-summer/2", "-from=9h", "-to=15h", "-candidate-set=export_margin_w=100"}, &o, &e)
	if code != 0 || e.String() != "" {
		t.Fatalf("exit %d: %s", code, e.String())
	}
	out := o.String()
	for _, s := range []string{"multi-deadline-just-unachievable/1\tdeadlines-met\t", "multi-load\tmulti-deadline-just-unachievable/1\tPASS\tdeadlines met 0 of 1\n",
		"deadline missed but not achievable", "Missed. The 19.206 kWh target"} {
		if !strings.Contains(out, s) {
			t.Errorf("the report lacks %q:\n%s", s, out)
		}
	}
	if strings.Contains(out, "clear-summer/2\tdeadlines-met") || strings.Contains(out, "multi-load\tclear-summer") {
		t.Errorf("a single-load day carries a multi-load verdict or the deadlines-met score:\n%s", out)
	}
	if strings.Index(out, "multi-load\t") < strings.LastIndex(out, "\tnet-cost\t") {
		t.Errorf("the verdict does not follow the score table")
	}
}

// goldenWindow is the fixed window of the score golden and the determinism run.
var goldenArgs = []string{"-scenarios=broken-summer/2,clear-equinox/1", "-from=10h30m", "-to=11h"}

// goldenLines keeps the reference line and the five scores' rows, which the
// golden holds to the three decimals the report prints.
func goldenLines(out string) string {
	var b strings.Builder
	for _, l := range strings.Split(out, "\n") {
		f := strings.Split(l, "\t")
		if f[0] == "reference" || (len(f) > 1 && slices.Contains(bench.Names(), f[1])) {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

func runArgs(t *testing.T, args ...string) (int, string) {
	t.Helper()
	t.Setenv(realdays.Env, "")
	var o, e bytes.Buffer
	code := run(args, &o, &e)
	if e.Len() != 0 {
		t.Fatalf("stderr: %s", e.String())
	}
	return code, o.String()
}

// JRN-TUNE-CONTROL-001.C1: two runs of the tool over a fixed window give
// byte-equal output, and the scores equal the checked-in golden, which the fast
// suite compares on linux/amd64 and the daily run compares on darwin/arm64
// (DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES). Near-miss: a changed
// seed changes the output.
func TestBenchmarkIsReproducibleAndMatchesTheScoreGolden(t *testing.T) {
	c1, a := runArgs(t, goldenArgs...)
	c2, b := runArgs(t, goldenArgs...)
	if c1 != 0 || c2 != 0 || a != b {
		t.Fatalf("two runs differ (exit %d, %d):\n%s\n---\n%s", c1, c2, a, b)
	}
	want, err := os.ReadFile("testdata/golden-scores.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if got := goldenLines(a); got != string(want) {
		t.Errorf("scores differ from testdata/golden-scores.tsv:\n%s\nwant:\n%s", got, want)
	}
	_, seeded := runArgs(t, "-scenarios=broken-summer/4,clear-equinox/1", "-from=10h30m", "-to=11h")
	if goldenLines(seeded) == string(want) {
		t.Error("a changed seed left the output unchanged")
	}
}

// multiArgs is every multi-load class, the on/off load's among them, over a
// fixed window of the day.
func multiArgs(seed string) []string {
	var ids []string
	for _, c := range scenario.Classes() {
		if c.Multi != "" {
			ids = append(ids, c.Name+"/"+seed)
		}
	}
	return []string{"-scenarios=" + strings.Join(ids, ","), "-from=11h", "-to=13h"}
}

// multiGoldenLines is [goldenLines] with the multi-load scores and verdicts.
func multiGoldenLines(out string) string {
	var b strings.Builder
	b.WriteString(goldenLines(out))
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Split(l, "\t"); f[0] == "multi-load" || len(f) > 1 && f[1] == "deadlines-met" {
			b.WriteString(l + "\n")
		}
	}
	return b.String()
}

// JRN-TUNE-CONTROL-001.C1, PER-MAINTAINER-001.C1: each multi-load and on/off
// scenario run twice gives byte-equal output, its scores equal to the
// checked-in ones to the three decimals the report prints, on linux/amd64 in
// the fast suite and darwin/arm64 in the daily run.
//   - Positive: a repeated run is equal.
//   - Near-miss: a changed seed is not.
//   - Boundary: the comparison is exact, to the last reported digit.
func TestMultiLoadScenariosAreReproducibleAndMatchTheirScoreGolden(t *testing.T) {
	c1, a := runArgs(t, multiArgs("1")...)
	c2, b := runArgs(t, multiArgs("1")...)
	if c1 != 0 || c2 != 0 || a != b {
		t.Fatalf("two runs differ (exit %d, %d):\n%s\n---\n%s", c1, c2, a, b)
	}
	want, err := os.ReadFile("testdata/golden-multi-scores.tsv")
	if err != nil {
		t.Fatal(err)
	}
	got := multiGoldenLines(a)
	if got != string(want) {
		t.Errorf("scores differ from testdata/golden-multi-scores.tsv:\n%s\nwant:\n%s", got, want)
	}
	for _, id := range multiArgs("1")[:1] {
		for _, x := range strings.Split(strings.TrimPrefix(id, "-scenarios="), ",") {
			if !strings.Contains(string(want), x+"\tnet-cost\t") {
				t.Errorf("the golden holds no score of %s", x)
			}
		}
	}
	if _, seeded := runArgs(t, multiArgs("2")...); strings.ReplaceAll(multiGoldenLines(seeded), "/2\t", "/1\t") == string(want) {
		t.Error("a changed seed left the scores unchanged")
	}
}

// JRN-TUNE-CONTROL-001.C1: the multi-load and on/off scenarios over their
// whole days, past every deadline, give byte-equal output on two runs, with the
// scores, the deadlines met among them, equal to the checked-in ones.
// Slow: it simulates every multi-load scenario's whole day twice.
func TestMultiLoadWholeDaysAreReproducibleAndMatchTheirScoreGolden(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: whole days of every multi-load scenario")
	}
	whole := multiArgs("1")[:1]
	c1, a := runArgs(t, whole...)
	c2, b := runArgs(t, whole...)
	if c1 != 0 || c2 != 0 || a != b {
		t.Fatalf("two runs differ (exit %d, %d):\n%s\n---\n%s", c1, c2, a, b)
	}
	want, err := os.ReadFile("testdata/golden-multi-day-scores.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if got := multiGoldenLines(a); got != string(want) {
		t.Errorf("scores differ from testdata/golden-multi-day-scores.tsv:\n%s\nwant:\n%s", got, want)
	}
	if !strings.Contains(string(want), "total\tdeadlines-met\t") {
		t.Error("the golden holds no deadlines-met score")
	}
}

// JRN-TUNE-CONTROL-001.C1: every condition class the generator declares, at one
// seed over its whole day, past every deadline, gives byte-equal output on two
// runs, with the scores equal to the checked-in ones on linux/amd64 and
// darwin/arm64. The classes come from [scenario.Classes], so a class added
// there fails this until its scores are pinned.
// Slow: it simulates every class's whole day twice.
func TestEveryScenarioClassWholeDayIsReproducibleAndMatchesItsScoreGolden(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: the whole day of every scenario class")
	}
	t.Setenv(realdays.Env, "")
	// the two runs share nothing, so they run side by side to halve the wait
	var out, errs [2]bytes.Buffer
	var code [2]int
	var wg sync.WaitGroup
	for i := range code {
		wg.Add(1)
		go func() {
			defer wg.Done()
			code[i] = run([]string{"-scenarios=all"}, &out[i], &errs[i])
		}()
	}
	wg.Wait()
	a, b := out[0].String(), out[1].String()
	if code[0] != 0 || code[1] != 0 || errs[0].Len() != 0 || errs[1].Len() != 0 || a != b {
		t.Fatalf("two runs differ or fail (exit %d, %d; stderr %q, %q):\n%s\n---\n%s",
			code[0], code[1], errs[0].String(), errs[1].String(), a, b)
	}
	want, err := os.ReadFile("testdata/golden-all-day-scores.tsv")
	if err != nil {
		t.Fatal(err)
	}
	if got := multiGoldenLines(a); got != string(want) {
		t.Errorf("scores differ from testdata/golden-all-day-scores.tsv:\n%s\nwant:\n%s", got, want)
	}
	for _, c := range scenario.Classes() {
		if !strings.Contains(string(want), "\n"+c.Name+"/1\tnet-cost\t") {
			t.Errorf("the golden holds no score of class %s", c.Name)
		}
	}
}

// JRN-TUNE-CONTROL-001.C2: every score is reported per scenario and in total,
// with the import and export value the costs use, and the deadlines met total
// beside the per-scenario counts; a non-default configuration shows its values.
func TestReportStatesTheReferenceValuesAndTotalDeadlines(t *testing.T) {
	_, def := runArgs(t, "-scenarios=clear-summer/2", "-from=10h", "-to=10h30m")
	if !strings.HasPrefix(def, "reference\timport_value\t0.300\texport_value\t0.050\n") {
		t.Errorf("default reference line:\n%s", def)
	}
	cfg := filepath.Join(t.TempDir(), "c.json")
	if err := os.WriteFile(cfg, []byte(`{"import_value":0.42,"export_value":0.07}`), 0o644); err != nil {
		t.Fatal(err)
	}
	_, out := runArgs(t, "-scenarios=multi-deadline-just-unachievable/1", "-from=12h30m", "-to=13h30m", "-candidate-set=export_margin_w=100", "-config="+cfg)
	if !strings.HasPrefix(out, "reference\timport_value\t0.420\texport_value\t0.070\n") {
		t.Errorf("configured reference line:\n%s", out)
	}
	for _, n := range []string{"unintended-import-wh", "intended-import-wh", "solar-used-wh", "missed-surplus-wh", "net-cost"} {
		for _, id := range []string{"multi-deadline-just-unachievable/1", "total"} {
			rowOf(t, out, id, n)
		}
	}
	rowOf(t, out, "total", "deadlines-met")
	if !strings.Contains(out, "multi-load\ttotal\tdeadlines met ") {
		t.Errorf("no total deadlines-met line:\n%s", out)
	}
}

// carriesFastChange is whether a set of scenario identifiers holds a broken
// sky with cloud events, a spiking house load with house events and a cycling
// house load with its cycle.
func carriesFastChange(t *testing.T, set []string) bool {
	t.Helper()
	var cloud, spike, cycle bool
	for _, id := range set {
		s, err := scenario.Generate(id)
		if err != nil {
			t.Fatal(err)
		}
		cloud = cloud || (s.Sky == scenario.Broken && len(s.Clouds) > 0)
		spike = spike || (s.House == scenario.Spiking && len(s.HouseEvents) > 0)
		cycle = cycle || (s.House == scenario.Cycling && s.CycleW > 0 && s.CycleOnS > 0 && s.CyclePeriodS > 0)
	}
	return cloud && spike && cycle
}

// JRN-TUNE-CONTROL-001.C5: the default set (all) resolves to classes with
// broken sky and spiking or cycling house load, whose days carry cloud and
// house events and the cycle. Near-miss: a steady-only set fails the check.
func TestDefaultScenarioSetCarriesFastChangingSolarAndHouseLoad(t *testing.T) {
	if !carriesFastChange(t, ids("all")) {
		t.Error("the default set lacks broken-sky cloud events, spiking house events or the cycling load")
	}
	var steady []string
	for _, c := range scenario.Classes() {
		if c.House == scenario.Steady && c.Sky != scenario.Broken {
			steady = append(steady, c.Name+"/1")
		}
	}
	if len(steady) == 0 || carriesFastChange(t, steady) {
		t.Errorf("a steady-only set passed the check: %v", steady)
	}
}
