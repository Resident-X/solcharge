package commission_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/state"
)

// REQ-COMMISSIONING-VALIDITY-001.C1, REQ-COMMISSIONING-VALIDITY-001.C1: a pass
// kept in the state file is restored when the system starts, and covers the
// load it was earned for.
func TestAPassSurvivesARestart(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger, near or over 1s on a CI runner; runs in the daily full run and on demand")
	}
	r := newRig(t)
	rec := r.check(t.Context(), nil)
	if !rec.Passed {
		t.Fatalf("the check did not pass: %+v", rec.Findings)
	}
	dir := t.TempDir()
	file, _, err := func() (state.File, struct{}, error) {
		f, err := state.Empty().With(commission.SectionName, commission.Section{Loads: map[string]commission.Record{"charger": rec}})
		return f, struct{}{}, err
	}()
	if err != nil {
		t.Fatal(err)
	}
	w := state.NewWriter(dir)
	w.Put(file)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	// A restart: the section is read afresh from the file.
	sec, _, err := commission.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	cov := commission.NewCoverage(r.inst, sec)
	if ok, why := cov.Covers("charger", load.Report{Identity: rec.Identity}); !ok {
		t.Errorf("the restored pass does not cover its load: %s", why)
	}
	if ok, _ := cov.Covers("charger", load.Report{}); ok {
		t.Error("a load whose device has not reported its identity is covered")
	}
	if !sec.Loads["charger"].CheckedAt.Equal(rec.CheckedAt) || sec.Loads["charger"].CheckedAt.Before(time.Time{}) {
		t.Error("the kept record lost its time")
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE, REQ-COMMISSIONING-VALIDITY-001.C1: when only
// the commissioning section is unreadable, the section reads as empty with the
// reason, and the file kept for the rewrite still holds every other section
// as it was.
func TestUnreadableCommissioningSectionKeepsTheOtherSections(t *testing.T) {
	dir := t.TempDir()
	const other = `{"mode":"keep","n":[1,2,3]}`
	doc := `{"schema_version":1,"sections":{"other":` + other + `,"commissioning":"garbage"}}`
	if err := os.WriteFile(state.Path(dir), []byte(doc), 0o600); err != nil {
		t.Fatal(err)
	}
	sec, f, err := commission.Read(dir)
	if err == nil || len(sec.Loads) != 0 {
		t.Fatalf("an unreadable section read as %+v, %v", sec, err)
	}
	out, err := f.With(commission.SectionName, commission.Section{Loads: map[string]commission.Record{"charger": {Passed: true}}})
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, out); err != nil {
		t.Fatal(err)
	}
	back, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(back.Sections["other"]); strings.Join(strings.Fields(got), "") != other {
		t.Errorf("the unrelated section is now %s, want %s", got, other)
	}
	if sec, _, err := commission.Read(dir); err != nil || !sec.Loads["charger"].Passed {
		t.Errorf("the rewritten commissioning section reads as %+v, %v", sec, err)
	}
}
