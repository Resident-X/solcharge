package commission

import (
	"fmt"
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// stepJudge is the one judgement of a step, used by the check, which commands
// the step itself, and by the finisher, which observes one control commanded
// (REQ-COMMISSIONING-CHECK-001.C1, REQ-COMMISSIONING-CHECK-001.C7,
// REQ-COMMISSIONING-CHECK-001.C11): the draw at the first reading taken once
// the declared response time has passed is within the load's resolution of the
// expected level, and the change in the load's reported draw agrees with the
// change at the site's grid measurement. Each caller reads the load and
// the site its own way; what a reading means is judged here.
type stepJudge struct {
	n          int     // the step's number, from 1
	expectedW  float64 // the draw the load should settle at
	tolW       float64 // how far a draw is taken to agree with a level
	siteTolW   float64 // how far the load's and the grid's changes may differ
	resp       time.Duration
	resolution string // the key of the load's entry that states its resolution, or its on draw
	onOff      bool   // whether the load has one level, its on draw
	report     time.Duration
}

// settleBound is how long after a command a load may take to reach the level
// it was given, before it is judged to have settled elsewhere.
func (j stepJudge) settleBound() time.Duration { return 3*j.resp + 2*j.report }

// follows is whether a draw is within the tolerance of the expected level.
func (j stepJudge) follows(drawW float64) bool { return math.Abs(drawW-j.expectedW) <= j.tolW+eps }

func (j stepJudge) noDraw() Finding {
	return Finding{Kind: KindNoReading, Step: j.n,
		Message: fmt.Sprintf("step %d: no reading of the load's draw arrived after the response time of %s", j.n, j.resp)}
}

// slow is the finding for a load that drew gotW when the response time had
// passed and reached the level only at laterAt, the step commanded at t0.
func (j stepJudge) slow(gotW float64, t0, laterAt time.Time) Finding {
	took := (laterAt.Sub(t0) + time.Second - 1).Truncate(time.Second)
	return advised(Finding{Kind: KindSlowResponse, Step: j.n, MeasuredW: gotW, ReachedAfter: Duration(took),
		Message: fmt.Sprintf("step %d: the load drew %.0f W when the response time of %s had passed, not the commanded %.0f W; it reached it only after %s",
			j.n, gotW, j.resp, j.expectedW, took)},
		"; if the device responds this slowly, state a response time of at least %s with response_time in the load's entry of the installation configuration", took)
}

// slowStop is the finding for a load that still drew gotW when the response
// time had passed after it was commanded off, and stopped later.
func slowStop(n int, gotW float64, resp time.Duration) Finding {
	return advised(Finding{Kind: KindSlowResponse, Step: n, MeasuredW: gotW,
		Message: fmt.Sprintf("step %d: the load drew %.0f W when the response time of %s had passed after it was commanded off; it stopped only later", n, gotW, resp)},
		"; if the device responds this slowly, state a longer response_time in the load's entry of the installation configuration")
}

// coarse is the finding for a load that drew gotW at the response time and
// settled at settledW, never at the level.
func (j stepJudge) coarse(gotW, settledW float64) Finding {
	if j.onOff {
		return advised(Finding{Kind: KindCoarseResolution, Step: j.n, MeasuredW: settledW,
			Message: fmt.Sprintf("step %d: the load settled at %.0f W, not its on draw of %.0f W within %.0f W (at the response time it drew %.0f W)",
				j.n, settledW, j.expectedW, j.tolW, gotW)},
			"; if it draws this much when on, state its on draw with %s in the load's entry of the installation configuration", j.resolution)
	}
	return advised(Finding{Kind: KindCoarseResolution, Step: j.n, MeasuredW: settledW,
		Message: fmt.Sprintf("step %d: the load settled at %.0f W, not the commanded %.0f W within the resolution of %.0f W (at the response time it drew %.0f W)",
			j.n, settledW, j.expectedW, j.tolW, gotW)},
		"; if the device cannot be commanded this finely, state its resolution with %s in the load's entry of the installation configuration", j.resolution)
}

// advised is a finding whose message ends by saying what to change for it.
func advised(f Finding, format string, a ...any) Finding {
	f.advice = fmt.Sprintf(format, a...)
	f.Message += f.advice
	return f
}

func (j stepJudge) noGrid() Finding {
	return Finding{Kind: KindNoReading, Step: j.n, Message: fmt.Sprintf("step %d: no grid measurement arrived after the change", j.n)}
}

// site compares the change in the load's draw across the step with the change
// at the grid, records both in st and gives the finding where they disagree.
func (j stepJudge) site(st *Step, loadChangeW, siteChangeW float64) (Finding, bool) {
	st.LoadChangeW, st.SiteChangeW, st.SiteCompared = loadChangeW, siteChangeW, true
	st.SiteAgrees = math.Abs(siteChangeW-loadChangeW) <= j.siteTolW
	if st.SiteAgrees {
		return Finding{}, false
	}
	return Finding{Kind: KindSiteDisagrees, Step: j.n, MeasuredW: loadChangeW,
		Message: fmt.Sprintf("step %d: the load's reported draw changed by %.0f W but the site's grid measurement changed by %.0f W, further apart than the configured %.0f W",
			j.n, loadChangeW, siteChangeW, j.siteTolW)}, true
}

// runStateAgrees is whether the run state a load reports agrees with what its
// measured draw says of whether it runs, and what the draw says
// (REQ-COMMISSIONING-CHECK-001.C8).
func runStateAgrees(rs protect.Found, d site.Reading, floorW, tolW float64) (agrees, running bool) {
	running, stopped := drawSays(d, floorW, tolW)
	switch {
	case !running && !stopped,
		running && rs == protect.Running, stopped && rs == protect.Stopped:
		return true, running
	}
	return false, running
}

func runStateFinding(step int, rs protect.Found, d site.Reading, running bool) Finding {
	return Finding{Kind: KindRunState, Step: step, MeasuredW: d.Value,
		Message: fmt.Sprintf("the load reports itself %s but its measured draw is %.0f W, which is %s",
			map[protect.Found]string{protect.Running: "running", protect.Stopped: "stopped"}[rs], d.Value,
			map[bool]string{true: "running", false: "stopped"}[running])}
}
