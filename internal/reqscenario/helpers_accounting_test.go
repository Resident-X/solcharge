package reqscenario_test

import (
	"fmt"
	"math"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

const allDays = "[mon, tue, wed, thu, fri, sat, sun]"

// forcedRunAllDay is a scheduled forced run of the load at w watts, all day.
func forcedRunAllDay(w float64) string {
	return fmt.Sprintf(`  forced_runs:
    - name: free power
      load: car
      days: %s
      from: "00:00"
      until: "00:00"
      rank: 1
      power_w: %v
`, allDays, w)
}

// allowanceAllDay is a standing demand of the load, all day, entitled to
// draw w watts from the grid (none where w is zero), with an energy target in kilowatt-hours where
// targetKWh is above zero.
func allowanceAllDay(w, targetKWh float64) string {
	s := fmt.Sprintf(`  demands:
    - name: keep warm
      load: car
      days: %s
      from: "00:00"
      until: "00:00"
      rank: 1
`, allDays)
	if w > 0 {
		s += fmt.Sprintf("      minimum_power_w: %v\n", w)
	}
	if targetKWh > 0 {
		s += fmt.Sprintf("      target_kwh: %v\n", targetKWh)
	}
	return s
}

// near reports whether a and b are within eps.
func near(a, b, eps float64) bool { return math.Abs(a-b) <= eps }

// attributedWh is the import the ledger blames on the load: intended plus
// unintended.
func attributedWh(a rs.Account) float64 { return a.Total.IntendedWh + a.Total.UnintendedWh }
