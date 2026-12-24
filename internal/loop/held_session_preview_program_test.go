package loop_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// sessionAbsence is the configured absence the fixture leaves at its default.
const sessionAbsence = 30 * time.Second

const unavailableWords = "Does not run now. The load is not available, so it stays off. It starts once the load is available, if that is before "

// OBL-USABILITY-001.C3, REQ-ONE-OFF-LIFETIME-001.C1, DEF-SESSION: a run
// previewed on a car gone for just less than the session absence (near-miss) is
// held, and is said to start only if the car is available before the run's end
// and before its session ends, as is a withdrawal that leaves it in place. With
// the car gone for exactly the absence (boundary) the request is refused.
func TestAPreviewOfAnAbsentCarSaysTheRunLapsesWithItsSession(t *testing.T) {
	p := openProgram(t, "")
	since := p.r.unplug(t)
	p.r.clock.Advance(since.Add(sessionAbsence - time.Nanosecond).Sub(p.r.clock.Now()))
	p.view()
	preview := func(id, body string) (string, map[string]any) {
		t.Helper()
		a := p.send(carTopic+"command", id, body)
		if a["accepted"] != true {
			t.Fatalf("%s was answered %v", body, a)
		}
		words, _ := a["words"].(string)
		exp, _ := a["expected"].(map[string]any)
		return words, exp
	}
	clock := func(exp map[string]any) string {
		t.Helper()
		stated, _ := exp["until"].(string)
		until, err := time.Parse(time.RFC3339, stated)
		if err != nil {
			t.Fatalf("no end is stated: %v", exp)
		}
		return until.Format("15:04")
	}
	words, exp := preview("timed", `{"command":"forced_run","power_w":3000,"minutes":600,"preview":true}`)
	if want := unavailableWords + clock(exp) + " and before its session ends."; words != want {
		t.Errorf("the preview says %q, want %q", words, want)
	}
	words, _ = preview("energy", `{"command":"forced_run","power_w":3000,"energy_kwh":2,"preview":true}`)
	if want := unavailableWords + "its session ends."; words != want {
		t.Errorf("the energy-bounded preview says %q, want %q", words, want)
	}
	preview("run", run30)
	preview("target", `{"command":"target","kwh":2}`)
	words, _ = preview("left", `{"command":"withdraw","request":"target","preview":true}`)
	if tail := " and before its session ends."; !strings.HasSuffix(words, tail) {
		t.Errorf("the withdrawal previews %q, want it to end %q", words, tail)
	}

	p.r.clock.Advance(time.Nanosecond)
	p.view()
	a := p.send(carTopic+"command", "gone", `{"command":"forced_run","power_w":3000,"minutes":600,"preview":true}`)
	if words := fmt.Sprint(a["words"], a["reasons"]); a["accepted"] != false || !strings.Contains(words, "No session is open") {
		t.Errorf("at the session absence the preview was answered %v, want a refusal that says no session is open", a)
	}
}

// OBL-USABILITY-001.C3, DEF-FORCED-RUN: the standing policy's scheduled run is
// no request, so it does not lapse with the session and is not said to.
func TestAHeldScheduledRunIsNotSaidToLapseWithTheSession(t *testing.T) {
	p := openProgram(t, freePower)
	p.r.clock.Advance(31 * time.Minute) // 11:31, inside the scheduled run
	p.hold(`{"command":"target","kwh":2}`)
	since := p.r.unplug(t)
	p.r.clock.Advance(since.Add(sessionAbsence - time.Nanosecond).Sub(p.r.clock.Now()))
	p.view()
	a := p.send(carTopic+"command", "left", `{"command":"withdraw","request":"target","preview":true}`)
	words, _ := a["words"].(string)
	if want := "It starts once the load is available, if that is before 12:30."; !strings.HasSuffix(words, want) {
		t.Errorf("the withdrawal previews %q, want it to end %q", words, want)
	}
}

// OBL-USABILITY-001.C3, DEF-SESSION: a load with no sessions keeps its
// requests however long it is gone, so its held run names no session.
func TestAHeldRunOfALoadWithNoSessionsNamesNoSession(t *testing.T) {
	d := newDuoWith(t, t0, daytime("water", "heater")+daytime("sun", "car"), heaterFirst, protect.Declared{}, t.TempDir(),
		func(hd *device.Declaration) { hd.AlwaysAvailable = true })
	d.site.SetHouse(simsite.Constant(300))
	d.site.SetSolar(simsite.Constant(5000))
	d.loop.Start()
	t.Cleanup(d.loop.Stop)
	d.heater.Plug(false)
	stop := d.site.Meter(time.Second, func(site.Reading) { d.loop.Measured() })
	d.clock.Advance(time.Minute)
	stop()
	pv, err := d.loop.PreviewRequest("heater", request.Request{Kind: request.Forced, W: 3000, For: time.Hour})
	if err != nil {
		t.Fatal(err)
	}
	if !pv.Hold.Unavailable || pv.EndsWithSession {
		t.Errorf("the preview is held %+v, lapsing with a session %v", pv.Hold, pv.EndsWithSession)
	}
}
