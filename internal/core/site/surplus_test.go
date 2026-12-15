package site_test

import (
	"testing"
	"time"

	. "github.com/Resident-X/solcharge/internal/core/site"
)

// REQ-HA-SITE-VIEW-001.C1 (DEF-SURPLUS, DEF-STALE-MEASUREMENT): the site's
// surplus is the controlled loads' fresh draw less the grid reading, with a
// declared battery's charging counted in and its discharge taken off; it has no
// figure while the grid reading, or a declared battery's power, is stale, and a
// load whose draw is stale is left out, never counted at its last value.
func TestSurplusOfTheSite(t *testing.T) {
	now := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	b := Bounds{MaxAge: 30 * time.Second, Min: -20000, Max: 20000}
	cfg := Config{Grid: b, Battery: b}
	rd := func(v float64, age time.Duration) Reading { return Reading{Value: v, Received: now.Add(-age)} }
	draw := func(v float64, age time.Duration) LoadDraw { return LoadDraw{Reading: rd(v, age), Bounds: b} }
	bat := cfg
	bat.BatteryDeclared = true
	for _, c := range []struct {
		name  string
		cfg   Config
		in    Inputs
		loads []LoadDraw
		want  float64
		ok    bool
	}{
		{"export alone", cfg, Inputs{Grid: rd(-3000, time.Second)}, nil, 3000, true},
		{"a load's draw is surplus it already takes", cfg, Inputs{Grid: rd(-1000, time.Second)}, []LoadDraw{draw(2000, time.Second), draw(500, 2*time.Second)}, 3500, true},
		{"import is no surplus", cfg, Inputs{Grid: rd(800, time.Second)}, nil, -800, true},
		{"a stale load's draw is left out", cfg, Inputs{Grid: rd(-1000, time.Second)}, []LoadDraw{draw(2000, time.Minute), draw(500, time.Second)}, 1500, true},
		{"a replayed load's draw is left out", cfg, Inputs{Grid: rd(-1000, time.Second)}, []LoadDraw{{Reading: Reading{Value: 2000, Received: now, Replayed: true}, Bounds: b}}, 1000, true},
		{"a stale grid has no surplus", cfg, Inputs{Grid: rd(-3000, time.Minute)}, []LoadDraw{draw(500, time.Second)}, 0, false},
		{"a missing grid has no surplus", cfg, Inputs{}, nil, 0, false},
		{"battery charging counts in", bat, Inputs{Grid: rd(-1000, time.Second), Battery: rd(-1500, time.Second)}, nil, 2500, true},
		{"battery discharge is taken off", bat, Inputs{Grid: rd(-1000, time.Second), Battery: rd(400, time.Second)}, nil, 600, true},
		{"a stale battery has no surplus", bat, Inputs{Grid: rd(-1000, time.Second), Battery: rd(400, time.Minute)}, nil, 0, false},
		{"a battery not declared is ignored", cfg, Inputs{Grid: rd(-1000, time.Second), Battery: rd(400, time.Minute)}, nil, 1000, true},
	} {
		if got, ok := c.cfg.Surplus(c.in, c.loads, now); got != c.want || ok != c.ok {
			t.Errorf("%s: surplus %v, %v; want %v, %v", c.name, got, ok, c.want, c.ok)
		}
	}
}
