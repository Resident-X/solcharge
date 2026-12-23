package main

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simcp"
)

// adoptWalk plays the installer's way through a failed check on the released
// program: the check of a device that does not meet its stated values fails and
// prints a proposal, the adopt command applies it, the load is checked again
// and passes. It gives the rig, the entry the file then holds and the check's
// first report.
func adoptWalk(t *testing.T, r *relRig, load string) (first string, id string) {
	t.Helper()
	r.solar = func(time.Time) float64 { return 9000 }
	code, out := r.commission()
	if code != exitRefused || !strings.Contains(out, "load "+load+": commissioning check FAILED") {
		t.Fatalf("the check of the load %s did not fail: exit %d\n%s", load, code, out)
	}
	id = proposalNamed(t, out)
	before, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	acode, aout := r.adopt(id)
	if acode != exitOK || !strings.Contains(aout, "proposal "+id+" adopted") {
		t.Fatalf("adopt: exit %d\n%s", acode, aout)
	}
	after, _ := os.ReadFile(r.path)
	if string(after) == string(before) {
		t.Fatal("the adopted file is as it was")
	}
	if prev, err := os.ReadFile(r.path + backupSuffix); err != nil || string(prev) != string(before) {
		t.Errorf("the previous file is not kept as the backup: %v", err)
	}
	return out, id
}

// JRN-CONFIGURE-SITE-001.C5, REQ-COMMISSIONING-ADOPT-001.C1: a charger slower
// than its stated response time fails its check and prints a proposal; the
// adopt command the report names writes the measured response time to the
// load's entry; the check is run again and passes; the played day is then
// controlled on the adopted time, no raise sooner than it after a change.
func TestWalkSlowChargerIsAdoptedChecksAgainAndIsControlled(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, time.Time{}, relOpt{load: "    response_time: 20s\n",
		sim: func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) }})
	r.pubOn = true
	r.step = time.Second
	_, id := adoptWalk(t, r, "charger")
	rec := recordOf(t, r.dir, "charger")
	adopted := loadEntry(t, r, "charger").ResponseTime
	if adopted <= 20*time.Second || rec["adopted"] == nil || rec["proposal"] != nil {
		t.Fatalf("the entry holds a response time of %s; record %v", adopted, rec)
	}
	if got := rec["adopted"].(map[string]any)["proposal"]; got != id {
		t.Errorf("the record names proposal %v adopted, want %s", got, id)
	}
	if code, out := r.commission(); code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("the load checked again on the adopted value: exit %d\n%s", code, out)
	}
	code, log, tap := r.control(func() { r.play(climb(90 * time.Second)) })
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	if n := checkPaced(t, sendsOf(tap.events()), 0.5, adopted); n < 2 {
		t.Errorf("the load was raised %d times above its floor on the adopted value, want at least 2", n)
	}
}

// JRN-CONFIGURE-SITE-001.C5, REQ-COMMISSIONING-ADOPT-001.C1: a charger that
// resolves more coarsely than stated fails its check; the adopted resolution
// (and the step and floor that keep the entry valid) is written, the load
// passes the check again and every level of the played day is a whole multiple
// of the adopted resolution.
func TestWalkCoarseChargerIsAdoptedChecksAgainAndIsControlled(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, time.Time{}, relOpt{load: "    resolution_a: 0.5\n    step_a: 0.5\n",
		sim: func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(2) }})
	r.pubOn = true
	r.step = time.Second
	adoptWalk(t, r, "charger")
	l := loadEntry(t, r, "charger")
	if l.Resolution <= 0.5 || l.StepA <= 0.5 {
		t.Fatalf("the entry holds a resolution of %v A and a step of %v A, want it coarser than the stated 0.5 A", l.Resolution, l.StepA)
	}
	if code, out := r.commission(); code != exitOK || !strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("the load checked again on the adopted value: exit %d\n%s", code, out)
	}
	code, log, tap := r.control(func() { r.play(steps(60 * time.Second)) })
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	if n := checkPaced(t, sendsOf(tap.events()), l.Resolution, l.ResponseTime); n < 2 {
		t.Errorf("the load was raised %d times above its floor on the adopted value, want at least 2", n)
	}
}

// JRN-CONFIGURE-SITE-001.C5, REQ-COMMISSIONING-ADOPT-001.C1: an on/off heater
// that draws other than the on draw its entry states fails its check with a
// proposal of the on draw; the charger of the same file passes and is
// untouched; the adopted on draw is written, the heater passes again and then
// draws what it is commanded on the adopted value.
func TestWalkHeaterOnDrawIsAdoptedChecksAgainAndIsControlled(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	r := twoLoads(t, func(e string) string { return strings.Replace(e, "    on_draw_w: 2000\n", "    on_draw_w: 1500\n", 1) }, nil)
	r.solar = func(time.Time) float64 { return 9000 }
	_, out := r.commission()
	if !strings.Contains(out, "load heater: commissioning check FAILED") || !strings.Contains(out, "on_draw_w: 1500 -> 2000") ||
		!strings.Contains(out, "load charger: commissioning check PASSED") {
		t.Fatalf("the check:\n%s", out)
	}
	id := proposalNamed(t, out)
	chargerOf := func() string {
		l := loadEntry(t, r, "charger")
		return fmt.Sprint(l.ResponseTime, l.Resolution, l.StepA, l.Floor, l.HardLimitA, l.FailSafeAfter)
	}
	charger := chargerOf()
	if code, out := r.adopt(id); code != exitOK || !strings.Contains(out, "proposal "+id+" adopted") {
		t.Fatalf("adopt: exit %d\n%s", code, out)
	}
	if got := loadEntry(t, r, "heater").Floor; got != 2000 {
		t.Errorf("the heater's entry holds an on draw of %v W, want 2000 W", got)
	}
	if got := chargerOf(); got != charger {
		t.Errorf("the adoption changed the charger's entry: %s, was %s", got, charger)
	}
	// Only the heater is checked again: the charger's check is no part of what
	// is adopted, and the system, controlling the heater as surplus allows, may
	// start it beside the charger inside the charger's check.
	var code int
	runCode, log, _ := r.control(func() { code, out = r.client("commission", "heater") })
	if runCode != exitOK {
		t.Fatalf("the system exited %d while it checked the heater again:\n%s", runCode, log)
	}
	r.vclk.Advance(time.Second)
	if code != exitOK || !strings.Contains(out, "load heater: commissioning check PASSED") {
		t.Fatalf("the heater checked again on the adopted value: exit %d\n%s", code, out)
	}
	from := len(r.sample)
	code, log, _ = r.control(func() { r.play([]relSeg{{d: 3 * time.Minute, solar: 9000}}) })
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	drawing := false
	for _, s := range r.sample[from:] {
		drawing = drawing || s.heaterW == 2000
	}
	if !drawing {
		t.Error("the heater never drew its adopted 2000 W under control")
	}
}

// REQ-COMMISSIONING-ADOPT-001.C3, JRN-CONFIGURE-SITE-001.C5 near-miss: a
// proposal made against the configuration as it was is refused once the file
// has changed (here, tightened by the installer), naming the proposal, and the
// file is as the installer left it.
func TestWalkStaleProposalIsRefusedAndTheFileIsLeftAlone(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, time.Time{}, relOpt{load: "    response_time: 20s\n",
		sim: func(cp *simcp.ChargePoint) { cp.SetSlowResponse(25 * time.Second) }})
	r.pubOn = true
	r.step = time.Second
	r.solar = func(time.Time) float64 { return 9000 }
	_, out := r.commission()
	id := proposalNamed(t, out)
	b, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	edited := strings.Replace(string(b), "    hard_limit_a: 32\n", "    hard_limit_a: 30\n", 1)
	if edited == string(b) {
		t.Fatal("the example has no load limit of 32 A")
	}
	if err := os.WriteFile(r.path, []byte(edited), 0o600); err != nil {
		t.Fatal(err)
	}
	code, msg := r.adopt(id)
	if code != exitRefused || !strings.Contains(msg, id) {
		t.Errorf("adopt of the stale proposal: exit %d\n%s", code, msg)
	}
	if now, _ := os.ReadFile(r.path); string(now) != edited {
		t.Errorf("the refused adoption changed the file:\n%s", firstDiff(edited, string(now)))
	}
	if _, err := os.Stat(r.path + backupSuffix); err == nil {
		t.Error("the refused adoption kept a backup")
	}
	if got := loadEntry(t, r, "charger").ResponseTime; got != 20*time.Second {
		t.Errorf("the entry holds a response time of %s, want the stated 20s untouched", got)
	}
}
