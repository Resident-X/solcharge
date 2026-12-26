package main

import (
	"context"
	"io"
	"slices"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/device"
)

// trialChecks are the commissioning checks a simulation run makes of its own
// accord: the real check on each simulated device before the loop controls
// them, then again on each that has not passed, until it does
// (DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE,
// REQ-LIVE-SIMULATION-001.C10). The control mode has none.
type trialChecks struct {
	commissioner
	clk    clock.Clock
	stderr io.Writer
	// waiting are the loads that have not passed, in the installation's order.
	waiting []*waitingCheck
}

// waitingCheck is a load whose latest check did not pass.
type waitingCheck struct {
	name string
	// due is when it is checked again, and kinds the kinds of finding of its
	// latest check, in order.
	due   time.Time
	kinds []string
}

// first checks each simulated device before the loop decides, and reports
// whether all passed.
func (t *trialChecks) first(ctx context.Context) bool {
	for _, ld := range t.inst.Loads() {
		if ld.Declaration.Protocol != device.OCPP16 && ld.Profile == "" {
			continue
		}
		say(t.stderr, "commissioning the simulated device of load %s before controlling it\n", ld.Name)
		rec, _ := t.check(ctx, ld.Name, t.progress)
		t.loop.CheckEnded(ld.Name, rec.Failure())
		say(t.stderr, "%s", commission.Report(ld.Name, rec, t.path))
		if rec.Passed {
			continue
		}
		w := &waitingCheck{name: ld.Name, kinds: findingKinds(rec)}
		w.due = t.clk.Now().Add(t.inst.Tuning().RetryInterval)
		t.waiting = append(t.waiting, w)
		if ctx.Err() == nil {
			say(t.stderr, "load %s has not passed its commissioning check; it will be tried again\n", ld.Name)
		}
	}
	return len(t.waiting) == 0
}

// retryWhile retries the waiting loads while run blocks, then cancels and
// returns once a check in flight has ended, its load returned to its floor, so
// none is left running when the loop stops.
func (t *trialChecks) retryWhile(ctx context.Context, cancel context.CancelFunc, run func()) {
	var retries sync.WaitGroup
	retries.Go(func() { t.retry(ctx) })
	run()
	cancel()
	retries.Wait()
}

// retry checks the waiting loads again, one at a time, the earliest due first,
// each once the configured retry interval has passed since its last check
// ended, until all have passed or ctx ends. It waits on the clock alone, so it
// moves no time on itself.
func (t *trialChecks) retry(ctx context.Context) {
	for len(t.waiting) > 0 {
		w := slices.MinFunc(t.waiting, func(a, b *waitingCheck) int { return a.due.Compare(b.due) })
		due := make(chan struct{})
		timer := t.clk.AfterFunc(w.due.Sub(t.clk.Now()), func() { close(due) })
		select {
		case <-ctx.Done():
		case <-due:
		}
		timer.Stop()
		if ctx.Err() != nil {
			return
		}
		t.again(ctx, w)
	}
}

// again is one further check of a waiting load, held from the loop as a check
// started inside the running system holds it
// (DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM).
func (t *trialChecks) again(ctx context.Context, w *waitingCheck) {
	release, err := t.loads.Commissioning.Claim(w.name)
	if err != nil {
		say(t.stderr, "load %s: not checked: %v\n", w.name, err)
		w.due = t.clk.Now().Add(t.inst.Tuning().RetryInterval)
		return
	}
	say(t.stderr, "commissioning the simulated device of load %s again\n", w.name)
	rec := t.checkClaimed(ctx, w.name, release, t.progress, nil)
	w.due = t.clk.Now().Add(t.inst.Tuning().RetryInterval)
	next := ""
	if !rec.Passed && ctx.Err() == nil {
		next = "; it will be tried again"
	}
	switch kinds := findingKinds(rec); {
	case rec.Passed:
		say(t.stderr, "%s", commission.Report(w.name, rec, t.path))
		t.waiting = slices.DeleteFunc(t.waiting, func(o *waitingCheck) bool { return o == w })
	case slices.Equal(kinds, w.kinds):
		say(t.stderr, "load %s: commissioning check FAILED again with the same finding: %s%s\n", w.name, rec.Failure(), next)
	default:
		w.kinds = kinds
		say(t.stderr, "%s", commission.Report(w.name, rec, t.path))
		if next != "" {
			say(t.stderr, "load %s has not passed its commissioning check%s\n", w.name, next)
		}
	}
}

func (t *trialChecks) progress(line string) { say(t.stderr, "%s\n", line) }

func findingKinds(r commission.Record) []string {
	var out []string
	for _, f := range r.Findings {
		out = append(out, f.Kind)
	}
	return out
}
