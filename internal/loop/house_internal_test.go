package loop

import (
	"testing"
	"time"
)

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: the mean house load is over the recent
// time; after a restart what was kept counts while no older than that, and
// older it is the mean of the readings since.
func TestTheKeptMeanHouseLoadResumesOnlyWhileRecent(t *testing.T) {
	const over = 30 * time.Minute
	t0 := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name string
		gone time.Duration
		want float64
	}{
		{"near-miss: within the recent time", 29 * time.Minute, 2000},
		{"boundary: exactly the recent time", over, 2000},
		{"positive: older than the recent time", over + time.Minute, 1000},
	} {
		t.Run(c.name, func(t *testing.T) {
			var kept houseLoad
			kept.add(t0, 3000, over)
			now := t0.Add(c.gone)
			kept.add(now, 1000, over)
			if got := kept.mean(now, over); got != c.want {
				t.Errorf("the mean is %v W, want %v W", got, c.want)
			}
		})
	}
}
