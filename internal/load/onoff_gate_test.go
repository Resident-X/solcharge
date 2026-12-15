package load_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// onOffHeater is a discrete device type with a 2000 W on draw and no declared
// protections, read through the real configuration parse.
func onOffHeater() device.Declaration {
	return device.Declaration{
		Type: "onoff-heater", Source: device.CompiledDriver, Shape: device.Discrete, Unit: device.Watts,
		Min: 2000, Max: 2000, Resolution: 1, ResponseTime: 10 * time.Second, Protections: &protect.Declared{},
		FailSafe: &device.FailSafe{After: 5 * time.Minute},
		States: []device.Report{{Name: "run state", Reported: true}, {Name: "availability", Reported: true},
			{Name: "fault", Reported: true}, {Name: "fail-safe armed", Reported: true}},
		Measurements: []device.Report{{Name: device.MeasureDraw, Reported: true}, {Name: device.MeasureVoltage, Reported: true},
			{Name: device.MeasureEnergy, Reported: true}},
		Variants: []device.Variant{{Name: "mains", NominalV: 230, MinV: 200, MaxV: 260}},
	}
}

// onOffInstallation is the fixture with its load an on/off load of the
// heater type, with the given extra lines in its entry.
func onOffInstallation(t *testing.T, extra string) *config.Installation {
	t.Helper()
	text := strings.NewReplacer("TYPE", "onoff-heater", "SITE_A", "40", "LIMIT_W", "5000").Replace(fixture)
	text = strings.Replace(text, "    variant: single-phase\n", "    variant: mains\n", 1)
	text = strings.Replace(text, "    hard_limit_a: 20\n", "    hard_limit_a: 10\n"+extra, 1)
	text = strings.Replace(text, "    charge_point_id: cp-1\n", "", 1)
	reg, err := device.NewRegistry(device.Charger, onOffHeater())
	if err != nil {
		t.Fatal(err)
	}
	in, rep := config.Parse([]byte(text), reg)
	if len(rep) > 0 {
		t.Fatalf("the on/off fixture is refused:\n%s", rep.Error())
	}
	return in
}

// OBL-SAFETY-001.C6, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: every path
// that can issue a command to an on/off load, the control path and the
// commissioning check's alike, hands it to the one gate, and the load receives
// exactly what the gate passed: a command at a level between off and the on
// draw, or above the load's limit, is lowered to off or the on draw, and a hold
// stays a hold, never turned into a stop.
func TestEveryPathHandsAnOnOffCommandToTheSameGate(t *testing.T) {
	const onW = 1500.0
	for _, path := range []struct {
		name string
		by   caller
	}{{"control", control}, {"commissioning", commissioning}} {
		for _, c := range []struct {
			name    string
			issued  load.Command
			wantW   float64
			wantNot load.Kind
		}{
			{"a level between off and the on draw", level(900), 0, load.Level},
			{"a level above the load's limit", level(3000), 0, load.Level},
			{"the on draw as an on/off command", load.Command{Kind: load.OnOff, W: onW}, onW, load.Level},
			{"a hold at the on draw", load.Command{Kind: load.Keep, W: onW}, onW, load.OnOff},
			{"a hold between off and the on draw", load.Command{Kind: load.Keep, W: 900}, 0, load.Level},
		} {
			t.Run(path.name+": "+c.name, func(t *testing.T) {
				m := loadtest.New(report(0, t0))
				f := gate(t, onOffInstallation(t, "    on_draw_w: 1500\n"), m)
				p := passOne(t, f, m, path.by, c.issued, grid(-6000, t0), covered, t0)
				got := p.Command()
				if got.W != c.wantW {
					t.Errorf("issued %+v: passed %v W, want %v W", c.issued, got.W, c.wantW)
				}
				if got.Kind == c.wantNot || got.Kind == load.None && c.issued.Kind != load.None {
					t.Errorf("issued %+v: passed %+v, an instruction its kind cannot give or a hold turned into a stop", c.issued, got)
				}
				if c.issued.Kind == load.Keep && got.Kind != load.Keep {
					t.Errorf("a hold was passed as %+v", got)
				}
			})
		}
	}
}

// REQ-DISCRETE-ON-DRAW-001.C2, DEC-LEARNED-ON-DRAW-JUDGES-START-BOTH-WAYS: with
// a learned on draw that has diverged from the declared one, the gate and the
// decision judge one set of levels: a learned draw above the declared one
// raises both, a learned draw below it changes neither, and the command the
// gate passes is the command the decision takes as in force.
func TestGateAndDecisionJudgeOneSetOfLevelsWithALearnedDraw(t *testing.T) {
	for _, c := range []struct {
		name    string
		learned float64
		wantW   float64
	}{{"above the declared draw", 1800, 1800}, {"below the declared draw", 1200, 1500}, {"none", 0, 1500}} {
		t.Run(c.name, func(t *testing.T) {
			m := loadtest.New(report(0, t0))
			f := gate(t, onOffInstallation(t, "    on_draw_w: 1500\n"), m)
			f.Control.SetLearned("car", c.learned)
			snap := f.Control.Snapshot()
			cfg := snap.Config("car")
			if got := cfg.Levels().OnW; got != c.wantW {
				t.Fatalf("the decision's on draw is %v W, want %v W", got, c.wantW)
			}
			p := passOne(t, f, m, control, load.Command{Kind: load.OnOff, W: c.wantW}, grid(-6000, t0), covered, t0)
			if p.Command().W != c.wantW {
				t.Errorf("the gate passed %v W, want the on draw the decision judges, %v W", p.Command().W, c.wantW)
			}
			lv := cfg.Levels()
			passed := p.Command().Core(lv)
			st := core.Received(cfg, snap.Inputs("car"), core.State{}, t0, passed)
			if st.Command != passed || lv.Settle(st.Command, 1e9) != st.Command {
				t.Errorf("the decision holds %+v in force for the %+v the gate passed", st.Command, passed)
			}
		})
	}
}

// DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES: the installation states
// the on draw of the device it has, either way round the declared one, and it
// does not move with the voltage: the levels at the lowest and highest voltage
// the variant allows are the same.
func TestOnOffLevelsDoNotMoveWithVoltage(t *testing.T) {
	for _, extra := range []string{"", "    on_draw_w: 1800\n", "    on_draw_w: 1200\n"} {
		in := onOffInstallation(t, extra)
		low := in.CoreConfig(0, site.Reading{Value: 200, Received: t0}, t0).Levels()
		high := in.CoreConfig(0, site.Reading{Value: 260, Received: t0}, t0).Levels()
		if low != high || low.Kind != core.KindOnOff || low.OnW == 0 {
			t.Errorf("%q: levels at 200 V %+v and at 260 V %+v differ, or are not an on/off load's", extra, low, high)
		}
		want := 2000.0
		if extra != "" {
			want = map[string]float64{"    on_draw_w: 1800\n": 1800, "    on_draw_w: 1200\n": 1200}[extra]
		}
		if low.OnW != want {
			t.Errorf("%q: on draw %v W, want %v W", extra, low.OnW, want)
		}
	}
}
