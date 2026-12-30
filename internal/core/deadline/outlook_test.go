package deadline_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/deadline"
)

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD,
// DEC-URGENT-DEMANDS-TAKE-SURPLUS-FIRST: a scheduled run that a demand now
// turning urgent governs ahead of is not taken off the other load's room, at
// the first look that finds it urgent.
func TestARunAnUrgentDemandGovernsAheadOfTakesNoRoom(t *testing.T) {
	now := time.Date(2026, 6, 1, 11, 0, 0, 0, time.UTC)
	level := func(w float64) float64 { return math.Min(w, 4000) }
	for _, c := range []struct {
		name  string
		due   time.Duration
		roomW float64
	}{
		{"positive: urgent at once", time.Hour, 5000},
		{"near-miss: its latest start still ahead", 5 * time.Hour, 3000},
	} {
		t.Run(c.name, func(t *testing.T) {
			run := deadline.OutlookLoad{Name: "run", CapW: 5000, LimitA: math.Inf(1), Level: level, Cfg: deadline.Config{DefaultRateW: 4000},
				Facts:   deadline.Facts{Now: now, AchievableW: 4000, MostW: 4000},
				Demands: []deadline.OpenDemand{{Demand: deadline.Demand{Key: "due", Deadline: now.Add(c.due), TargetWh: 8000}}},
				Forced: func(urgent map[string]bool) (float64, bool) {
					if urgent["due"] {
						return 0, false
					}
					return 2000, true
				}}
			other := deadline.OutlookLoad{Name: "other", CapW: 5000, LimitA: math.Inf(1), Level: level,
				Forced: func(map[string]bool) (float64, bool) { return 0, false }}
			if got := deadline.NewOutlook(time.Minute, []deadline.OutlookLoad{run, other}).Load("other").CapW; got != c.roomW {
				t.Errorf("the other load's room is %v W, want %v", got, c.roomW)
			}
		})
	}
}

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: the outlook plans a demand on a later
// run's figures only with none of it delivered and no less room than that run
// was offered, and on the late finish's otherwise.
func TestTheOutlookPlansOnALaterRunOnlyWhereItStands(t *testing.T) {
	t.Parallel()
	now := time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC)
	learner := deadline.Learner{HeldShare: 0.5, HeldCeilingW: 2000,
		LaterRun: deadline.Measured{Share: 1, W: 4000, Wh: 8000, OfferW: 4000}}
	for _, c := range []struct {
		name                     string
		roomW, targetWh, takenWh float64
		want                     time.Duration
	}{
		{"positive: the energy and room it was measured over", 4000, 8000, 0, 2 * time.Hour},
		{"near-miss: more energy than it delivered", 4000, 8400, 0, 8400 * time.Hour / 2000},
		{"near-miss: less room than it was offered", 3000, 6000, 0, 4 * time.Hour},
		{"near-miss: part of it delivered", 4000, 8000, 2000, 3 * time.Hour},
	} {
		t.Run(c.name, func(t *testing.T) {
			load := deadline.OutlookLoad{Name: "car", CapW: c.roomW, LimitA: math.Inf(1), Learner: learner,
				Level: func(w float64) float64 { return w }, Cfg: deadline.Config{DefaultRateW: 4000},
				Facts:   deadline.Facts{Now: now, AchievableW: c.roomW, MostW: c.roomW},
				Demands: []deadline.OpenDemand{{Demand: deadline.Demand{Key: "due", Deadline: now.Add(12 * time.Hour), TargetWh: c.targetWh, DeliveredWh: c.takenWh}}},
				Forced:  func(map[string]bool) (float64, bool) { return 0, false }}
			if got := deadline.NewOutlook(time.Minute, []deadline.OutlookLoad{load}).Load("car").RunTime; got != c.want {
				t.Errorf("run time %v, want %v", got, c.want)
			}
		})
	}
}
