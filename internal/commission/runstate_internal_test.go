package commission

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/site"
)

// REQ-COMMISSIONING-CHECK-001.C8: a draw at or above the floor less the
// tolerance says the load runs and one at or below the tolerance says it is
// stopped, judged at the threshold itself; between them, or with no usable
// reading, it says neither.
func TestDrawSaysRunningOrStoppedAtItsThresholds(t *testing.T) {
	const floor, tol = 1000.0, 100.0
	at := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	for _, c := range []struct {
		name             string
		d                site.Reading
		running, stopped bool
	}{
		{"well above the floor", site.Reading{Value: 3000, Received: at}, true, false},
		{"positive: at the floor", site.Reading{Value: floor, Received: at}, true, false},
		{"boundary: exactly the floor less the tolerance", site.Reading{Value: floor - tol, Received: at}, true, false},
		{"near-miss: a watt under the floor less the tolerance", site.Reading{Value: floor - tol - 1, Received: at}, false, false},
		{"the dead band between", site.Reading{Value: 500, Received: at}, false, false},
		{"near-miss: a watt over the tolerance", site.Reading{Value: tol + 1, Received: at}, false, false},
		{"boundary: exactly the tolerance", site.Reading{Value: tol, Received: at}, false, true},
		{"positive: no draw", site.Reading{Value: 0, Received: at}, false, true},
		{"no reading", site.Reading{Value: 0}, false, false},
		{"not a number", site.Reading{Value: math.NaN(), Received: at}, false, false},
	} {
		running, stopped := drawSays(c.d, floor, tol)
		if running != c.running || stopped != c.stopped {
			t.Errorf("%s: a draw of %.0f W says running %v stopped %v, want %v %v", c.name, c.d.Value, running, stopped, c.running, c.stopped)
		}
	}
}
