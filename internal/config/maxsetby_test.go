package config

import (
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
)

// REQ-LIMITED-FORCED-RUN-002.C1: the most a load may be commanded to is set by
// its own hard limit or the site's, whichever gives the lower whole step, the
// load's on a tie.
func TestTheLoadsMaximumSaysWhichLimitSetsIt(t *testing.T) {
	for _, c := range []struct {
		name, siteA string
		want        core.MaxSource
	}{
		{"site well above", "40", core.MaxByLoadLimit},
		{"site alike", "20", core.MaxByLoadLimit},
		{"site under a step below, the same whole step", "19.9", core.MaxBySiteLimit},
		{"site one step below", "19.5", core.MaxBySiteLimit},
		{"site a shade above", "20.4", core.MaxByLoadLimit},
	} {
		text := strings.Replace(validFile, "hard_limit_a: 40", "hard_limit_a: "+c.siteA, 1)
		if text == validFile && c.siteA != "40" {
			t.Fatal("the fixture's site hard limit is not 40 A")
		}
		in, rep := Parse([]byte(text), device.Compiled())
		if len(rep) > 0 {
			t.Fatalf("%s: %s", c.name, rep.Error())
		}
		if got := in.CoreConfig(0, site.Reading{}, time.Time{}).Load.MaxSetBy; got != c.want {
			t.Errorf("%s: set by %d, want %d", c.name, got, c.want)
		}
	}
}
