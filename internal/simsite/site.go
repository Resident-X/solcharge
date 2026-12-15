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
	// follow is set for a battery run by its own controller
	// ([Site.SetBatteryFollowing]), with the most it charges and discharges
	// at; batLatest is the battery meter's latest delivered reading.
	follow              bool
	chargeW, dischargeW float64
	batLatest           site.Reading
	faults              []MeterFault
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
	}
	s.mu.Lock()
	s.latest, s.batLatest = r, bat
	s.mu.Unlock()
	return r, true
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
	defer s.mu.Unlock()
	return s.latest
}

// PV is the latest solar generation reading the site delivered: none, as the
// simulated site has no solar meter.
func (s *Site) PV() site.Reading { return site.Reading{} }

// Battery is the latest reading of the site battery's power its meter
// delivered with the grid's ([Site.Measure]); the zero reading before the
// first.
func (s *Site) Battery() site.Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.batLatest
}

// SoC is the battery's state of charge as the site reads it: none, as the
// simulated battery has no state of charge.
func (s *Site) SoC() site.Reading { return site.Reading{} }

// BatteryThreshold is the standing policy's battery threshold: none.
func (s *Site) BatteryThreshold() site.Threshold { return site.Threshold{} }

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
