package core_test

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// DEF-STALE-MEASUREMENT: a cumulative energy reading is usable only as a finite,
// non-negative, live one younger than its bound.
func TestEnergyUsableBoundaries(t *testing.T) {
	now := time.Date(2026, 6, 1, 8, 0, 0, 0, time.UTC)
	at := func(v float64, age time.Duration) site.Reading {
		return site.Reading{Value: v, Received: now.Add(-age)}
	}
	replayed := at(1, 0)
	replayed.Replayed = true
	for name, c := range map[string]struct {
		r    site.Reading
		want bool
	}{
		"never received":        {site.Reading{Value: 1}, false},
		"replayed":              {replayed, false},
		"not a number":          {at(math.NaN(), 0), false},
		"infinite":              {at(math.Inf(1), 0), false},
		"below zero":            {at(-0.001, 0), false},
		"zero":                  {at(0, 0), true},
		"above zero":            {at(0.001, 0), true},
		"received after now":    {at(1, -time.Nanosecond), false},
		"received now":          {at(1, 0), true},
		"a nanosecond old":      {at(1, time.Nanosecond), true},
		"just inside the bound": {at(1, time.Minute-time.Nanosecond), true},
		"at the bound":          {at(1, time.Minute), false},
		"just beyond the bound": {at(1, time.Minute+time.Nanosecond), false},
	} {
		if got := core.EnergyUsable(c.r, now, time.Minute); got != c.want {
			t.Errorf("%s: usable %v, want %v", name, got, c.want)
		}
	}
}
