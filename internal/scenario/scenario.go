// Package scenario is the seeded scenario generator (DEC-SYNTHETIC-SCENARIOS-ARE-PRIMARY-TEST-DATA,
// DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES): a pure function from a
// scenario identifier, a condition class and an integer seed written
// `<class>/<seed>`, to one day's conditions. It does no input or output and
// never reads a clock.
//
// A scenario is held as integers only (watts, seconds, percent, day of year)
// drawn from the package's own integer random sequence, so it cannot differ
// between platforms through floating-point fusing. Its canonical serialisation
// and the digest of it are its identity (REQ-SCENARIO-GENERATOR-001.C1); the
// profiles a run evaluates are worked out from the integers at run time.
package scenario

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"strconv"
	"strings"
)

// Sky is the cloud condition of a day.
type Sky string

const (
	Clear    Sky = "clear"
	Broken   Sky = "broken"
	Overcast Sky = "overcast"
)

// Season is the time of year of a day.
type Season string

const (
	Winter  Season = "winter"  // midwinter
	Equinox Season = "equinox" // an equinox
	Summer  Season = "summer"  // midsummer
)

// House is the kind of house load of a day.
type House string

const (
	Steady  House = "steady"
	Spiking House = "spiking"
	Cycling House = "cycling"
)

// FaultKind is a kind of measurement fault the site meter delivers.
type FaultKind string

const (
	Stale       FaultKind = "stale"       // the meter goes silent, so its last reading ages
	Missing     FaultKind = "missing"     // a reading without a value, the source unavailable
	Repeated    FaultKind = "repeated"    // an earlier reading delivered again
	Implausible FaultKind = "implausible" // a value outside any plausible range
	Late        FaultKind = "late"        // a reading received well after the time it was taken
)

// BatteryKind is the kind of site battery a day has.
type BatteryKind string

const (
	NoBattery        BatteryKind = ""               // no site battery
	BatteryFollowing BatteryKind = "following"      // run by its own controller: it follows the meter
	BatteryFixed     BatteryKind = "fixed-charging" // charges at its rate in daylight whatever the site draws, so it never yields
)

// BatteryPolicy is how the standing policy treats the site battery in a
// scenario; the empty one states nothing of it.
type BatteryPolicy string

const (
	// NoBatteryPolicy: the policy leaves the battery out of the priority list.
	NoBatteryPolicy BatteryPolicy = ""
	// SharedRank: the battery shares a rank with the load's demand, equal
	// weights, below a threshold its state of charge never reaches
	// (DEC-BATTERY-THRESHOLD-ON-LIST-ENTRY).
	SharedRank BatteryPolicy = "shared-rank"
	// KeptOff: the load's minimum-power demand is kept off the battery's
	// discharge (DEC-BATTERY-DRAW-PER-DEMAND).
	KeptOff BatteryPolicy = "kept-off"
)

// FaultTarget is which of the site meter's readings a fault touches.
type FaultTarget string

const (
	AllReadings    FaultTarget = ""        // the grid reading and the battery's alike
	BatteryReading FaultTarget = "battery" // the battery's reading alone: the grid's stays fresh
)

// Allowance is the grid allowance of the load's demand.
type Allowance string

const (
	SurplusOnly  Allowance = "surplus-only"
	MinimumPower Allowance = "minimum-power"
)

// Class is a named preset that fixes one value on every axis. The set of
// classes covers the axes when each axis value appears in at least one class,
// not as the full cross product (REQ-SCENARIO-GENERATOR-001.C2).
type Class struct {
	Name   string
	Sky    Sky
	Season Season
	House  House
	Fault  FaultKind // empty for clean measurements
	// FaultTarget is which reading the class's faults touch.
	FaultTarget FaultTarget
	Battery     BatteryKind
	Allowance   Allowance
	// BatteryPolicy is what the standing policy says of the battery.
	BatteryPolicy BatteryPolicy
}

// Classes is every condition class the generator knows, in a fixed order: the
// nine sky and season classes, then one class for each measurement fault, then
// the classes added since, in the order they were added (so a stored baseline's
// scenario identifiers never move): a battery that does not yield, and a
// battery whose meter alone goes stale. The load in every class is one
// continuous load that comes and goes.
func Classes() []Class {
	var out []Class
	houses := []House{Steady, Spiking, Cycling}
	i := 0
	for _, se := range []Season{Winter, Equinox, Summer} {
		for _, sk := range []Sky{Clear, Broken, Overcast} {
			al := SurplusOnly
			if i%2 == 1 {
				al = MinimumPower
			}
			out = append(out, Class{Name: string(sk) + "-" + string(se), Sky: sk, Season: se,
				House: houses[i%3], Battery: followingIf(i%3 == 1), Allowance: al})
			i++
		}
	}
	for j, f := range []FaultKind{Stale, Missing, Repeated, Implausible, Late} {
		al := SurplusOnly
		if j%2 == 1 {
			al = MinimumPower
		}
		out = append(out, Class{Name: "meter-" + string(f), Sky: Broken, Season: Equinox, House: Spiking,
			Fault: f, Battery: followingIf(j%2 == 0), Allowance: al})
	}
	// Appended classes: only ever added at the end.
	out = append(out,
		Class{Name: "battery-no-yield", Sky: Broken, Season: Summer, House: Steady, Battery: BatteryFixed, Allowance: SurplusOnly},
		Class{Name: "meter-battery-stale", Sky: Clear, Season: Equinox, House: Spiking, Fault: Stale, FaultTarget: BatteryReading,
			Battery: BatteryFollowing, Allowance: MinimumPower},
		Class{Name: "battery-shared-rank", Sky: Clear, Season: Summer, House: Steady, Battery: BatteryFollowing, Allowance: SurplusOnly,
			BatteryPolicy: SharedRank},
		Class{Name: "battery-kept-off", Sky: Clear, Season: Equinox, House: Steady, Battery: BatteryFollowing, Allowance: MinimumPower,
			BatteryPolicy: KeptOff})
	return out
}

func followingIf(b bool) BatteryKind {
	if b {
		return BatteryFollowing
	}
	return NoBattery
}

// Event is a stretch of a condition: when it begins (seconds from the start of
// the day), how long it lasts, and how big it is (percent of solar generation
// lost for a cloud, watts for a house load).
type Event struct{ StartS, DurS, Size int }

// Fault is a stretch in which the site meter delivers a fault. LagS is how
// long before its receipt a late reading was taken, zero for other kinds.
type Fault struct {
	Kind         FaultKind
	StartS, DurS int
	LagS         int
	Target       FaultTarget
}

// Visit is a stretch in which the load is available (for example a vehicle is
// plugged in).
type Visit struct{ ArriveS, DepartS int }

// Scenario is one day's conditions, integers only.
type Scenario struct {
	Class     string
	Seed      uint64
	Sky       Sky
	House     House
	Allowance Allowance
	// BatteryPolicy is what the standing policy says of the battery.
	BatteryPolicy BatteryPolicy

	DayOfYear int
	SunriseS  int // seconds from the start of the day
	SunsetS   int
	PeakW     int // solar generation at noon under a clear sky
	SkyPct    int // percent of generation a steady sky leaves: 100 clear

	Clouds []Event // Size: percent of generation lost

	HouseBaseW  int
	HouseEvents []Event // Size: watts added
	// The cycling load: CycleW added for CycleOnS of every CyclePeriodS from
	// CycleFromS; all zero unless the house load cycles.
	CycleW, CycleOnS, CyclePeriodS, CycleFromS int

	// BatteryKind is the kind of battery; BatteryChargeW is the most it
	// charges at, and BatteryDischargeW the most it discharges at, zero for a
	// site without a battery and for a battery that never discharges.
	BatteryKind                       BatteryKind
	BatteryChargeW, BatteryDischargeW int

	Faults []Fault
	Visits []Visit
}

// Generate is the scenario of an identifier `<class>/<seed>`.
func Generate(id string) (Scenario, error) {
	name, seedText, ok := strings.Cut(id, "/")
	if !ok {
		return Scenario{}, fmt.Errorf("scenario %q is not <class>/<seed>", id)
	}
	seed, err := strconv.ParseUint(seedText, 10, 64)
	if err != nil {
		return Scenario{}, fmt.Errorf("scenario %q: seed %q is not a whole number", id, seedText)
	}
	for _, c := range Classes() {
		if c.Name == name {
			return build(c, seed), nil
		}
	}
	return Scenario{}, fmt.Errorf("scenario %q: no condition class %q", id, name)
}

// ID is the scenario's identifier.
func (s Scenario) ID() string { return s.Class + "/" + strconv.FormatUint(s.Seed, 10) }

func build(c Class, seed uint64) Scenario {
	// the seed is mixed with the class so two classes at one seed differ
	r := &rng{s: seed}
	for _, b := range []byte(c.Name) {
		r.s = r.s*31 + uint64(b)
	}
	r.next()
	s := Scenario{Class: c.Name, Seed: seed, Sky: c.Sky, House: c.House, Allowance: c.Allowance, BatteryPolicy: c.BatteryPolicy}

	base := map[Season]int{Winter: 355, Equinox: 80, Summer: 172}[c.Season]
	s.DayOfYear = base + r.between(-7, 7)
	// distance from midsummer, in days, sets the day's length and strength
	d := s.DayOfYear - 172
	if d < 0 {
		d = -d
	}
	if d > 182 {
		d = 365 - d
	}
	dayLen := 59400 - d*(59400-27900)/182
	s.SunriseS = 43200 - dayLen/2
	s.SunsetS = 43200 + dayLen/2
	s.PeakW = 6000 - d*4200/182 + r.between(-300, 300)
	switch c.Sky {
	case Clear:
		s.SkyPct = 100
	case Broken:
		s.SkyPct = r.between(80, 95)
	case Overcast:
		s.SkyPct = r.between(15, 30)
	}

	var n, sizeLo, sizeHi, durLo, durHi, gapLo, gapHi int
	switch c.Sky {
	case Clear:
		n, sizeLo, sizeHi, durLo, durHi, gapLo, gapHi = 3, 5, 15, 60, 300, 1800, 7200
	case Broken:
		n, sizeLo, sizeHi, durLo, durHi, gapLo, gapHi = r.between(10, 20), 30, 85, 30, 900, 60, 1800
	case Overcast:
		n, sizeLo, sizeHi, durLo, durHi, gapLo, gapHi = r.between(4, 8), 10, 40, 120, 1200, 300, 3600
	}
	s.Clouds = events(r, n, s.SunriseS, s.SunsetS, sizeLo, sizeHi, durLo, durHi, gapLo, gapHi)

	s.HouseBaseW = r.between(250, 700)
	switch c.House {
	case Steady:
		s.HouseEvents = events(r, r.between(4, 8), 0, 86400, 1200, 2600, 60, 300, 1200, 10800)
	case Spiking:
		s.HouseEvents = events(r, r.between(20, 40), 0, 86400, 500, 4200, 5, 180, 120, 3600)
	case Cycling:
		s.CycleW = r.between(1500, 2500)
		s.CyclePeriodS = r.between(600, 1200)
		s.CycleOnS = r.between(s.CyclePeriodS/4, s.CyclePeriodS/2)
		s.CycleFromS = s.SunriseS + r.between(0, 7200)
	}

	s.BatteryKind = c.Battery
	switch c.Battery {
	case BatteryFollowing:
		s.BatteryChargeW = r.between(2500, 5000)
		s.BatteryDischargeW = r.between(2500, 5000)
	case BatteryFixed:
		s.BatteryChargeW = r.between(1000, 2000)
	}
	if c.Fault != "" {
		s.Faults = faults(r, c.Fault, s.SunriseS, s.SunsetS)
		for i := range s.Faults {
			s.Faults[i].Target = c.FaultTarget
		}
	}
	s.Visits = visits(r)
	switch c.BatteryPolicy {
	case SharedRank:
		// the load is there for the whole of the sun, so the rank is shared in it
		s.Visits = []Visit{{ArriveS: s.SunriseS, DepartS: s.SunsetS}}
	case KeptOff:
		// the load is there from the sun's first hours through the evening, when
		// the battery covers the house
		s.Visits = []Visit{{ArriveS: s.SunriseS, DepartS: 86100}}
	}
	return s
}

// events lays n events between lo and hi seconds, in order, each differing
// from the one before in size, duration and the gap before it.
func events(r *rng, n, lo, hi, sizeLo, sizeHi, durLo, durHi, gapLo, gapHi int) []Event {
	var out []Event
	at := lo
	var prev Event
	prevGap := -1
	for i := 0; i < n; i++ {
		gap := r.differing(gapLo, gapHi, prevGap)
		dur := r.differing(durLo, durHi, prev.DurS)
		size := r.differing(sizeLo, sizeHi, prev.Size)
		if at+gap+dur > hi {
			break
		}
		e := Event{StartS: at + gap, DurS: dur, Size: size}
		out = append(out, e)
		at, prev, prevGap = e.StartS+e.DurS, e, gap
	}
	return out
}

func faults(r *rng, k FaultKind, lo, hi int) []Fault {
	var out []Fault
	at := lo
	prevGap, prevDur := -1, -1
	for n := r.between(3, 6); n > 0; n-- {
		gap := r.differing(900, 5400, prevGap)
		dur := r.differing(120, 900, prevDur)
		if at+gap+dur > hi {
			break
		}
		f := Fault{Kind: k, StartS: at + gap, DurS: dur}
		if k == Late {
			f.LagS = r.between(120, 600)
		}
		out = append(out, f)
		at, prevGap, prevDur = f.StartS+f.DurS, gap, dur
	}
	return out
}

// visits is one to three stretches, in order and apart, in which the load is
// available, each inside its own third of the day.
func visits(r *rng) []Visit {
	var out []Visit
	for i := 0; i < 3; i++ {
		if i > 0 && r.between(0, 2) == 0 {
			continue
		}
		base := i * 28800
		a := base + r.between(0, 7200)
		out = append(out, Visit{ArriveS: a, DepartS: a + r.between(3600, 18000)})
	}
	return out
}

// Canonical is the scenario's canonical serialisation: one `key=value` line
// for each field in a fixed order, integers in decimal, so it is the same
// bytes on every run and platform.
func (s Scenario) Canonical() []byte {
	var b strings.Builder
	line := func(k string, v ...any) {
		b.WriteString(k)
		b.WriteByte('=')
		for i, x := range v {
			if i > 0 {
				b.WriteByte(',')
			}
			fmt.Fprint(&b, x)
		}
		b.WriteByte('\n')
	}
	line("class", s.Class)
	line("seed", s.Seed)
	line("sky", s.Sky)
	line("house", s.House)
	line("allowance", s.Allowance)
	line("day", s.DayOfYear)
	line("sun", s.SunriseS, s.SunsetS)
	line("peak", s.PeakW)
	line("skypct", s.SkyPct)
	for _, e := range s.Clouds {
		line("cloud", e.StartS, e.DurS, e.Size)
	}
	line("housebase", s.HouseBaseW)
	for _, e := range s.HouseEvents {
		line("houseevent", e.StartS, e.DurS, e.Size)
	}
	line("cycle", s.CycleW, s.CycleOnS, s.CyclePeriodS, s.CycleFromS)
	line("battery", s.BatteryChargeW, s.BatteryDischargeW)
	// Only a battery that is not the default kind says its kind, so a scenario
	// of the earlier classes serialises as it always did.
	if s.BatteryKind == BatteryFixed {
		line("batterykind", s.BatteryKind)
	}
	if s.BatteryPolicy != NoBatteryPolicy {
		line("batterypolicy", s.BatteryPolicy)
	}
	for _, f := range s.Faults {
		if f.Target != AllReadings {
			line("fault", f.Kind, f.StartS, f.DurS, f.LagS, f.Target)
			continue
		}
		line("fault", f.Kind, f.StartS, f.DurS, f.LagS)
	}
	for _, v := range s.Visits {
		line("visit", v.ArriveS, v.DepartS)
	}
	return []byte(b.String())
}

// Digest is the hex SHA-256 of the canonical serialisation.
func (s Scenario) Digest() string {
	h := sha256.Sum256(s.Canonical())
	return hex.EncodeToString(h[:])
}
