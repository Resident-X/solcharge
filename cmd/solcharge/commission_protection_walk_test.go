package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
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

// onLine is an output that calls then once what has been written holds want.
type onLine struct {
	safeBuf
	want string
	then func()
}

func (o *onLine) Write(p []byte) (int, error) {
	n, err := o.safeBuf.Write(p)
	if strings.Contains(o.String(), o.want) {
		o.then()
	}
	return n, err
}

// JRN-CONFIGURE-SITE-001.C9, REQ-COMMISSIONING-CHECK-001.C3: through the
// running program, interrupting the command while the check waits to stop a
// running heater leaves the heater running and keeps the check as stopped.
func TestWalkHeaterCheckInterruptedInAWaitLeavesItRunning(t *testing.T) {
	r := twoLoads(t, func(e string) string { return e + "    protections:\n      min_on: 10m\n" }, nil)
	r.solar = func(time.Time) float64 { return 9000 }
	was := interrupted
	t.Cleanup(func() { interrupted = was })
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	interrupted = func() (context.Context, context.CancelFunc) { return ctx, cancel }
	var code int
	var after []float64
	out := &onLine{want: "before letting its device fail-safe stop it", then: cancel}
	runCode, log, _ := r.control(func() {
		code = run([]string{"commission", r.path, "heater"}, out, out)
		for range 12 {
			r.advance(10 * time.Second)
			after = append(after, r.heaterDrawW(r.vclk.Now()))
		}
	})
	if runCode != exitOK {
		t.Fatalf("the system exited %d:\n%s", runCode, log)
	}
	if code != exitRefused || !strings.Contains(out.String(), out.want) {
		t.Fatalf("the interrupted check: exit %d\n%s", code, out.String())
	}
	for _, w := range after {
		if w < 1900 {
			t.Fatalf("the heater was not left running: it drew %v W after the interrupt", after)
		}
	}
	rec := recordOf(t, r.dir, "heater")
	found, _ := rec["findings"].([]any)
	if rec["passed"] != false || len(found) != 1 {
		t.Fatalf("want the check kept as failed with the one finding, got %v", rec)
	}
	if f, _ := found[0].(map[string]any); f["kind"] != commission.KindInterrupted {
		t.Errorf("the finding is %v, want the check kept as stopped", f)
	}
}
