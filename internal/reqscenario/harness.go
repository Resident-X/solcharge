// Package reqscenario is the requirement-scenario harness
// (DEC-REQUIREMENT-SCENARIO-HARNESS): black-box scenarios that prove one
// clause of a requirement through the boundary of the decision, with
// positive, near-miss and boundary cases (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY).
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
//	Rig.SiteReplayed(bool)   the site meter's readings arrive marked buffered, retained or replayed
//	Rig.LoseLink(bool)       the link to the load goes away, so its last report ages
//	Rig.RenewLink()          the link is established again with no loss of reports, the fail-safe confirmed for the link before; Rig.ArmFailSafe() confirms it for this one
//	Rig.RestoreLoadMeter()   the load's meter reads again after SilenceLoadMeter
//	Setup.SiteHardLimitA     the site's hard limit in amps; Setup.LoadHardLimitA the load's own
//	Setup.SecondLoad         a second continuous load on the same site, beside a continuous or an on/off first; Rig.Second() its handle (SilenceMeter, Cap, Ignore, Delivered, Changes, LevelW, DrawW, Reason, Params)
//	Rig.Cap/Refuse/StopByItself/Ignore/SilenceLoadMeter  how the closed-loop load misbehaves
//	Rig.Restart()            the system restarts; its state is lost or persisted as Setup declares
//	Rig.StateSaved()         a state record has been written to the installation's declared state directory
//	Rig.EnergyWh()           the energy accounted to the loads in total, kept only where state persists
//	Rig.Delivered()          every command the load received after the gate
//	Rig.LevelW()             the level the load is commanded at now, zero for off
//	Rig.Binding()            the constraint that set the latest decision; Rig.Decisions() every one
//	Rig.Changes()            the commands that changed the level, in order
//	Rig.Conditions()         the conditions the load's driver reports
//	Rig.Shown()              the conditions the latest decision shows (idle, not responding, ...); Decided.Shown each decision's
//	Rig.Resumes()            when the load was sent a resume after the gate, apart from the routine refresh
//	Rig.Reports()            the observations the latest decision reports and does not apply; Decided.Reports each decision's
//	Rig.RequestStop()        a one-off request to stop the load; Rig.RequestForced(w) to run it at w; Rig.ClearRequest()
//	Rig.Observe(Observation) characteristics seen of the load at run time
//	Setup.Zone/Start         the site's time zone and the virtual time the rig begins at
//	Setup.ScheduledRuns/StandingDemands  the standing policy's wall-clock windows for the load
//	Setup.SecondDemands/SecondFirst      the second load's standing demands and whether they rank ahead of the first's
//	Setup.SecondScheduledRuns            the second load's scheduled forced runs
//	Setup.Share                          the two loads' first demands in one share group, with optional weights; Load.Account() the second load's accounts
//	Setup.Storage            instant, blocked, slow or failing state storage; Rig.StorageWrites() the writes begun, Rig.ReleaseStorage() lets a blocked one finish
//	Setup.Link               the home-automation view over a healthy, blocked, slow or failing link; Rig.LinkPublishes() the publishes tried
//	Setup.Recording          the site recorder over a healthy, unwritable, blocked or failing location; Rig.RecordingWrites() the writes begun, Rig.RecordingDropped() the lines dropped
//	Rig.PeakCap(w)           the standing policy's peak-import cap, zero for none
//	Load.PreviewForced(w, d) what the second load's forced run would run at, and the limit holding it, through the loop's preview
//	Setup.Battery            the site declares a battery, measured with the grid; Rig.SetBattery(w) its power, positive while it discharges
//	Setup.BatteryThresholdPct the battery's own priority entry, above the loads' demands, with a threshold at this state of charge
//	Setup.BatteryShareWeight the battery's entry in one share group with the first load's first demand, with this weight
//	Window.KeptOffBattery    a standing demand's battery setting: it may not draw from the battery while it discharges
//	Rig.SetSoC(pct)          the battery's state of charge, delivered with the site meter's readings
//	Rig.SilenceSoC(bool)     the site meter delivers the battery's state of charge no more, the rest clean
//	Rig.BatteryReplayed(bool) the battery's reading alone arrives marked buffered, retained or replayed
//	Rig.SilenceBattery(bool)the site meter delivers the battery's reading no more, the grid's clean
//	Rig.Fault(bool)          the load reports a fault
//	Rig.Accounts()           the energy accounts as of the latest decision; Rig.Snapshots() after each Run step
//	ReportedBindings()       the binding names the program reports
//	Rig.RestartWithValues(i, e)  a restart with the import and export values changed
//	Rig.Progress()/Progresses()  the demand the load serves as a decision showed it (target, delivered, deadline, latest start, urgent, overdue)
//	Rig.Outcomes()           the load's ended deadline occurrences, met, missed or stopped
//	Rig.RequestTarget(wh, by) a one-off target with a deadline, through the loop's request path
//	Load.RequestTarget(wh, by) the second load's one-off target, through the loop's request path
//	Rig.RequestForcedFor(w, d) a one-off forced run at w for d, through the loop's request path
//	Rig.AskForcedEnergy(w, wh) a one-off forced run at w until wh watt-hours are delivered, through the loop's request path
//	Rig.RegisterWh()         the load's energy register now; LoadModel.Yield the share of its draw the register counts
//	LoadModel.RegisterStepWh the register moves in whole steps, RegisterEvery and RegisterOnMovement report it that often or only when it moves; Rig.StickRegister(bool) its readings keep the value, Rig.QuietRegister(bool) they stop arriving, Rig.AgeRegister(d) each arrives d old, Rig.SetYield(y) its share of the draw changes, zero for none, Rig.GarbleRegister(bool) its readings are no number; Rig.CapLoad(w) the load draws no more than w, Rig.SetVoltage(v) it reports the voltage v, Rig.ReplaceDevice(id) it reports another device identity
//	Setup.ResponseTime       the load's response time as the installation states it
//	Rig.Alerts()             every alert the loop has raised for the load (DeadlineMissAlert: a deadline that will be missed)
//	Rig.RestartRegister()    the load's energy register restarts while it stays available, as a new device transaction does
//	Setup.StepA              the step in amps the load is commanded in
//	Setup.CautiousRateW      the load's cautious rate as the installation states it
//	Setup.ProgressUnit       the load's device type reports progress in a unit; Rig.ReportProgress(v), Rig.StaleProgress(), Rig.CommissionProgress(bool) (or Setup.Commissioned the real record) its reported progress and whether it passed commissioning; Rig.RequestLevel(start, goal, capacityWh) a one-off charge-level target; Rig.AlertShown(kind, from) the first decision showing an alert
//	Rig.Satisfy(bool)        the load reports itself satisfied
//	Setup.ImportLimitW       the site's import limit, a hard limit from the installation
//	Setup.Protections        the installation's tightening of the load's declared device protections
//	Setup.Alternative        the load's device type declares an alternative means of reducing its draw
//	Setup.Sessionless        the load's device type declares no sessions (with OnOff, an always-available on/off load)
//	Setup.OnOff              the load is an on/off load of a synthetic discrete device type; Load.ActualOnW what it really draws
//	Rig.Reason()             the plain-words reason of the latest decision
//	Rig.Sample()             the site and every load as they stand now, with what the loop reported of each at its latest decision
//	Rig.DropLink()/RestoreLink()  the link to the load and its meter go, and come back new with the fail-safe confirmed; Load has them too, with Plug, SetYield and AskForced
//	Rig.ReverseOrder()/SetPolicyCap(w)  the standing policy changed while running, applied as the program applies it
//	SequenceWithRestarts     a seeded input sequence that also restarts the system and requests stops and forced runs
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
	// Protections are the installation's tightening of the load's declared
	// device protections, by their keys in the installation's protections
	// section (min_on, min_off, max_stops, stop_period).
	Protections map[string]string
	// ImportLimitW is the site's import limit in watts, a hard limit set in
	// the installation; the default is none.
	ImportLimitW string
	// SiteHardLimitA, where set, is the site's hard limit in amps, in place
	// of the template's.
	SiteHardLimitA string
	// LoadHardLimitA, where set, is the load's own hard limit in amps, in
	// place of the template's.
	LoadHardLimitA string
	// StepA, where set, is the step in amps the first load is commanded in.
	StepA string
	// Alternative makes the load's device type declare an alternative means
	// of reducing its draw, which draws Load.AlternativeW once engaged;
	// Sessionless that it declares no sessions (alone or with OnOff, which
	// then declares itself always available). Either is a synthetic device
	// type registered for the scenarios and read through the installation's
	// real parse.
	Alternative, Sessionless bool
	// Battery declares a site battery in the installation, run by its own
	// controller and only measured: the site meter delivers its power beside
	// the grid's.
	Battery bool
	// BatteryThresholdPct, above zero, gives the battery its own entry in the
	// standing policy's priority list with a threshold at that state of
	// charge in percent, ranked above every demand of the loads, so the loads
	// are ranked below it. The site then declares the battery's state of
	// charge, which a threshold is judged against. It needs Battery and the
	// scenario's standing demands.
	BatteryThresholdPct float64
	// BatteryShareWeight, above zero, puts the battery's entry in one share
	// group with the first load's first standing demand (weight 1) instead of
	// above the demands, so the battery holds a rank beside the load with
	// this weight. It needs BatteryThresholdPct and a standing demand.
	BatteryShareWeight float64
	// ProgressUnit makes the load's device type report its progress towards a
	// target in that unit ("percent" or "kWh"), a synthetic device type read
	// through the installation's real parse; the load's progress input then
	// counts as commissioned until [Rig.CommissionProgress] says otherwise.
	ProgressUnit string
	// Commissioned replaces the rig's stand-in commissioning record with the
	// real one, holding a passed check of the load whose progress check
	// "reached" its target or was skipped because a limit held the sweep back
	// ("unreached"); it needs ProgressUnit.
	Commissioned string
	// OnOff makes the load an on/off load: a synthetic discrete device type
	// registered for the scenarios, declaring its on draw (2000 W) and device
	// protections, read through the installation's real parse. The load's
	// real on draw is Load.ActualOnW where that is set.
	OnOff bool
	// OnDrawW, where set, is the installation's own statement of the on/off
	// load's on draw in watts, overriding the device type's declared one in
	// either direction.
	OnDrawW string
	// SecondLoad adds a second continuous charger on the same site, declared
	// through the installation beside the first (a continuous charger, or the
	// on/off load of Setup.OnOff): surplus-only and ranked after it, with no
	// standing policy of its own. The first may carry Setup.StandingDemands,
	// which rank it above the second. Rig.Second() is its handle; the
	// rig's own verbs keep meaning the first load.
	SecondLoad bool
	// ResponseTime, where set, is the load's response time as the installation
	// states it (a duration), in place of its device type's declared one.
	ResponseTime string
	// ImportValue and ExportValue are the installation's value of a
	// kilowatt-hour imported and exported; the defaults are the template's.
	ImportValue, ExportValue string
	// Zone is the site's time zone as the installation names it (an IANA
	// name); empty is UTC. Start is the virtual time the rig begins at; zero
	// is the harness's default.
	Zone  string
	Start time.Time
	// ScheduledRuns are the standing policy's scheduled forced runs for the
	// load, and StandingDemands its standing demands (PowerW the minimum
	// power; the demand may carry a TargetKWh), rendered through the installation's real parse.
	ScheduledRuns, StandingDemands []Window
	// RunsFirst ranks the load's scheduled forced runs ahead of its standing
	// demands in the standing policy's priority order, so a run governs the
	// load beside a live demand; the default lists demands first.
	RunsFirst bool
	// SecondOnOff makes the second load (Setup.SecondLoad needed) an on/off load
	// of the synthetic discrete device type beside a continuous first, and
	// SecondOnDrawW is the installation's own statement of its on draw in
	// watts, so it can be set below the first's floor.
	SecondOnOff   bool
	SecondOnDrawW string
	// ShareGroup puts the first load's standing demands and the second's
	// (Setup.SecondDemands) in one share group, so the two hold one rank
	// together; every demand of both is a member.
	ShareGroup bool
	// SecondDemands are the second load's standing demands (Setup.SecondLoad
	// needed), and SecondFirst puts them ahead of the first load's in the
	// standing policy's priority order; the default order lists the first
	// load's demands first.
	SecondDemands []Window
	SecondFirst   bool
	// SecondBetween puts the second load's standing demands between the first
	// load's first demand and the rest of its demands, so one load's demands
	// rank either side of the other's (it overrides SecondFirst).
	SecondBetween bool
	// SecondScheduledRuns are the standing policy's scheduled forced runs for
	// the second load (Setup.SecondLoad needed), listed as the first's are.
	SecondScheduledRuns []Window
	// SecondCautiousRateW is CautiousRateW for the second load.
	SecondCautiousRateW string
	// Share, where set, puts the first demand of each load (Setup.StandingDemands
	// and Setup.SecondDemands) in one share group, so the two hold one rank;
	// each member carries its weight, zero for none.
	Share *Share
	// Storage is how the system's state storage behaves: instant (the zero
	// value), blocked, slow (each write takes StorageDelay of virtual time)
	// or failing. A blocked or slow write is released at the rig's cleanup,
	// before the loop stops.
	Storage      Storage
	StorageDelay time.Duration
	// Link is the home-automation link the system publishes its view over:
	// none (the zero value: no view), healthy (every publish succeeds at
	// once), blocked, slow (each publish takes LinkDelay of virtual time) or
	// failing. The view is handed every decision as the program hands it. A
	// blocked or slow publish is released at the rig's cleanup.
	Link      Link
	LinkDelay time.Duration
	// CautiousRateW, where set, is the load's cautious rate in watts as the
	// installation states it: the rate its time to target is predicted at until
	// its own is known, in place of its lowest running power.
	CautiousRateW string
	// Recording is the site recorder's recording location: none (the zero
	// value: nothing recorded), healthy, unwritable, blocked (each write waits
	// until the rig's cleanup) or failing (every write fails). The recorder is
	// handed every decision beside the view, as the program hands it.
	Recording Recording
}

// Share is the weights of the two loads' demands in one share group.
type Share struct{ FirstWeight, SecondWeight float64 }

// Energy is energy in watt-hours in the three classes load-caused import is
// reported in.
type Energy struct{ SolarWh, IntendedWh, UnintendedWh float64 }

// Sum is the energy of all three classes.
func (e Energy) Sum() float64 { return e.SolarWh + e.IntendedWh + e.UnintendedWh }

// CostParts is money in the components it is reported in.
type CostParts struct{ IntendedImport, UnintendedImport, Solar float64 }

// Account is one load's or the site's energy, cost and losses, for the local
// day so far and in total. The By maps are keyed by binding name.
type Account struct {
	Today, Total         Energy
	TodayCost, TotalCost CostParts
	TodayMissedWh        float64
	TotalMissedWh        float64
	TodayUnintendedBy    map[string]float64
	TotalUnintendedBy    map[string]float64
	TodayMissedBy        map[string]float64
	TotalMissedBy        map[string]float64
}

// SessionRecord is one session's energy by class and its cost; End is zero
// while it is open.
type SessionRecord struct {
	Start, End time.Time
	Energy     Energy
	Cost       CostParts
}

// Accounts are the energy accounts as of a decision, with what the site meter
// last reported beside them.
type Accounts struct {
	At         time.Time
	Load, Site Account
	// Open is the load's session in progress, nil when none; Ended are its
	// ended sessions, the latest last.
	Open  *SessionRecord
	Ended []SessionRecord
	// SiteImportW and SiteExportW are the site meter's latest reported grid
	// import and export; LoadDrawW is what the load truly draws.
	SiteImportW, SiteExportW, LoadDrawW float64
}

// Window is a standing entry's wall-clock window: on Days (mon to sun), from
// From to Until (hh:mm) in the site's zone, at PowerW.
type Window struct {
	Days        []string
	From, Until string
	PowerW      float64
	// TargetKWh, above zero, is a standing demand's energy target in kWh.
	TargetKWh float64
	// EnergyKWh, above zero, bounds a scheduled forced run by the energy it
	// draws in each occurrence.
	EnergyKWh float64
	// Deadline, where set (hh:mm), is a standing demand's local time to reach
	// the target by.
	Deadline string
	// KeptOffBattery is a standing demand's battery setting on a site with a
	// battery: set, it may not draw from the battery while it discharges;
	// unset, it may.
	KeptOffBattery bool
}

// Storage is how the state storage behaves.
type Storage int

const (
	// StorageInstant writes at once, as the program does.
	StorageInstant Storage = iota
	// StorageBlocked never completes a write until released.
	StorageBlocked
	// StorageSlow completes each write only after Setup.StorageDelay of
	// virtual time.
	StorageSlow
	// StorageFailing fails every write.
	StorageFailing
)

// Link is how the home-automation link behaves.
type Link int

const (
	// LinkNone is no home-automation view at all.
	LinkNone Link = iota
	// LinkHealthy publishes every message at once.
	LinkHealthy
	// LinkBlocked never completes a publish until the rig's cleanup.
	LinkBlocked
	// LinkSlow completes each publish only after Setup.LinkDelay of virtual
	// time.
	LinkSlow
	// LinkFailing fails every publish.
	LinkFailing
)

// Recording is how the site recorder's recording location behaves.
type Recording int

const (
	// RecordingNone records nothing.
	RecordingNone Recording = iota
	// RecordingHealthy writes every line to the location at once.
	RecordingHealthy
	// RecordingUnwritable is a location that cannot be written: a regular
	// file where the location's directory should be.
	RecordingUnwritable
	// RecordingBlocked never completes a write until the rig's cleanup.
	RecordingBlocked
	// RecordingFailing fails every write.
	RecordingFailing
)

// Observation is what is seen of the load at run time; a zero field is not
// observed.
type Observation struct {
	// StepW is the resolution the load applies its commands at, MaxW the most
	// it was seen to draw, ResponseTime how soon it was seen to follow a
	// change and DrawScale the ratio of its true draw to its own reading.
	StepW, MaxW  float64
	ResponseTime time.Duration
	DrawScale    float64
}

// Reported is one observation a decision reports and does not apply.
type Reported struct {
	What                 string
	Observed, Configured float64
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
	// DipAfter and DipFor make its meter read nothing drawn for DipFor from
	// DipAfter after the start, whatever it is commanded.
	DipAfter, DipFor time.Duration
	// AlternativeW is what it draws once its alternative means of reducing
	// its draw is engaged.
	AlternativeW float64
	// ActualOnW is what an on/off load really draws while it runs, whatever
	// on draw it declares; zero draws the declared one.
	ActualOnW float64
	// EnergyMeter makes each report of the load carry its cumulative energy.
	EnergyMeter bool
	// Yield is the share of the energy it draws that its energy register
	// counts as delivered; zero is all of it.
	Yield float64
	// RegisterStepWh makes the load's cumulative energy move only in whole
	// steps of this many watt-hours; zero moves continuously.
	RegisterStepWh float64
	// RegisterEvery makes the register be reported only that often, and
	// RegisterOnMovement only when it moves; see [loadtest.Behaviour].
	RegisterEvery      time.Duration
	RegisterOnMovement bool
}

// Params are the thresholds the configuration gives the decision.
type Params struct {
	// LoadFreshness is how old a measurement of the load's own draw may be and
	// still be fresh; EvidenceMin the least time a rise needs its evidence for.
	LoadFreshness, EvidenceMin time.Duration
	// StaleGrace is how long measurements may stay stale before a load whose
	// demand entitles less than its floor is stopped.
	StaleGrace time.Duration
	// RiseEvidence is how long surplus must be sustained for a rise of the
	// given size.
	RiseEvidence func(riseW float64) time.Duration
	// FloorW is the load's lowest running power and MaxW its highest.
	FloorW, MaxW float64
	// StepW is the resolution the load is commanded in.
	StepW float64
	// StartTime is how long surplus must sustain the floor before a start.
	StartTime time.Duration
	// BatteryDischargingW is the power in watts the battery's reading must
	// exceed for it to be discharging; BatteryFreshness and SoCFreshness how
	// old its power and its state of charge may be and still be fresh;
	// BatteryThresholdPct the state of charge in percent its entry's
	// threshold sets (zero for none) and SoCMaxPct the highest state of
	// charge a reading may carry and be plausible.
	BatteryDischargingW            float64
	BatteryFreshness, SoCFreshness time.Duration
	BatteryThresholdPct, SoCMaxPct float64
	// SiteFreshness is how old a site measurement may be and still be fresh;
	// GapBound the longest gap between consecutive fresh site measurements a
	// run of surplus survives.
	SiteFreshness, GapBound time.Duration
	// ResponseTime is how long after a change the load's draw may take to follow.
	ResponseTime time.Duration
	// ExportMarginW is the surplus left unused below every level, and
	// HysteresisW how far above a new level evidence must be.
	ExportMarginW, HysteresisW float64
	// CycleCuts is how many import-prompted cuts of similar size, each within
	// CycleInterval of the one before, recognise a cycling house load.
	CycleCuts     int
	CycleInterval time.Duration
	// CycleTolerance is the share of the larger of two cuts by which their
	// sizes may differ and still be similar; CycleWindow how long after the
	// last cut a hold through a cycling house load waits before it can end;
	// CycleSwingShare the share of the held cut's size the swing of surplus
	// over that window must stay below for the hold to end.
	CycleTolerance  float64
	CycleWindow     time.Duration
	CycleSwingShare float64
	// ImportLimitW is the site's import limit, zero for none, and
	// ImportLimitTime how long import may stay above it.
	ImportLimitW    float64
	ImportLimitTime time.Duration
	// ToleranceW is how far below its command the load may draw and count as
	// drawing it; HeadroomW how far above its draw an under-drawing load is
	// offered; UnderdrawTime how long it must under-draw before that.
	ToleranceW, HeadroomW float64
	UnderdrawTime         time.Duration
	// LossBound is how long after its last report a load is treated as lost;
	// SiteLimitW is the site's hard limit in watts at the load's voltage.
	LossBound  time.Duration
	SiteLimitW float64
	// FailSafeTime is how long after its last command a lost load's device
	// fail-safe takes over; until then the load counts at its last command
	// or its draw.
	FailSafeTime time.Duration
	// FailSafeW is what that fail-safe leaves the load drawing, and
	// CountedPerW how many watts of the site's hard limit a watt of the
	// load's draw is counted at: more than one for a load commanded only in
	// watts, counted at its lowest supply voltage
	// (DEC-INSTALLATION-CONFIG-STRICT-YAML).
	FailSafeW, CountedPerW float64
	// MinOn, MinOff, MaxStops and StopPeriod are the load's device
	// protections as the configuration gives them: it may not be stopped
	// within MinOn of starting nor started within MinOff of stopping, and
	// makes at most MaxStops stops within any StopPeriod (zero for no limit).
	MinOn, MinOff, StopPeriod time.Duration
	MaxStops                  int
	// MinOffHold is the system's own hold on an automatic start after it
	// stopped the load; RetryInterval the least time between two resumes of a
	// load that left its commanded state and RetryCount the most resumes.
	MinOffHold, RetryInterval time.Duration
	RetryCount                int
	// CapInterval is how long each reduction under an import cap waits for
	// the one before it; FloorHoldImportWh and FloorHoldTime bound a spell at
	// the floor that surplus does not sustain, by the unintended import it
	// accrues and by its length.
	CapInterval       time.Duration
	FloorHoldImportWh float64
	FloorHoldTime     time.Duration
	// LearnRuns is how many runs of an on/off load must agree before its draw
	// is learned, and LearnTolerance how far apart they may be as a share of
	// their mean; DeclaredOnW is the on draw its device type declares.
	LearnRuns      int
	LearnTolerance float64
	DeclaredOnW    float64
	// DeadlineMargin brings every latest start forward; DeadlineRuns is how
	// many completed runs a load needs before its own rate is used and
	// DeadlineMinRun how long a run must last to count; CautiousRateW is the
	// rate a load is predicted at until then.
	DeadlineMargin time.Duration
	DeadlineRuns   int
	DeadlineMinRun time.Duration
	// DeadlineTolerance is the share below its rate a load's draw may fall and
	// still count towards its learned rate.
	DeadlineTolerance float64
	CautiousRateW     float64
	// SessionHistoryLen is how many ended sessions are kept and SessionAbsence
	// how long a load must be unavailable before its session has ended.
	SessionHistoryLen int
	SessionAbsence    time.Duration
	// NoProgressTime is how long a load drawing as commanded may report no
	// advance of its commissioned progress before it is alerted.
	NoProgressTime time.Duration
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
	// Shown are the conditions the decision shows, Reports the observations
	// it reports and does not apply.
	Shown   []string
	Reports []Reported
	// Reason is the decision's binding in plain words, with the protection
	// that holds the load and when it ends where one does.
	Reason string
}

// Input is one step of a seeded sequence: after Dwell, the surplus becomes
// SurplusW, the load's availability is Plugged, and the site meter is
// Silent while it lasts.
type Input struct {
	Dwell    time.Duration
	SurplusW float64
	Plugged  bool
	Silent   bool
	// Restart restarts the system before the step's surplus is set; Stop and
	// ForcedW are the one-off request in force from the step on (a stop, a
	// forced run at ForcedW watts, or none).
	Restart bool
	Stop    bool
	ForcedW float64
}

// Sample is the run at one moment ([Rig.Sample]).
type Sample struct {
	// At is the time since the rig began; SurplusW the surplus the site would
	// have with every load off; GridNowW the grid as it is, positive for
	// import; CapW the peak-import cap in force, zero for none.
	At                       time.Duration
	SurplusW, GridNowW, CapW float64
	// GridW is the site measurement the latest decision used, GridReceived
	// when it arrived and GridFresh whether it is still fresh now.
	GridW        float64
	GridFresh    bool
	GridReceived time.Duration
	// Loads are the first load, then the second.
	Loads []LoadSample
}

// LoadSample is one load at one moment.
type LoadSample struct {
	// LevelW is the level it is commanded at, DrawW what it truly draws and
	// MeterW what its meter last read, MeterFresh while that is fresh.
	LevelW, DrawW, MeterW  float64
	MeterFresh, Available  bool
	Lost, ForcedHeld       bool
	Binding, Reason        string
	Demand                 string
	HasTarget, Urgent      bool
	Overdue                bool
	TargetWh, DeliveredWh  float64
	Deadline, LatestStart  time.Duration
	Outcomes               []OutcomeSample
	Alerts                 []string
	SolarWh, IntendedWh    float64
	UnintendedWh, MissedWh float64
	// UnintendedByWh and MissedByWh are the per-constraint totals summed.
	UnintendedByWh, MissedByWh float64
}

// OutcomeSample is one ended deadline occurrence.
type OutcomeSample struct {
	Deadline              time.Duration
	Met, Stopped, Reached bool
	ShortfallWh           float64
	// ReachedAt is the time since the rig began at which the target was
	// reached, zero where it was not.
	ReachedAt time.Duration
	Cause     string
}
