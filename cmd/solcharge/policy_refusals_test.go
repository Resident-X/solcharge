package main

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// refusalCase is a policy change and the problems it is to be refused with:
// each want is a fragment of exactly one reason, and there is no other reason.
type refusalCase struct {
	name, doc string
	want      []string
}

// JRN-SET-POLICY-001.C2: through the policy command of the running program, a
// change with several independent faults is refused with each named once and
// the previous policy kept; a single fault is named alone, with no second
// problem that only follows from it; and each limit is judged at the value and
// just past it beside another fault.
func TestARefusedPolicyChangeNamesEveryIndependentProblem(t *testing.T) {
	slowLimited(t)
	w := newPolicyWalkOn(t, filePolicy, siteBattery)
	inst, code := read(w.r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", code)
	}

	const whole = `"days":["mon"],"from":"00:00","until":"00:00"`
	entry := func(name, load, fields string) string {
		return `{"name":"` + name + `","load":"` + load + `",` + fields + `}`
	}
	charge, hot := entry("charge", "charger", whole), entry("hot", "heater", whole)
	place := func(load, name, extra string) string {
		return `{"load":"` + load + `","demand":"` + name + `"` + extra + `}`
	}
	chargePlace, hotPlace := place("charger", "charge", ""), place("heater", "hot", "")
	doc := func(demands, priority, extra string) string {
		return `{"demands":[` + demands + `],"priority":[` + priority + `]` + extra + `}`
	}
	both := chargePlace + "," + hotPlace
	// withCharge is a policy whose charger demand has the fields given.
	withCharge := func(fields, extra string) string {
		return doc(entry("charge", "charger", fields)+","+hot, both, extra)
	}
	const (
		badCap, cap0  = `,"peak_import_cap_w":-1`, `,"peak_import_cap_w":0`
		capWords      = "import cap"
		outside       = "outside the load's limits"
		badDays       = `"days":["monday"],"from":"00:00","until":"00:00"`
		monday        = `day "monday"`
		needsTarget   = "a deadline needs a target"
		outsideWindow = "is outside the window"
		twice         = "is listed twice"
		unlisted      = `"hot" of "heater" is not listed`
		groupWeight   = "a weight is for a member of a share group"
		shortGroup    = "at least two members"
		onePoint      = "only one charge level"
		unknownName   = "has no demand or forced run called"
	)
	threshold := func(points string) string {
		return doc(charge+","+hot, `{"battery":{"threshold":[`+points+`]}},`+both, "")
	}
	point := func(pct int) string { return fmt.Sprintf(`{"state_of_charge":%d}`, pct) }
	run := func(fields string) string {
		return `{"forced_runs":[` + entry("free", "charger", whole+","+fields) + `],"priority":[` + place("charger", "free", "") + `]}`
	}

	cases := []refusalCase{
		// Each way one fault hid another.
		{"a fault elsewhere and a load limit", withCharge(whole+`,"minimum_power_w":99999,"from_battery":true`, badCap), []string{capWords, outside}},
		{"a bad field and the entry's other faults", withCharge(badDays+`,"minimum_power_w":99999,"from_battery":true,"target_kwh":101`, ""), []string{monday, outside, "101 kWh"}},
		{"a demand with two faults", withCharge(`"days":["mon"],"from":"09:00","until":"17:00","deadline":"05:00","from_battery":true`, ""), []string{needsTarget, outsideWindow}},
		{"two duplicated names", doc(charge+","+charge+","+hot+","+hot+","+hot, both, ""), []string{`two entries called "charge"`, `two entries called "hot"`}},
		{"a duplicate beside a misplaced weight", doc(charge+","+hot, chargePlace+","+place("charger", "charge", `,"weight":2`)+","+hotPlace, ""), []string{twice, groupWeight}},
		{"a fault hiding an unlisted demand", doc(charge+","+hot, chargePlace, badCap), []string{capWords, unlisted}},
		{"a rejected demand left unlisted", doc(charge+","+entry("hot", "heater", badDays), chargePlace, ""), []string{monday, unlisted}},
		{"a place with two faults", doc(charge+","+hot, place("charger", "charge", `,"weight":2,"colour":1`)+","+hotPlace, ""), []string{`"colour"`, groupWeight}},
		{"a share group with two faults", doc(charge+","+hot, `{"group":[`+place("charger", "charge", `,"weight":0`)+`]},`+hotPlace, ""), []string{shortGroup, "must be above 0"}},
		{"two bad threshold points", threshold(point(150) + "," + point(-1)), []string{"150 is out of range", "-1 is out of range", onePoint}},
		{"two bad day names", withCharge(`"days":["monday","tuesday","monday"],"from":"00:00","until":"00:00"`, ""), []string{monday, `day "tuesday"`}},

		// JRN-SET-POLICY-001.C2: an incomplete place can be for one demand
		// only, so two left out are named beside it.
		{"two demands left out beside one incomplete place", doc(charge+","+entry("second", "charger", whole)+","+hot, `{"load":"charger"},`+hotPlace, ""), []string{"demand: missing", `"charge" of "charger" is not listed`, `"second" of "charger" is not listed`}},
		{"two demands left out beside one empty place", doc(charge+","+entry("second", "charger", whole)+","+hot, `{},`+hotPlace, ""), []string{"demand: missing", "load: missing", `"charge" of "charger" is not listed`, `"second" of "charger" is not listed`}},
		{"as many demands left out as incomplete places", doc(charge+","+hot, `{"load":"charger"},`+hotPlace, ""), []string{"demand: missing"}},
		{"two left out beside two incomplete places", doc(charge+","+entry("second", "charger", whole)+","+hot, `{"load":"charger"},{"load":"charger","weight":2},`+hotPlace, ""), []string{"Place 1 in the priority list, demand: missing", "Place 2 in the priority list, demand: missing", groupWeight}},

		// JRN-SET-POLICY-001.C2: the places of different kinds are counted
		// together, each as one demand.
		{"more left out than a load's place and an empty one", doc(charge+","+entry("second", "charger", whole)+","+hot, `{"load":"charger"},{}`, ""), []string{"Place 1 in the priority list, demand: missing", "Place 2 in the priority list, demand: missing", "Place 2 in the priority list, load: missing", `"charge" of "charger" is not listed`, `"second" of "charger" is not listed`, unlisted}},
		{"as many left out as a load's place and a name's", doc(charge+","+entry("second", "charger", whole)+","+hot, `{"load":"charger"},{"demand":"second"},`+hotPlace, ""), []string{"demand: missing", "load: missing"}},

		// Near-miss: one fault, named once.
		{"a negative cap", withCharge(whole, badCap), []string{capWords}},
		{"a bad day", withCharge(badDays, ""), []string{monday}},
		{"a deadline with no target", withCharge(whole+`,"deadline":"05:00","from_battery":true`, ""), []string{needsTarget}},
		{"a target that is no number", withCharge(whole+`,"deadline":"05:00","from_battery":true,"target_kwh":"x"`, ""), []string{"must be a number"}},
		{"a start that is no time", withCharge(`"days":["mon"],"from":"9:00","until":"17:00","deadline":"10:00","target_kwh":1,"from_battery":true`, ""), []string{`"9:00"`}},
		{"a largest target that is no number", withCharge(whole+`,"target_kwh":150`, `,"max_target_kwh":"x"`), []string{"must be a number"}},
		{"a name used three times", doc(charge+","+charge+","+charge+","+hot, both, ""), []string{"two entries called"}},
		{"a place listed three times", doc(charge+","+hot, chargePlace+","+both+","+chargePlace, ""), []string{twice}},
		{"a demand left out", doc(charge+","+hot, chargePlace, ""), []string{unlisted}},
		{"a misspelt name in the list", doc(charge+","+hot, chargePlace+","+place("heater", "hto", ""), ""), []string{unknownName}},
		{"a demand with no name", doc(charge+`,{"load":"heater",`+whole+`}`, both, ""), []string{"name"}},
		{"a weight outside a group", doc(charge+","+hot, place("charger", "charge", `,"weight":2`)+","+hotPlace, ""), []string{groupWeight}},
		{"a group of one", doc(charge+","+hot, `{"group":[`+chargePlace+`]},`+hotPlace, ""), []string{shortGroup}},
		{"one bad threshold point", threshold(point(150)), []string{"150 is out of range"}},
		{"two good threshold points", threshold(point(50) + "," + point(60)), []string{onePoint}},
		{"an unknown bound with a duration", run(`"power_w":3000,"bound":"forever","duration":"1h"`), []string{`"forever"`}},
		{"an unknown bound with an energy", run(`"power_w":3000,"bound":"forever","energy_kwh":1`), []string{`"forever"`}},

		// Boundary: the largest energy, and an import cap of 0 and of -1, each
		// beside one other fault.
		{"the largest target beside a fault", withCharge(badDays+`,"target_kwh":100`, ""), []string{monday}},
		{"a target just past the largest", withCharge(badDays+`,"target_kwh":100.001`, ""), []string{monday, "100.001 kWh"}},
		{"a cap of 0 beside a fault", withCharge(badDays, cap0), []string{monday}},
		{"a cap of -1 beside a fault", withCharge(badDays, badCap), []string{monday, capWords}},
	}
	// Boundary: a demand's power at and one watt past each load limit.
	for i, l := range inst.Loads() {
		floor, ceiling := inst.PowerLimits(i)
		for _, c := range []struct {
			what   string
			w      float64
			within bool
		}{{"at the floor", floor, true}, {"at the ceiling", ceiling, true}, {"under the floor", floor - 1, false}, {"over the ceiling", ceiling + 1, false}} {
			name, other := "charge", hot
			if l.Name == "heater" {
				name, other = "hot", charge
			}
			fields := badDays + fmt.Sprintf(`,"minimum_power_w":%v,"from_battery":true`, c.w)
			want := []string{monday}
			if !c.within {
				want = append(want, outside)
			}
			cases = append(cases, refusalCase{l.Name + " " + c.what, doc(entry(name, l.Name, fields)+","+other, both, ""), want})
		}
	}

	w.run(func() {
		w.r.pubOn = true
		before := w.view.get("solcharge/site/policy")
		for _, c := range cases {
			a := w.change(c.doc)
			if a.Accepted || len(a.Reasons) != len(c.want) {
				t.Errorf("%s: accepted %v with reasons %q, want it refused with %d: %q", c.name, a.Accepted, a.Reasons, len(c.want), c.want)
				continue
			}
			for _, want := range c.want {
				n := 0
				for _, r := range a.Reasons {
					if strings.Contains(r, want) {
						n++
					}
				}
				if n != 1 {
					t.Errorf("%s: %q is named %d times in %q", c.name, want, n, a.Reasons)
				}
			}
			if after := w.view.get("solcharge/site/policy"); after != before {
				t.Errorf("%s: the policy changed to %s", c.name, after)
			}
		}
	})
}
