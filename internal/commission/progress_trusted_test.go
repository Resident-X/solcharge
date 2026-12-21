package commission_test

import (
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
)

// progressInstallation is the example installation whose load's device type
// declares a progress in percent, or none.
func progressInstallation(t *testing.T, unit string) *config.Installation {
	t.Helper()
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	text := string(b)
	d := device.Charger
	d.Type, d.ProgressUnit = "progress-charger", unit
	if unit != "" {
		text = strings.Replace(text, "\n    type: ocpp-charger\n", "\n    type: progress-charger\n", 1)
		text = strings.Replace(text, "    charge_point_id: wallbox\n", "    charge_point_id: wallbox\n    progress_rate: {min_per_hour: 1, max_per_hour: 60}\n", 1)
	}
	reg := device.Compiled()
	if unit != "" {
		var err error
		if reg, err = device.NewRegistry(d); err != nil {
			t.Fatal(err)
		}
	}
	inst, rep := config.Parse([]byte(text), reg)
	if len(rep) > 0 {
		t.Fatal(rep.Error())
	}
	return inst
}

// REQ-NO-PROGRESS-001.C1: a load's reported progress is trusted only while the
// load is covered by a pass whose progress check ran and reached its target,
// recorded for a progress its device type still declares. Near-miss: a pass
// where a limit held the sweep back (the progress check skipped), a device
// type that declares no progress, a progress unit changed since, and a load
// with no pass are each not trusted.
func TestProgressIsTrustedOnlyOnAPassWhoseProgressCheckReachedItsTarget(t *testing.T) {
	const who = "Acme / Wallbox 7 / S-1"
	inst := progressInstallation(t, "percent")
	rec := func(edit func(*commission.Record)) commission.Section {
		r := commission.Record{Passed: true, DeviceType: "progress-charger", Identity: who,
			Entry: commission.EntryOf(inst.Loads()[0]), CheckedAt: time.Now()}
		edit(&r)
		return commission.Section{Loads: map[string]commission.Record{"charger": r}}
	}
	trusted := func(inst *config.Installation, sec commission.Section, identity string) bool {
		return commission.NewCoverage(inst, sec).ProgressTrusted("charger", load.Report{Identity: identity})
	}
	t.Run("positive: reached its target", func(t *testing.T) {
		if !trusted(inst, rec(func(*commission.Record) {}), who) {
			t.Error("a pass that reached its target is not trusted")
		}
	})
	t.Run("a pass where a limit held the sweep back", func(t *testing.T) {
		sec := rec(func(r *commission.Record) {
			r.Unreached = &commission.Unreached{FromW: 3000, ToW: 4000, Limit: "the load's hard limit"}
		})
		if trusted(inst, sec, who) {
			t.Error("an unreached pass is trusted")
		}
	})
	t.Run("a device type that declares no progress", func(t *testing.T) {
		none := progressInstallation(t, "")
		sec := commission.Section{Loads: map[string]commission.Record{"charger": {Passed: true, DeviceType: "ocpp-charger", Identity: who,
			Entry: commission.EntryOf(none.Loads()[0]), CheckedAt: time.Now()}}}
		if trusted(none, sec, who) {
			t.Error("a load with no progress input is trusted")
		}
	})
	t.Run("a progress unit recorded that the type no longer declares", func(t *testing.T) {
		none := progressInstallation(t, "")
		sec := rec(func(r *commission.Record) {
			r.DeviceType = "ocpp-charger"
			r.Entry = commission.EntryOf(none.Loads()[0])
			r.Entry.Declared.ProgressUnit = "percent"
		})
		if trusted(none, sec, who) {
			t.Error("a progress the type no longer declares is trusted")
		}
	})
	t.Run("a load that is not covered: failed, other device, no pass", func(t *testing.T) {
		if trusted(inst, rec(func(r *commission.Record) { r.Passed = false }), who) {
			t.Error("a failed check is trusted")
		}
		if trusted(inst, rec(func(*commission.Record) {}), "another device") {
			t.Error("another device is trusted")
		}
		if trusted(inst, commission.Section{}, who) {
			t.Error("a load with no check is trusted")
		}
	})
}

// REQ-NO-PROGRESS-001.C1: the loop judges progress trust through the optional
// answer, so the commissioning record must offer it.
var _ load.ProgressCoverage = (*commission.Coverage)(nil)
