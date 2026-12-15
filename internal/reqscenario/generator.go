package reqscenario

import (
	"math/rand"
	"time"
)

// Sequence is n steps of input from the seed, the same sequence for the same
// seed: surplus swinging between none and the load's whole range, the load
// plugged and unplugged, the site meter falling silent now and then. It is
// the harness's own generator, not the seeded day generator.
func Sequence(seed int64, n int, maxW float64) []Input {
	r := rand.New(rand.NewSource(seed))
	out := make([]Input, 0, n)
	plugged := true
	for i := 0; i < n; i++ {
		if r.Intn(8) == 0 {
			plugged = !plugged
		}
		out = append(out, Input{
			Dwell:    time.Duration(10+r.Intn(170)) * time.Second,
			SurplusW: float64(r.Intn(int(maxW)+1)) * float64(r.Intn(2)),
			Plugged:  plugged,
			Silent:   r.Intn(10) == 0,
		})
	}
	return out
}

// SequenceWithRestarts is [Sequence] that also restarts the system now and
// then and asks for one-off stops and forced runs, from the same seed
// scheme: the same sequence for the same seed.
func SequenceWithRestarts(seed int64, n int, maxW float64) []Input {
	r := rand.New(rand.NewSource(seed))
	out := make([]Input, 0, n)
	plugged := true
	var stop bool
	var forced float64
	for i := 0; i < n; i++ {
		if r.Intn(8) == 0 {
			plugged = !plugged
		}
		if r.Intn(6) == 0 {
			stop, forced = false, 0
			switch r.Intn(3) {
			case 0:
				stop = true
			case 1:
				forced = float64(1 + r.Intn(int(maxW)))
			}
		}
		out = append(out, Input{
			Dwell:    time.Duration(10+r.Intn(170)) * time.Second,
			SurplusW: float64(r.Intn(int(maxW)+1)) * float64(r.Intn(2)),
			Plugged:  plugged,
			Silent:   r.Intn(10) == 0,
			Restart:  r.Intn(9) == 0,
			Stop:     stop,
			ForcedW:  forced,
		})
	}
	return out
}
