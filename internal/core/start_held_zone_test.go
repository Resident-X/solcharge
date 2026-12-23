package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/protect"
)

// OBL-USABILITY-001.C1: the words for a start hold name its end in the
// configured zone, whatever zone the decision's time is in; with no zone
// configured they name it in the time's own.
func TestAStartHoldsEndIsSaidInTheConfiguredZone(t *testing.T) {
	site, err := time.LoadLocation("Europe/London")
	if err != nil {
		t.Fatal(err)
	}
	host, err := time.LoadLocation("Pacific/Auckland")
	if err != nil {
		t.Fatal(err)
	}
	now := coretest.At(0).In(host)
	prev := core.State{Protect: protect.State{Known: true, StoppedAt: now}}
	for _, c := range []struct {
		name string
		zone *time.Location
		in   *time.Location
	}{{"configured", site, site}, {"none configured", nil, host}} {
		cfg := core.Config{Zone: c.zone}
		cfg.Load.Protections = protect.Declared{MinOff: 10 * time.Minute}
		want := "is held by its minimum off time until " + now.Add(10*time.Minute).In(c.in).Format("15:04:05 MST on 2 Jan")
		if got := cfg.StartHeldWords(prev, now); got != want {
			t.Errorf("%s: the words are %q, want %q", c.name, got, want)
		}
	}
}
