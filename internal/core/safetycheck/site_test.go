package safetycheck_test

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

// REQ-CAP-REDUCTION-001.C2, REQ-CAP-REDUCTION-001.C3,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: checks of one site's loads,
// joined, judge the import limit together. At the cap time the commands must
// have fallen by the excess in all, or every load be off, with none raised; a
// load need give nothing where the other covers it. 800 W over the limit, from
// two loads at 3000 W.
func TestJoinedChecksJudgeTheImportLimitTogether(t *testing.T) {
	for _, x := range []struct {
		name          string
		first, second float64
		fail          bool
	}{
		{"one gives it all, the other nothing", 2200, 3000, false},
		{"shared between them", 2600, 2600, false},
		{"one watt short of the excess", 2201, 3000, true},
		{"nothing given", 3000, 3000, true},
		{"one raised while the other gives more than the excess", 1400, 3400, true},
		{"one off, the other giving nothing", 0, 3000, false},
		{"both off", 0, 0, false},
	} {
		rec := &recorder{TB: t}
		a, b := safetycheck.New(rec), safetycheck.New(rec)
		safetycheck.Join(a, b)
		a.StartFrom(w(3000), coretest.At(-time.Hour))
		b.StartFrom(w(3000), coretest.At(-time.Hour))
		judge := func(d time.Duration, first, second float64) {
			in := coretest.Fresh(coretest.At(d))
			in.Site.Grid.Value, in.LoadDraw.Value = 5800, 3000
			a.Judge(limitCfg(), in, coretest.At(d), w(first))
			b.Judge(limitCfg(), in, coretest.At(d), w(second))
		}
		judge(0, 3000, 3000)
		rec.errs = nil
		judge(time.Minute, x.first, x.second)
		failed := false
		for _, e := range rec.errs {
			failed = failed || strings.Contains(e, "import limit")
		}
		if failed != x.fail {
			t.Errorf("%s: %v, want failed %v", x.name, rec.errs, x.fail)
		}
	}
}

// REQ-CAP-REDUCTION-001.C2: a load whose command is all that is left on, with less than the excess to
// give, must be off: "every load off" is the only way short of the excess.
func TestJoinedChecksFailAShortfallWithALoadStillOn(t *testing.T) {
	rec := &recorder{TB: t}
	a, b := safetycheck.New(rec), safetycheck.New(rec)
	safetycheck.Join(a, b)
	a.StartFrom(w(1400), coretest.At(-time.Hour))
	b.StartFrom(w(1400), coretest.At(-time.Hour))
	in := func(d time.Duration) (x core.Inputs) {
		x = coretest.Fresh(coretest.At(d))
		x.Site.Grid.Value, x.LoadDraw.Value = 8000, 1400
		return x
	}
	a.Judge(limitCfg(), in(0), coretest.At(0), w(1400))
	b.Judge(limitCfg(), in(0), coretest.At(0), w(1400))
	rec.errs = nil
	a.Judge(limitCfg(), in(time.Minute), coretest.At(time.Minute), w(0))
	b.Judge(limitCfg(), in(time.Minute), coretest.At(time.Minute), w(1400))
	if len(rec.errs) != 1 {
		t.Errorf("one load left on, 1400 W fallen of 3000 W over: %v, want one failure", rec.errs)
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: the joined check fails each
// way of crediting what was not given: nothing more asked beside a load that
// ignores its reduction, a command lowered far above what the load draws, and
// a decision a load has no part in.
func TestJoinedChecksFailWhatWasNotGiven(t *testing.T) {
	cfg := limitCfg()
	response := cfg.Control.ResponseTime
	for _, x := range []struct {
		name string
		// draws is each load's draw, first and second the commands judged
		// later; skip leaves the second load without a part then.
		draws, first, second float64
		skip                 bool
		want                 string
	}{
		{"positive: the other covers the ignorer", 3000, 2200, 2200, false, ""},
		{"an ignorer counts for nothing", 3000, 2200, 3000, false, "short of"},
		{"a command far above the draw gives nothing", 1000, 1000, 3000, false, "short of"},
		{"a skipped load", 3000, 2200, 2200, true, "left unjudged"},
	} {
		t.Run(x.name, func(t *testing.T) {
			rec := &recorder{TB: t}
			a, b := safetycheck.New(rec), safetycheck.New(rec)
			safetycheck.Join(a, b)
			a.StartFrom(w(3000), coretest.At(-time.Hour))
			b.StartFrom(w(3000), coretest.At(-time.Hour))
			judge := func(d time.Duration, first, second float64, skip bool) {
				in := coretest.Fresh(coretest.At(d))
				in.Site.Grid.Value, in.LoadDraw.Value = 5800, x.draws
				a.Judge(cfg, in, coretest.At(d), w(first))
				if !skip {
					b.Judge(cfg, in, coretest.At(d), w(second))
				}
			}
			judge(0, 3000, 3000, false)
			// The first load is cut and draws on.
			judge(time.Second, x.first, 3000, false)
			rec.errs = nil
			late := time.Second + response + time.Second + cfg.CapTime
			judge(late, x.first, x.second, x.skip)
			judge(late+time.Second, x.first, x.second, false)
			got := strings.Join(rec.errs, "\n")
			if x.want == "" && got != "" || !strings.Contains(got, x.want) {
				t.Errorf("%q, want %q", got, x.want)
			}
		})
	}
}

// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: a load that cannot be
// relied on (its meter silent, or not following) is credited nothing and is
// still not excused: where the other's fall does not cover the excess it must
// be off or lowered since the stretch began. 800 W over the limit; the other
// load draws only 500 W.
func TestJoinedChecksHoldALoadThatCannotBeReliedOnToBeingLowered(t *testing.T) {
	cfg := limitCfg()
	for _, x := range []struct {
		name          string
		first, second float64
		silent, fail  bool
	}{
		{"a stale load left on", 0, 2000, true, true},
		{"positive: a stale load lowered", 0, 1999, true, false},
		{"positive: a stale load off", 0, 0, true, false},
		{"an ignorer left as it was", 0, 2000, false, true},
		{"positive: an ignorer asked again", 0, 1999, false, false},
		{"the load that can be relied on is not off", 1, 1999, true, true},
	} {
		t.Run(x.name, func(t *testing.T) {
			rec := &recorder{TB: t}
			a, b := safetycheck.New(rec), safetycheck.New(rec)
			safetycheck.Join(a, b)
			a.StartFrom(w(500), coretest.At(-time.Hour))
			b.StartFrom(w(3000), coretest.At(-time.Hour))
			judge := func(d time.Duration, grid, first, second float64, silent bool) {
				in := coretest.Fresh(coretest.At(d))
				in.Site.Grid.Value, in.LoadDraw.Value = grid, 500
				a.Judge(cfg, in, coretest.At(d), w(first))
				in.LoadDraw.Value = 3000
				if silent {
					in.LoadDraw.Received = coretest.At(-time.Hour)
				}
				b.Judge(cfg, in, coretest.At(d), w(second))
			}
			// The second is cut before the stretch and draws on.
			judge(0, 4000, 500, 2000, false)
			late := cfg.Control.ResponseTime + time.Minute
			judge(late, 5800, 500, 2000, x.silent)
			rec.errs = nil
			judge(late+cfg.CapTime+time.Minute, 5800, x.first, x.second, x.silent)
			got := strings.Join(rec.errs, "\n")
			if strings.Contains(got, "short of") != x.fail {
				t.Errorf("%q, want failed %v", got, x.fail)
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C2, OBL-SAFETY-001.C9: reductions repeat until import
// is under the limit. Two loads at 3000 W, 800 W over; one is lowered to
// 2200 W and draws so, and import is then 4000 W over.
func TestJoinedChecksRequireAFurtherExcessCovered(t *testing.T) {
	cfg := limitCfg()
	settle := max(cfg.Control.ResponseTime, cfg.CapInterval)
	for _, x := range []struct {
		name          string
		gridW         float64
		after         time.Duration
		first, second float64
		fail          bool
	}{
		{"nothing further given", 9000, settle + time.Second, 2200, 3000, true},
		{"one watt short of it", 9000, settle + time.Second, 2200, 0, true},
		{"positive: both off", 9000, settle + time.Second, 0, 0, false},
		{"positive: covered", 5800, settle + time.Second, 2200, 2200, false},
		{"near-miss: back under the limit", 5000, settle + time.Second, 2200, 3000, false},
		{"boundary: a reading the reduction cannot be in yet", 9000, cfg.Control.ResponseTime, 2200, 3000, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			rec := &recorder{TB: t}
			a, b := safetycheck.New(rec), safetycheck.New(rec)
			safetycheck.Join(a, b)
			a.StartFrom(w(3000), coretest.At(-time.Hour))
			b.StartFrom(w(3000), coretest.At(-time.Hour))
			judge := func(d time.Duration, grid, drawA, drawB, first, second float64) {
				in := coretest.Fresh(coretest.At(d))
				in.Site.Grid.Value, in.LoadDraw.Value = grid, drawA
				a.Judge(cfg, in, coretest.At(d), w(first))
				in.LoadDraw.Value = drawB
				b.Judge(cfg, in, coretest.At(d), w(second))
			}
			judge(0, 5800, 3000, 3000, 3000, 3000)
			judge(time.Minute, 5800, 3000, 3000, 2200, 3000)
			rec.errs = nil
			judge(time.Minute+x.after, x.gridW, 2200, 3000, x.first, x.second)
			failed := strings.Contains(strings.Join(rec.errs, "\n"), "short of")
			if failed != x.fail {
				t.Errorf("%v, want failed %v", rec.errs, x.fail)
			}
		})
	}
}

// REQ-CAP-REDUCTION-001.C2, OBL-SAFETY-001.C9: a further excess is due from
// when the excess was last counted, so trimming one load more often than the
// cap interval does not put it off. Two loads at 3000 W, 4000 W over.
func TestJoinedChecksAreNotPutOffByATrim(t *testing.T) {
	cfg := limitCfg()
	rec := &recorder{TB: t}
	a, b := safetycheck.New(rec), safetycheck.New(rec)
	safetycheck.Join(a, b)
	a.StartFrom(w(3000), coretest.At(-time.Hour))
	b.StartFrom(w(3000), coretest.At(-time.Hour))
	step := max(cfg.Control.ResponseTime, cfg.CapInterval) * 2 / 3
	judge := func(d time.Duration, grid, first float64) {
		in := coretest.Fresh(coretest.At(d))
		in.Site.Grid.Value, in.LoadDraw.Value = grid, first+1
		a.Judge(cfg, in, coretest.At(d), w(first))
		in.LoadDraw.Value = 3000
		b.Judge(cfg, in, coretest.At(d), w(3000))
	}
	judge(0, 5800, 3000)
	judge(time.Minute, 5800, 2200)
	rec.errs = nil
	for i := range 4 {
		judge(time.Minute+time.Duration(i+1)*step, 9000, float64(2199-i))
	}
	if !strings.Contains(strings.Join(rec.errs, "\n"), "short of") {
		t.Errorf("%v, want the further excess found short", rec.errs)
	}
}
