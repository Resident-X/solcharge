package loadtest

import (
	"testing"
	"time"
)

// DEC-ONE-SIMULATED-SITE: what a simulated load draws at a moment, a past one
// included, is the level of the last command kept that has had its lag by
// then, in the order kept and not by the commands' times: a load that stops by
// itself keeps a stop dated its lag before now, so the list is not in time
// order.
func TestTheSimulatedLoadDrawsTheLastCommandKeptThatHasHadItsLag(t *testing.T) {
	start := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	at := func(s int) time.Time { return start.Add(time.Duration(s) * time.Second) }
	now := start
	m := NewSimulated(func() time.Time { return now }, start, Behaviour{FollowLag: 10 * time.Second, SelfW: 5})
	// Commands kept as Send keeps them, the stop by itself by its own path.
	m.cmds = append(m.cmds, cmdAt{at: at(0), w: 1000}, cmdAt{at: at(20), w: 2000}, cmdAt{at: at(25), w: 3000})
	now = at(26)
	m.StopByItself() // kept last, dated at second 16
	m.cmds = append(m.cmds, cmdAt{at: at(40), w: 4000})
	for _, c := range []struct {
		s    int
		want float64
	}{
		{9, 5},      // no command has had its lag
		{10, 1000},  // exactly its lag
		{25, 1000},  // the stop, dated second 16, has not had its lag
		{26, 5},     // the stop: draws its own, though later commands are dated after it
		{29, 5},     // the 2000 W command is due at 30, the stop kept after it wins
		{30, 5},     // and still wins once that command has had its lag
		{49, 5},     // the last command is due at 50
		{50, 4000},  // exactly its lag
		{100, 4000}, // long after
		{27, 5},     // a past moment asked after a later one
	} {
		if got := m.DrawW(at(c.s)); got != c.want {
			t.Errorf("at second %d the load draws %v W, want %v", c.s, got, c.want)
		}
	}
}
