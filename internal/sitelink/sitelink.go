// Package sitelink is the site's measurements as the broker delivers them:
// the source of the site's measurements the load interface reads
// ([load.SiteSource]). Each measurement the installation configuration binds
// to a broker topic (the site's grid power, a declared battery's power and
// optional state of charge, its optional solar generation, and the draw of a
// load whose device does not report its own) is read
// through the one value binding ([binding.Read]), stamped with its arrival
// time on the injected clock, and the control loop is told it arrived
// (DEC-SITE-MEASUREMENTS-FROM-THE-BROKER, REQ-DECISION-TIMING-001.C1).
//
// It judges nothing: a reading's freshness is the decision core's rule alone,
// from its arrival time and whether the broker marked it replayed.
package sitelink

import (
	"sync"

	"github.com/Resident-X/solcharge/internal/binding"
	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// role is one measurement read from a topic: which one, and its binding.
type role struct {
	kind roleKind
	load string // the load whose draw it is
	b    config.Binding
}

type roleKind int

const (
	grid roleKind = iota
	solar
	battery
	soc
	draw
)

// Site is the site's measurements as they arrive from the broker.
type Site struct {
	clock clock.Clock
	roles map[string][]role // by topic
	// policy is the standing policy in force, which the owner can change
	// while the system runs; the site link follows it
	// (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
	policy *config.PolicyBook

	mu      sync.Mutex
	grid    site.Reading
	solar   site.Reading
	battery site.Reading
	soc     site.Reading
	draws   map[string]site.Reading
	arrived func()
}

// New is the site's measurements for an installation, on the clock every
// arrival is stamped by.
func New(inst *config.Installation, clk clock.Clock) *Site {
	s := &Site{clock: clk, roles: map[string][]role{}, draws: map[string]site.Reading{}, policy: config.NewPolicyBook(inst.Policy())}
	st := inst.Site()
	s.add(st.Grid, role{kind: grid})
	s.add(st.Solar, role{kind: solar})
	s.add(st.Battery, role{kind: battery})
	s.add(st.BatterySoC, role{kind: soc})
	for _, l := range inst.Loads() {
		s.add(l.Draw, role{kind: draw, load: l.Name})
	}
	return s
}

func (s *Site) add(b config.Binding, r role) {
	if b.Topic == "" {
		return
	}
	r.b = b
	s.roles[b.Topic] = append(s.roles[b.Topic], r)
}

// Topics are the broker topics the measurements are read from.
func (s *Site) Topics() []string {
	ts := make([]string, 0, len(s.roles))
	for t := range s.roles {
		ts = append(ts, t)
	}
	return ts
}

// OnArrival sets what is told each time a measurement arrives: the control
// loop, which decides on it at once.
func (s *Site) OnArrival(f func()) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.arrived = f
}

// Receive takes one message from the broker's intake: each measurement bound
// to its topic is read from it, received now, replacing the one before, and
// the control loop is told. A message on a topic nothing is bound to is
// ignored.
func (s *Site) Receive(m broker.Message) {
	rs := s.roles[m.Topic]
	if len(rs) == 0 {
		return
	}
	now := s.clock.Now()
	s.mu.Lock()
	for _, r := range rs {
		rd := binding.Read(r.b, m.Payload, now, m.Replayed)
		switch r.kind {
		case grid:
			s.grid = rd
		case solar:
			s.solar = rd
		case battery:
			s.battery = rd
		case soc:
			s.soc = rd
		case draw:
			s.draws[r.load] = rd
		}
	}
	arrived := s.arrived
	s.mu.Unlock()
	if arrived != nil {
		arrived()
	}
}

// Grid is the latest grid reading received; the zero reading before the first.
func (s *Site) Grid() site.Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.grid
}

// PV is the latest solar generation reading received; the zero reading before
// the first or where none is bound.
func (s *Site) PV() site.Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.solar
}

// Draw is the latest draw reading received for the named load, and whether
// its draw is read from the broker at all.
func (s *Site) Draw(name string) (site.Reading, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, rs := range s.roles {
		for _, r := range rs {
			if r.kind == draw && r.load == name {
				return s.draws[name], true
			}
		}
	}
	return site.Reading{}, false
}

// FollowPolicy has the site link read the standing policy from the book, so a
// change the owner makes governs from the next decision.
func (s *Site) FollowPolicy(b *config.PolicyBook) {
	s.mu.Lock()
	s.policy = b
	s.mu.Unlock()
}

// PeakCapW is the standing policy's peak-import cap in force, zero for none
// (JRN-SET-POLICY-001.C4).
func (s *Site) PeakCapW() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policy.Get().PeakImportCapW
}

// Battery is the latest reading of a declared battery's power received; the
// zero reading before the first or where none is bound.
func (s *Site) Battery() site.Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.battery
}

// SoC is the latest reading of a declared battery's state of charge
// received; the zero reading before the first or where none is bound.
func (s *Site) SoC() site.Reading {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.soc
}

// BatteryThreshold is the battery's entry in the standing policy in force,
// unset where the policy sets none
// (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
func (s *Site) BatteryThreshold() site.Threshold {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.policy.Get().Battery.Threshold()
}
