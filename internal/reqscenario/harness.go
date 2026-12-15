// Package reqscenario is the requirement-scenario harness
// (DEC-REQUIREMENT-SCENARIO-HARNESS): black-box scenarios that prove one
// clause of a requirement through the boundary of the decision, with
// positive, near-miss and boundary cases (DEC-VERIFICATION-LEVELS).
//
// A scenario is written against this package's own small vocabulary and
// names nothing of the decision core: readings in (surplus, availability, the
// site meter and its source clock, the load's own meter), the command the
// load actually receives after the command gate out, with the binding that
// decided, the conditions and the run state it reports. Every step of every
// scenario passes the independent safety check, the configuration is built
// from a synthetic installation through the real configuration path, and
// every threshold a scenario judges is read from it ([Rig.Params]), never
// written as a literal. The one file adapter.go maps the vocabulary to the
// core, the load interface, the loop and the one simulated site; a restructure
// of the core edits only it. Scenario files live in this package's external
// test package and the import guard (import_guard_test.go) fails when one
// imports anything but this package and the standard library.
//
// Vocabulary:
//
//	New(t, Setup)            a rig: one load on the one simulated site, virtual time
//	Setup                    tuning values, the load's behaviour, the site meter cadence, whether a restart keeps its state
//	Rig.Epoch()              the virtual time the rig began at
//	Rig.Params()             the thresholds read from the configuration
//	Rig.SetSurplus(w)        the surplus the site would have with the load off
//	Rig.Run(d)               advance virtual time, the site meter delivering on its cadence
//	Rig.Plug(bool)           the load is available or not
//	Rig.SiteSilent(bool)     the site meter reports itself available and sends nothing
//	Rig.SourceClockOffset(d) the site meter's own clock is wrong by d
//	Rig.Cap/Refuse/StopByItself/Ignore/SilenceLoadMeter  how the closed-loop load misbehaves
//	Rig.Restart()            the system restarts; its state is lost or persisted as Setup declares
//	Rig.StateSaved()         a state record has been written to the installation's declared state directory
//	Rig.EnergyWh()           the energy accounted to the loads in total, kept only where state persists
//	Rig.Delivered()          every command the load received after the gate
//	Rig.LevelW()             the level the load is commanded at now, zero for off
//	Rig.Binding()            the constraint that set the latest decision; Rig.Decisions() every one
//	Rig.Changes()            the commands that changed the level, in order
//	Rig.Conditions()         the conditions reported
//	Sequence(seed, n)        a seeded input sequence; Rig.Play applies it
//
// Case-table convention: a clause is one test function holding a table of
// cases named "positive", "near-miss" and "boundary"; each case builds a rig
// with its setup, drives it, and asserts only what its criterion states
// through the outputs above. A threshold's boundary case is built from the
// value in Params, one step either side of it, which pins whether the
// threshold itself counts. A scenario cites the requirement, obligation or
// journey criterion it proves in its trace comment, never a delivery node.
package reqscenario

import "time"

// Setup is what a rig is built from.
type Setup struct {
	// Tuning places values in the installation's tuning section, by their
	// keys in the tuning record.
	Tuning map[string]string
	// Load is how the closed-loop load follows its commands and measures itself.
	Load LoadModel
	// MeterEvery is how often the site meter delivers; zero is ten seconds.
	MeterEvery time.Duration
	// Persist makes a restart keep what the installation persists in its
	// declared state directory; without it the directory is lost with the
	// restart.
	Persist bool
	// Unplugged starts the load unavailable.
	Unplugged bool
}

// LoadModel is how the closed-loop load follows and measures.
type LoadModel struct {
	// FollowLag is how long after a command its draw takes to reach it.
	FollowLag time.Duration
	// MeterEvery and MeterOffset set the cadence of its own meter and how long
	// after each multiple of it a reading is taken; zero reads at each report.
	MeterEvery, MeterOffset time.Duration
	// SelfW is what it draws on its own while commanded off.
	SelfW float64
}

// Params are the thresholds the configuration gives the decision.
type Params struct {
	// LoadFreshness is how old a measurement of the load's own draw may be and
	// still be fresh; EvidenceMin the least time a rise needs its evidence for.
	LoadFreshness, EvidenceMin time.Duration
	// RiseEvidence is how long surplus must be sustained for a rise of the
	// given size.
	RiseEvidence func(riseW float64) time.Duration
	// FloorW is the load's lowest running power and MaxW its highest.
	FloorW, MaxW float64
	// StepW is the resolution the load is commanded in.
	StepW float64
	// StartTime is how long surplus must sustain the floor before a start.
	StartTime time.Duration
	// SiteFreshness is how old a site measurement may be and still be fresh;
	// GapBound the longest gap between consecutive fresh site measurements a
	// run of surplus survives.
	SiteFreshness, GapBound time.Duration
	// ResponseTime is how long after a change the load's draw may take to follow.
	ResponseTime time.Duration
	// ExportMarginW is the surplus left unused below every level, and
	// HysteresisW how far above a new level evidence must be.
	ExportMarginW, HysteresisW float64
	// ToleranceW is how far below its command the load may draw and count as
	// drawing it; HeadroomW how far above its draw an under-drawing load is
	// offered; UnderdrawTime how long it must under-draw before that.
	ToleranceW, HeadroomW float64
	UnderdrawTime         time.Duration
}

// Delivery is one command the load received after the command gate.
type Delivery struct {
	At time.Time
	// W is the level in watts, zero for off. Kept is a command that leaves
	// the load's level as it is.
	W    float64
	Kept bool
}

// Decided is one decision taken: when, and the binding that set it.
type Decided struct {
	At      time.Time
	Binding string
}

// Input is one step of a seeded sequence: after Dwell, the surplus becomes
// SurplusW, the load's availability is Plugged, and the site meter is
// Silent while it lasts.
type Input struct {
	Dwell    time.Duration
	SurplusW float64
	Plugged  bool
	Silent   bool
}
