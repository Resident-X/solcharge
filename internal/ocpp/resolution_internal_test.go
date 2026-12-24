package ocpp

import (
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
)

// offeredRig is a driver of a charger on a link with a limit in force, so each
// offered reading is judged at an exact instant.
type offeredRig struct {
	d  *Driver
	l  *link
	t0 time.Time
	n  int
}

const respond = 10 * time.Second

func newOfferedRig(stepA, sentA float64) *offeredRig {
	d := &Driver{c: &Central{log: &strings.Builder{}}, cfg: config.Load{StepA: stepA, ResponseTime: respond},
		statable:      func(float64) bool { return true },
		failSafeAfter: 5 * time.Hour, skew: 2 * time.Hour} // queued readings carry old stamps
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	l := &link{d: d, armed: true, clockSet: true, skewSeen: true, status: "Charging", sent: true, sentA: sentA, sentAt: t0, changedAt: t0}
	d.cur = l
	return &offeredRig{d: d, l: l, t0: t0}
}

// read is a reading of a amps offered, after the response time.
func (r *offeredRig) read(a float64) {
	r.n++
	r.l.offered(a, r.t0.Add(respond+time.Duration(r.n)*time.Second))
}

func (r *offeredRig) step(t *testing.T, what string, want float64) {
	t.Helper()
	if got := r.d.ObservedStepA(); got != want {
		t.Errorf("%s: observed step %g A, want %g A", what, got, want)
	}
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: nothing is judged while the fail-safe is
// unconfirmed, and once it is confirmed the charger has its response time to
// apply the limit before a reading counts.
func TestReadingsCountFromTheResponseTimeAfterTheFailSafeIsConfirmed(t *testing.T) {
	r := newOfferedRig(0.5, 13.5)
	r.l.skewed = true
	r.read(13)
	r.read(13)
	r.step(t, "unconfirmed", 0)
	from := r.t0.Add(time.Minute)
	r.l.skewed = false
	r.l.judgeFrom(false, from)
	r.l.offered(13, from.Add(respond))
	r.l.offered(13, from.Add(respond+time.Nanosecond))
	r.step(t, "one reading at the response time and one after it", 0)
	r.l.offered(13, from.Add(respond+time.Second))
	r.step(t, "two after it", 1)
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: the boundaries of what a charger's offered
// current shows: two readings in a row, later than the response time, each
// differing from the limit by any amount.
func TestTheOfferedCurrentShowsADisagreementAtItsBoundaries(t *testing.T) {
	r := newOfferedRig(0.5, 13.5)
	r.read(13)
	r.step(t, "a single differing reading", 0)
	r.read(13.5)
	r.read(13)
	r.step(t, "a matching reading between", 0)
	r.read(0)
	r.read(13)
	r.step(t, "a zero reading between", 0)

	r = newOfferedRig(0.5, 13.5)
	r.l.offered(13, r.t0.Add(respond))
	r.read(13)
	r.step(t, "one of the two exactly at the response time", 0)
	r.read(13)
	r.step(t, "the next after it", 1)

	for _, c := range []struct {
		name string
		a, b float64
		want float64
	}{
		{"a difference of float error", 13.5 + 1e-7, 13.5 + 1e-7, 0},
		{"a small difference", 13.5 - 1e-3, 13.5 - 1e-3, 1},
		{"a large difference", 6, 6, 1},
		{"unequal differences", 13, 8, 1},
		{"offered above the limit", 14, 14, 1},
		{"zero offered", 0, 0, 0},
	} {
		r = newOfferedRig(0.5, 13.5)
		r.read(c.a)
		r.read(c.b)
		r.step(t, c.name, c.want)
	}

	r = newOfferedRig(0.5, 13.5)
	r.l.status = "SuspendedEVSE"
	r.read(13)
	r.read(13)
	r.step(t, "not charging", 0)
}

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: a configured step of 1 A or coarser is
// kept, and a kept record of any step restores as whole amps.
func TestAConfiguredStepOfAnAmpIsKeptAndAKeptRecordIsWholeAmps(t *testing.T) {
	for _, c := range []struct{ step, want float64 }{{0.99, 1}, {1, 0}, {2, 0}} {
		r := newOfferedRig(c.step, 13)
		r.read(12)
		r.read(12)
		r.step(t, "observed", c.want)
		r.d.SetObservedStepA(2)
		r.step(t, "restored", c.want)
		r.d.SetObservedStepA(0)
		r.step(t, "cleared", 0)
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

// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: the log says no whole-amp floor fits, and
// that the load is off, only where the next whole amp is above what it may be
// commanded. Where the configuration refuses the stated values for another
// reason, the load still runs and neither is said. Boundary: a next whole amp
// equal to the ceiling is within it.
func TestTheLogSaysOffOnlyWhereNoWholeAmpFloorFits(t *testing.T) {
	for _, c := range []struct {
		name     string
		ceilingA float64
		off      bool
	}{
		{"refused for another reason", 32, false},
		{"the next whole amp at the ceiling", 7, false},
		{"the next whole amp above the ceiling", 6.9, true},
	} {
		r := newOfferedRig(0.5, 13.5)
		log := &strings.Builder{}
		r.d.c.log = log
		r.d.floorBits.Store(math.Float64bits(6.5))
		r.d.statable = func(float64) bool { return false }
		r.d.ceilingA = c.ceilingA
		r.read(13)
		r.read(13)
		got := log.String()
		if !strings.Contains(got, "commanded in whole amps") || strings.Contains(got, "so it is off") != c.off || strings.Contains(got, "step_a") {
			t.Errorf("%s: logged %q, want off said: %v", c.name, got, c.off)
		}
	}
}
