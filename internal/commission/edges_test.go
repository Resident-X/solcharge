package commission_test

import (
	"context"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// tuned is the edit that sets control tuning keys, one "key: value" per line,
// the charger's report interval among them: 7 s unless a case sets its own, so
// its readings and the 5 s site meter's meet only every 35 s and a baseline
// never lands on the instant a change does.
func tuned(lines ...string) []string {
	if !slices.ContainsFunc(lines, func(l string) bool { return strings.HasPrefix(l, "report_interval") }) {
		lines = append(lines, "report_interval: 7s")
	}
	return []string{"# tuning:\n", "tuning:\n  " + strings.Join(lines, "\n  ") + "\n"}
}

// edge is one commissioning run of the shipped example against a simulated
// charger set to a deviation, with the configuration edits it is run under.
type edge struct {
	name  string
	edits []string
	set   func(*simcp.ChargePoint)
	want  string // the finding kind it must fail naming; "" for a pass
	says  []string
	// held, where set, keeps the charge point's frames unhandled for this long,
	// in real time, from before it connects: a machine slow to exchange them.
	held time.Duration
}

func (e edge) run(t *testing.T) commission.Record {
	t.Helper()
	var before func(*simcp.ChargePoint)
	if e.held > 0 {
		before = func(cp *simcp.ChargePoint) {
			cp.HoldFrames(true)
			release := time.AfterFunc(e.held, func() { cp.HoldFrames(false) })
			t.Cleanup(func() { release.Stop() })
		}
	}
	r := newRigConnecting(t, "S-1", nil, before, e.edits...)
	if e.set != nil {
		e.set(r.cp)
	}
	// The load has charged at its device's default limit since it connected;
	// the check is begun once the site has measured that.
	r.sleep(30 * time.Second)
	// Each wait first lets the frames in flight settle, so the charge point has
	// the command at the instant it was given and a delay runs from it exactly.
	return r.check(context.Background(), func(d time.Duration) {
		r.settle()
		r.sleep(d)
	})
}

func (e edge) judge(t *testing.T, rec commission.Record) {
	t.Helper()
	if e.want == "" {
		if !rec.Passed {
			t.Fatalf("failed with %v, want it passed:\n%+v", kinds(rec), rec.Findings)
		}
		return
	}
	f := finding(t, rec, e.want)
	for _, s := range e.says {
		if !strings.Contains(f.Message, s) {
			t.Errorf("the finding does not say %q: %s", s, f.Message)
		}
	}
	if f.MeasuredW <= 0 && e.want != commission.KindEnergyDisagrees && e.want != commission.KindSiteDisagrees {
		t.Errorf("the finding names no measured value: %+v", f)
	}
}

// REQ-COMMISSIONING-CHECK-001.C1: a step's response is followed when the draw
// at the first reading taken once the response time has passed is within the
// resolution of the commanded level, and a response that completes exactly at
// the response time counts as within it. The report interval is 2 s and the
// stated response time a whole multiple of it, so the reading taken at the
// instant the response completes is the one the check reads: a response
// half an interval late is stale at that reading and fails, whereas a bound
// that excluded the instant or drifted by an interval would pass it.
func TestResponseTimeEdges(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link for each case, over 1s on a CI runner; runs in the daily full run and on demand")
	}
	at := func(d time.Duration) func(*simcp.ChargePoint) {
		return func(cp *simcp.ChargePoint) { cp.SetSlowResponse(d) }
	}
	edits := append(stated("    response_time: 10s\n"), tuned("report_interval: 2s")...)
	for _, c := range []edge{
		{name: "positive: well within the stated response time", edits: edits, set: at(4 * time.Second)},
		{name: "boundary: exactly the stated response time", edits: edits, set: at(10 * time.Second)},
		{name: "near-miss: half a report interval past it", edits: edits, set: at(10500 * time.Millisecond),
			want: commission.KindSlowResponse, says: []string{"response time of 10s", "response_time"}},
	} {
		t.Run(c.name, func(t *testing.T) { c.judge(t, c.run(t)) })
	}
}

// REQ-COMMISSIONING-CHECK-001.C1: a step's draw is within the resolution of
// the commanded level when it differs by no more than the resolution, so one
// off by exactly the resolution passes and one off by more fails naming the
// measured value and the key to state. The declared resolution is 0.5 A, so a
// charger rounding down to whole amps is off by exactly it on the half-amp
// steps, and one rounding down to 1.2 A steps is off by up to 0.8 A (184 W),
// 69 W over it.
func TestResolutionEdges(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link for each case, over 1s on a CI runner; runs in the daily full run and on demand")
	}
	coarse := func(a float64) func(*simcp.ChargePoint) {
		return func(cp *simcp.ChargePoint) { cp.SetCoarserResolution(a) }
	}
	const tol = 0.5 * volts
	for _, c := range []edge{
		{name: "positive: as declared", edits: tuned(), set: coarse(0.5)},
		{name: "boundary: off by exactly the resolution", edits: tuned(), set: coarse(1)},
		{name: "near-miss: off by more than the resolution", edits: tuned(), set: coarse(1.2),
			want: commission.KindCoarseResolution, says: []string{"resolution_a", "within the resolution of 115 W"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := c.run(t)
			c.judge(t, rec)
			if c.name[:8] == "boundary" {
				i := slices.IndexFunc(rec.Steps, func(s commission.Step) bool {
					return math.Abs(math.Abs(s.MeasuredW-s.ExpectedW)-tol) < 1e-6
				})
				if i < 0 {
					t.Errorf("no step was off by exactly the resolution of %g W: %+v", tol, rec.Steps)
				}
			}
			if c.name[:9] == "near-miss" {
				worst := 0.0
				for _, s := range rec.Steps {
					worst = math.Max(worst, math.Abs(s.MeasuredW-s.ExpectedW))
				}
				if worst <= tol || worst > tol+100 {
					t.Errorf("the worst step is off by %g W, want just over the resolution of %g W", worst, tol)
				}
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C7: the change in the load's reported draw
// agrees with the change at the site when they differ by no more than the
// configured tolerance. The simulated site counts half of the draw, so the
// largest step (9 A, 2070 W) disagrees by 0.5 of it, 1035 W, exactly: a
// tolerance above it passes, exactly it passes and one watt under it fails
// naming the disagreement.
func TestSiteAgreementEdges(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link for each case, over 1s on a CI runner; runs in the daily full run and on demand")
	}
	site := func(cp *simcp.ChargePoint) { cp.SetDrawAtSite(0.5) }
	for _, c := range []edge{
		{name: "positive: inside the tolerance", edits: tuned("commission_site_tolerance_w: 1100"), set: site},
		{name: "boundary: exactly the tolerance", edits: tuned("commission_site_tolerance_w: 1035"), set: site},
		{name: "near-miss: one watt past the tolerance", edits: tuned("commission_site_tolerance_w: 1034"), set: site,
			want: commission.KindSiteDisagrees, says: []string{"further apart than the configured 1034 W"}},
	} {
		t.Run(c.name, func(t *testing.T) { c.judge(t, c.run(t)) })
	}
}

// REQ-COMMISSIONING-CHECK-001.C10: the increase in the load's reported energy
// agrees with its measured draw integrated over time when they differ by no
// more than the configured share of the larger. The simulated charger counts
// 0.9 of what it draws; a run with a loose tolerance fixes the shares the
// check measures, and the tolerance is then set to exactly that share and to
// a hair under it.
func TestEnergyAgreementEdges(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: runs a full check over a real OCPP link for each case, over 1s on a CI runner; runs in the daily full run and on demand")
	}
	counted := func(cp *simcp.ChargePoint) { cp.SetEnergyCounted(0.9) }
	pin := edge{edits: tuned("commission_energy_tolerance: 0.5"), set: counted}.run(t)
	rep, integral := pin.Energy.ReportedWh, pin.Energy.IntegratedWh
	if !pin.Passed || rep <= 0 || integral <= 0 || rep == integral {
		t.Fatalf("the pinning run did not measure two differing energies: %+v %v", pin.Energy, kinds(pin))
	}
	share := math.Abs(rep-integral) / math.Max(rep, integral)
	exact := strconv.FormatFloat(share, 'g', -1, 64)
	under := strconv.FormatFloat(share*0.999, 'g', -1, 64)
	for _, c := range []edge{
		{name: "positive: inside the tolerance", edits: tuned("commission_energy_tolerance: " + strconv.FormatFloat(share*2, 'g', -1, 64)), set: counted},
		{name: "boundary: exactly the tolerance", edits: tuned("commission_energy_tolerance: " + exact), set: counted},
		{name: "near-miss: a hair past the tolerance", edits: tuned("commission_energy_tolerance: " + under), set: counted,
			want: commission.KindEnergyDisagrees, says: []string{"further apart than the configured"}},
	} {
		// Each case's start-up frames are exchanged late, and it must still
		// measure what the run with prompt ones did, as the edge is at that.
		c.held = 200 * time.Millisecond
		t.Run(c.name, func(t *testing.T) {
			rec := c.run(t)
			if rec.Energy.ReportedWh != rep || rec.Energy.IntegratedWh != integral {
				t.Fatalf("the run measured %+v, not the %v Wh reported and %v Wh integrated with its start-up frames on time", rec.Energy, rep, integral)
			}
			c.judge(t, rec)
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C7, JRN-CONFIGURE-SITE-001.C8: a device that
// responds exactly at its stated response time passes when each step's baseline
// is taken on a load report, which puts the step's start on the report
// cadence: the reading at the instant the response completes is the one the
// check reads. The report interval divides the response time, so the two fall
// on the same instant, and a response half an interval late is stale at that
// reading and fails.
func TestResponseExactlyAtStatedTimePassesWithABaselineOnAReport(t *testing.T) {
	at := func(d time.Duration) func(*simcp.ChargePoint) {
		return func(cp *simcp.ChargePoint) { cp.SetSlowResponse(d) }
	}
	edits := append(stated("    response_time: 20s\n"), tuned("report_interval: 10s")...)
	for _, c := range []edge{
		{name: "boundary: exactly the stated response time", edits: edits, set: at(20 * time.Second)},
		{name: "near-miss: half a report interval past it", edits: edits, set: at(25 * time.Second),
			want: commission.KindSlowResponse, says: []string{"response time of 20s"}},
	} {
		t.Run(c.name, func(t *testing.T) { c.judge(t, c.run(t)) })
	}
}
