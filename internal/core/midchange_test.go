package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/onoff"
)

// DEC-SURPLUS-PAIRS-SITE-AND-LOAD-MEASUREMENTS-CONSERVATIVELY, REQ-NO-OVERSTATED-SURPLUS-001.C2: a site
// reading is mid-change for a load when received at or before its last change
// (a draw measured after would pair with it) and until the end of its response
// time inclusive; the first instant past that is clean. Held alike for a
// continuous and an on/off load.
func TestConfigMidChangeBoundaries(t *testing.T) {
	const resp = 10 * time.Second
	cfg := core.Config{
		Control: continuous.Config{ResponseTime: resp},
		OnOff:   onoff.Config{ResponseTime: resp, OnW: 2000, DeclaredW: 2000},
	}
	for _, kind := range []struct {
		name  string
		kind  core.Kind
		state core.State
	}{
		{"continuous", core.KindContinuous, core.State{Control: continuous.State{}.Changed(cfg.Control, coretest.T0, 0, 1400)}},
		{"on/off", core.KindOnOff, core.State{OnOff: onoff.State{}.Changed(cfg.OnOff, coretest.T0, 0, 2000)}},
	} {
		c := cfg
		c.Kind = kind.kind
		for _, at := range []struct {
			name string
			at   time.Duration
			want bool
		}{
			{"before the change", -time.Second, true},
			{"at the change instant", 0, true},
			{"1ns after, response time not passed", time.Nanosecond, true},
			{"at the end of the response time", resp, true},
			{"1ns past the response time", resp + time.Nanosecond, false},
		} {
			if got := c.MidChange(kind.state, coretest.T0.Add(at.at)); got != at.want {
				t.Errorf("%s, %s: mid-change %v, want %v", kind.name, at.name, got, at.want)
			}
		}
	}
}
