package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// stallBound is the non-default decision bound the runs are configured with
// (the default is 5s).
const stallBound = 7 * time.Second

// stallRun runs the program in its simulation mode on a virtual clock, once
// deciding is under way skips a gap in which the host ran nothing, lets the
// clock go on, and returns what the program wrote to its error stream, with
// the instant of the last decision before the gap and the instant the clock
// reached after it.
func stallRun(t *testing.T, gap time.Duration) (log string, began, after time.Time) {
	t.Helper()
	passwordSet(t)
	dir := t.TempDir()
	b, err := os.ReadFile(example)
	if err != nil {
		t.Fatal(err)
	}
	text := strings.Replace(string(b), `  listen: ":8887"`, `  listen: ":`+freePort(t)+`"`, 1)
	text = strings.Replace(text, "state_dir: /var/lib/solcharge", "state_dir: "+dir, 1)
	text += "\ntuning:\n  decision_bound: " + stallBound.String() + "\n\nsimulation:\n  meter_interval: 1s\n"
	path := filepath.Join(dir, "site.yaml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	vclk := simsite.NewVirtual(time.Date(2027, 6, 1, 12, 0, 0, 0, time.UTC))
	wasCheck, wasClock, wasStop, wasSim := checkLoad, runClock, stopped, startSimulators
	t.Cleanup(func() { checkLoad, runClock, stopped, startSimulators = wasCheck, wasClock, wasStop, wasSim })
	checkLoad = func(context.Context, commission.Env) commission.Record { return commission.Record{} }
	startSimulators = func(*config.Installation, clock.Clock, *simsite.Site, string, *fleet) (func(), error) {
		return func() {}, nil
	}
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, vclk.Advance }
	stopped = func() {
		// The site meter reads each second and each reading is decided on, so
		// the clock is at the last decision's instant after a whole second.
		vclk.Advance(30 * time.Second)
		began = vclk.Now()
		vclk.Skip(gap)
		after = vclk.Now()
		// Timers that fell due in the gap run late, now; then deciding goes on.
		vclk.Advance(0)
		vclk.Advance(30 * time.Second)
	}
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	return errOut.String(), began, after
}

func stallLines(log string) (stalled, resumed []string) {
	for _, l := range strings.Split(log, "\n") {
		switch {
		case strings.Contains(l, "deciding has stalled"):
			stalled = append(stalled, l)
		case strings.Contains(l, "deciding has resumed"):
			resumed = append(resumed, l)
		}
	}
	return
}

// REQ-DECISION-TIMING-001.C3: a run of the program in virtual time, on a clock
// that skips a gap in which the host ran nothing, reports the stall with when
// it began and how long it lasted, read from what the program writes. The
// bound is a non-default configured value. Positive: a gap of twice the bound
// reports a stall. Near-miss: a gap equal to the bound reports none. Boundary:
// a gap of the bound plus one nanosecond reports exactly one.
func TestARunOfTheProgramReportsAStallOfMoreThanTheConfiguredBound(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	for _, c := range []struct {
		name  string
		gap   time.Duration
		stall bool
	}{
		{"positive: twice the bound", 2 * stallBound, true},
		{"near-miss: exactly the bound", stallBound, false},
		{"boundary: the bound and one nanosecond", stallBound + time.Nanosecond, true},
		{"near-miss: a nanosecond under the bound", stallBound - time.Nanosecond, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			log, began, _ := stallRun(t, c.gap)
			stalled, resumed := stallLines(log)
			if !c.stall {
				if len(stalled)+len(resumed) != 0 {
					t.Fatalf("a gap of %v, within the bound of %v, was reported as a stall:\n%s", c.gap, stallBound, log)
				}
				return
			}
			if len(stalled) != 1 || len(resumed) != 1 {
				t.Fatalf("a gap of %v: %d stall reports and %d resumed, want exactly one of each:\n%s", c.gap, len(stalled), len(resumed), log)
			}
			zone, err := time.LoadLocation("Europe/London")
			if err != nil {
				t.Fatal(err)
			}
			when := began.In(zone).Format("2006-01-02 15:04:05 MST")
			for _, l := range []string{stalled[0], resumed[0]} {
				if !strings.Contains(l, when) {
					t.Errorf("the report does not say when the stall began (%s): %q", when, l)
				}
			}
			if !strings.Contains(stalled[0], "longer than the "+stallBound.String()+" allowed") {
				t.Errorf("the report does not name the configured bound %v: %q", stallBound, stalled[0])
			}
			if want := "lasted " + c.gap.String(); !strings.Contains(resumed[0], want) {
				t.Errorf("the report does not say how long it lasted (%s): %q", want, resumed[0])
			}
		})
	}
}
