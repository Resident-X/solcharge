package loop

import (
	"slices"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	"github.com/Resident-X/solcharge/internal/core/demand"
)

// The sources of a demand the view names (REQ-HA-LOAD-PROGRESS-001.C1).
const (
	SourceStanding    = "standing policy"
	SourceForcedRun   = "scheduled forced run"
	SourceOneOff      = "one-off request"
	SourceNone        = "none"
	ExpectedByIt      = "expected by its deadline"
	ExpectedMissed    = "will miss its deadline"
	ExpectedNoTarget  = "no target"
	ExpectedUnknown   = "not expected"
	ExpectedPredicted = "expected"
	// ExpectedNotYetKnown is a deadline demand whose finish is neither met nor
	// missed yet: no time is shown (DEC-DEADLINE-MISS-DECLARED-ONLY-WHEN-DETERMINED).
	ExpectedNotYetKnown = "finish not yet known"
)

// forcedRunName is what the demand reads while the household's one-off forced
// run is in force and no demand would be shown without it
// (DEC-FORCED-RUN-KEEPS-THE-DEMAND-NAME).
const forcedRunName = "one-off forced run"

// Progress is what the decision served and how far it has come: the demand in
// force for the load, where it comes from, its target, deadline and progress,
// when the target is expected and whether the load is overdue
// (REQ-HA-LOAD-PROGRESS-001.C1, .C2, .C4). It is worked out once by the
// decision from the deadline plan the decision used, so the view and the
// recorded outcome agree.
type Progress struct {
	// Demand is the name of the demand in force, as the standing policy names
	// it; empty when the load serves none, and "one-off forced run" when only
	// the household's forced run is in force.
	Demand string
	// Source is [SourceStanding], [SourceForcedRun] or [SourceOneOff], empty
	// with no demand; [SourceOneOff] throughout a one-off forced run.
	Source string
	// HasTarget says the demand has a target, TargetWh and DeliveredWh being
	// the energy that reaches it and the energy delivered toward it in the
	// occurrence.
	HasTarget             bool
	TargetWh, DeliveredWh float64
	// Deadline is the demand's deadline, zero for none; LatestStart when it
	// turns urgent.
	Deadline, LatestStart time.Time
	// Expected is when the target is predicted to be reached, zero when it is
	// not expected at all.
	Expected time.Time
	// WillMiss says a deadline demand's target is not expected by its deadline,
	// ImportNeeded that meeting it needs grid import: the latest start has
	// passed with the target short (DEF-LATEST-START).
	WillMiss, ImportNeeded bool
	// NotYetKnown says a deadline demand's finish is not yet known to be met
	// or missed: no expected time, no miss and no alert. WillMiss and
	// NotYetKnown are never both set.
	NotYetKnown bool
	// start is the occurrence the progress describes, so a look at today
	// recognises the demand in force.
	start time.Time
	// Overdue says the deadline passed with the target short and the demand is
	// still being served (DEC-MISSED-DEADLINE-STAYS-URGENT).
	Overdue bool
	// Stopped says the deadline passed with the target short while the
	// household's stop held the load, which is not overdue and raises no alert
	// that the deadline was missed (REQ-DEADLINE-OUTCOME-001.C1).
	Stopped bool
}

// Expectation is the plain words of when the target is expected.
func (p Progress) Expectation() string {
	switch {
	case !p.HasTarget:
		return ExpectedNoTarget
	case p.Deadline.IsZero() && p.Expected.IsZero():
		return ExpectedUnknown
	case p.Deadline.IsZero():
		return ExpectedPredicted
	case p.NotYetKnown:
		return ExpectedNotYetKnown
	case p.WillMiss:
		return ExpectedMissed
	}
	return ExpectedByIt
}

// underRequest is the progress as the view shows it beside the household's
// one-off request. A forced run is a one-off request whatever else is in force,
// and changes only the source: the name and figures stay those of the demand it
// runs beside, and with none it names itself, with no target
// (REQ-HA-LOAD-PROGRESS-001.C1, DEC-FORCED-RUN-KEEPS-THE-DEMAND-NAME).
func (p Progress) underRequest(r core.Request) Progress {
	if r.Kind != core.RequestForced {
		return p
	}
	p.Source = SourceOneOff
	if p.Demand == "" {
		p.Demand = forcedRunName
	}
	return p
}

// progressOf is the load's demand in force and its progress at the decision,
// from the served demands the decision and the deadline model were both made
// from, so the target, delivered energy, deadline, expectation, import and
// overdue all describe one demand. The caller holds mu.
func (l *Loop) progressOf(name string, out demand.Outcome, served []demand.Served,
	plans map[string]deadline.Plan, cfg core.Config, in core.Inputs, zone *time.Location, now time.Time, drawing bool) Progress {
	var p Progress
	i := slices.IndexFunc(served, func(s demand.Served) bool { return s.Key == out.Entry })
	if out.Entry == "" || i < 0 {
		return p
	}
	s := served[i]
	p.Demand, p.start = s.Key, s.Start
	switch {
	case s.Kind == demand.KindRun:
		p.Source = SourceForcedRun
		return p
	case s.OneOff:
		p.Source = SourceOneOff
	default:
		p.Source = SourceStanding
	}
	if s.TargetWh <= 0 {
		return p
	}
	p.HasTarget, p.TargetWh, p.DeliveredWh = true, s.TargetWh, s.DeliveredWh
	remaining := max(s.TargetWh-s.DeliveredWh, 0)
	ttt := time.Duration(0)
	plan, planned := plans[s.Key]
	switch {
	case planned:
		ttt = plan.TimeToTarget
	case l.learners[name] != nil:
		ttt = l.learners[name].TimeToTarget(cfg.Deadline, remaining, cfg.AchievableW(in))
	default:
		ttt = deadline.Forever
	}
	// REQ-HA-LOAD-PROGRESS-001.C2: a load drawing and making progress shows
	// the time at the rate it achieves, never above what it can draw now; the
	// learned time stands before then. The plan's time to target stays on the
	// learned time (DEC-EXPECTED-COMPLETION-SHOWS-ACHIEVED-RATE-WHEN-RUNNING);
	// its latest start and import need also allow for a slower latest run
	// (DEC-TIME-TO-TARGET-LEARNED-PER-LOAD).
	st := l.stretchOf(name)
	key := s.Key
	if s.OneOff { // a one-off target replacing a standing demand is another demand
		key += "\x00one-off"
	}
	st.Observe(key, s.Start, now, s.DeliveredWh, drawing, l.bound)
	if rate, ok := st.RateW(); ok {
		ttt = deadline.TimeAtRate(remaining, rate, cfg.AchievableW(in), ttt)
	}
	if ttt < deadline.Forever {
		p.Expected = now.Add(ttt).In(zone)
	}
	if !planned {
		return p
	}
	p.Deadline, p.LatestStart = plan.Deadline.In(zone), plan.LatestStart.In(zone)
	p.ImportNeeded = plan.Urgent
	occ := l.books[name].Pending[s.Key]
	var lr deadline.Learner
	if x := l.learners[name]; x != nil {
		lr = *x
	}
	rate, measured := st.RateW()
	j := deadline.Determine(cfg.Deadline, lr, now, plan.Deadline, remaining, cfg.AchievableW(in), rate, measured, occ != nil && occ.MissDeclared)
	p.WillMiss, p.NotYetKnown = j.Answer == deadline.AnswerMissed, j.Answer == deadline.AnswerNotYetKnown
	p.Expected = time.Time{}
	if !j.Expected.IsZero() {
		p.Expected = j.Expected.In(zone)
	}
	if occ != nil {
		// A declared miss stands until a known prediction meets the deadline;
		// the occurrence is persisted, so it survives a restart.
		if occ.MissDeclared != p.WillMiss {
			// A change to the declaration is written at once, not at the next
			// write interval: a restart in between would otherwise lose it.
			occ.MissDeclared = p.WillMiss
			l.putDeadlines()
		}

		// What is shown follows the household's stop in force now
		// (JRN-UNATTENDED-DAY-001.C4): a stop taken up after the deadline
		// leaves the record a miss but shows the load as stopped, never
		// overdue and never alerted; withdrawn, it is overdue again.
		// StoppedAt is set exactly while the stop holds the occurrence.
		held := !occ.StoppedAt.IsZero()
		p.Stopped = occ.Judged && (occ.Stopped || held) && !occ.Done
		p.Overdue = occ.Judged && occ.Missed && !occ.Done && !held
	}
	return p
}

// stretchOf is the load's stretch, made on first use.
func (l *Loop) stretchOf(name string) *deadline.Stretch {
	st := l.stretches[name]
	if st == nil {
		st = &deadline.Stretch{}
		l.stretches[name] = st
	}
	return st
}

// recordsOf gives the view the load's open session, its recent ended sessions
// and its recent deadline outcomes, copied from the records the loop keeps,
// in the site's zone. The caller holds mu.
func (l *Loop) recordsOf(v *LoadView) {
	zone := l.o.Loads.Zone()
	local := func(s core.Session) core.Session {
		s.Start, s.End = s.Start.In(zone), s.End.In(zone)
		return s
	}
	for _, s := range l.ledger.Sessions {
		if s.Load == v.Name {
			v.Sessions = append(v.Sessions, local(s))
		}
	}
	if s, ok := l.ledger.Open[v.Name]; ok {
		s = local(s)
		v.Open = &s
	}
	if b := l.books[v.Name]; b != nil {
		for _, r := range b.Records {
			r.Deadline, r.EndedAt = r.Deadline.In(zone), r.EndedAt.In(zone)
			v.Outcomes = append(v.Outcomes, r)
		}
	}
}
