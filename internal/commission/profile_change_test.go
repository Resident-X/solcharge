package commission_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
)

// profile is a profile's content as a pass saw it.
func profile() *commission.Profile {
	return &commission.Profile{
		Name: "widget", BaseTopic: "dev/a/", Shape: "continuous", Unit: "W", Reports: []string{"draw=true"},
		Declaration: commission.ProfileDeclaration{Min: 1000, Max: 5000, Resolution: 100, ResponseTime: commission.Duration(10 * time.Second),
			FailSafeTime: commission.Duration(time.Minute), FailSafeMax: 1000, MinOn: commission.Duration(time.Minute), MinOff: commission.Duration(time.Minute)},
		Variants: []commission.ProfileVariant{{Name: "fixed", NominalV: 230, MinV: 200, MaxV: 255}},
		Roles: []commission.ProfileRole{
			{Role: "command", Topic: "dev/a/set", Field: "level", Scale: 1},
			{Role: "draw", Topic: "dev/a/power", Field: "p", Unit: "W", Scale: 1},
			{Role: "run_state", Topic: "dev/a/state", States: []commission.ProfileState{{Value: "on", Meaning: "running"}, {Value: "off", Meaning: "stopped"}}},
		},
	}
}

func entryOf(p *commission.Profile) commission.Entry {
	return commission.Entry{Declared: commission.Declared{Min: 1000, Max: 5000, Resolution: 100}, Profile: p}
}

// SOL-ONBOARD-PROFILE-ADAPTER.C4, REQ-COMMISSIONING-VALIDITY-001.C2: an edit to
// a profile that only tightens its declaration keeps a pass, and any other edit
// to what the profile says withdraws it, the reason naming the profile.
func TestProfileEditsWithdrawAPassUnlessTheyOnlyTightenTheDeclaration(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(*commission.Profile)
		keep bool
	}{
		{"nothing changed", func(*commission.Profile) {}, true},
		{"a lower maximum", func(p *commission.Profile) { p.Declaration.Max = 4000 }, true},
		{"a maximum equal to the commissioned one", func(p *commission.Profile) { p.Declaration.Max = 5000 }, true},
		{"a higher maximum", func(p *commission.Profile) { p.Declaration.Max = 5100 }, false},
		{"a higher minimum", func(p *commission.Profile) { p.Declaration.Min = 1500 }, true},
		{"a lower minimum", func(p *commission.Profile) { p.Declaration.Min = 900 }, false},
		{"a shorter fail-safe time", func(p *commission.Profile) { p.Declaration.FailSafeTime = commission.Duration(30 * time.Second) }, true},
		{"a longer fail-safe time", func(p *commission.Profile) { p.Declaration.FailSafeTime = commission.Duration(61 * time.Second) }, false},
		{"a lower fail-safe level", func(p *commission.Profile) { p.Declaration.FailSafeMax = 500 }, true},
		{"a higher fail-safe level", func(p *commission.Profile) { p.Declaration.FailSafeMax = 1001 }, false},
		{"longer protections", func(p *commission.Profile) {
			p.Declaration.MinOn, p.Declaration.MinOff = commission.Duration(2*time.Minute), commission.Duration(2*time.Minute)
		}, true},
		{"a shorter minimum on time", func(p *commission.Profile) { p.Declaration.MinOn = commission.Duration(59 * time.Second) }, false},
		{"a limit on stops added", func(p *commission.Profile) {
			p.Declaration.MaxStops, p.Declaration.StopPeriod = 4, commission.Duration(time.Hour)
		}, true},
		{"a longer response time", func(p *commission.Profile) { p.Declaration.ResponseTime = commission.Duration(11 * time.Second) }, false},
		{"a shorter response time", func(p *commission.Profile) { p.Declaration.ResponseTime = commission.Duration(9 * time.Second) }, false},
		{"a coarser resolution", func(p *commission.Profile) { p.Declaration.Resolution = 200 }, false},
		{"a finer resolution", func(p *commission.Profile) { p.Declaration.Resolution = 50 }, false},
		{"one item tightened and another loosened", func(p *commission.Profile) {
			p.Declaration.Max, p.Declaration.FailSafeTime = 4000, commission.Duration(2*time.Minute)
		}, false},
		{"where a value is found", func(p *commission.Profile) { p.Roles[1].Topic = "dev/a/draw" }, false},
		{"the field of a value", func(p *commission.Profile) { p.Roles[1].Field = "w" }, false},
		{"a unit", func(p *commission.Profile) { p.Roles[1].Unit = "kW" }, false},
		{"a scale", func(p *commission.Profile) { p.Roles[1].Scale = 2 }, false},
		{"a state meaning", func(p *commission.Profile) { p.Roles[2].States[0].Meaning = "stopped" }, false},
		{"how a command is sent", func(p *commission.Profile) { p.Roles[0].Field = "lvl" }, false},
		{"a role added", func(p *commission.Profile) {
			p.Roles = append(p.Roles, commission.ProfileRole{Role: "voltage", Topic: "dev/a/volts"})
		}, false},
		{"the control shape", func(p *commission.Profile) { p.Shape = "discrete" }, false},
		{"a variant's voltage range", func(p *commission.Profile) { p.Variants[0].MaxV = 260 }, false},
		{"what the declaration reports", func(p *commission.Profile) { p.Reports = []string{"draw=false"} }, false},
		{"the profile selected", func(p *commission.Profile) { p.Name = "other" }, false},
		{"the base topic", func(p *commission.Profile) { p.BaseTopic = "dev/b/" }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			now := profile()
			c.edit(now)
			what := entryOf(profile()).ChangedFrom(entryOf(now))
			switch {
			case c.keep && what != "":
				t.Errorf("a pass is withdrawn by an edit that only tightens: %s", what)
			case !c.keep && !strings.HasPrefix(what, "the device profile it selects changed"):
				t.Errorf("a pass is not withdrawn, naming the profile, by %s: %q", c.name, what)
			}
		})
	}
	// a load that selected no profile and now selects one, or the reverse
	if what := entryOf(nil).ChangedFrom(entryOf(profile())); what == "" {
		t.Error("selecting a profile did not withdraw the pass")
	}
	if what := entryOf(profile()).ChangedFrom(entryOf(nil)); what == "" {
		t.Error("selecting no profile did not withdraw the pass")
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: a change to what a device type declares
// keeps the pass only where it tightens, for a load of a compiled driver too.
func TestADeclarationChangeKeepsAPassOnlyWhereItTightens(t *testing.T) {
	was := commission.Entry{Declared: commission.Declared{Min: 6, Max: 32, Resolution: 1, ResponseTime: commission.Duration(10 * time.Second),
		FailSafeTime: commission.Duration(time.Minute), FailSafeMax: 6}}
	for _, c := range []struct {
		name string
		edit func(*commission.Declared)
		keep bool
	}{
		{"a lower maximum", func(d *commission.Declared) { d.Max = 16 }, true},
		{"a higher maximum", func(d *commission.Declared) { d.Max = 33 }, false},
		{"a higher minimum", func(d *commission.Declared) { d.Min = 8 }, true},
		{"a lower minimum", func(d *commission.Declared) { d.Min = 5 }, false},
		{"a shorter fail-safe time", func(d *commission.Declared) { d.FailSafeTime = commission.Duration(30 * time.Second) }, true},
		{"a longer fail-safe time", func(d *commission.Declared) { d.FailSafeTime = commission.Duration(2 * time.Minute) }, false},
		{"a lower fail-safe level", func(d *commission.Declared) { d.FailSafeMax = 0 }, true},
		{"a higher fail-safe level", func(d *commission.Declared) { d.FailSafeMax = 7 }, false},
		{"a different resolution", func(d *commission.Declared) { d.Resolution = 2 }, false},
		{"a different response time", func(d *commission.Declared) { d.ResponseTime = commission.Duration(5 * time.Second) }, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			now := was
			c.edit(&now.Declared)
			what := was.ChangedFrom(now)
			if c.keep != (what == "") {
				t.Errorf("keep %v, got %q", c.keep, what)
			}
		})
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE: a pass kept in the state file and read back
// after a restart covers the unedited profile still, and a record written
// before profiles existed has none to differ from for a load of a compiled
// driver.
func TestAProfilePassSurvivesBeingKept(t *testing.T) {
	was := entryOf(profile())
	b, err := json.Marshal(was)
	if err != nil {
		t.Fatal(err)
	}
	var back commission.Entry
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if what := back.ChangedFrom(entryOf(profile())); what != "" {
		t.Errorf("a kept pass is withdrawn by the profile it was earned on: %s", what)
	}
	var old commission.Entry
	if err := json.Unmarshal([]byte(`{"variant":"x","declared":{"min":6}}`), &old); err != nil {
		t.Fatal(err)
	}
	if old.Profile != nil || old.ChangedFrom(commission.Entry{Variant: "x", Declared: commission.Declared{Min: 6}}) != "" {
		t.Error("a record without a profile is not the entry of a load that selects none")
	}
}
