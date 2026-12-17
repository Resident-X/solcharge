package commission

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// REQ-COMMISSIONING-CHECK-001.C11: the one judgement of a step, which the
// check and the finisher share, counts a draw exactly at the tolerance of the
// expected level as following it and one just over as not, and the grid's
// change exactly at the configured tolerance of the load's as agreeing.
func TestStepJudgeBoundaries(t *testing.T) {
	j := stepJudge{n: 2, expectedW: 2000, tolW: 115, siteTolW: 300, resp: 10 * time.Second, report: 10 * time.Second}
	for _, c := range []struct {
		drawW float64
		want  bool
	}{{2115, true}, {1885, true}, {2115.5, false}, {1884.5, false}, {2000, true}} {
		if got := j.follows(c.drawW); got != c.want {
			t.Errorf("draw %v W follows: %v, want %v", c.drawW, got, c.want)
		}
	}
	for _, c := range []struct {
		siteChange float64
		want       bool
	}{{1300, true}, {700, true}, {1300.5, false}, {699.5, false}} {
		var st Step
		_, bad := j.site(&st, 1000, c.siteChange)
		if st.SiteAgrees != c.want || bad == c.want || !st.SiteCompared {
			t.Errorf("site change %v W: agrees %v, want %v", c.siteChange, st.SiteAgrees, c.want)
		}
	}
	d := site.Reading{Value: 3000, Received: time.Unix(1, 0)}
	if ok, _ := runStateAgrees(protect.Stopped, d, 1400, 115); ok {
		t.Error("a load drawing 3000 W reporting stopped agrees")
	}
}
