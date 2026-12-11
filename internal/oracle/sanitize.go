package oracle

import (
	"math"
	"time"
)

// Plausibility bounds for inputs. Anything outside is treated as "no data"
// by the engine itself, whatever upstream validated (defence in depth: a NaN
// or an absurd register must never move the limit).
const (
	maxPlausibleA   = 40.0                // single-phase 32 A unit, with margin
	maxPlausibleEVW = maxPlausibleA * 270 // ~10.8 kW
	minPlausibleV   = 180.0               // V
	maxPlausibleV   = 270.0               // V
	maxPlausibleGW  = 30000.0             // |grid| W on a domestic supply
	maxPlausibleWh  = 1e10                // energy register
	negTolerance    = -50.0               // small negative power readings round to 0
)

func finite(v float64) bool { return !math.IsNaN(v) && !math.IsInf(v, 0) }

// sanitizeInputs returns inputs in which every implausible value is marked
// absent: a bad charger power/current makes the meter sample stale, a bad
// grid value makes the grid sample stale, bad registers fall back to
// integration, bad voltages and offers are dropped.
func sanitizeInputs(in Inputs) Inputs {
	c := &in.Charger
	if !finite(c.PowerW) || c.PowerW < negTolerance || c.PowerW > maxPlausibleEVW ||
		!finite(c.CurrentA) || c.CurrentA < -1 || c.CurrentA > maxPlausibleA {
		c.MeterAt = time.Time{} // no usable sample
		c.PowerW, c.CurrentA = 0, 0
	}
	c.PowerW, c.CurrentA = math.Max(0, c.PowerW), math.Max(0, c.CurrentA)
	if !finite(c.VoltageV) || c.VoltageV < minPlausibleV || c.VoltageV > maxPlausibleV {
		c.VoltageV = 0
	}
	if !finite(c.OfferedA) || c.OfferedA < 0 || c.OfferedA > maxPlausibleA {
		c.OfferedA = 0
	}
	if !finite(c.MeterWh) || !finite(c.TxStartWh) || c.MeterWh < 0 || c.TxStartWh < 0 ||
		c.MeterWh > maxPlausibleWh || c.TxStartWh > maxPlausibleWh {
		c.MeterWh, c.TxStartWh = 0, 0 // unknown register: integrate instead
	}
	if c.MeterInterval < 0 {
		c.MeterInterval = 0
	}

	s := &in.Solar
	if !finite(s.GridW) || math.Abs(s.GridW) > maxPlausibleGW {
		s.GridW, s.GridAt = 0, time.Time{} // no usable sample
	}
	if !finite(s.PVW) || s.PVW < 0 || s.PVW > maxPlausibleGW {
		s.PVW, s.PVAt = 0, time.Time{} // no usable PV reading
	}
	if !finite(s.VoltageV) || s.VoltageV < minPlausibleV || s.VoltageV > maxPlausibleV {
		s.VoltageV = 0
	}
	return in
}
