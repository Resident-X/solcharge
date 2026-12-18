package loop_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// REQ-HA-REQUEST-ANSWER-001.C2: a request to a load a commissioning check holds
// is refused with a plain reason and changes nothing, a withdrawal is still
// accepted, and the check-only variant names what Request would, changing
// nothing. Near-miss: the same request the instant the check has ended is
// taken.
func TestARequestToACheckedLoadIsRefusedAndCheckingChangesNothing(t *testing.T) {
	both := daytime("car solar", "car") + daytime("van solar", "van")
	prio := "    - {load: car, demand: car solar}\n    - {load: van, demand: van solar}\n"
	p := newPair(t, both, "", prio)
	p.site.SetHouse(simsite.Constant(500))
	p.site.SetSolar(simsite.Constant(500))
	release, err := p.paths.Commissioning.Claim("van")
	if err != nil {
		t.Fatal(err)
	}
	p.loop.Start()
	stop := p.site.Meter(5*time.Second, func(_ site.Reading) { p.loop.Measured() })
	p.clock.Advance(time.Minute)
	stopReq := request.Request{Kind: request.Stop}
	for name, ask := range map[string]func() error{
		"Request":      func() error { return p.loop.Request("van", stopReq) },
		"CheckRequest": func() error { return p.loop.CheckRequest("van", stopReq) },
	} {
		err := ask()
		if err == nil || !strings.Contains(err.Error(), "checked for commissioning") {
			t.Errorf("%s: a stop for a load under a check gave %v, want a plain refusal naming the check", name, err)
		}
	}
	if err := p.loop.Withdraw("van", request.Stop); err != nil {
		t.Errorf("withdrawing from a load under a check gave %v, want it accepted", err)
	}
	// The check-only variant changes nothing for an admissible request on a
	// free load: no request is in force afterwards.
	if err := p.loop.CheckRequest("car", stopReq); err != nil {
		t.Fatalf("checking an allowed stop gave %v", err)
	}
	p.clock.Advance(10 * time.Second)
	last := p.obs[len(p.obs)-1]
	for _, l := range last.Loads {
		if l.StopHeld || l.ForcedHeld {
			t.Errorf("load %s shows a request held after only checks were made", l.Name)
		}
	}
	release()
	if err := p.loop.Request("van", stopReq); err != nil {
		t.Errorf("after the check ended the stop was refused: %v", err)
	}
	p.clock.Advance(10 * time.Second)
	held := map[string]bool{}
	for _, l := range p.obs[len(p.obs)-1].Loads {
		held[l.Name] = l.StopHeld
	}
	if !held["van"] || held["car"] {
		t.Errorf("held stops after the van's stop: %v, want only the van's", held)
	}
	stop()
	p.loop.Stop()
}
