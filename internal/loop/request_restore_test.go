package loop_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/state"
)

// putSection rewrites one section of the state directory's file as given.
func putSection(t *testing.T, dir, section string, v any) {
	t.Helper()
	f, err := state.Read(dir)
	if err != nil {
		f = state.Empty()
	}
	f, err = f.With(section, v)
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
}

// rebound rewrites the car's saved energy-bounded forced run so that its
// amount is the energy the ledger holds beyond its base plus remaining Wh.
func rebound(t *testing.T, dir string, remaining float64) {
	t.Helper()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var led core.Ledger
	if ok, err := f.Get(loop.EnergySection, &led); !ok || err != nil {
		t.Fatalf("no energy record: %v", err)
	}
	var books map[string][]map[string]any
	if _, err := f.Get(loop.RequestsSection, &books); err != nil {
		t.Fatal(err)
	}
	base, _ := books["car"][0]["BaseWh"].(float64)
	books["car"][0]["EnergyWh"] = led.Loads["car"].Total.Sum() - base + remaining
	putSection(t, dir, loop.RequestsSection, books)
}

// JRN-OVERRIDE-001.C2, REQ-ONE-OFF-LIFETIME-001.C2 (near-miss and boundary):
// an energy-bounded run that has one Wh left to deliver at
// the restart is in force; one whose amount is exactly delivered lapses at the first
// decision. The amount is read through the ledger the run is measured on.
func TestAnEnergyBoundedRunAtItsAmountLapsesAfterARestart(t *testing.T) {
	for _, c := range []struct {
		name      string
		remaining float64
		inForce   bool
	}{
		{"near-miss: one Wh short", 1, true},
		{"boundary: exactly the amount", 0, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			r := bookRig(t, t0, dir, 0)
			r.loop.Start()
			r.advance(time.Minute)
			mustRequest(t, r, energyForced(120))
			r.advance(30 * time.Second)
			r.loop.Stop()
			rebound(t, dir, c.remaining)
			r2 := bookRig(t, t0.Add(time.Minute+31*time.Second), dir, 0)
			r2.loop.Start()
			if got := r2.last().in.Request.Kind == core.RequestForced; got != c.inForce {
				t.Errorf("with %v Wh still to deliver the run is in force: %v, want %v", c.remaining, got, c.inForce)
			}
			r2.loop.Stop()
		})
	}
}

// OBL-SAFETY-001.C1, REQ-ONE-OFF-LIFETIME-001.C2: a requests section that
// holds a request no request could be made with (a forced run with no end and
// no energy, a negative power, an amount of energy on a stop, two forced runs,
// a duration, a base that is not a total) starts that load with no requests,
// said once, and the load goes on from its demands, never run unbounded.
func TestARestoredBookThatNoRequestCouldMakeStartsTheLoadWithNone(t *testing.T) {
	cases := map[string]string{
		"a forced run with no end and no energy": `[{"Kind":2,"W":3000,"Session":"2026-06-01T10:00:00Z"}]`,
		"a negative power":                       `[{"Kind":2,"W":-5,"Until":"2026-06-01T12:00:00Z","Session":"2026-06-01T10:00:00Z"}]`,
		"energy on a stop":                       `[{"Kind":1,"EnergyWh":5,"Session":"2026-06-01T10:00:00Z"}]`,
		"a duration held":                        `[{"Kind":2,"W":3000,"For":60000000000,"Session":"2026-06-01T10:00:00Z"}]`,
		"a negative base":                        `[{"Kind":2,"W":3000,"EnergyWh":10,"BaseWh":-1,"Session":"2026-06-01T10:00:00Z"}]`,
		"two forced runs":                        `[{"Kind":2,"W":3000,"EnergyWh":10,"Session":"2026-06-01T10:00:00Z"},{"Kind":2,"W":1000,"EnergyWh":10,"Session":"2026-06-01T10:00:00Z"}]`,
		"a stop beside a forced run":             `[{"Kind":1,"Session":"2026-06-01T10:00:00Z"},{"Kind":2,"W":1000,"EnergyWh":10,"Session":"2026-06-01T10:00:00Z"}]`,
		"a request with no session":              `[{"Kind":2,"W":3000,"EnergyWh":10}]`,
	}
	for name, book := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			putSection(t, dir, loop.RequestsSection, map[string]json.RawMessage{"car": json.RawMessage(book)})
			r := bookRig(t, t0, dir, 0)
			r.loop.Start()
			r.advance(time.Minute)
			if d := r.last(); d.in.Request.Kind != core.RequestNone || d.cmd.W() != 0 {
				t.Errorf("an unfit book left %+v, command %v W", d.in.Request, d.cmd.W())
			}
			said := 0
			for _, l := range r.lines() {
				if strings.Contains(l, "could not be read back") && strings.Contains(l, "car") {
					said++
				}
			}
			if said != 1 {
				t.Errorf("%d lines report the unreadable requests, want one", said)
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C2: a load whose book is unfit starts with none and
// is named once, while another load's book is restored as it was.
func TestOneLoadsUnfitBookDoesNotLoseAnotherLoadsRequests(t *testing.T) {
	dir := t.TempDir()
	putSection(t, dir, loop.RequestsSection, map[string]json.RawMessage{
		"car":    json.RawMessage(`[{"Kind":2,"W":3000}]`),
		"heater": json.RawMessage(`[{"Kind":1,"Session":"2026-06-01T09:00:00Z"}]`),
	})
	d := newDuoIn(t, t0, daytime("water", "heater")+daytime("sun", "car"), heaterFirst, protect.Declared{}, dir)
	d.loop.Start()
	d.to(2 * time.Minute)
	d.loop.Stop()
	said := strings.Count(d.log.String(), "could not be read back")
	if said != 1 || !strings.Contains(d.log.String(), "requests of car could not") || strings.Contains(d.log.String(), "car, heater") {
		t.Errorf("the report names the unfit book %d times:\n%s", said, d.log.String())
	}
	// The heater's request was restored: it then ended with its session at the
	// first decision and said so, which a dropped book could not.
	if !strings.Contains(d.log.String(), "load heater: the one-off stop ended: its session ended") {
		t.Errorf("the heater's request was not restored:\n%s", d.log.String())
	}
}

// OBL-SAFETY-001.C1: a forced run measured on energy whose energy record was
// lost (the requests section intact, the energy section missing) lapses with
// the reason, and never runs unbounded.
func TestAnEnergyOnlyRunWhoseEnergyRecordWasLostLapses(t *testing.T) {
	dir := t.TempDir()
	r := bookRig(t, t0, dir, 0)
	r.loop.Start()
	r.advance(time.Minute)
	mustRequest(t, r, energyForced(120))
	r.advance(30 * time.Second)
	r.loop.Stop()
	f, err := state.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	delete(f.Sections, loop.EnergySection)
	if err := state.Write(dir, f); err != nil {
		t.Fatal(err)
	}
	r2 := bookRig(t, t0.Add(time.Minute+31*time.Second), dir, 0)
	r2.loop.Start()
	r2.advance(time.Minute)
	if d := r2.last(); d.in.Request.Kind != core.RequestNone || d.cmd.W() != 0 {
		t.Errorf("after the energy record was lost the run is %+v, command %v W", d.in.Request, d.cmd.W())
	}
	r2.loop.Stop()
}

func energyForced(wh float64) request.Request {
	return request.Request{Kind: request.Forced, W: 3000, EnergyWh: wh}
}
