package config

import (
	"math"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/onoff"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
)

// Voltage is the voltage load i is reckoned at for a decision at now: its
// reported voltage when that is fresh, by the freshness bound of its own draw
// reading it arrives with, and inside its variant's plausible range (edges
// included), otherwise its variant's nominal voltage. A voltage is an
// optional measurement: a stale or missing one never makes surplus stale
// (DEC-INSTALLATION-CONFIG-STRICT-YAML).
func (in *Installation) Voltage(i int, reported site.Reading, now time.Time) float64 {
	return in.loads[i].VoltageAt(reported, now)
}

// VoltageAt is the voltage the load is reckoned at, as [Installation.Voltage]
// chooses it: the reported one when fresh and plausible, else its variant's
// nominal voltage.
func (l Load) VoltageAt(reported site.Reading, now time.Time) float64 {
	b := site.Bounds{MaxAge: l.Draw.Freshness, Min: l.Variant.MinV, Max: l.Variant.MaxV}
	if b.Fresh(reported, now) {
		return reported.Value
	}
	return l.Variant.NominalV
}

// CoreConfig is the decision core's configuration for load i at a decision at
// now, in watts at the voltage [Installation.Voltage] chooses from the
// reported one. Hard limits are held in amps (DEF-HARD-LIMIT); the load's
// maximum handed to the core is the lower of its own hard limit and the
// site's, and of its declared maximum, in whole steps, so its commanded
// current never exceeds either limit at that voltage. A load commanded only
// in watts is counted against those limits at the low end of its variant's
// plausible voltage range, so its current is never undercounted. Tuning
// values written in amps are turned into watts at the same voltage.
func (in *Installation) CoreConfig(i int, reported site.Reading, now time.Time) core.Config {
	return in.coreAt(i, in.Voltage(i, reported, now))
}

// levelsAt is load i's floor, maximum, step and fail-safe level in watts at
// voltage v: one level for an on/off load (its on draw), the load's own
// figures for one commanded in watts, and its currents times v otherwise.
func (in *Installation) levelsAt(i int, v float64) (floorW, maxW, stepW, failSafeW float64) {
	l := in.loads[i]
	d := l.Declaration
	switch {
	case d.Shape == device.Discrete:
		// One level, the on draw: its floor, its maximum and its step.
		floorW, maxW, stepW = l.Floor, l.Floor, l.Floor
		failSafeW = d.FailSafe.MaxLevel
	case d.Unit == device.Watts:
		stepW = l.Resolution
		floorW = l.Floor
		maxW = stepDown(in.CommandCeiling(i), stepW)
		failSafeW = d.FailSafe.MaxLevel
	default:
		maxA := stepDown(in.CommandCeiling(i), l.StepA)
		floorW, maxW, stepW = l.Floor*v, maxA*v, l.StepA*v
		failSafeW = d.FailSafe.MaxLevel * v
	}
	return
}

// ownMaxW is the most load i could be commanded to at voltage v were the
// site's hard limit not there, in watts.
func (in *Installation) ownMaxW(i int, v float64) float64 {
	l := in.loads[i]
	d := l.Declaration
	switch {
	case d.Shape == device.Discrete:
		return l.Floor
	case d.Unit == device.Watts:
		return stepDown(math.Min(d.Max, l.HardLimitA*l.Variant.MinV), l.Resolution)
	default:
		return stepDown(math.Min(d.Max, l.HardLimitA), l.StepA) * v
	}
}

// coreAt is the decision core's configuration for load i at voltage v. It is
// the one place a load's limits, step and voltage are combined, so the guard
// against a load that could never run judges what it builds.
func (in *Installation) coreAt(i int, v float64) core.Config {
	l, t := in.loads[i], in.tuning
	d := l.Declaration
	limitA := math.Min(l.HardLimitA, in.site.HardLimitA)

	discrete := d.Shape == device.Discrete
	floorW, maxW, stepW, failSafeW := in.levelsAt(i, v)

	sc := site.Config{
		Grid:   site.Bounds{MaxAge: in.site.Grid.Freshness, Min: in.site.Grid.MinW, Max: in.site.Grid.MaxW},
		MaxGap: t.MaxGap,
		Smooth: t.SmoothWindow,

		ImportValue: in.site.ImportValue,
		ExportValue: in.site.ExportValue,
	}
	if b := in.site.Battery; b.Topic != "" {
		soc := in.site.BatterySoC
		sc.BatteryDeclared = true
		sc.DischargingW = t.BatteryDischargingW
		sc.Battery = site.Bounds{MaxAge: b.Freshness, Min: b.MinW, Max: b.MaxW}
		sc.SoC = site.Bounds{MaxAge: soc.Freshness, Min: soc.MinW, Max: soc.MaxW}
	}
	cfg := core.Config{
		Zone: in.site.Zone,
		Site: sc,
		Load: core.Load{
			FloorW:          floorW,
			Draw:            site.Bounds{MaxAge: l.Draw.Freshness, Min: l.Draw.MinW, Max: l.Draw.MaxW},
			Protections:     l.Protections,
			Alternative:     d.Alternative,
			FailSafeTime:    l.FailSafeAfter,
			FailSafeW:       failSafeW,
			MaxSetBy:        in.maxSetBy(i),
			OwnMaxW:         in.ownMaxW(i, v),
			AlwaysAvailable: d.AlwaysAvailable,
			CapacityWh:      l.CapacityKWh * 1000,
			Efficiency:      l.Efficiency,
		},
		Control: continuous.Config{
			MaxW:          maxW,
			StepW:         stepW,
			ResponseTime:  l.ResponseTime,
			ExportMarginW: t.ExportMarginW,
			HysteresisW:   t.HysteresisA * v,
			StartTime:     t.StartTime,
			EvidencePerW:  time.Duration(float64(t.EvidencePerA) / v),
			EvidenceMin:   t.EvidenceMin,
			EvidenceFull:  t.EvidenceFull,
			ToleranceW:    t.ToleranceA * v,
			UnderdrawTime: t.UnderdrawTime,
			HeadroomW:     t.HeadroomA * v,

			CycleCuts:       t.CycleCuts,
			CycleInterval:   t.CycleInterval,
			CycleTolerance:  t.CycleTolerance,
			CycleWindow:     t.CycleWindow,
			CycleSwingShare: t.CycleSwingShare,

			FloorHoldImportWh: t.FloorHoldImportWh,
			FloorHoldTime:     t.FloorHoldTime,
		},
		CapTime:       in.site.ImportLimitTime,
		CapInterval:   t.CapInterval,
		ImportLimitW:  in.site.ImportLimitW,
		StaleGrace:    in.site.FallbackGrace,
		MinOffHold:    t.MinOffHold,
		LossBound:     t.LossBound,
		RetryInterval: t.RetryInterval,
		RetryCount:    t.RetryCount,

		SelfStopCount:  t.SelfStopCount,
		SelfStopPeriod: t.SelfStopPeriod,
		// A load can tell a finished cycle from a trip when it reports itself
		// satisfied: a compiled driver's device always does, a profile's only
		// when the profile maps that role (REQ-SELF-STOPPED-LOAD-001.C3).
		ReportsSatisfied: l.Declaration.Source == device.CompiledDriver || hasRole(l.Roles, "satisfied"),

		SessionAbsence: t.SessionAbsence,

		// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: until a load's own rate is
		// known it is predicted at the cautious rate, by default the slowest
		// it can run.
		Deadline: deadline.Config{Margin: t.DeadlineMargin, Runs: t.DeadlineRuns, MinRun: t.DeadlineMinRun,
			Tolerance: t.LearnTolerance, DefaultRateW: cautiousRateW(l, floorW), MaxRecords: t.DeadlineRecordLen},
	}
	if discrete {
		// DEC-CORE-PER-KIND-CONTROLLER: an on/off load's controller reads its
		// own configuration; the shared rules read the shared fields above.
		cfg.Kind, cfg.Load.OnW = core.KindOnOff, floorW
		cfg.Control = continuous.Config{} // the continuous kind's own: none for this one
		hardW := floorW
		if limitA > 0 && l.Variant.MinV > 0 {
			hardW = math.Max(floorW, limitA*l.Variant.MinV) // the load's and the site's hard limit, in watts
		}
		cfg.OnOff = onoff.Config{Site: sc, OnW: floorW, DeclaredW: floorW, HardLimitW: hardW, StartTime: t.StartTime,
			ExportMarginW: t.ExportMarginW, ToleranceW: t.ToleranceA * v, ResponseTime: l.ResponseTime,
			LearnRuns: t.LearnRuns, LearnTolerance: t.LearnTolerance, FloorHoldImportWh: t.FloorHoldImportWh,
			FloorHoldTime: t.FloorHoldTime}
	}
	return cfg
}

// hasRole reports whether the profile roles bind the named one.
func hasRole(roles map[string]Role, name string) bool {
	_, ok := roles[name]
	return ok
}

// cautiousRateW is the rate a load is predicted to need until its own is known:
// the one its entry sets, else its lowest running power.
func cautiousRateW(l Load, floorW float64) float64 {
	if l.CautiousRateW > 0 {
		return l.CautiousRateW
	}
	return floorW
}

// stepDown is x rounded down to a whole number of steps, never above x.
func stepDown(x, step float64) float64 {
	n := math.Floor(x / step)
	if (n+1)*step <= x {
		n++ // x/step fell just short of a whole number it equals
	}
	return n * step
}

// AmpsAt is the current a draw of w watts by load i is counted at against
// the hard limits at a decision at now: at the voltage [Installation.Voltage]
// chooses from the reported one, or, for a load commanded only in watts, at
// the low end of its variant's plausible range, so its current is never
// undercounted (DEC-INSTALLATION-CONFIG-STRICT-YAML).
func (in *Installation) AmpsAt(i int, w float64, reported site.Reading, now time.Time) float64 {
	l := in.loads[i]
	if l.Declaration.Unit == device.Watts {
		return w / l.Variant.MinV
	}
	return w / in.Voltage(i, reported, now)
}

// DeviceLevel is a command of w watts to load i, at a decision at now, in the
// unit its device type is commanded in, rounded down to a whole step: for a
// load commanded in amps, at the voltage [Installation.Voltage] chooses from
// the reported one, which the decision core's watts were reckoned at, in steps
// of its configured step, or of the observed step stepA where that is coarser
// (zero for none, DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS); for
// one commanded in watts, in steps of its resolution. It is never above w, so
// a driver that sends it never raises a command (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE); only a rounding error
// of the conversion itself, far below any step, is forgiven.
func (in *Installation) DeviceLevel(i int, w, stepA float64, reported site.Reading, now time.Time) float64 {
	if !(w > 0) {
		return 0
	}
	l := in.loads[i]
	const ulp = 1e-9
	if l.Declaration.Unit == device.Watts {
		return stepDown(w*(1+ulp), l.Resolution)
	}
	return stepDown(w/in.Voltage(i, reported, now)*(1+ulp), math.Max(l.StepA, stepA))
}
