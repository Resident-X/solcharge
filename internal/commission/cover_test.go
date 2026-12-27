package commission_test

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
)

func parseEdited(t *testing.T, edits ...string) *config.Installation {
	t.Helper()
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	f := string(b)
	for i := 0; i+1 < len(edits); i += 2 {
		if !strings.Contains(f, edits[i]) {
			t.Fatalf("the example has no %q", edits[i])
		}
		f = strings.Replace(f, edits[i], edits[i+1], 1)
	}
	inst, rep := config.Parse([]byte(f), device.Compiled())
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	return inst
}

const pauseLine = "    pause_method: zero-limit\n"

// protections is the load's protections block as a configuration edit.
func protections(minOn, stops, period string) []string {
	b := "    protections:\n"
	if minOn != "" {
		b += "      min_on: " + minOn + "\n"
	}
	if stops != "" {
		b += "      max_stops: " + stops + "\n      stop_period: " + period + "\n"
	}
	return []string{pauseLine, pauseLine + b}
}

// REQ-COMMISSIONING-VALIDITY-001.C2, REQ-COMMISSIONING-VALIDITY-001.C2,
// DEC-STATE-IN-ONE-ATOMIC-FILE: a pass covers a load only while its device
// type and reported identity are the same and every field of its entry is
// equal or changed only in the tightening direction; any other change, or no
// identity yet, leaves it uncovered; a failed or missing check covers nothing.
func TestPassCoversOnlyWhileTheLoadIsAsCommissioned(t *testing.T) {
	const who = "Acme / Wallbox 7 / S-1"
	was := parseEdited(t, protections("5m", "4", "1h")...)
	sec := commission.Section{Loads: map[string]commission.Record{"charger": {Passed: true, DeviceType: "ocpp-charger",
		Identity: who, Entry: commission.EntryOf(was.Loads()[0]), CheckedAt: time.Now()}}}
	for _, c := range []struct {
		name     string
		edits    []string
		identity string
		covered  bool
	}{
		{"the same", protections("5m", "4", "1h"), who, true},
		{"no identity yet", protections("5m", "4", "1h"), "", false},
		{"a different device", protections("5m", "4", "1h"), "Acme / Wallbox 7 / S-2", false},
		{"a lower hard limit", append(protections("5m", "4", "1h"), "    hard_limit_a: 32\n", "    hard_limit_a: 20\n"), who, true},
		{"a shorter fail-safe time", append(protections("5m", "4", "1h"), "    hard_limit_a: 32\n", "    hard_limit_a: 32\n    fail_safe_after: 4m\n"), who, true},
		{"a longer confirm time", append(protections("5m", "4", "1h"), "fail_safe_confirm_time: 2m", "fail_safe_confirm_time: 3m"), who, false},
		{"a longer minimum on time", protections("10m", "4", "1h"), who, true},
		{"a shorter minimum on time", protections("1m", "4", "1h"), who, false},
		{"fewer stops allowed", protections("5m", "2", "1h"), who, true},
		{"more stops allowed", protections("5m", "8", "1h"), who, false},
		{"no limit on stops", protections("5m", "", ""), who, false},
		{"another charge point id", append(protections("5m", "4", "1h"), "charge_point_id: wallbox", "charge_point_id: other"), who, false},
		{"a site-level setting", append(protections("5m", "4", "1h"), "  import_limit_time: 30s\n", "  import_limit_time: 90s\n"), who, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			got, why := commission.NewCoverage(parseEdited(t, c.edits...), sec).Covers("charger", load.Report{Identity: c.identity})
			if got != c.covered {
				t.Errorf("covered %v (%s), want %v", got, why, c.covered)
			}
			if !got && why == "" {
				t.Error("an uncovered load gives no reason")
			}
		})
	}
	// A record made under the withdrawn hold-floor is still read, and covers
	// the load neither with zero-limit set nor with the line left out.
	held := sec.Loads["charger"]
	held.Entry.PauseMethod = "hold-floor"
	b, err := json.Marshal(commission.Section{Loads: map[string]commission.Record{"charger": held}})
	if err != nil {
		t.Fatal(err)
	}
	var kept commission.Section
	if err := json.Unmarshal(b, &kept); err != nil {
		t.Fatal(err)
	}
	for name, edits := range map[string][]string{
		"zero-limit set": protections("5m", "4", "1h"),
		"line left out":  append(protections("5m", "4", "1h"), pauseLine, ""),
	} {
		got, why := commission.NewCoverage(parseEdited(t, edits...), kept).Covers("charger", load.Report{Identity: who})
		if got || !strings.Contains(why, "its pause method") {
			t.Errorf("%s, a record made under hold-floor: covered %v (%s), want not covered for its pause method", name, got, why)
		}
	}
	failed := commission.Section{Loads: map[string]commission.Record{"charger": {Passed: false, DeviceType: "ocpp-charger", Identity: who, Entry: sec.Loads["charger"].Entry}}}
	if got, _ := commission.NewCoverage(was, failed).Covers("charger", load.Report{Identity: who}); got {
		t.Error("a failed check covers the load")
	}
	if got, _ := commission.NewCoverage(was, commission.Section{}).Covers("charger", load.Report{Identity: who}); got {
		t.Error("a load never checked is covered")
	}
}

// DEC-STATE-HOLDS-NO-CREDENTIALS, REQ-COMMISSIONING-VALIDITY-001.C2: a pass
// records nothing of the load's credentials, so a changed password neither
// withdraws it nor leaves a trace of either password in the kept state.
func TestAPassHoldsNoCredentials(t *testing.T) {
	l := parseEdited(t).Loads()[0]
	before, after := l, l
	before.Password, after.Password = "first-secret-pw", "second-secret-pw"
	was, now := commission.EntryOf(before), commission.EntryOf(after)
	if why := was.ChangedFrom(now); why != "" {
		t.Errorf("a changed password withdraws the pass: %s", why)
	}
	b, err := json.Marshal(commission.Record{Passed: true, DeviceType: "ocpp-charger", Identity: "Acme / Wallbox 7 / S-1", Entry: was})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), "secret") || strings.Contains(strings.ToLower(string(b)), "password") {
		t.Errorf("the kept record carries a credential: %s", b)
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: a pass recorded for another device type
// than the load's current one does not cover it, and says why, while a pass
// of the identical type, with everything else equal, still does.
func TestPassOfAnotherDeviceTypeDoesNotCover(t *testing.T) {
	const who = "Acme / Wallbox 7 / S-1"
	inst := parseEdited(t)
	entry := commission.EntryOf(inst.Loads()[0])
	for _, c := range []struct {
		name, recorded string
		covered        bool
	}{
		{"the identical type", "ocpp-charger", true},
		{"another type", "mqtt-hws", false},
		{"a type differing in case", "OCPP-charger", false},
		{"a type with a suffix", "ocpp-charger-2", false},
		{"no type recorded", "", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			sec := commission.Section{Loads: map[string]commission.Record{"charger": {Passed: true, DeviceType: c.recorded,
				Identity: who, Entry: entry, CheckedAt: time.Now()}}}
			got, why := commission.NewCoverage(inst, sec).Covers("charger", load.Report{Identity: who})
			if got != c.covered {
				t.Fatalf("covered %v (%s), want %v", got, why, c.covered)
			}
			if !got && !strings.Contains(why, "device type") {
				t.Errorf("the reason %q does not name the device type", why)
			}
			if got && why != "" {
				t.Errorf("a covered load gives a reason: %q", why)
			}
		})
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C1, REQ-COMMISSIONING-CHECK-001.C3: a check
// taken as the system runs covers the load from then only if it passed, a later
// failed check (one a caller abandoned, say) withdraws the cover the earlier
// pass gave, and the section handed back for the state record holds every
// load's latest check.
func TestCoverageTakesEachCheckAsTheSystemRuns(t *testing.T) {
	const who = "Acme / Wallbox 7 / S-1"
	inst := parseEdited(t)
	cov := commission.NewCoverage(inst, commission.Section{Loads: map[string]commission.Record{}})
	rep := load.Report{Identity: who}
	if ok, _ := cov.Covers("charger", rep); ok {
		t.Fatal("a load with no check is covered")
	}
	rec := commission.Record{Passed: true, DeviceType: "ocpp-charger", Identity: who, Entry: commission.EntryOf(inst.Loads()[0])}
	sec := cov.Record("charger", rec)
	if ok, why := cov.Covers("charger", rep); !ok || !sec.Loads["charger"].Passed {
		t.Errorf("a passed check does not cover the load: %q", why)
	}
	rec.Passed = false
	rec.Findings = []commission.Finding{{Kind: commission.KindInterrupted}}
	sec = cov.Record("charger", rec)
	if ok, why := cov.Covers("charger", rep); ok || why != "its latest commissioning check did not pass" {
		t.Errorf("a failed later check leaves the load covered: %v %q", ok, why)
	}
	if sec.Loads["charger"].Passed || len(sec.Loads["charger"].Findings) != 1 {
		t.Errorf("the section for the state record does not hold the failure: %+v", sec.Loads["charger"])
	}
}
