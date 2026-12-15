package commission_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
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

// keep writes a check's record to a state directory and reads it back, as a
// restart does, and gives the coverage it makes for the installation.
func keep(t *testing.T, rec commission.Record, inst *config.Installation) *commission.Coverage {
	t.Helper()
	dir := t.TempDir()
	f, err := state.Empty().With(commission.SectionName, commission.Section{Loads: map[string]commission.Record{"charger": rec}})
	if err != nil {
		t.Fatal(err)
	}
	w := state.NewWriter(dir)
	w.Put(f)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	sec, _, err := commission.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	return commission.NewCoverage(inst, sec)
}

// REQ-COMMISSIONING-VALIDITY-001.C2: a change to the load's configuration other
// than tightening withdraws the pass until the check is run again. Shown
// through the commissioning run and the state kept: a pass earned at a hard
// limit of 32 A covers the load at 32 A (the boundary: no change), at a lower
// limit (tightening), and not at the smallest raise, 32.5 A (the near-miss); a
// check run again at the raised limit and passing restores the cover, and one
// that fails leaves the load uncovered.
func TestAChangeWithdrawsThePassUntilTheCheckIsRunAgain(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger for each run; runs in the daily full run and on demand")
	}
	const limit, raised, lowered = "    hard_limit_a: 32\n", "    hard_limit_a: 32.5\n", "    hard_limit_a: 30\n"
	first := newRig(t)
	rec := first.check(t.Context(), nil)
	if !rec.Passed {
		t.Fatalf("the check did not pass: %+v", rec.Findings)
	}
	id := load.Report{Identity: rec.Identity}
	for _, c := range []struct {
		name    string
		edits   []string
		covered bool
	}{
		{"the limit it was checked at", nil, true},
		{"a tightened limit", []string{limit, lowered}, true},
		{"the smallest raise of the limit", []string{limit, raised}, false},
	} {
		got, why := keep(t, rec, parseEdited(t, c.edits...)).Covers("charger", id)
		if got != c.covered || (!got && !strings.Contains(why, "hard limit")) {
			t.Errorf("%s: covered %v (%q), want %v", c.name, got, why, c.covered)
		}
	}
	now := parseEdited(t, limit, raised)
	// Run again at the raised limit and failing: the load is still uncovered.
	bad := newRig(t, limit, raised)
	bad.cp.SetSlowResponse(25 * time.Second)
	failed := bad.check(t.Context(), nil)
	if failed.Passed {
		t.Fatal("a charger following more slowly than declared passed")
	}
	if got, _ := keep(t, failed, now).Covers("charger", id); got {
		t.Error("a failed check run again covers the load")
	}
	// Run again at the raised limit and passing: the load is covered again.
	again := newRig(t, limit, raised)
	rec2 := again.check(t.Context(), nil)
	if !rec2.Passed {
		t.Fatalf("the check run again did not pass: %+v", rec2.Findings)
	}
	if got, why := keep(t, rec2, now).Covers("charger", id); !got {
		t.Errorf("a check run again and passed does not cover the load: %s", why)
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: a change to the device that reports for
// the load withdraws the pass until the check is run again. Shown through the
// commissioning run and the state kept: the identity recorded is the one the
// simulated charge point reported, a restart with the same device keeps the
// cover (the positive: nothing changed), a different serial number, the
// smallest change of identity (the near-miss), withdraws it with the reason, and a check run
// again against that device and passing records its identity and restores the
// cover, while the old device is then no longer the one covered.
// The device type is declared by the load's configuration and the only type
// the artefact serves is the charger, so a run cannot report a different type;
// a changed type is shown on the record and coverage in
// TestPassOfAnotherDeviceTypeDoesNotCover.
func TestAChangedDeviceIdentityWithdrawsThePassUntilTheCheckIsRunAgain(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link to a simulated charger for each run; runs in the daily full run and on demand")
	}
	first := newRig(t)
	rec := first.check(t.Context(), nil)
	if !rec.Passed {
		t.Fatalf("the check did not pass: %+v", rec.Findings)
	}
	if !strings.Contains(rec.Identity, "S-1") {
		t.Fatalf("the record does not hold the identity the device reported: %q", rec.Identity)
	}
	if got, why := keep(t, rec, first.inst).Covers("charger", load.Report{Identity: rec.Identity}); !got {
		t.Errorf("the same device after a restart is not covered: %s", why)
	}
	swapped := newRigWithSerial(t, "S-2")
	rec2 := swapped.check(t.Context(), nil)
	if !rec2.Passed {
		t.Fatalf("the check on the other device did not pass: %+v", rec2.Findings)
	}
	if rec2.Identity == rec.Identity || !strings.Contains(rec2.Identity, "S-2") {
		t.Fatalf("the record kept a stale identity: %q after %q", rec2.Identity, rec.Identity)
	}
	// The first pass, kept across a restart, no longer covers the device now reporting.
	got, why := keep(t, rec, swapped.inst).Covers("charger", load.Report{Identity: rec2.Identity})
	if got || !strings.Contains(why, "not the one") {
		t.Errorf("a changed device is covered by the old pass: %v (%q)", got, why)
	}
	// Run again against it: the cover is restored, and is for it alone.
	cov := keep(t, rec2, swapped.inst)
	if got, why := cov.Covers("charger", load.Report{Identity: rec2.Identity}); !got {
		t.Errorf("a check run again and passed does not cover the device: %s", why)
	}
	if got, _ := cov.Covers("charger", load.Report{Identity: rec.Identity}); got {
		t.Error("the new pass covers the device it replaced")
	}
}
