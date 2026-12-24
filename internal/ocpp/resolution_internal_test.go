package ocpp

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
)

// offeredRig is a driver of a charger on a link with a limit in force, so each
// offered reading is judged at an exact instant.
type offeredRig struct {
	d   *Driver
	l   *link
	log *strings.Builder
	t0  time.Time
	n   int
}

const respond = 10 * time.Second

func newOfferedRig(stepA, sentA float64) *offeredRig {
	log := &strings.Builder{}
	d := &Driver{c: &Central{log: log}, cfg: config.Load{StepA: stepA, ResponseTime: respond}}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := &link{d: d, status: "Charging", sent: true, sentA: sentA, changedAt: t0}
	d.cur = l
	return &offeredRig{d: d, l: l, log: log, t0: t0}
}

// read is a reading of a amps offered, after the response time.
func (r *offeredRig) read(a float64) {
	r.n++
	r.l.offered(a, r.t0.Add(respond+time.Duration(r.n)*time.Second))
}

// send puts a new limit in force.
func (r *offeredRig) send(a float64) { r.l.sentA, r.l.pairA, r.l.changedAt = a, 0, r.t0 }

func (r *offeredRig) step(t *testing.T, what string, want float64) {
	t.Helper()
	if kept, _ := r.d.ObservedStepA(); kept != want {
		t.Errorf("%s: observed step %g A, want %g A", what, kept, want)
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: the boundaries of what a charger's offered
// current shows. Two readings in a row, later than the response time, each in
// one pair, under 2 A from the limit, give the smallest whole multiple of the
// configured step that divides the current offered and is coarser than both the
// gap and any step already observed.
func TestTheOfferedCurrentShowsAStepAtItsBoundaries(t *testing.T) {
	r := newOfferedRig(0.5, 13.5)
	r.read(13)
	r.step(t, "a single disagreeing reading", 0)
	r.read(12)
	r.step(t, "two readings that do not agree", 0)
	r.read(13.5)
	r.read(12)
	r.step(t, "an agreeing reading between", 0)

	r = newOfferedRig(0.5, 13.5)
	r.l.offered(13, r.t0.Add(respond))
	r.read(13)
	r.step(t, "one of the two exactly at the response time", 0)
	r.read(13)
	r.step(t, "the next after it", 1)

	// A gap of one configured step is observed.
	r = newOfferedRig(0.5, 13.5)
	r.read(13)
	r.read(13)
	r.step(t, "a gap of one configured step", 1)
	// Each reading counts in one pair only.
	r.send(14.5)
	r.read(13)
	r.step(t, "one reading of a new pair", 1)

	// A charger of 2 A steps first read as 1.5 A.
	r = newOfferedRig(0.5, 7)
	r.read(6)
	r.read(6)
	r.step(t, "first read", 1.5)
	r.send(7.5)
	r.read(6)
	r.read(6)
	r.step(t, "the next disagreement", 2)

	r = newOfferedRig(0.5, 13.5)
	r.read(13)
	r.send(13.5)
	r.read(13)
	r.step(t, "a new limit starts the pair again", 0)

	// The gap just under 2 A, and at it.
	r = newOfferedRig(0.1, 13.5)
	r.read(11.6)
	r.read(11.6)
	r.step(t, "a gap of 1.9 A", 2.9)
	r = newOfferedRig(0.1, 13.6)
	r.read(11.6)
	r.read(11.6)
	r.step(t, "a gap of 2 A", 0)
	// Offered above the limit by rounding to nearest counts by its size.
	r = newOfferedRig(0.5, 13.5)
	r.read(14)
	r.read(14)
	r.step(t, "offered above the limit", 1)
	if got := strings.Count(r.log.String(), "step_a: 1\n"); got != 1 {
		t.Errorf("logged %d times:\n%s", got, r.log)
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a reading is judged at when it was
// sampled, so one queued under an earlier limit and sent late shows nothing;
// one sampled exactly at the response time does not count either.
func TestAQueuedReadingIsJudgedWhenItWasSampled(t *testing.T) {
	r := newOfferedRig(0.5, 13.5)
	late := r.t0.Add(time.Hour)
	send := func(sampled time.Time) {
		r.l.meter(ocppj.MeterValuesReq{MeterValue: []ocppj.MeterValue{{Timestamp: ocppj.Time(sampled),
			SampledValue: []ocppj.SampledValue{{Measurand: ocppj.Offered, Value: ocppj.Value{V: 13, Valid: true}}}}}}, late)
	}
	send(r.t0.Add(-time.Minute))
	send(r.t0.Add(-time.Minute))
	send(r.t0.Add(respond))
	send(r.t0.Add(respond))
	r.step(t, "queued readings", 0)
	send(r.t0.Add(respond + time.Second))
	send(r.t0.Add(respond + 2*time.Second))
	r.step(t, "readings sampled after the response time", 1)
}
