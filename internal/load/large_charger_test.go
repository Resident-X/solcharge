package load_test

import (
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// REQ-DEVICE-DECLARATION-001.C3: a single-phase charger on a
// circuit above the old 32 A ceiling is validated and commanded up to its hard
// limit, and no further.
func TestSinglePhaseChargerAboveTheOldCeilingIsCommandedWithinItsLimit(t *testing.T) {
	file := strings.NewReplacer("TYPE", "ocpp-charger", "SITE_A", "80", "LIMIT_W", "0",
		"    hard_limit_a: 20\n", "    hard_limit_a: 63\n").Replace(fixture)
	in := installationOf(t, file)
	const top = 63 * 230.0
	if got := in.CoreConfig(0, site.Reading{}, t0).Control.MaxW; got != top {
		t.Fatalf("the most the core may command is %g W, want 63 A at 230 V", got)
	}
	m := loadtest.New(report(0, t0))
	f := gate(t, in, m)
	p := passOne(t, f, m, control, level(top), grid(-16000, t0), covered, t0)
	want(t, p, top, "")
	m = loadtest.New(report(0, t0))
	f = gate(t, in, m)
	p = passOne(t, f, m, control, level(top+115), grid(-16000, t0), covered, t0)
	want(t, p, 0, load.ReasonHardLimit)
}
