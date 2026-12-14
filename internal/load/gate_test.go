package load_test

import (
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// The fixture: a 40 A site with a 5000 W import limit and one charger on a
// 20 A circuit. At 230 V its floor is 1380 W, its step 115 W and its most
// 4600 W.
const fixture = `broker:
  url: tcp://broker.invalid:1883
site:
  zone: Europe/London
  hard_limit_a: SITE_A
  import_limit_w: LIMIT_W
  import_limit_time: 45s
  fallback_grace: 3m
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: meter/grid
    unit: W
    freshness: 50s
    plausible: {min_w: -20000, max_w: 20000}
ocpp:
  listen: ":8887"
state_dir: /var/lib/solcharge
loads:
  - name: car
    type: TYPE
    variant: single-phase
    hard_limit_a: 20
    fail_safe_confirm_time: 90s
    charge_point_id: cp-1
    draw:
      freshness: 25s
      plausible: {min_w: -40, max_w: 9000}
`

var t0 = time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

const (
	floorW = 1380.0
	stepW  = 115.0
	maxW   = 4600.0
)

// protectedCharger is the charger with declared protections: a minimum on
// time of 10 minutes and a minimum off time of 5.
func protectedCharger() device.Declaration {
	d := device.Charger
	d.Type = "protected-charger"
	d.Protections = &protect.Declared{MinOn: 10 * time.Minute, MinOff: 5 * time.Minute}
	return d
}

// installation is the fixture as the validate command accepts it.
func installation(t *testing.T, typ, siteA, limitW string) *config.Installation {
	t.Helper()
	return installationOf(t, strings.NewReplacer("TYPE", typ, "SITE_A", siteA, "LIMIT_W", limitW).Replace(fixture))
}

// installationOf is the configuration file f as the validate command accepts
// it, with the fixture's device types.
func installationOf(t *testing.T, f string) *config.Installation {
	t.Helper()
	reg, err := device.NewRegistry(device.Charger, protectedCharger())
	if err != nil {
		t.Fatal(err)
	}
	in, rep := config.Parse([]byte(f), reg)
	if len(rep) > 0 {
		t.Fatalf("the fixture is refused:\n%s", rep.Error())
	}
	return in
}

// report is a load drawing w, measured at, at 230 V, linked with its
// fail-safe confirmed armed on that link.
func report(w float64, at time.Time) load.Report {
	run := protect.Stopped
	if w > 0 {
		run = protect.Running
	}
	link := t0.Add(-time.Hour)
	return load.Report{Draw: site.Reading{Value: w, Received: at}, Voltage: site.Reading{Value: 230, Received: at},
		Available: true, RunState: run, Link: link, FailSafeArmed: link, LastReport: at}
}

// measured is the site's measurements as a site source holds them: the latest
// grid reading, with when it arrived, and the peak-import cap, zero for none.
type measured struct {
	Grid     site.Reading
	PeakCapW float64
	// Battery is a declared site battery's power.
	Battery site.Reading
}

func grid(w float64, at time.Time) measured {
	return measured{Grid: site.Reading{Value: w, Received: at}}
}

// meter is a site source the test sets.
type meter struct {
	mu sync.Mutex
	m  measured
}

func (s *meter) Grid() site.Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m.Grid
}

func (s *meter) PV() site.Reading { return site.Reading{} }

func (s *meter) Draw(string) (site.Reading, bool) { return site.Reading{}, false }

func (s *meter) PeakCapW() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m.PeakCapW
}

func (s *meter) set(m measured) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.m = m
}

// measure sets the site's measurements the interface's site source holds,
// which the next snapshot reads.
func measure(t *testing.T, f load.Paths, m measured) {
	t.Helper()
	src, ok := load.SourceOf(f).(*meter)
	if !ok {
		t.Fatal("the interface's site source is not the test's meter")
	}
	src.set(m)
}

// gate is the load interface over in-memory loads for the installation.
func gate(t *testing.T, in *config.Installation, mems ...*loadtest.Memory) load.Paths {
	t.Helper()
	ds := map[string]load.Driver{}
	for i, l := range in.Loads() {
		ds[l.Name] = mems[i]
	}
	f, err := load.New(in, simsite.NewVirtual(t0), &meter{}, ds)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

var covered = load.Passes{"car": true, "van": true}

// clockAt sets the gate's virtual clock to now, the time the next snapshot is read
// and the next pass judged at: the gate judges by its own clock, never a time
// its caller supplies.
func clockAt(t *testing.T, f load.Paths, now time.Time) {
	t.Helper()
	v, ok := load.ClockOf(f).(*simsite.Virtual)
	if !ok {
		t.Fatal("the gate's clock is not virtual")
	}
	if now.Before(v.Now()) {
		t.Fatalf("a pass at %v is before the gate's clock, %v", now, v.Now())
	}
	v.Skip(now.Sub(v.Now()))
}

// passAt passes issued by the path on a snapshot read at now, by the gate's
// own clock set to now, with the interface's site source holding s.
func passAt(t *testing.T, f load.Paths, h *load.Path, issued []load.Issued, s measured, passes load.Passes,
	now time.Time) []load.Passed {
	t.Helper()
	clockAt(t, f, now)
	measure(t, f, s)
	return h.Pass(issued, h.Snapshot(), passes)
}

// caller picks one path's handle of the interface: the path is known by the
// handle it was given, never by what it declares.
type caller func(load.Paths) *load.Path

func control(p load.Paths) *load.Path       { return p.Control }
func commissioning(p load.Paths) *load.Path { return p.Commissioning }

// passOne passes one command to the car and returns what passed, checking
// the gate never passed more than was issued and that the load received
// exactly what is reported passed.
func passOne(t *testing.T, f load.Paths, m *loadtest.Memory, by caller, cmd load.Command, s measured, passes load.Passes,
	now time.Time) load.Passed {
	t.Helper()
	before := len(m.Sent())
	ps := passAt(t, f, by(f), []load.Issued{{Load: "car", Command: cmd}}, s, passes, now)
	if len(ps) != 1 {
		t.Fatalf("%d commands passed for one issued", len(ps))
	}
	p := ps[0]
	checkLower(t, p)
	sent := m.Sent()
	if len(sent) != before+1 || sent[len(sent)-1].Command() != p.Command() {
		t.Fatalf("the load received %v, not the command reported passed %v", sent[before:], p.Command())
	}
	return p
}

// checkLower fails a passed command above the one issued.
func checkLower(t *testing.T, p load.Passed) {
	t.Helper()
	if p.Command().W > p.Issued().W {
		t.Errorf("%s: issued %v W, passed %v W: the gate raised a command", p.Load(), p.Issued().W, p.Command().W)
	}
}

func want(t *testing.T, p load.Passed, w float64, r load.Reason) {
	t.Helper()
	if p.Command().W != w || p.Reason() != r {
		t.Errorf("issued %v W: passed %v W (%q), want %v W (%q)", p.Issued().W, p.Command().W, p.Reason(), w, r)
	}
}

func level(w float64) load.Command { return load.Command{Kind: load.Level, W: w} }

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE, REQ-RAISE-UNDER-CAP-001.C2: the
// gate refuses a raise, starting from off included, that would break a hard
// limit, start against a declared protection's bar on starts, or exceed the
// headroom the latest fresh site reading leaves under the lowest import cap,
// by passing the command in force; a raise within all of them passes as
// issued.
func TestGateRefusesEachRaise(t *testing.T) {
	for _, c := range []struct {
		name, typ string
		gridW     float64
		issued    float64
		passed    float64
		reason    load.Reason
	}{
		{"within every limit", "ocpp-charger", -3000, 2300, 2300, ""},
		{"above the load's hard limit", "ocpp-charger", -6000, maxW + stepW, 0, load.ReasonHardLimit},
		{"against the minimum off time", "protected-charger", -3000, floorW, 0, load.ReasonProtection},
		{"beyond the headroom under the import limit", "ocpp-charger", 4000, floorW, 0, load.ReasonHeadroom},
	} {
		t.Run(c.name, func(t *testing.T) {
			m := loadtest.New(report(0, t0))
			f := gate(t, installation(t, c.typ, "40", "5000"), m)
			p := passOne(t, f, m, control, level(c.issued), grid(c.gridW, t0), covered, t0)
			want(t, p, c.passed, c.reason)
		})
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: one decision's commands for
// several loads share the import headroom and the site's hard limit, each
// passed raise deducted in the order given, so two raises that each fit
// alone do not both pass together.
func TestGateSharesHeadroomAndSiteLimit(t *testing.T) {
	two := func(siteA, limitW string) *config.Installation {
		return installation(t, "ocpp-charger", siteA, limitW).WithLoadAs(0, "van")
	}
	for _, c := range []struct {
		name, siteA, limitW string
		gridW, raiseW       float64
		reason              load.Reason
	}{
		// 5000 W limit, 1000 W import: 4000 W of headroom, 2300 W each.
		{"import headroom", "40", "5000", 1000, 2300, load.ReasonHeadroom},
		// 30 A site, 20 A each.
		{"site hard limit", "30", "0", -10000, maxW, load.ReasonSiteHardLimit},
	} {
		t.Run(c.name, func(t *testing.T) {
			for _, alone := range []string{"car", "van"} {
				car, van := loadtest.New(report(0, t0)), loadtest.New(report(0, t0))
				f := gate(t, two(c.siteA, c.limitW), car, van)
				ps := passAt(t, f, f.Control, []load.Issued{{Load: alone, Command: level(c.raiseW)}}, grid(c.gridW, t0), covered, t0)
				want(t, ps[0], c.raiseW, "")
			}
			car, van := loadtest.New(report(0, t0)), loadtest.New(report(0, t0))
			f := gate(t, two(c.siteA, c.limitW), car, van)
			ps := passAt(t, f, f.Control, []load.Issued{{Load: "car", Command: level(c.raiseW)}, {Load: "van", Command: level(c.raiseW)}},
				grid(c.gridW, t0), covered, t0)
			want(t, ps[0], c.raiseW, "")
			want(t, ps[1], 0, c.reason)
			if s := van.Sent(); len(s) != 1 || s[0].Command().W != 0 {
				t.Errorf("the second load received %v, want off", s)
			}
		})
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the gate never keeps running a
// load a command cut or stopped: a cut to off for import goes through while
// the load's minimum on time is unmet. A running load's raise is measured
// from the higher of the command in force and its current floor, so lifting
// it to a floor that has risen passes with no import headroom left, and
// anything above that is refused, back to that floor.
func TestGatePassesCutsAndFloorLift(t *testing.T) {
	m := loadtest.New(report(2300, t0))
	f := gate(t, installation(t, "protected-charger", "40", "5000"), m)
	// Found running at the gate's first pass: it has just started, so its
	// minimum on time is unmet.
	p := passOne(t, f, m, control, level(0), grid(5500, t0), covered, t0)
	want(t, p, 0, "")

	m = loadtest.New(report(floorW, t0))
	f = gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
	want(t, passOne(t, f, m, control, level(floorW), grid(-2000, t0), covered, t0), floorW, "")
	// At 240 V the floor is 1440 W and the step 120 W; the site imports at
	// its import limit, so there is no headroom.
	at := t0.Add(5 * time.Second)
	r := report(floorW, at)
	r.Voltage.Value = 240
	m.Set(func(x *load.Report) { *x = r })
	want(t, passOne(t, f, m, control, level(1440), grid(5000, at), covered, at), 1440, "")
	m.Set(func(x *load.Report) { *x = r })
	want(t, passOne(t, f, m, control, level(1560), grid(5000, at), covered, at), 1440, load.ReasonHeadroom)
}

func (s *meter) Battery() site.Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.m.Battery
}

func (s *meter) SoC() site.Reading { return site.Reading{} }

func (s *meter) BatteryThreshold() site.Threshold { return site.Threshold{} }
