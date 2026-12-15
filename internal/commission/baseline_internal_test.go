package commission

import (
	"testing"
	"time"
)

// REQ-COMMISSIONING-CHECK-001.C7: reports bracket a site measurement as the
// latest received before it and the first received at or after it, count only
// when they agree within the step (exactly one step apart agrees, a hair over
// does not), and the baseline's reported draw is the later of the two.
func TestBaselinePairBracketsAndAgreesWithinTheStep(t *testing.T) {
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	g := at.Add(10 * time.Second)
	rep := func(s int, w float64) sample { return sample{at: at.Add(time.Duration(s) * time.Second), drawW: w} }
	const step = 230.0
	for _, c := range []struct {
		name    string
		samples []sample
		want    float64
		ok      bool
	}{
		{"steady reports", []sample{rep(5, 1000), rep(12, 1000)}, 1000, true},
		{"exactly one step apart", []sample{rep(5, 1000), rep(12, 1000+step)}, 1000 + step, true},
		{"a hair over one step apart", []sample{rep(5, 1000), rep(12, 1000+step+0.01)}, 0, false},
		{"draw began after the earlier report", []sample{rep(5, 0), rep(12, 7000)}, 0, false},
		{"no report before the measurement", []sample{rep(12, 1000)}, 0, false},
		{"no report after the measurement", []sample{rep(5, 1000)}, 0, false},
		{"a report at the measurement is the later one", []sample{rep(3, 1000), rep(10, 1100), rep(17, 5000)}, 1100, true},
		{"later reports do not bracket it", []sample{rep(2, 0), rep(9, 0), rep(16, 7000)}, 0, false},
	} {
		got, ok := baselinePair(c.samples, g, step)
		if ok != c.ok || ok && got.drawW != c.want {
			t.Errorf("%s: got %v %v, want %v %v", c.name, got.drawW, ok, c.want, c.ok)
		}
	}
}
