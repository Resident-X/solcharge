package simsite

import (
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
func (s *Site) SetBattery(p Profile) { s.set(&s.battery, p) }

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
	now := s.clock.Now()
	s.mu.Lock()
	house, solar, battery, devices := s.house, s.solar, s.battery, append([]Device(nil), s.devices...)
	s.mu.Unlock()
	w := house(now) - solar(now) - battery(now)
	for _, d := range devices {
		w += d.DrawW(now)
	}
	return w
}

// Reading is the site meter's grid reading now, as received now.
func (s *Site) Reading() site.Reading {
	return site.Reading{Value: s.GridW(), Received: s.clock.Now(), SourceTime: s.clock.Now(), SourceAvailable: true}
}

// Meter delivers a grid reading every interval, from one interval on, until
// the returned stop is called.
func (s *Site) Meter(every time.Duration, deliver func(site.Reading)) (stop func()) {
	var mu sync.Mutex
	stopped := false
	var t clock.Timer
	var tick func()
	tick = func() {
		deliver(s.Reading())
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
