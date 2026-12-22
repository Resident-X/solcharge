package loop_test

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// achievedPolicy is a demand that runs the load from the first decision (its
// minimum power) toward 8 kWh by 15:00 local, which the cautious 1380 W rate
// (5 h 47 m 49.57 s) misses and twice that rate (2760 W) meets.
const achievedPolicy = `  demands:
    - name: by afternoon
      load: car
      days: [mon]
      from: "09:00"
      until: "20:00"
      minimum_power_w: 1500
      target_kwh: 8
      deadline: "15:00"
`

// drawStep is the second, from the start, of the first decision at which the
// car draws on this rig (the first two have no draw yet).
const drawStep = 2

// seenAt is one decision's view of the car, with its time.
type seenAt struct {
	At time.Time
	loop.LoadView
}

// runAchieved runs the car from start under the policy for steps one-second
// decisions, setting its cumulative energy register to wh(i) before the
// decision of step i, and returns every decision's view of the car.
func runAchieved(t *testing.T, policy string, start time.Time, steps int, wh func(i int) float64) (*rig, []seenAt) {
	t.Helper()
	r, v := progressRig(t, start, knownRateDir(t, 1380), policy)
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	for i := 0; i < steps; i++ {
		registerAt(r, wh(i))
		r.clock.Advance(time.Second)
	}
	stop()
	r.loop.Stop()
	v.mu.Lock()
	defer v.mu.Unlock()
	var out []seenAt
	for _, o := range v.list {
		for _, l := range o.Loads {
			if l.Name == "car" {
				out = append(out, seenAt{o.At, l})
			}
		}
	}
	return r, out
}

func hours(h float64) time.Duration { return time.Duration(h * float64(time.Hour)) }

func hasDeadlineAlert(l loop.LoadView) bool {
	return slices.Contains(kinds(l.Alerts), loop.AlertDeadline)
}

// learnedAt is when the load's known 1380 W rate reaches the target from the
// remaining energy.
func learnedAt(at time.Time, remainingWh float64) time.Time { return at.Add(hours(remainingWh / 1380)) }

func near(a, b time.Time) bool { return a.Sub(b).Abs() < time.Millisecond }

// REQ-HA-LOAD-PROGRESS-001.C2, DEC-EXPECTED-COMPLETION-SHOWS-ACHIEVED-RATE-WHEN-RUNNING:
// a load running at twice its learned rate shows the earlier time and, for a
// deadline between the two times, reads as expected by it and raises no will-miss
// alert; before it draws, and while it draws with no progress, the learned time
// shows and the demand reads as missing its deadline with the alert raised.
func TestViewExpectedCompletionFollowsTheAchievedRateOfARunningLoad(t *testing.T) {
	const progressFrom = drawStep // the register rises from drawing's first decision, so the rate is exact
	_, seen := runAchieved(t, achievedPolicy, t0, 30, func(i int) float64 {
		return max(float64(i-progressFrom+1), 0) * 2760.0 / 3600
	})
	for _, o := range seen {
		i := int(o.At.Sub(t0) / time.Second)
		g := o.Progress
		switch {
		case o.Draw.Value <= 0 || g.DeliveredWh <= 0:
			// Near-miss: not yet drawing, and drawing with no progress yet.
			if !near(g.Expected, learnedAt(o.At, 8000-g.DeliveredWh)) || !g.WillMiss || !hasDeadlineAlert(o.LoadView) ||
				g.Expectation() != loop.ExpectedMissed {
				t.Errorf("step %d (draw %v W, delivered %v Wh): progress %+v, alerts %v, want the learned time, will miss and the alert", i, o.Draw.Value, g.DeliveredWh, g, o.Alerts)
			}
		default:
			// Positive: progress is seen, the achieved 2760 W shows.
			want := o.At.Add(hours((8000 - g.DeliveredWh) / 2760))
			if !near(g.Expected, want) || g.WillMiss || hasDeadlineAlert(o.LoadView) || g.Expectation() != loop.ExpectedByIt {
				t.Errorf("step %d: progress %+v, alerts %v, want %s, expected by the deadline and no alert", i, g, o.Alerts, want)
			}
			if !g.Expected.Before(learnedAt(o.At, 8000-g.DeliveredWh)) || g.Expected.After(g.Deadline) {
				t.Errorf("step %d: expected %s, want earlier than the learned time and by the deadline %s", i, g.Expected, g.Deadline)
			}
			// The latest start and the import need stay on the learned time.
			ls := g.Deadline.Add(-hours((8000-g.DeliveredWh)/1380) - 15*time.Minute)
			if g.LatestStart.Sub(ls).Abs() > time.Minute || !g.ImportNeeded {
				t.Errorf("step %d: latest start %s, want %s on the learned time", i, g.LatestStart, ls)
			}
		}
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: the first decision at which delivered energy is
// seen to have risen shows the achieved rate's time, and the decision before it,
// with the load drawing and no rise yet, shows the learned time. The rate is
// the energy delivered over the time spent drawing, never above what the load
// can draw now.
func TestViewShowsTheAchievedTimeFromTheFirstDecisionThatSeesProgress(t *testing.T) {
	for _, c := range []struct {
		name   string
		jump   float64
		wantW  func(ranS float64) float64
		wantOK string
	}{
		{"a rise of one watt-hour", 1, func(ran float64) float64 { return 3600 / ran }, "uncapped"},
		{"a rise above what the load can draw", 100, func(ran float64) float64 { return 4600 }, "capped at its achievable draw"},
	} {
		_, seen := runAchieved(t, achievedPolicy, t0, 20, func(i int) float64 {
			if i >= 12 {
				return c.jump
			}
			return 0
		})
		first, rise := -1, -1
		for i, o := range seen {
			if first < 0 && o.Draw.Value > 0 {
				first = i
			}
			if rise < 0 && o.Progress.DeliveredWh > 0 {
				rise = i
			}
		}
		if first < 0 || rise <= first+1 {
			t.Fatalf("%s: the car drew at decision %d and its progress was first seen at %d", c.name, first, rise)
		}
		before, at := seen[rise-1], seen[rise]
		if before.Draw.Value <= 0 || !near(before.Progress.Expected, learnedAt(before.At, 8000)) {
			t.Errorf("%s: the decision before the rise (draw %v W) shows %s, want the learned time", c.name, before.Draw.Value, before.Progress.Expected)
		}
		ran := at.At.Sub(seen[first].At).Seconds()
		want := at.At.Add(hours((8000 - c.jump) / c.wantW(ran)))
		if !near(at.Progress.Expected, want) {
			t.Errorf("%s: the decision that sees the rise shows %s, want %s (%s)", c.name, at.Progress.Expected, want, c.wantOK)
		}
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: a shown time exactly at the deadline is on time
// and reads as expected by it with no alert; just after it, the demand will
// miss it and the alert is raised.
func TestViewShownTimeAtTheDeadlineIsOnTimeAndAfterItIsMissed(t *testing.T) {
	// Drawing from the third decision, the rise seen at the 14th decision after
	// 11 s of drawing: one watt-hour in 11 s is 3600/11 W, so the remaining
	// target less one watt-hour takes 11 s per watt-hour.
	for _, c := range []struct {
		name   string
		target string
		miss   bool
	}{
		{"exactly at the deadline", "1.31", false},
		{"a second after the deadline", "1.3100909", true},
	} {
		policy := achievedPolicy
		policy = replaceOnce(policy, "target_kwh: 8", "target_kwh: "+c.target)
		start := t0.Add(-12 * time.Second)
		_, seen := runAchieved(t, policy, start, 16, func(i int) float64 {
			if i >= 12 {
				return 1
			}
			return 0
		})
		var rise *seenAt
		for i := range seen {
			if seen[i].Progress.DeliveredWh > 0 {
				rise = &seen[i]
				break
			}
		}
		if rise == nil {
			t.Fatalf("%s: progress was never seen", c.name)
		}
		g := rise.Progress
		if c.miss != g.WillMiss || hasDeadlineAlert(rise.LoadView) != c.miss || (g.Expectation() == loop.ExpectedMissed) != c.miss {
			t.Errorf("%s: expected %s against the deadline %s: will miss %v, alert %v, words %q", c.name, g.Expected, g.Deadline, g.WillMiss, hasDeadlineAlert(rise.LoadView), g.Expectation())
		}
		if !c.miss && !g.Expected.Equal(g.Deadline) {
			t.Errorf("%s: expected %s, want exactly the deadline %s", c.name, g.Expected, g.Deadline)
		}
	}
}

func replaceOnce(s, old, new string) string {
	i := indexOf(s, old)
	return s[:i] + new + s[i+len(old):]
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

// REQ-HA-LOAD-PROGRESS-001.C2: a one-off request replacing a running standing
// demand restarts the stretch, so the learned time shows at its first decision
// and until progress resumes; the same demand on successive decisions keeps the
// achieved rate.
func TestViewAOneOffRequestRestartsTheStretchOfTheDemandItReplaces(t *testing.T) {
	r, v := progressRig(t, t0, knownRateDir(t, 1380), achievedPolicy)
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	stop := r.meter(time.Second)
	defer stop()
	wh := 0.0
	step := func(rate float64) {
		wh += rate / 3600
		registerAt(r, wh)
		r.clock.Advance(time.Second)
	}
	step(0)
	for i := 0; i < 20; i++ {
		step(2760)
	}
	// Near-miss: the same demand and occurrence keeps the achieved rate.
	g := v.last().Loads[0].Progress
	if g.Source != loop.SourceStanding || !near(g.Expected, v.last().At.Add(hours((8000-g.DeliveredWh)/2760))) {
		t.Fatalf("before the request progress %+v, want the standing demand at its achieved rate", g)
	}
	r.clock.Advance(500 * time.Millisecond)
	oneOffWh(t, r, 6000, time.Time{}) // decided on at once, between two measurements
	o := v.last()
	g = o.Loads[0].Progress
	if g.Source != loop.SourceOneOff || !near(g.Expected, learnedAt(o.At, g.TargetWh-g.DeliveredWh)) {
		t.Errorf("at the decision of the one-off request progress %+v, want its learned time %s", g, learnedAt(o.At, g.TargetWh-g.DeliveredWh))
	}
	// Until progress is seen the learned time shows; once seen, the rate over
	// the time since the restart.
	v.mu.Lock()
	base := v.list[0]
	for _, x := range v.list {
		if x.Loads[0].Progress.Source == loop.SourceOneOff {
			base = x
			break
		}
	}
	v.mu.Unlock()
	for i := 0; i < 3; i++ {
		step(2760)
		o = v.last()
		g = o.Loads[0].Progress
		d0 := base.Loads[0].Progress.DeliveredWh
		if o.At.Equal(base.At) {
			continue
		}
		want := learnedAt(o.At, g.TargetWh-g.DeliveredWh)
		if g.DeliveredWh > d0 {
			rate := (g.DeliveredWh - d0) / o.At.Sub(base.At).Hours()
			want = o.At.Add(hours((g.TargetWh - g.DeliveredWh) / rate))
		}
		if !near(g.Expected, want) {
			t.Errorf("%s after the request: delivered %v, expected %s, want %s", o.At.Format(time.TimeOnly), g.DeliveredWh, g.Expected, want)
		}
	}
	r.loop.Stop()
}

// REQ-HA-LOAD-PROGRESS-001.C2: a window rolling over to its next occurrence
// while the load keeps drawing restarts the stretch: the first decision of the
// new occurrence shows the learned time, and the achieved rate returns once
// progress is seen in it.
func TestViewANewOccurrenceRestartsTheStretch(t *testing.T) {
	const policy = `  demands:
    - name: by afternoon
      load: car
      days: [sun, mon]
      from: "11:01"
      until: "11:01"
      minimum_power_w: 1500
      target_kwh: 8
      deadline: "15:00"
`
	start := t0.Add(time.Minute - 40*time.Second) // 11:00:20 local
	_, seen := runAchieved(t, policy, start, 60, func(i int) float64 { return max(float64(i-1), 0) * 2760.0 / 3600 })
	rollover := t0.Add(time.Minute)
	var first *seenAt
	for i := range seen {
		o := &seen[i]
		g := o.Progress
		switch {
		case o.At.Before(rollover) && g.DeliveredWh > 0:
			want := o.At.Add(hours((g.TargetWh - g.DeliveredWh) / 2760))
			if !near(g.Expected, want) {
				t.Errorf("%s: before the rollover expected %s, want the achieved %s", o.At.Format(time.TimeOnly), g.Expected, want)
			}
		case !o.At.Before(rollover) && first == nil:
			first = o
		}
	}
	if first == nil {
		t.Fatal("the decisions never reached the next occurrence")
	}
	g := first.Progress
	if !first.At.Equal(rollover) || !near(g.Expected, learnedAt(first.At, g.TargetWh-g.DeliveredWh)) {
		t.Errorf("the first decision of the new occurrence at %s shows %s, want the learned time %s", first.At, g.Expected, learnedAt(first.At, g.TargetWh-g.DeliveredWh))
	}
	for i := range seen {
		o := &seen[i]
		if o.At.Equal(rollover.Add(time.Second)) && o.Progress.DeliveredWh > 0 &&
			!near(o.Progress.Expected, o.At.Add(hours((o.Progress.TargetWh-o.Progress.DeliveredWh)/2760))) {
			t.Errorf("once progress is seen in the new occurrence expected %s, want the achieved rate", o.Progress.Expected)
		}
	}
}

// stepAchieved is a car under achievedPolicy, advanced one second at a time
// with its register and draw set by the test; each decision's view is kept.
type stepAchieved struct {
	t    *testing.T
	r    *rig
	v    *views
	wh   float64
	stop func()
}

func newStepAchieved(t *testing.T) *stepAchieved { return newStepPolicy(t, achievedPolicy) }

func newStepPolicy(t *testing.T, policy string) *stepAchieved {
	return newStepIn(t, knownRateDir(t, 1380), policy)
}

// newStepIn is a stepped rig with the state directory dir, so its learned rate
// is what the directory holds.
func newStepIn(t *testing.T, dir, policy string) *stepAchieved {
	r, v := progressRig(t, t0, dir, policy)
	r.site.SetSolar(simsite.Constant(4000))
	r.loop.Start()
	s := &stepAchieved{t: t, r: r, v: v, stop: r.meter(time.Second)}
	t.Cleanup(func() { s.stop(); r.loop.Stop() })
	return s
}

// step advances dt with the register rising by rateW over it.
func (s *stepAchieved) step(dt time.Duration, rateW float64) loop.LoadView {
	s.wh += rateW * dt.Hours()
	registerAt(s.r, s.wh)
	s.r.clock.Advance(dt)
	return s.v.last().Loads[0]
}

// warm runs n seconds at the achieved 2760 W and checks it is shown.
func (s *stepAchieved) warm(n int) loop.LoadView {
	s.step(time.Second, 0)
	s.step(time.Second, 0)
	var l loop.LoadView
	for i := 0; i < n; i++ {
		l = s.step(time.Second, 2760)
	}
	g := l.Progress
	if g.DeliveredWh <= 0 || !near(g.Expected, s.v.last().At.Add(hours((8000-g.DeliveredWh)/2760))) {
		s.t.Fatalf("warm-up shows %+v, want the achieved rate", g)
	}
	return l
}

func (s *stepAchieved) wantLearned(l loop.LoadView, what string) {
	s.t.Helper()
	g := l.Progress
	if !near(g.Expected, learnedAt(s.v.last().At, g.TargetWh-g.DeliveredWh)) {
		s.t.Errorf("%s: expected %s, want the learned %s", what, g.Expected, learnedAt(s.v.last().At, g.TargetWh-g.DeliveredWh))
	}
}

func (s *stepAchieved) wantAchieved(l loop.LoadView, what string) {
	s.t.Helper()
	g := l.Progress
	if want := s.v.last().At.Add(hours((g.TargetWh - g.DeliveredWh) / 2760)); !near(g.Expected, want) {
		s.t.Errorf("%s: expected %s, want the achieved %s", what, g.Expected, want)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: a stale draw and a zero draw each show the
// learned time, and the achieved rate returns only once progress is seen again
// after the draw is back.
func TestViewAStaleOrZeroDrawRestartsTheStretch(t *testing.T) {
	for _, c := range []struct {
		name  string
		steps int
		zero  bool
	}{
		{"a stale draw", 90, false},
		{"a zero draw", 3, true},
	} {
		s := newStepAchieved(t)
		s.warm(10)
		s.r.car.Silence()
		var l loop.LoadView
		for i := 0; i < c.steps; i++ {
			if c.zero {
				s.r.car.Set(func(rep *load.Report) { rep.Draw = site.Reading{Value: 0, Received: s.r.clock.Now().Add(time.Second)} })
			}
			l = s.step(time.Second, 2760)
		}
		s.wantLearned(l, c.name)
		s.r.car.Resume()
		s.wantLearned(s.step(time.Second, 2760), c.name+", draw back with no rise seen since")
		s.wantAchieved(s.step(time.Second, 2760), c.name+", progress seen again")
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: a register that goes down does not take
// delivered energy back, and the stretch is restarted by the next decision,
// which still shows a time.
func TestViewADecreasingRegisterKeepsDeliveredEnergyAndShowsATime(t *testing.T) {
	s := newStepAchieved(t)
	before := s.warm(10).Progress.DeliveredWh
	s.wh -= 5
	l := s.step(time.Second, 0)
	if l.Progress.DeliveredWh < before {
		t.Errorf("delivered energy fell from %v to %v with the register", before, l.Progress.DeliveredWh)
	}
	if l = s.step(time.Second, 2760); l.Progress.Expected.IsZero() || l.Progress.DeliveredWh < before {
		t.Errorf("after the dip progress %+v, want a time shown and delivered energy kept", l.Progress)
	}
}

// drawing holds the car's draw reading fresh at the achieved 2760 W whatever it
// is commanded, so a decision that serves nothing does not stop the draw.
func (s *stepAchieved) drawing() {
	now := s.r.clock.Now()
	s.r.car.Set(func(rep *load.Report) { rep.Draw = site.Reading{Value: 2760, Received: now.Add(time.Second)} })
}

// run advances one second at a time at the achieved rate, the draw held, until
// stop is true of the latest decision's view, within limit seconds.
func (s *stepAchieved) run(limit int, stop func(loop.LoadView) bool) loop.LoadView {
	s.t.Helper()
	for i := 0; i < limit; i++ {
		s.drawing()
		if l := s.step(time.Second, 2760); stop(l) {
			return l
		}
	}
	s.t.Fatalf("the view never reached the awaited state within %d s: %+v at %s", limit, s.v.last().Loads[0].Progress, s.v.last().At)
	return loop.LoadView{}
}

const (
	// aForcedRun is a scheduled forced run ahead of the target demand that is met
	// after three seconds of running, so the decisions that serve it are within
	// the decision bound of the ones either side.
	aForcedRun = `  forced_runs:
    - name: free power
      load: car
      days: [mon]
      from: "11:01"
      until: "11:02"
      power_w: 3000
      bound: duration
      duration: 3s
`
)

// REQ-HA-LOAD-PROGRESS-001.C2, DEC-EXPECTED-COMPLETION-SHOWS-ACHIEVED-RATE-WHEN-RUNNING:
// a decision between two decisions of the same target demand that serves a
// forced run, a demand with no target, or nothing ends the stretch though the
// load keeps drawing in the same occurrence: the first decision back shows the
// learned time and the next that sees a rise the achieved time. Near miss: with
// no such decision between, the achieved time stays.
func TestViewADecisionThatDoesNotServeTheTargetEndsTheStretch(t *testing.T) {
	// A late deadline keeps the target demand from being urgent, which would
	// govern ahead of the forced run and the demand with no target.
	relaxed := strings.NewReplacer(`until: "20:00"`, `until: "23:00"`, `deadline: "15:00"`, `deadline: "22:00"`).Replace(achievedPolicy)
	forced := aForcedRun + relaxed
	for _, c := range []struct {
		name   string
		policy string
		skip   func(loop.LoadView) bool
	}{
		{"a forced run in force", forced, func(l loop.LoadView) bool { return l.Progress.Source == loop.SourceForcedRun }},
	} {
		s := newStepPolicy(t, c.policy)
		s.warm(10)
		s.drawing()
		s.wantAchieved(s.step(time.Second, 2760), c.name+", successive decisions of the demand") // near miss
		s.run(120, c.skip)
		l := s.run(120, func(l loop.LoadView) bool { return !c.skip(l) })
		if l.Progress.Demand != "by afternoon" {
			t.Fatalf("%s: back on %+v, want the target demand", c.name, l.Progress)
		}
		s.wantLearned(l, c.name+", first decision back")
		s.drawing()
		s.wantAchieved(s.step(time.Second, 2760), c.name+", progress seen again")
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: two decisions at the same instant credit no
// progress between them: a request decided on at the time of a measurement's
// decision, with the register risen in between, leaves the achieved rate as it
// was, and the next decision a second on credits normally.
func TestViewTwoDecisionsAtOneInstantCreditNoProgress(t *testing.T) {
	s := newStepAchieved(t)
	s.warm(10)
	at := s.v.last().At
	s.wh += 50
	registerAt(s.r, s.wh)
	s.drawing()
	mustRequest(t, s.r, request.Request{Kind: request.Stop})
	if o := s.v.last(); !o.At.Equal(at) {
		t.Fatalf("the request was decided at %s, want the instant of the last decision %s", o.At, at)
	}
	s.wantLearned(s.v.last().Loads[0], "the second decision of the instant") // restarted, the rise in between credited to no one
	s.drawing()
	s.wantAchieved(s.step(time.Second, 2760), "a second on")
}
