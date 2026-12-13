package commission_test

import (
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
