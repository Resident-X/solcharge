package reqscenario_test

import (
	"math"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// allDaysList is every day of the week.
var allDaysList = []string{"mon", "tue", "wed", "thu", "fri", "sat", "sun"}

// forcedRunAllDay is a scheduled forced run of the load at w watts, all day.
func forcedRunAllDay(w float64) rs.Window {
	return rs.Window{Days: allDaysList, From: "00:00", Until: "00:00", PowerW: w}
}

// allowanceAllDay is a standing demand of the load, all day, entitled to
// draw w watts from the grid (none where w is zero), with an energy target in
// kilowatt-hours where targetKWh is above zero.
func allowanceAllDay(w, targetKWh float64) rs.Window {
	return rs.Window{Days: allDaysList, From: "00:00", Until: "00:00", PowerW: w, TargetKWh: targetKWh}
}

// near reports whether a and b are within eps.
func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

// attributedWh is the import the ledger blames on the load: intended plus
// unintended.
func attributedWh(a rs.Account) float64 { return a.Total.IntendedWh + a.Total.UnintendedWh }
