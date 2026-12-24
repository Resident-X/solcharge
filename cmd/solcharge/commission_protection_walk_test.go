package main

import (
	"strings"
	"testing"
	"time"
)

// JRN-CONFIGURE-SITE-001.C9, REQ-COMMISSIONING-CHECK-001.C3: through the
// running program, a check of an on/off heater with a minimum on time of ten
// minutes tells the installer why it waits and for how long, never stops the
// heater inside that time of a start, and then passes with the heater off.
func TestWalkHeaterCheckWaitsOutItsMinimumOnTime(t *testing.T) {
	const minOn = 10 * time.Minute
	r := twoLoads(t, func(e string) string { return e + "    protections:\n      min_on: 10m\n" }, nil)
	r.solar = func(time.Time) float64 { return 9000 }
	var code int
	var out string
	runCode, log, _ := r.control(func() { code, out = r.client("commission", "heater") })
	if runCode != exitOK {
		t.Fatalf("the system exited %d while it checked the heater:\n%s", runCode, log)
	}
	if code != exitOK || !strings.Contains(out, "load heater: commissioning check PASSED") {
		t.Fatalf("the check: exit %d\n%s", code, out)
	}
	for _, before := range []string{"letting its device fail-safe stop it", "switching it off"} {
		want := "for its minimum on time of 10 minutes before " + before + "; interrupting the command cancels the check and leaves the load running"
		if !strings.Contains(out, "load heater: waiting ") || !strings.Contains(out, want) {
			t.Errorf("no line says it waits %q:\n%s", before, out)
		}
	}
	var since, last time.Time
	runs := 0
	for _, s := range r.sample {
		on := s.heaterW > 0
		switch {
		case on && since.IsZero():
			since = s.at
		case !on && !since.IsZero():
			runs++
			// The draw begins after the command to start by the heater's
			// response, and is read once a second.
			if ran := last.Sub(since); ran < minOn-30*time.Second {
				t.Errorf("the heater was stopped after running %s, inside its minimum on time of %s", ran, minOn)
			}
			since = time.Time{}
		}
		last = s.at
	}
	if runs != 2 {
		t.Errorf("%d runs of the heater ended during the check, want the one its fail-safe stopped and the one the check switched off", runs)
	}
}
