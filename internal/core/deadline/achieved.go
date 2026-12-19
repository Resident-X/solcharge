package deadline

import (
	"math"
	"time"
)

// Stretch is one served demand occurrence's run of drawing and progress, from
// which the rate the load is achieving is read: energy delivered while drawing
// over the time spent drawing (DEC-EXPECTED-COMPLETION-SHOWS-ACHIEVED-RATE-WHEN-RUNNING).
// It is display state only and is never persisted: a restart, a gap in the
// decisions, a draw that is stale, missing or zero, or a change of the served
// demand or of its occurrence starts it afresh.
type Stretch struct {
	key       string
	start     time.Time
	at        time.Time
	delivered float64
	ran       time.Duration
	gained    float64
	live      bool
}

// Observe brings the stretch up to date at now: the demand's key and the start
// of its occurrence, the energy delivered toward its target, whether the load
// is drawing (a fresh, non-zero draw reading), and the longest gap between
// decisions the stretch bridges.
func (s *Stretch) Observe(key string, start, now time.Time, deliveredWh float64, drawing bool, maxGap time.Duration) {
	continues := s.live && drawing && s.key == key && s.start.Equal(start) &&
		now.After(s.at) && now.Sub(s.at) <= maxGap && deliveredWh >= s.delivered
	if continues {
		s.ran += now.Sub(s.at)
		s.gained += deliveredWh - s.delivered
	} else {
		s.ran, s.gained = 0, 0
	}
	s.key, s.start, s.at, s.delivered = key, start, now, deliveredWh
	s.live = drawing
}

// RateW is the rate achieved in watts of energy delivered, and whether the
// load has made progress in the stretch: drawing, with delivered energy seen
// to have risen since drawing began.
func (s *Stretch) RateW() (float64, bool) {
	if !s.live || s.ran <= 0 || s.gained <= 0 {
		return 0, false
	}
	return s.gained / s.ran.Hours(), true
}

// TimeAtRate is the time to deliver remainingWh at the rate achieved, never
// taken above what the load can achieve now; Forever when that is nothing.
func TimeAtRate(remainingWh, rateW, achievableW float64) time.Duration {
	if remainingWh <= 0 {
		return 0
	}
	rate := math.Min(rateW, achievableW)
	if !(rate > 0) {
		return Forever
	}
	d := remainingWh / rate * float64(time.Hour)
	if d >= float64(Forever) {
		return Forever
	}
	return time.Duration(d)
}
