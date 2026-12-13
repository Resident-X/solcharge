package config

import (
	"testing"
	"time"
)

const (
	batteryPower = "    power:\n      topic: battery/state\n      field: p\n      unit: kW\n      sign: inverted\n      freshness: 40s\n      plausible: {min_w: -5000, max_w: 5000}\n"
	batterySoC   = "    state_of_charge:\n      topic: battery/state\n      field: soc\n      unit: percent\n      scale: 100\n      freshness: 5m\n      plausible: {min_pct: 0, max_pct: 100}\n"
)

// withBattery is validFile with a battery section holding the given items,
// and the given standing-policy section (empty for none).
func withBattery(t *testing.T, items, policy string) string {
	return edit(t, "  zone: Europe/London\n", "  zone: Europe/London\n  battery:\n"+items) + policy
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C1, DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED:
// a declared battery's power and optional state of charge are bindings read
// as strictly as the grid's, and handed to the core as a declared battery
// with their freshness bounds and plausible ranges; a site with no battery
// declares none.
func TestBatteryBindingsRead(t *testing.T) {
	if st := accepted(t, validFile).Site(); st.Battery.Topic != "" || st.BatterySoC.Topic != "" {
		t.Errorf("a site with no battery has one: %+v", st)
	}
	if accepted(t, validFile).CoreConfig(0, nominal, t0).Site.BatteryDeclared {
		t.Error("a site with no battery declares one to the core")
	}
	in := accepted(t, withBattery(t, batteryPower+batterySoC, ""))
	st := in.Site()
	if b := st.Battery; b.Topic != "battery/state" || b.Field != "p" || b.Unit != "kW" || !b.Inverted || b.Freshness != 40*time.Second || b.MinW != -5000 || b.MaxW != 5000 {
		t.Errorf("the battery's power binding read as %+v", b)
	}
	if s := st.BatterySoC; s.Topic != "battery/state" || s.Field != "soc" || s.Unit != "percent" || s.Scale != 100 || s.Freshness != 5*time.Minute || s.MinW != 0 || s.MaxW != 100 {
		t.Errorf("the battery's state of charge binding read as %+v", s)
	}
	sc := in.CoreConfig(0, nominal, t0).Site
	if !sc.BatteryDeclared || sc.Battery.MaxAge != 40*time.Second || sc.Battery.Max != 5000 || sc.SoC.MaxAge != 5*time.Minute || sc.SoC.Max != 100 {
		t.Errorf("the core sees the battery as %+v", sc)
	}
	if sc := accepted(t, withBattery(t, batteryPower, "")).CoreConfig(0, nominal, t0).Site; !sc.BatteryDeclared || sc.SoC.MaxAge != 0 {
		t.Errorf("a battery with no state of charge reads to the core as %+v", sc)
	}
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C1: a battery's state of charge is refused
// without its power, and a declared battery without its power is refused;
// each refusal names the item and says what to set. A state of charge is in
// percent, its plausible range within 0 to 100, and its binding takes no
// sign; a power binding takes no percent.
func TestBatteryBindingRefusals(t *testing.T) {
	refused(t, withBattery(t, batterySoC, ""), [2]string{"site.battery.power", "read only beside its power: set power"})
	refused(t, withBattery(t, "    {}\n", ""), [2]string{"site.battery.power", "a declared battery must have it"})
	refused(t, edit(t, "  zone: Europe/London\n", "  zone: Europe/London\n  battery:\n"),
		[2]string{"site.battery.power", "a declared battery must have it"})
	refused(t, withBattery(t, batteryPower+"    state_of_charge:\n      topic: b\n      unit: W\n      freshness: 5m\n      plausible: {min_pct: 0, max_pct: 100}\n", ""),
		[2]string{"site.battery.state_of_charge.unit", "must be one of percent"})
	refused(t, withBattery(t, batteryPower+"    state_of_charge:\n      topic: b\n      unit: percent\n      sign: inverted\n      freshness: 5m\n      plausible: {min_pct: 0, max_pct: 101}\n", ""),
		[2]string{"site.battery.state_of_charge.sign", "unknown item"},
		[2]string{"site.battery.state_of_charge.plausible.max_pct", "must be from 0 to 100"})
	refused(t, withBattery(t, batteryPower+"    state_of_charge:\n      topic: b\n      unit: percent\n", ""),
		[2]string{"site.battery.state_of_charge.freshness", "missing"},
		[2]string{"site.battery.state_of_charge.plausible.min_pct", "missing: the lowest plausible reading in percent"})
	refused(t, withBattery(t, "    power:\n      topic: b\n      unit: percent\n      freshness: 5m\n      plausible: {min_w: 0, max_w: 100}\n", ""),
		[2]string{"site.battery.power.unit", "must be one of W, kW"})
}

// SOL-RUN-SITE-MEASUREMENT-LINK.C5, DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET:
// the standing policy starts from the optional standing-policy section,
// checked as strictly as the rest: left out, or with no threshold, the
// battery threshold is unset; set, it is read from 0 to 100 percent, and
// refused where the site declares no battery or no state of charge to judge
// it against, each refusal saying what to set.
func TestBatteryThresholdFromThePolicySection(t *testing.T) {
	full := batteryPower + batterySoC
	if p := accepted(t, withBattery(t, full, "")).Policy(); p.BatteryThresholdSet {
		t.Errorf("no policy section: %+v, want no threshold", p)
	}
	if p := accepted(t, withBattery(t, full, "standing_policy: {}\n")).Policy(); p.BatteryThresholdSet {
		t.Errorf("an empty policy section: %+v, want no threshold", p)
	}
	for _, pct := range []string{"0", "80", "100"} {
		p := accepted(t, withBattery(t, full, "standing_policy:\n  battery_threshold_pct: "+pct+"\n")).Policy()
		if !p.BatteryThresholdSet || p.BatteryThresholdPct != map[string]float64{"0": 0, "80": 80, "100": 100}[pct] {
			t.Errorf("threshold %s read as %+v", pct, p)
		}
	}
	refused(t, withBattery(t, full, "standing_policy:\n  battery_threshold_pct: 100.5\n"),
		[2]string{"standing_policy.battery_threshold_pct", "from 0 to 100 percent"})
	refused(t, withBattery(t, full, "standing_policy:\n  battery_threshold_pct: -1\n"),
		[2]string{"standing_policy.battery_threshold_pct", "from 0 to 100 percent"})
	refused(t, withBattery(t, full, "standing_policy:\n  peak_import_cap_w: 3000\n"),
		[2]string{"standing_policy.peak_import_cap_w", "unknown item"})
	refused(t, validFile+"standing_policy:\n  battery_threshold_pct: 80\n",
		[2]string{"standing_policy.battery_threshold_pct", "needs a battery: declare site.battery"})
	refused(t, withBattery(t, batteryPower, "standing_policy:\n  battery_threshold_pct: 80\n"),
		[2]string{"standing_policy.battery_threshold_pct", "set site.battery.state_of_charge"})
}
