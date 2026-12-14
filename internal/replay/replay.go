// Package replay plays a site recording ([realdays.ReadRecording]) on the one
// simulated site (DEC-ONE-SIMULATED-SITE), on its virtual clock, so a
// candidate control can be judged against the days a site really had. The
// recorded control is not replayed: the site's uncontrolled power is the
// recording's grid power net of each recorded load's draw
// ([realdays.UncontrolledPower]), and the simulated devices registered with
// the site add their own draw to it.
package replay

import (
	"math"

	"github.com/Resident-X/solcharge/internal/realdays"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// Schedule sets every measurement of the recording to be presented at its
// receive time on the virtual clock, measured from the clock's current time:
// the recording's first receive time is the clock's now, and each later one
// follows by the time the recording shows between them. Measurements at the
// same time run in the recording's order. Each real grid measurement whose
// uncontrolled power is known is presented to the site as a meter reading
// with its source time kept; it is never marked as a retained or replayed
// reading, as it is presented at its recorded time and is fresh then. A grid
// measurement whose uncontrolled power is missing is not presented: a
// missing value is never made zero. seen, when set, is called for every
// measurement at its time, after the site has taken it.
//
// Only grid measurements reach the site, as it has no meter for the others:
// solar, battery, voltage and load measurements go to seen alone. The replay
// owns the site's house function: it sets it to the uncontrolled power at
// each grid reading, replacing any the caller set. A grid measurement with no
// source time is presented as not source-stamped.
func Schedule(c *simsite.Virtual, s *simsite.Site, ms []realdays.Measurement, seen func(realdays.Measurement)) {
	if len(ms) == 0 {
		return
	}
	power := realdays.UncontrolledPower(ms)
	origin := ms[0].Received
	next := 0
	for _, m := range ms {
		var u *realdays.Uncontrolled
		if m.Role == realdays.RoleSite && m.Name == realdays.NameGrid {
			u = &power[next]
			next++
		}
		c.AfterFunc(m.Received.Sub(origin), func() {
			if u != nil && !math.IsNaN(u.PowerW) {
				s.SetHouse(simsite.Constant(u.PowerW))
				s.MeasureSourced(m.Source)
			}
			if seen != nil {
				seen(m)
			}
		})
	}
}
