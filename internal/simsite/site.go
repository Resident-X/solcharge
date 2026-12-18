package simsite

import (
	"math"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// Profile is a power in watts over time: configured as a constant or
// scripted.
type Profile func(time.Time) float64

// Constant is a profile that is always w.
func Constant(w float64) Profile { return func(time.Time) float64 { return w } }

// Device is a simulated device registered with the site: what it draws.
type Device interface {
	DrawW(now time.Time) float64
}

// Site is the simulated site.
type Site struct {
	clock clock.Clock

	mu      sync.Mutex
	house   Profile
	solar   Profile
	battery Profile
	devices []Device
	state   map[string]float64
	latest  site.Reading // the meter's latest delivered reading
	peakW   float64
	// threshold is the battery's entry in the standing policy's priority list.
	threshold site.Threshold
	// socPct is the battery's state of charge in percent where socSet.
	socPct float64
	socSet bool
	// socLatest is the state of charge the meter last delivered, and
	// socMetered is set while the fault schedule has a fault aimed at the
	// state of charge: the reading then ages with the meter's silence instead
	// of being stamped at each read.
	socLatest  site.Reading
	socMetered bool
	// follow is set for a battery run by its own controller
	// ([Site.SetBatteryFollowing]), with the most it charges and discharges
	// at; batLatest is the battery meter's latest delivered reading.
	follow              bool
	chargeW, dischargeW float64
	batLatest           site.Reading
	faults              []MeterFault
	// live, where set, is the real site the measurements are read from, with
	// gridBounds judging its grid reading
	// (REQ-LIVE-SIMULATION-001.C1).
	live       Real
	gridBounds site.Bounds
}

// Real is the real site's measurements as the site link delivers them: the
// measurements a live simulated site carries through, the grid reading with
// each simulated device's draw added.
type Real interface {
	Grid() site.Reading
	PV() site.Reading
	Battery() site.Reading
	SoC() site.Reading
	BatteryThreshold() site.Threshold
}

// SetLive makes the site a live base: its grid reading is the real site's
// measured grid power plus every registered device's draw, keeping the real
// reading's arrival, source time and replay mark, and stale whenever the real
// reading is stale by bounds (missing, old, replayed, non-numeric or out of its
// plausible range), even where the draw would bring the sum back into range;
// its solar, battery and state of charge are the real site's. The scripted house
// load, solar and meter are not used.
func (s *Site) SetLive(r Real, grid site.Bounds) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.live, s.gridBounds = r, grid
}

// Live reports whether the site is a live base ([Site.SetLive]).
func (s *Site) Live() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live != nil
}

// RealGrid is the real site's grid reading with no simulated draw in it: the
// live base's real reading, and the meter's own where the site is scripted.
func (s *Site) RealGrid() site.Reading {
	s.mu.Lock()
	live := s.live
	s.mu.Unlock()
	if live == nil {
		return s.Grid()
	}
	return live.Grid()
}

// combined is the real reading with the devices' draw added, the draw as it is
// at the moment of the read, on every call, so the grid and a load's draw are
// paired at the same instant; stale when the real reading is
// (DEC-ONE-SIMULATED-SITE, REQ-LIVE-SIMULATION-001.C1, .C5).
func (s *Site) combined(real Real, bounds site.Bounds, devices []Device, now time.Time) site.Reading {
	r := real.Grid()
	if !bounds.Fresh(r, now) {
		r.Value, r.SourceAvailable = math.NaN(), false
		return r
	}
	for _, d := range devices {
		r.Value += d.DrawW(now)
	}
	return r
}

// New is a simulated site on the given clock with no house load, solar
// generation, site battery or devices.
func New(c clock.Clock) *Site {
	return &Site{clock: c, house: Constant(0), solar: Constant(0), battery: Constant(0), state: map[string]float64{}}
}

// Clock is the site's clock.
func (s *Site) Clock() clock.Clock { return s.clock }

// SetHouse sets the house load.
func (s *Site) SetHouse(p Profile) { s.set(&s.house, p) }

// SetSolar sets the solar generation.
func (s *Site) SetSolar(p Profile) { s.set(&s.solar, p) }

// SetBattery sets the site battery's discharge: positive while it
// discharges, negative while it charges.
func (s *Site) SetBattery(p Profile) {
	s.mu.Lock()
	s.follow = false
	s.mu.Unlock()
	s.set(&s.battery, p)
}

// SetBatteryFollowing sets a site battery run by its own controller, as most
// are: it charges from what the site would otherwise export, up to chargeW,
// and discharges to cover what it would otherwise import, up to dischargeW,
// so the grid shows only what it cannot take or cover. It replaces any
// battery profile.
func (s *Site) SetBatteryFollowing(chargeW, dischargeW float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.follow, s.chargeW, s.dischargeW = true, chargeW, dischargeW
}

func (s *Site) set(field *Profile, p Profile) {
	s.mu.Lock()
	defer s.mu.Unlock()
	*field = p
}

// Register adds a simulated device, whose draw the site meter counts from
// then on.
func (s *Site) Register(d Device) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.devices = append(s.devices, d)
}

// SetState sets one item of the household state (for example whether a
// vehicle is connected, or its state of charge) from outside.
func (s *Site) SetState(name string, v float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.state[name] = v
}

// State is one item of the household state, and whether it is set.
func (s *Site) State(name string) (float64, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	v, ok := s.state[name]
	return v, ok
}

// GridW is the site meter's grid reading now, in watts, positive for import:
// the house load plus every simulated device's draw, less the solar
// generation and the site battery's discharge (a charging battery adds to
// import).
func (s *Site) GridW() float64 {
	g, _ := s.flows()
	return g
}

// BatteryW is the site battery's power now, positive while it discharges.
func (s *Site) BatteryW() float64 {
	_, b := s.flows()
	return b
}

// flows are the grid reading and the battery's power now.
func (s *Site) flows() (gridW, batteryW float64) { return s.flowsAt(s.clock.Now()) }

// flowsAt are the grid reading and the battery's power at now.
func (s *Site) flowsAt(now time.Time) (gridW, batteryW float64) {
	s.mu.Lock()
	house, solar, battery, devices := s.house, s.solar, s.battery, append([]Device(nil), s.devices...)
	follow, chargeW, dischargeW := s.follow, s.chargeW, s.dischargeW
	s.mu.Unlock()
	w := house(now) - solar(now)
	for _, d := range devices {
		w += d.DrawW(now)
	}
	b := battery(now)
	if follow {
		b = math.Max(-chargeW, math.Min(dischargeW, w))
	}
	return w - b, b
}

// Reading is the site meter's grid reading now, as received now.
func (s *Site) Reading() site.Reading {
	return site.Reading{Value: s.GridW(), Received: s.clock.Now(), SourceTime: s.clock.Now(), SourceAvailable: true}
}

// FaultKind is a kind of fault the site meter delivers in a [MeterFault].
type FaultKind int

const (
	// FaultSilent is a meter that delivers nothing, so its last reading ages.
	FaultSilent FaultKind = iota + 1
	// FaultMissing is a reading without a value, from a source that reports
	// itself unavailable.
	FaultMissing
	// FaultRepeated is the previous reading delivered again, with its own
	// source time.
	FaultRepeated
	// FaultImplausible is a reading whose value lies outside any plausible
	// range.
	FaultImplausible
	// FaultLate is a reading received after the time it was taken by the
	// fault's lag: its value is the site's as it was then.
	FaultLate
	// FaultReplayed is a reading the transport marks as buffered, retained or
	// replayed: it arrives now with the site's current value, flagged.
	FaultReplayed
)

// ImplausibleW is the value an implausible reading carries.
const ImplausibleW = 1e9

// FaultTarget is which of the meter's readings a [MeterFault] touches.
type FaultTarget int

const (
	// TargetAll faults the grid reading and the battery's alike.
	TargetAll FaultTarget = iota
	// TargetBattery faults the battery's reading alone: the grid reading is
	// delivered clean, fresh and on time throughout.
	TargetBattery
	// TargetSoC faults the battery's state of charge alone: the grid and
	// battery power readings are delivered clean, fresh and on time throughout.
	TargetSoC
)

// MeterFault is a stretch of time, from From until To, in which the meter
// delivers Kind of fault; Lag is how late a late reading is. Target is the
// reading it touches, both by default.
type MeterFault struct {
	Kind     FaultKind
	From, To time.Time
	Lag      time.Duration
	Target   FaultTarget
}

// SetMeterFaults sets the meter's fault schedule, replacing any earlier. A
// fault touches the grid reading and the battery's alike unless its Target
// names the battery's alone.
func (s *Site) SetMeterFaults(fs []MeterFault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.faults = append([]MeterFault(nil), fs...)
	s.socMetered = false
	for _, f := range fs {
		if f.Target == TargetSoC {
			s.socMetered = true
		}
	}
}

// Measure is the site meter delivering its grid reading now: it is recorded
// as the latest reading, which [Site.Grid] gives until the next. In a stretch
// of the fault schedule it delivers that fault instead; a silent meter
// delivers nothing and Measure gives the zero reading.
func (s *Site) Measure() site.Reading {
	r, _ := s.measure()
	return r
}

// measure is [Site.Measure], and whether the meter delivered at all.
func (s *Site) measure() (site.Reading, bool) {
	now := s.clock.Now()
	s.mu.Lock()
	var fault MeterFault
	for _, f := range s.faults {
		if !now.Before(f.From) && now.Before(f.To) {
			fault = f
			break
		}
	}
	prev, prevBat := s.latest, s.batLatest
	s.mu.Unlock()
	// A fault aimed at the state of charge touches that reading alone.
	socFault := MeterFault{}
	if fault.Target == TargetSoC {
		socFault, fault = fault, MeterFault{}
	}
	s.deliverSoC(now, fault, socFault)

	at := now
	if fault.Kind == FaultLate && fault.Target == TargetAll {
		at = now.Add(-fault.Lag)
	}
	g, b := s.flowsAt(at)
	r := site.Reading{Value: g, Received: now, SourceTime: at, SourceAvailable: true}
	bat := site.Reading{Value: b, Received: now, SourceTime: at, SourceAvailable: true}
	if fault.Kind == FaultLate && fault.Target == TargetBattery {
		// the battery's value is the site's as it was then; the grid's is now
		lateAt := now.Add(-fault.Lag)
		_, lb := s.flowsAt(lateAt)
		bat = site.Reading{Value: lb, Received: now, SourceTime: lateAt, SourceAvailable: true}
	}
	if fault.Target == TargetBattery {
		// the grid reading is clean: the fault is the battery's alone
		switch fault.Kind {
		case FaultSilent:
			bat = prevBat // nothing new from the battery: its last reading ages
		case FaultMissing:
			bat.Value, bat.SourceAvailable = math.NaN(), false
		case FaultRepeated:
			if !prevBat.Received.IsZero() {
				bat = prevBat
				bat.Received = now
			}
		case FaultImplausible:
			bat.Value = ImplausibleW
		case FaultReplayed:
			bat.Replayed = true
		}
		s.mu.Lock()
		s.latest, s.batLatest = r, bat
		s.mu.Unlock()
		return r, true
	}
	switch fault.Kind {
	case FaultSilent:
		return site.Reading{}, false
	case FaultMissing:
		r.Value, r.SourceAvailable = math.NaN(), false
		bat.Value, bat.SourceAvailable = math.NaN(), false
	case FaultRepeated:
		if prev.Received.IsZero() {
			return site.Reading{}, false
		}
		r, bat = prev, prevBat
		r.Received, bat.Received = now, now
	case FaultImplausible:
		r.Value, bat.Value = ImplausibleW, ImplausibleW
	case FaultReplayed:
		r.Replayed, bat.Replayed = true, true
	}
	s.mu.Lock()
	s.latest, s.batLatest = r, bat
	s.mu.Unlock()
	return r, true
}

// deliverSoC is the meter delivering the battery's state of charge with its
// other readings: stamped as received now, unless the meter is silent for it
// (or wholly), when the last delivered reading ages.
func (s *Site) deliverSoC(now time.Time, fault, socFault MeterFault) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.socSet || socFault.Kind == FaultSilent || fault.Kind == FaultSilent && fault.Target == TargetAll {
		return
	}
	s.socLatest = site.Reading{Value: s.socPct, Received: now, SourceAvailable: true}
}

// MeasureSourced is [Site.Measure] for a reading the source stamped with the
// given time, kept as the reading's source time; it is received now. A zero
// time means the source gave none: the reading is then not source-stamped. It
// delivers the reading as given and is not subject to the fault schedule.
func (s *Site) MeasureSourced(source time.Time) site.Reading {
	r := s.Reading() // received now; its source time is also now, replaced just below
	// A zero source time is a reading the source did not stamp: it claims no
	// source time, and so is never presented as stamped.
	r.SourceTime, r.SourceAvailable = source, !source.IsZero()
	b := site.Reading{Value: s.BatteryW(), Received: r.Received, SourceTime: source, SourceAvailable: !source.IsZero()}
	s.mu.Lock()
	s.latest, s.batLatest = r, b
	s.mu.Unlock()
	return r
}

// Grid is the latest grid reading the meter delivered, with the time it
// arrived; the zero reading before the first. It ages until the meter
// delivers again, so a meter gone quiet leaves it stale.
func (s *Site) Grid() site.Reading {
	s.mu.Lock()
	live, bounds, devices := s.live, s.gridBounds, append([]Device(nil), s.devices...)
	latest := s.latest
	s.mu.Unlock()
	if live != nil {
		return s.combined(live, bounds, devices, s.clock.Now())
	}
	return latest
}

// PV is the latest solar generation reading the site delivered: none, as the
// simulated site has no solar meter.
func (s *Site) PV() site.Reading {
	if live := s.liveBase(); live != nil {
		return live.PV()
	}
	return site.Reading{}
}

func (s *Site) liveBase() Real {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.live
}

// Battery is the latest reading of the site battery's power its meter
// delivered with the grid's ([Site.Measure]); the zero reading before the
// first.
func (s *Site) Battery() site.Reading {
	if live := s.liveBase(); live != nil {
		return live.Battery()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.batLatest
}

// SoC is the battery's state of charge as the site reads it: none until
// [Site.SetSoC], then the value set, received at each read.
func (s *Site) SoC() site.Reading {
	if live := s.liveBase(); live != nil {
		return live.SoC()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.socSet {
		return site.Reading{}
	}
	if s.socMetered {
		return s.socLatest
	}
	return site.Reading{Value: s.socPct, Received: s.clock.Now(), SourceAvailable: true}
}

// SetSoC sets the battery's state of charge in percent, reported fresh at
// every read.
func (s *Site) SetSoC(pct float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.socPct, s.socSet = pct, true
}

// BatteryThreshold is the battery's own entry in the standing policy's
// priority list as set by [Site.SetBatteryThreshold]: none until set.
func (s *Site) BatteryThreshold() site.Threshold {
	if live := s.liveBase(); live != nil {
		return live.BatteryThreshold()
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.threshold
}

// SetBatteryThreshold sets the battery's entry in the standing policy's
// priority list, as the installation configuration states it.
func (s *Site) SetBatteryThreshold(th site.Threshold) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.threshold = th
}

// Draw is a load's draw as the site reads it: never, as each simulated
// device's draw is reported by its own driver.
func (s *Site) Draw(string) (site.Reading, bool) { return site.Reading{}, false }

// SetPeakCap sets the standing policy's peak-import cap, zero for none.
func (s *Site) SetPeakCap(w float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.peakW = w
}

// PeakCapW is the standing policy's peak-import cap in force, zero for none.
func (s *Site) PeakCapW() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.peakW
}

// Meter delivers a grid reading every interval, recorded as the latest
// ([Site.Measure]), from one interval on, until the returned stop is called;
// a silent meter ([FaultSilent]) delivers none.
func (s *Site) Meter(every time.Duration, deliver func(site.Reading)) (stop func()) {
	var mu sync.Mutex
	stopped := false
	var t clock.Timer
	var tick func()
	tick = func() {
		if r, ok := s.measure(); ok {
			deliver(r)
		}
		mu.Lock()
		defer mu.Unlock()
		if !stopped {
			t = s.clock.AfterFunc(every, tick)
		}
	}
	mu.Lock()
	t = s.clock.AfterFunc(every, tick)
	mu.Unlock()
	return func() {
		mu.Lock()
		defer mu.Unlock()
		stopped = true
		t.Stop()
	}
}
