package main

import (
	"time"

	"github.com/Resident-X/solcharge/internal/oracle"
)

// predecessorDay is what the predecessor's accounting gave a simulated day's
// recorded readings.
type predecessorDay struct{ energyWh, solarWh, importWh float64 }

// replayReading is one decision's intake as the daemon saw it.
type replayReading struct {
	at              time.Time
	observed        bool
	drawW           float64
	drawAt          time.Time
	gridW           float64
	gridAt          time.Time
	restartedBefore bool
	// staleIntake is a decision taken on a stale draw or site reading: the
	// daemon counts its interval as import whole, which the predecessor does
	// not, so the interval is left out of the comparison.
	staleIntake bool
}

// predecessorStream is the predecessor's accounting taking one decision's
// readings at a time.
type predecessorStream struct {
	rp                   *oracle.Replay
	gridFresh, drawFresh time.Duration
}

func newPredecessorStream(loc *time.Location, gridFresh, drawFresh time.Duration) *predecessorStream {
	return &predecessorStream{rp: oracle.NewReplay(loc), gridFresh: gridFresh, drawFresh: drawFresh}
}

// feed gives the predecessor one decision's readings, accounting only; its
// commands are never used. A restart, or a load seen again after it was not
// observed, breaks its integration, so the energy across it, which the
// daemon takes from the device meter, is outside the comparison
// (DEC-ACCOUNTING-REPLAY-ADMITTED-BY-ORACLE-GUARD, DEC-PREDECESSOR-DIVERGENCES:
// energy-from-device-meter).
func (s *predecessorStream) feed(r replayReading) {
	if r.restartedBefore || r.staleIntake {
		s.rp.Break()
	}
	s.rp.Feed(oracle.ReplayReading{At: r.at, Observed: r.observed, DrawW: r.drawW, DrawAt: r.drawAt,
		GridW: r.gridW, GridAt: r.gridAt, GridFresh: s.gridFresh, DrawFresh: s.drawFresh})
}

func (s *predecessorStream) totals() predecessorDay {
	e, so, i := s.rp.Totals()
	return predecessorDay{e, so, i}
}

// replayPredecessor is the predecessor's totals after every reading of the day.
func replayPredecessor(loc *time.Location, gridFresh, drawFresh time.Duration, rs []replayReading) predecessorDay {
	s := newPredecessorStream(loc, gridFresh, drawFresh)
	for _, r := range rs {
		s.feed(r)
	}
	return s.totals()
}
