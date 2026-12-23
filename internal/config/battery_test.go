package config

import (
	"fmt"
	"strings"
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

// DEC-SITE-BATTERY-WATCHED-NOT-CONTROLLED:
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

// DEC-INSTALLATION-CONFIG-STRICT-YAML: a battery's state of charge is refused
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

// DEC-BATTERY-THRESHOLD-ON-LIST-ENTRY, DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET:
// the battery's threshold is part of its own entry in the priority list, a
// list of points of which one is read; left out, or with no threshold, the
// battery claims no surplus. It is read from 0 to 100 percent, a second point
// and the retired standing_policy key are refused by the strict reading, and
// the entry is refused where the site declares no battery or no state of
// charge to judge it against, each refusal saying what to set.
func TestBatteryThresholdOnThePriorityEntry(t *testing.T) {
	full := batteryPower + batterySoC
	entry := func(body string) string { return "standing_policy:\n  priority:\n    - battery:\n" + body }
	if p := accepted(t, withBattery(t, full, "")).Policy(); p.Battery.Listed || p.Battery.ThresholdSet {
		t.Errorf("no policy section: %+v, want no entry", p.Battery)
	}
	if p := accepted(t, withBattery(t, full, "standing_policy: {}\n")).Policy(); p.Battery.Listed {
		t.Errorf("an empty policy section: %+v, want no entry", p.Battery)
	}
	if p := accepted(t, withBattery(t, full, "standing_policy:\n  priority:\n    - battery: {}\n")).Policy(); !p.Battery.Listed || p.Battery.ThresholdSet || p.Battery.Rank != 1 {
		t.Errorf("a bare battery entry: %+v, want listed at rank 1 with no threshold", p.Battery)
	}
	for _, pct := range []float64{0, 80, 100} {
		body := entry("        threshold:\n          - state_of_charge: " + map[float64]string{0: "0", 80: "80", 100: "100"}[pct] + "\n")
		b := accepted(t, withBattery(t, full, body)).Policy().Battery
		if !b.Listed || !b.ThresholdSet || b.ThresholdPct != pct || b.Rank != 1 {
			t.Errorf("threshold %v read as %+v", pct, b)
		}
	}
	point := func(x string) string { return entry("        threshold:\n          - state_of_charge: " + x + "\n") }
	refused(t, withBattery(t, full, point("100.5")),
		[2]string{"standing_policy.priority[0].battery.threshold[0].state_of_charge", "from 0 to 100 percent"})
	refused(t, withBattery(t, full, point("-1")),
		[2]string{"standing_policy.priority[0].battery.threshold[0].state_of_charge", "from 0 to 100 percent"})
	refused(t, withBattery(t, full, entry("        threshold:\n          - state_of_charge: 50\n          - state_of_charge: 80\n")),
		[2]string{"standing_policy.priority[0].battery.threshold[1]", "only one point is supported"})
	refused(t, withBattery(t, full, "standing_policy:\n  battery_threshold_pct: 80\n"),
		[2]string{"standing_policy.battery_threshold_pct", "unknown item"})
	refused(t, withBattery(t, full, "standing_policy:\n  peak_cap_w: 3000\n"),
		[2]string{"standing_policy.peak_cap_w", "unknown item"})
	refused(t, validFile+point("80"),
		[2]string{"standing_policy.priority[0]", "needs a battery: declare site.battery"})
	refused(t, withBattery(t, batteryPower, point("80")),
		[2]string{"standing_policy.priority[0].battery.threshold[0].state_of_charge", "set site.battery.state_of_charge"})
	refused(t, withBattery(t, full, "standing_policy:\n  priority:\n    - battery: {}\n    - battery: {}\n"),
		[2]string{"standing_policy.priority[1]", "listed twice"})
	refused(t, withBattery(t, full, entry("        weight: 2\n")),
		[2]string{"standing_policy.priority[0].battery.weight", "a weight is for a member of a share group"})
}

// DEF-BATTERY-DISCHARGING: the discharging threshold is a tuning value in
// watts with a default of the order of the export margin, read into the core
// for a site with a battery.
func TestBatteryDischargingTuning(t *testing.T) {
	in := accepted(t, withBattery(t, batteryPower, ""))
	if w := in.CoreConfig(0, nominal, t0).Site.DischargingW; w != 100 {
		t.Errorf("the default discharging threshold is %v W, want 100", w)
	}
	set := strings.Replace(withBattery(t, batteryPower, ""), "  export_margin_w: 150\n", "  export_margin_w: 150\n  battery_discharging_w: 250\n", 1)
	if w := accepted(t, set).CoreConfig(0, nominal, t0).Site.DischargingW; w != 250 {
		t.Errorf("a configured discharging threshold reads as %v W, want 250", w)
	}
}

const batteryDemands = `standing_policy:
  demands:
    - name: overnight minimum
      load: car
      days: [fri]
      from: "22:00"
      until: "06:00"
      minimum_power_w: 1500
%s    - name: daytime solar
      load: car
      days: [mon]
      from: "10:00"
      until: "15:00"
  priority:
    - {load: car, demand: overnight minimum}
    - {load: car, demand: daytime solar}
`

// REQ-BATTERY-DRAW-001.C5: on a site with a battery, a standing policy that
// does not state, for each demand whose allowance entitles grid draw, whether
// it may draw from the battery is refused, naming the demand by its configured
// name; the same demand with the setting stated is accepted, and a surplus-only
// demand needs none. A site with no battery asks for none.
func TestBatteryDrawSettingRequiredPerEntitledDemand(t *testing.T) {
	site := batteryPower
	refused(t, withBattery(t, site, fmt.Sprintf(batteryDemands, "")),
		[2]string{"standing_policy.demands[0].from_battery", `"overnight minimum"`})
	for _, v := range []bool{true, false} {
		in := accepted(t, withBattery(t, site, fmt.Sprintf(batteryDemands, fmt.Sprintf("      from_battery: %v\n", v))))
		d := in.Policy().DemandsOf("car")[0]
		if !d.BatterySet || d.FromBattery != v {
			t.Errorf("from_battery %v read as set %v, answer %v", v, d.BatterySet, d.FromBattery)
		}
		if s := in.Policy().DemandsOf("car")[1]; s.BatterySet {
			t.Errorf("the surplus-only demand read a setting it was not given: %+v", s)
		}
	}
	refused(t, withBattery(t, site, fmt.Sprintf(batteryDemands, "      from_battery: maybe\n")),
		[2]string{"standing_policy.demands[0].from_battery", "true or false"})
	accepted(t, validFile+fmt.Sprintf(batteryDemands, ""))
}

// REQ-BATTERY-DRAW-001.C5: a deadline entitles grid draw from the latest start
// whatever the demand's minimum power, so a deadline-only demand on a site with
// a battery states its setting too: refused naming the demand when unset,
// accepted when set, and a demand with neither a minimum power nor a deadline
// (surplus only) needs none. The deadline is read before the check is made.
func TestBatteryDrawSettingRequiredForADeadlineOnlyDemand(t *testing.T) {
	const head = "standing_policy:\n  demands:\n    - name: by evening\n      load: car\n      days: [mon]\n      from: \"09:00\"\n      until: \"17:00\"\n"
	const tail = "  priority:\n    - {load: car, demand: by evening}\n"
	file := func(body string) string { return withBattery(t, batteryPower, head+body+tail) }
	refused(t, file("      target_kwh: 5\n      deadline: \"16:00\"\n"),
		[2]string{"standing_policy.demands[0].from_battery", `"by evening"`})
	for _, v := range []bool{true, false} {
		in := accepted(t, file(fmt.Sprintf("      target_kwh: 5\n      deadline: \"16:00\"\n      from_battery: %v\n", v)))
		if d := in.Policy().DemandsOf("car")[0]; !d.BatterySet || d.FromBattery != v || !d.HasDeadline {
			t.Errorf("from_battery %v with a deadline read as %+v", v, d)
		}
	}
	// Near miss: no minimum power and no deadline asks for no setting.
	if d := accepted(t, file("")).Policy().DemandsOf("car")[0]; d.BatterySet {
		t.Errorf("the surplus-only demand read a setting it was not given: %+v", d)
	}
}

// REQ-BATTERY-PRIORITY-001.C5, DEC-BATTERY-THRESHOLD-ON-LIST-ENTRY: the battery
// takes its place in a share group of the priority list with a weight, sharing
// the rank of the demands beside it.
func TestBatteryEntryInShareGroup(t *testing.T) {
	file := withBattery(t, batteryPower+batterySoC, "standing_policy:\n  demands:\n    - name: solar\n      load: car\n      days: [mon]\n      from: \"10:00\"\n      until: \"15:00\"\n"+
		"  priority:\n    - group:\n        - {load: car, demand: solar, weight: 1}\n        - battery:\n            weight: 3\n            threshold:\n              - state_of_charge: 70\n")
	in := accepted(t, file)
	b, d := in.Policy().Battery, in.Policy().DemandsOf("car")[0]
	if !b.Listed || b.Rank != 1 || b.Group == "" || b.Group != d.Group || b.Weight != 3 || b.ThresholdPct != 70 || d.Rank != 1 {
		t.Errorf("battery entry %+v and demand %+v, want one rank and group, weight 3, threshold 70", b, d)
	}
}

const twoEntitledDemands = `standing_policy:
  demands:
    - name: first minimum
      load: car
      days: [mon]
      from: "10:00"
      until: "15:00"
      minimum_power_w: 1500
    - name: second minimum
      load: car
      days: [tue]
      from: "10:00"
      until: "15:00"
      minimum_power_w: 2000
  priority:
    - {load: car, demand: first minimum}
    - {load: car, demand: second minimum}
`

// REQ-BATTERY-DRAW-001.C5: on a battery site, two demands entitled to grid draw
// that both leave the battery setting unset are refused naming each demand at
// its own path, from the installation file and from a policy change alike; with
// one stated, only the other is named.
func TestBatterySettingRefusalNamesEachUnsetDemand(t *testing.T) {
	file := withBattery(t, batteryPower, twoEntitledDemands)
	refused(t, file,
		[2]string{"standing_policy.demands[0].from_battery", `"first minimum"`},
		[2]string{"standing_policy.demands[1].from_battery", `"second minimum"`})
	one := strings.Replace(twoEntitledDemands, "      minimum_power_w: 1500\n", "      minimum_power_w: 1500\n      from_battery: true\n", 1)
	rep := refused(t, withBattery(t, batteryPower, one), [2]string{"standing_policy.demands[1].from_battery", `"second minimum"`})
	for _, p := range rep {
		if p.Path == "standing_policy.demands[0].from_battery" {
			t.Errorf("the demand that states its setting is named: %v", p)
		}
	}
	doc := func(a, b string) string {
		return `{"demands":[{"name":"first minimum","load":"car","days":["mon"],"from":"10:00","until":"15:00","minimum_power_w":1500` + a + `},` +
			`{"name":"second minimum","load":"car","days":["tue"],"from":"10:00","until":"15:00","minimum_power_w":2000` + b + `}],` +
			`"priority":[{"load":"car","demand":"first minimum"},{"load":"car","demand":"second minimum"}]}`
	}
	_, probs := batteryInstallation(t).CheckPolicy([]byte(doc("", "")))
	all := strings.Join(probs, "\n")
	for _, name := range []string{`"first minimum"`, `"second minimum"`} {
		if !strings.Contains(all, name) || strings.Count(all, "use of the battery") < 2 {
			t.Errorf("a policy change leaving both unset gave %q, want each demand named", probs)
		}
	}
	if _, probs := batteryInstallation(t).CheckPolicy([]byte(doc(`,"from_battery":true`, `,"from_battery":false`))); len(probs) > 0 {
		t.Errorf("both settings stated was refused: %v", probs)
	}
}

// REQ-BATTERY-DRAW-001.C5: grid entitlement starts above zero minimum power. A
// demand with no minimum power and no deadline is accepted with the setting
// unset; the smallest positive minimum power the configuration accepts, the
// load's lowest running power, is refused for its setting; one watt below it,
// with the setting stated, is refused for its range alone, and unset for the
// setting.
func TestBatterySettingEntitlementStartsAboveZeroMinimumPower(t *testing.T) {
	in := batteryInstallation(t)
	floor := in.CoreConfig(0, nominal, t0).Load.FloorW
	file := func(extra string) string {
		return withBattery(t, batteryPower, "standing_policy:\n  demands:\n    - name: edge\n      load: car\n      days: [mon]\n      from: \"10:00\"\n      until: \"15:00\"\n"+extra+
			"  priority:\n    - {load: car, demand: edge}\n")
	}
	accepted(t, file(""))
	refused(t, file(fmt.Sprintf("      minimum_power_w: %g\n", floor)),
		[2]string{"standing_policy.demands[0].from_battery", `"edge"`})
	accepted(t, file(fmt.Sprintf("      minimum_power_w: %g\n      from_battery: false\n", floor)))
	below := floor - 1
	rep := refused(t, file(fmt.Sprintf("      minimum_power_w: %g\n      from_battery: false\n", below)),
		[2]string{"standing_policy.demands[0]", "minimum power"})
	for _, p := range rep {
		if strings.Contains(p.Message, "from_battery") {
			t.Errorf("one watt below the floor, setting stated, is refused for the setting: %v", p)
		}
	}
	refused(t, file(fmt.Sprintf("      minimum_power_w: %g\n", below)),
		[2]string{"standing_policy.demands[0].from_battery", `"edge"`})
	doc := func(extra string) string {
		return `{"demands":[{"name":"edge","load":"car","days":["mon"],"from":"10:00","until":"15:00"` + extra + `}],"priority":[{"load":"car","demand":"edge"}]}`
	}
	if _, probs := in.CheckPolicy([]byte(doc(""))); len(probs) > 0 {
		t.Errorf("no minimum power, setting unset, was refused: %v", probs)
	}
	if _, probs := in.CheckPolicy([]byte(doc(fmt.Sprintf(`,"minimum_power_w":%g`, floor)))); len(probs) == 0 || !strings.Contains(probs[0], "use of the battery") {
		t.Errorf("the lowest running power with the setting unset gave %v, want the setting named", probs)
	}
	if _, probs := in.CheckPolicy([]byte(doc(fmt.Sprintf(`,"minimum_power_w":%g,"from_battery":true`, below)))); len(probs) == 0 || strings.Contains(strings.Join(probs, ""), "use of the battery") {
		t.Errorf("one watt below the floor with the setting stated gave %v, want a range refusal alone", probs)
	}
}
