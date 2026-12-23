package request_test

import (
	"encoding/json"
	"math"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/request"
)

var t0 = time.Date(2026, 12, 11, 12, 0, 0, 0, time.UTC)

const step = 5 * time.Second

func sessionAt(start time.Time) request.Session { return request.Session{Start: start} }

// internalWords are the shapes of an identifier internal to the code or the
// graph; none may appear in words a household member reads.
var internalWords = regexp.MustCompile(`[A-Z]{2,}-[A-Z0-9-]+|no-demand|no-sustained-surplus|\bBinding`)

// REQ-ONE-OFF-LIFETIME-001.C1: a
// session ends only when the load has been unavailable for the configured
// absence: a shorter absence keeps it, exactly the absence ends it, a longer
// one ends it.
func TestSessionEndsOnlyAfterTheConfiguredAbsence(t *testing.T) {
	const absence = 30 * time.Second
	for _, c := range []struct {
		name  string
		gone  time.Duration
		ended bool
	}{
		{"near-miss: one step short", absence - step, false},
		{"boundary: exactly the absence", absence, true},
		{"positive: one step over", absence + step, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			s, _ := request.Session{}.Step(true, absence, t0)
			if !s.Start.Equal(t0) {
				t.Fatalf("a session starts when the load becomes available: %+v", s)
			}
			// Unavailable from t0+10s, seen every step until gone has passed.
			from := t0.Add(10 * time.Second)
			var ended bool
			for at := from; !at.After(from.Add(c.gone)); at = at.Add(step) {
				if s, ended = s.Step(false, absence, at); ended {
					break
				}
			}
			if ended != c.ended {
				t.Fatalf("after %s unavailable: ended %v, want %v (%+v)", c.gone, ended, c.ended, s)
			}
			if !c.ended && !s.Start.Equal(t0) {
				t.Errorf("a brief absence keeps the session's start: %+v", s)
			}
			if c.ended && !s.Start.IsZero() {
				t.Errorf("an ended session is empty: %+v", s)
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: coming back inside the absence clears it, so
// two short absences never add up to a long one.
func TestAbsenceRestartsEachTimeTheLoadReturns(t *testing.T) {
	s, _ := request.Session{}.Step(true, 30*time.Second, t0)
	at := t0
	for range 3 {
		for range 5 { // 25 s away
			at = at.Add(step)
			var ended bool
			if s, ended = s.Step(false, 30*time.Second, at); ended {
				t.Fatalf("ended at %s on a 25 s absence", at.Sub(t0))
			}
		}
		at = at.Add(step)
		s, _ = s.Step(true, 30*time.Second, at)
	}
	if !s.Start.Equal(t0) || !s.AbsentSince.IsZero() {
		t.Errorf("session after three short absences: %+v", s)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: a load that was never available has no session
// to end.
func TestUnavailableLoadWithNoSessionHasNoneToEnd(t *testing.T) {
	s, ended := request.Session{}.Step(false, 0, t0)
	if ended || !s.Start.IsZero() {
		t.Errorf("%+v ended %v", s, ended)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: a request lapses at its stated time: still in
// force one step before it, lapsed at it and one step after it.
func TestRequestLapsesAtItsStatedTime(t *testing.T) {
	until := t0.Add(time.Hour)
	s := sessionAt(t0)
	for _, c := range []struct {
		name    string
		now     time.Time
		inForce bool
	}{
		{"near-miss: one step before", until.Add(-step), true},
		{"boundary: at it", until, false},
		{"positive: one step after", until.Add(step), false},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := put(t, request.Book{}, request.Request{Kind: request.Stop, Until: until}, t0, s)
			_, v := b.At(c.now, nil, s, false, request.Conversion{})
			if (v.Command == request.Stop) != c.inForce {
				t.Fatalf("view %+v, want in force %v", v, c.inForce)
			}
			if !c.inForce && (len(v.Lapsed) != 1 || v.Lapsed[0].Kind != request.Stop || !strings.Contains(v.Lapsed[0].Why, "stated time")) {
				t.Errorf("lapsed %+v, want the stop and why", v.Lapsed)
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: a request lapses with its session: a stop,
// a forced run and a target alike, and a later session never inherits one.
func TestRequestLapsesWithItsSession(t *testing.T) {
	s := sessionAt(t0)
	b := put(t, request.Book{}, request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6}, t0, s)
	b = put(t, b, request.Request{Kind: request.Goal, WantWh: 5000}, t0, s)
	_, v := b.At(t0.Add(step), nil, s, false, request.Conversion{})
	if v.Command != request.Forced || !v.Target.Set() {
		t.Fatalf("a forced run and a target stand together: %+v", v)
	}
	// The session ends at this step.
	_, v = b.At(t0.Add(time.Minute), nil, request.Session{}, true, request.Conversion{})
	if v.Command != request.None || v.Target.Set() || len(v.Lapsed) != 2 {
		t.Fatalf("at the session end: %+v", v)
	}
	// A new session does not inherit what lapsed, nor what was kept from the old.
	b2 := put(t, request.Book{}, request.Request{Kind: request.Stop}, t0, s)
	if _, v = b2.At(t0.Add(2*time.Minute), nil, sessionAt(t0.Add(time.Minute)), false, request.Conversion{}); v.Command != request.None {
		t.Errorf("a request of an earlier session governs a later one: %+v", v)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C3: the later of two conflicting requests on one
// load governs and the earlier ends, whatever the order, and a request made
// at the same instant as the one before it is the later.
func TestLaterRequestGovernsAndEarlierEnds(t *testing.T) {
	s := sessionAt(t0)
	conv := request.Conversion{}
	stop := request.Request{Kind: request.Stop}
	forced := request.Request{Kind: request.Forced, W: 4000, EnergyWh: 1e6}
	goal := func(wh float64) request.Request { return request.Request{Kind: request.Goal, WantWh: wh} }

	b := put(t, put(t, request.Book{}, stop, t0, s), forced, t0.Add(step), s)
	if b, v := b.At(t0.Add(2*step), nil, s, false, conv); v.Command != request.Forced || v.W != 4000 {
		t.Fatalf("a forced run after a stop: %+v", v)
	} else if _, v = b.Withdraw(request.Forced).At(t0.Add(3*step), nil, s, false, conv); v.Command != request.None {
		t.Errorf("the earlier stop ended and does not come back when the later is withdrawn: %+v", v)
	}

	b = put(t, put(t, request.Book{}, forced, t0, s), stop, t0.Add(step), s)
	if _, v := b.At(t0.Add(2*step), nil, s, false, conv); v.Command != request.Stop {
		t.Fatalf("a stop after a forced run: %+v", v)
	}

	b = put(t, put(t, request.Book{}, goal(1000), t0, s), goal(2000), t0, s) // the same instant
	if _, v := b.At(t0.Add(step), nil, s, false, conv); v.Target.Wh != 2000 {
		t.Fatalf("two targets: the later governs, got %+v", v.Target)
	}
	b = put(t, put(t, put(t, request.Book{}, goal(1000), t0, s), stop, t0.Add(step), s), goal(3000), t0.Add(2*step), s)
	if _, v := b.At(t0.Add(3*step), nil, s, false, conv); v.Command != request.None || v.Target.Wh != 3000 {
		t.Fatalf("a target after a stop ends the stop: %+v", v)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: a request is withdrawn by its kind.
func TestWithdrawEndsOnlyThatKind(t *testing.T) {
	s := sessionAt(t0)
	b := put(t, request.Book{}, request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6}, t0, s)
	b = put(t, b, request.Request{Kind: request.Goal, WantWh: 800}, t0, s).Withdraw(request.Goal)
	if _, v := b.At(t0.Add(step), nil, s, false, request.Conversion{}); v.Command != request.Forced || v.Target.Set() {
		t.Errorf("after withdrawing the target: %+v", v)
	}
}

// DEF-SESSION, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: a request made in the step its
// session ends lapses with it; one made a step before is in force for that
// step.
func TestRequestMadeInTheStepASessionEndsLapsesWithIt(t *testing.T) {
	s := sessionAt(t0)
	now := t0.Add(time.Hour)
	b := put(t, request.Book{}, request.Request{Kind: request.Stop}, now, s)
	if _, v := b.At(now, nil, request.Session{}, true, request.Conversion{}); v.Command != request.None || len(v.Lapsed) != 1 {
		t.Errorf("made in the step the session ends: %+v", v)
	}
	b = put(t, request.Book{}, request.Request{Kind: request.Stop}, now.Add(-step), s)
	if _, v := b.At(now.Add(-step), nil, s, false, request.Conversion{}); v.Command != request.Stop {
		t.Errorf("made a step before the end: %+v", v)
	}
}

// REQ-CHARGE-LEVEL-TARGET-001.C1: the energy to deliver is the difference in
// level converted at the capacity given with the request or else configured,
// and at the configured efficiency; the request's own capacity wins.
func TestLevelIsConvertedAtCapacityAndEfficiency(t *testing.T) {
	conv := request.Conversion{CapacityWh: 50000, Efficiency: 1}
	got, err := request.Level{Start: 0, Goal: 50}.NeededWh(conv)
	if err != nil || got != 25000 {
		t.Fatalf("0 to 50 %% of 50 kWh: %v, %v", got, err)
	}
	got, err = request.Level{Start: 20, Goal: 60}.NeededWh(request.Conversion{CapacityWh: 50000, Efficiency: 0.5})
	if err != nil || got < 39999.999 || got > 40000.001 {
		t.Errorf("20 to 60 %% at half efficiency: %v, %v, want 40000", got, err)
	}
	got, _ = request.Level{Start: 0, Goal: 50, CapacityWh: 10000}.NeededWh(conv)
	if got != 5000 {
		t.Errorf("the capacity given with the request wins: %v", got)
	}
	got, _ = request.Level{Start: 0, Goal: 50}.NeededWh(request.Conversion{CapacityWh: 50000})
	if got != 25000 {
		t.Errorf("an unset efficiency counts as one: %v", got)
	}
}

// REQ-CHARGE-LEVEL-TARGET-001.C1: a level that cannot be converted is refused
// with the reason, never counted as reached.
func TestLevelThatCannotBeConvertedIsRefused(t *testing.T) {
	ok := request.Conversion{CapacityWh: 50000, Efficiency: 1}
	for _, c := range []struct {
		name string
		l    request.Level
		c    request.Conversion
	}{
		{"goal at its start", request.Level{Start: 50, Goal: 50}, ok},
		{"goal below its start", request.Level{Start: 60, Goal: 50}, ok},
		{"goal above 100 %", request.Level{Start: 0, Goal: 101}, ok},
		{"start below 0", request.Level{Start: -1, Goal: 50}, ok},
		{"no capacity anywhere", request.Level{Start: 0, Goal: 50}, request.Conversion{Efficiency: 1}},
		{"efficiency above one", request.Level{Start: 0, Goal: 50}, request.Conversion{CapacityWh: 50000, Efficiency: 1.1}},
		{"negative efficiency", request.Level{Start: 0, Goal: 50}, request.Conversion{CapacityWh: 50000, Efficiency: -0.1}},
	} {
		if wh, err := c.l.NeededWh(c.c); err == nil {
			t.Errorf("%s: accepted as %v Wh", c.name, wh)
		}
	}
}

// DEF-SESSION, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: every request in force says in
// plain words what ends it, with no identifier of the code or the graph; a
// level target is the energy it converts to.
func TestRequestsSayWhatEndsThemInPlainWords(t *testing.T) {
	s := sessionAt(t0)
	conv := request.Conversion{CapacityWh: 50000, Efficiency: 1}
	until := t0.Add(time.Hour)
	b := put(t, request.Book{}, request.Request{Kind: request.Forced, W: 3000, Until: until}, t0, s)
	b = put(t, b, request.Request{Kind: request.Goal, WantLevel: &request.Level{Start: 20, Goal: 80}}, t0, s, conv)
	_, v := b.At(t0.Add(step), nil, s, false, conv)
	if v.Target.Wh != 30000 {
		t.Fatalf("the level target in energy: %+v", v.Target)
	}
	for name, words := range map[string]string{"forced run": v.Ends, "target": v.TargetEnds, "target text": v.Target.Text} {
		if words == "" || internalWords.MatchString(words) {
			t.Errorf("%s says %q", name, words)
		}
	}
	for _, want := range []string{"until 13:00 today or the session ends"} {
		if !strings.Contains(v.Ends, want) {
			t.Errorf("a forced run's end %q lacks %q", v.Ends, want)
		}
	}
	if !strings.Contains(v.TargetEnds, "the target is reached") {
		t.Errorf("a target's end %q lacks the target being reached", v.TargetEnds)
	}
}

// put sets a request and fails the test if it is refused; the conversion is
// the one given, else a capacity of 10 kWh at full efficiency.
func put(t *testing.T, b request.Book, r request.Request, now time.Time, s request.Session, conv ...request.Conversion) request.Book {
	t.Helper()
	c := request.Conversion{CapacityWh: 10000, Efficiency: 1}
	if len(conv) > 0 {
		c = conv[0]
	}
	nb, err := b.Set(r, now, s, true, c)
	if err != nil {
		t.Fatalf("request refused: %v", err)
	}
	return nb
}

// REQ-CHARGE-LEVEL-TARGET-001.C1: a target whose level cannot be converted is
// refused at intake with its reason, and the earlier target stays in force,
// whatever the reason: no capacity, a level out of range, a goal at or below
// its start, an efficiency out of range, a one-off target of no energy.
func TestUnconvertibleLevelTargetIsRefusedAndLeavesTheEarlierInForce(t *testing.T) {
	s := sessionAt(t0)
	good := request.Conversion{CapacityWh: 10000, Efficiency: 1}
	lvl := func(start, goal, capWh float64) request.Request {
		return request.Request{Kind: request.Goal, WantLevel: &request.Level{Start: start, Goal: goal, CapacityWh: capWh}}
	}
	for _, c := range []struct {
		name string
		r    request.Request
		conv request.Conversion
	}{
		{"no capacity given or configured", lvl(0, 50, 0), request.Conversion{}},
		{"goal above 100", lvl(0, 101, 0), good},
		{"start below 0", lvl(-1, 50, 0), good},
		{"goal equal to start", lvl(50, 50, 0), good},
		{"goal below start", lvl(60, 50, 0), good},
		{"efficiency above 1", lvl(0, 50, 0), request.Conversion{CapacityWh: 10000, Efficiency: 1.5}},
		{"efficiency negative", lvl(0, 50, 0), request.Conversion{CapacityWh: 10000, Efficiency: -0.5}},
		{"no energy", request.Request{Kind: request.Goal, WantWh: 0}, good},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := put(t, request.Book{}, request.Request{Kind: request.Goal, WantWh: 1000}, t0, s)
			nb, err := b.Set(c.r, t0.Add(step), s, true, c.conv)
			if err == nil {
				t.Fatal("an unconvertible target was accepted")
			}
			_, v := nb.At(t0.Add(2*step), nil, s, false, c.conv)
			if v.Target.Wh != 1000 || len(v.Lapsed) != 0 {
				t.Errorf("the earlier target did not stay in force: %+v", v)
			}
		})
	}
	// Near-miss and boundary: the smallest convertible level is accepted and governs.
	b := put(t, request.Book{}, request.Request{Kind: request.Goal, WantWh: 1000}, t0, s)
	if _, err := b.Set(lvl(99, 100, 0), t0.Add(step), s, true, good); err != nil {
		t.Errorf("a goal one point above its start up to 100 %% was refused: %v", err)
	}
	// A capacity given with the request stands in for a missing configured one.
	if _, err := b.Set(lvl(0, 50, 20000), t0.Add(step), s, true, request.Conversion{}); err != nil {
		t.Errorf("a request giving its own capacity was refused: %v", err)
	}
}

// REQ-CHARGE-LEVEL-TARGET-001.C1, DEC-ONE-OFF-TARGET-REPLACES-FOR-SESSION: Set
// admits every kind of request through one check; a refused request of any
// kind leaves the earlier stop, forced run and target in force, and none
// comes back when the configuration changes.
func TestRefusedRequestLeavesEarlierRequestsInForce(t *testing.T) {
	s := sessionAt(t0)
	conv := request.Conversion{CapacityWh: 10000, Efficiency: 1}
	nan, inf := math.NaN(), math.Inf(1)
	for _, c := range []struct {
		name string
		r    request.Request
	}{
		{"unknown kind none", request.Request{Kind: request.None}},
		{"unknown kind 99", request.Request{Kind: request.Kind(99)}},
		{"end equal to now", request.Request{Kind: request.Stop, Until: t0.Add(step)}},
		{"end before now", request.Request{Kind: request.Forced, W: 1000, Until: t0}},
		{"goal with end passed", request.Request{Kind: request.Goal, WantWh: 500, Until: t0}},
		{"forced NaN", request.Request{Kind: request.Forced, W: nan, EnergyWh: 1e6}},
		{"forced +Inf", request.Request{Kind: request.Forced, W: inf, EnergyWh: 1e6}},
		{"forced negative", request.Request{Kind: request.Forced, W: -1, EnergyWh: 1e6}},
		{"target +Inf energy", request.Request{Kind: request.Goal, WantWh: inf}},
		{"target NaN energy", request.Request{Kind: request.Goal, WantWh: nan}},
		{"level +Inf capacity", request.Request{Kind: request.Goal, WantLevel: &request.Level{Start: 0, Goal: 50, CapacityWh: inf}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			b := put(t, request.Book{}, request.Request{Kind: request.Goal, WantWh: 1000}, t0, s)
			b = put(t, b, request.Request{Kind: request.Forced, W: 3000, EnergyWh: 1e6}, t0, s)
			nb, err := b.Set(c.r, t0.Add(step), s, true, conv)
			if err == nil {
				t.Fatal("an invalid request was accepted")
			}
			_, v := nb.At(t0.Add(2*step), nil, s, false, conv)
			if v.Command != request.Forced || v.W != 3000 || v.Target.Wh != 1000 || len(v.Lapsed) != 0 {
				t.Errorf("the earlier forced run and target did not stay in force: %+v", v)
			}
			// An earlier stop stays too.
			sb := put(t, request.Book{}, request.Request{Kind: request.Stop}, t0, s)
			nsb, err := sb.Set(c.r, t0.Add(step), s, true, conv)
			if err == nil {
				t.Fatal("an invalid request was accepted over a stop")
			}
			_, v = nsb.At(t0.Add(2*step), nil, s, false, conv)
			if v.Command != request.Stop || len(v.Lapsed) != 0 {
				t.Errorf("the earlier stop did not stay in force: %+v", v)
			}
		})
	}
	// Boundary: an end one instant after now, and a forced run of no power, are admitted.
	b := request.Book{}
	if _, err := b.Set(request.Request{Kind: request.Stop, Until: t0.Add(step + 1)}, t0.Add(step), s, true, conv); err != nil {
		t.Errorf("an end just after now was refused: %v", err)
	}
	if _, err := b.Set(request.Request{Kind: request.Forced, W: 0, EnergyWh: 1e6}, t0.Add(step), s, true, conv); err != nil {
		t.Errorf("a forced run of 0 W was refused: %v", err)
	}
}

// DEF-FORCED-RUN, REQ-ONE-OFF-LIFETIME-001.C1: a forced run bounded by an
// amount of energy runs while the energy delivered since it was made is below
// the amount (positive, and one watt-hour short), and ends at the amount
// (boundary), whatever total the load had when it was made.
func TestForcedRunEndsWhereItsEnergyIsDelivered(t *testing.T) {
	const base, bound = 4000.0, 2000.0
	s := request.Session{Start: t0, TotalWh: base}
	b := put(t, request.Book{}, request.Request{Kind: request.Forced, W: 3000, EnergyWh: bound}, t0, s)
	for _, c := range []struct {
		name      string
		delivered float64
		runs      bool
	}{
		{"positive: nothing delivered", 0, true},
		{"near-miss: one watt-hour short", bound - 1, true},
		{"boundary: at the amount", bound, false},
		{"positive: over the amount", bound + 1, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			at := s
			at.TotalWh = base + c.delivered
			nb, v := b.At(t0.Add(step), nil, at, false, request.Conversion{})
			if got := v.Command == request.Forced; got != c.runs {
				t.Fatalf("%v Wh delivered of %v: in force %v, want %v", c.delivered, bound, got, c.runs)
			}
			if !c.runs && (len(v.Lapsed) != 1 || v.Lapsed[0].Why != "its energy was delivered" || len(nb.Requests()) != 0) {
				t.Errorf("the ended run lapsed as %+v, book %v", v.Lapsed, nb.Requests())
			}
		})
	}
}

// REQ-ONE-OFF-LIFETIME-001.C1: a forced run for a duration is held as the
// absolute end it makes at the request, never as a duration to start again.
func TestDurationBecomesAnAbsoluteEndAtTheRequest(t *testing.T) {
	s := sessionAt(t0)
	b := put(t, request.Book{}, request.Request{Kind: request.Forced, W: 3000, For: 10 * time.Minute}, t0, s)
	if got := b.Requests(); len(got) != 1 || !got[0].Until.Equal(t0.Add(10*time.Minute)) || got[0].For != 0 {
		t.Fatalf("the request held is %+v, want an end at %v", got, t0.Add(10*time.Minute))
	}
	if _, v := b.At(t0.Add(10*time.Minute-step), nil, s, false, request.Conversion{}); v.Command != request.Forced {
		t.Errorf("one step before the end the run is %+v", v)
	}
	if _, v := b.At(t0.Add(10*time.Minute), nil, s, false, request.Conversion{}); v.Command != request.None {
		t.Errorf("at the end the run is %+v", v)
	}
}

// OBL-SAFETY-001, DEF-FORCED-RUN: a forced run is bounded by an end or an
// energy; one with neither is refused, as is a duration given beside an end,
// and the refusal names every problem at once, leaving the book unchanged.
func TestRefusalNamesEveryProblemAndAnUnboundedRunIsRefused(t *testing.T) {
	held := put(t, request.Book{}, request.Request{Kind: request.Stop}, t0, sessionAt(t0))
	nb, err := held.Set(request.Request{Kind: request.Forced, W: math.NaN(), EnergyWh: -1, By: t0.Add(time.Hour), For: time.Minute, Until: t0},
		t0, request.Session{}, true, request.Conversion{})
	if err == nil {
		t.Fatal("admitted")
	}
	for _, want := range []string{"no session is open", "a duration is only for a forced run with no stated end", "stated end is not after", "A deadline is only for a target", "not a finite power", "not a finite amount"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
	if len(nb.Requests()) != 1 || nb.Requests()[0].Kind != request.Stop {
		t.Errorf("the refusal changed the book: %v", nb.Requests())
	}
	if _, err := (request.Book{}).Set(request.Request{Kind: request.Forced, W: 3000}, t0, sessionAt(t0), true, request.Conversion{}); err == nil || !strings.Contains(err.Error(), "needs an end") {
		t.Errorf("an unbounded forced run was admitted: %v", err)
	}
}

// REQ-ONE-OFF-LIFETIME-001.C2: the book kept in the state file is read back as
// it was: every kind, a level target with its start, and every bound.
func TestBookRoundTripsThroughJSON(t *testing.T) {
	s := request.Session{Start: t0, TotalWh: 1500}
	conv := request.Conversion{CapacityWh: 50000}
	b := put(t, request.Book{}, request.Request{Kind: request.Forced, W: 3000, EnergyWh: 800, Until: t0.Add(time.Hour)}, t0, s)
	b = put(t, b, request.Request{Kind: request.Goal, WantLevel: &request.Level{Start: 20, Goal: 80}, By: t0.Add(5 * time.Hour)}, t0, s, conv)
	raw, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	var back request.Book
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	at := t0.Add(step)
	_, want := b.At(at, nil, s, false, conv)
	_, got := back.At(at, nil, s, false, conv)
	if !reflect.DeepEqual(want, got) || want.Command != request.Forced || !want.Target.Set() || want.Target.BaseWh != 1500 {
		t.Errorf("the book read back says %+v, want %+v", got, want)
	}
	over := s
	over.TotalWh = 1500 + 800
	if _, v := back.At(at, nil, over, false, conv); v.Command != request.None {
		t.Errorf("the energy bound did not survive: %+v", v)
	}
}

// OBL-SAFETY-001.C3, REQ-ONE-OFF-LIFETIME-001.C2: a book is read back only if
// every request in it is one Set could hold; a refused book names every
// problem, and a valid one decodes (control).
func TestBookReadBackRefusesWhatNoRequestCouldBeMadeWith(t *testing.T) {
	ses := `"Session":"2026-12-11T12:00:00Z"`
	for _, c := range []struct {
		name, book, want string
	}{
		{"forced with no end and no energy", `[{"Kind":2,"W":3000,` + ses + `}]`, "needs an end"},
		{"negative power", `[{"Kind":2,"W":-1,"EnergyWh":5,` + ses + `}]`, "not a finite power"},
		{"energy on a stop", `[{"Kind":1,"EnergyWh":5,` + ses + `}]`, "is only for a forced run"},
		{"energy on a goal", `[{"Kind":3,"WantWh":5,"EnergyWh":5,` + ses + `}]`, "is only for a forced run"},
		{"a duration held", `[{"Kind":2,"W":3000,"For":1000,` + ses + `}]`, "a duration is never held"},
		{"two forced runs", `[{"Kind":2,"EnergyWh":5,` + ses + `},{"Kind":2,"EnergyWh":6,` + ses + `}]`, "conflict"},
		{"a stop and a forced run", `[{"Kind":1,` + ses + `},{"Kind":2,"EnergyWh":6,` + ses + `}]`, "conflict"},
		{"negative base", `[{"Kind":2,"EnergyWh":5,"BaseWh":-1,` + ses + `}]`, "not a finite total"},
		{"unknown kind", `[{"Kind":9}]`, "is not one this load takes"},
		{"deadline on a stop", `[{"Kind":1,"By":"2026-12-12T00:00:00Z",` + ses + `}]`, "A deadline is only for a target"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var b request.Book
			err := json.Unmarshal([]byte(c.book), &b)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Errorf("read back with %v, want a refusal naming %q", err, c.want)
			}
			if len(b.Requests()) != 0 {
				t.Errorf("a refused book held %v", b.Requests())
			}
		})
	}
	both := `[{"Kind":2,"W":-1,"For":1,` + ses + `}]`
	var b request.Book
	err := json.Unmarshal([]byte(both), &b)
	if err == nil || !strings.Contains(err.Error(), "needs an end") || !strings.Contains(err.Error(), "not a finite power") || !strings.Contains(err.Error(), "never held") {
		t.Errorf("the refusal does not name every problem: %v", err)
	}
	var ok request.Book
	if err := json.Unmarshal([]byte(`[{"Kind":2,"W":3000,"EnergyWh":5,"BaseWh":0,`+ses+`},{"Kind":3,"WantWh":9,`+ses+`}]`), &ok); err != nil || len(ok.Requests()) != 2 {
		t.Errorf("a valid book (forced run beside a target) was refused: %v", err)
	}
}

// OBL-SAFETY-001.C1, REQ-ONE-OFF-LIFETIME-001.C2: a restored book is judged at
// the first step with its own time: an end that passed, or is exactly now,
// lapses with its reason; a target past its deadline stays (it is overdue); a
// forced run measured on energy whose base is above the total (the energy
// record was lost) lapses, while one at the total (delivered nothing) stays.
func TestRestoredBookIsJudgedAtTheFirstStep(t *testing.T) {
	s := request.Session{Start: t0, TotalWh: 100}
	read := func(js string) request.Book {
		var b request.Book
		if err := json.Unmarshal([]byte(js), &b); err != nil {
			t.Fatal(err)
		}
		return b
	}
	ses := `"Session":"` + t0.Format(time.RFC3339) + `"`
	end := func(d time.Duration) string { return `"Until":"` + t0.Add(d).Format(time.RFC3339) + `"` }
	for _, c := range []struct {
		name, book string
		kept       bool
		why        string
	}{
		{"a stop whose end passed", `[{"Kind":1,` + end(-time.Second) + `,` + ses + `}]`, false, "its stated time passed"},
		{"a stop ending exactly now", `[{"Kind":1,` + end(0) + `,` + ses + `}]`, false, "its stated time passed"},
		{"a stop ending a second on", `[{"Kind":1,` + end(time.Second) + `,` + ses + `}]`, true, ""},
		{"a goal past its deadline", `[{"Kind":3,"WantWh":500,"By":"` + t0.Add(-time.Hour).Format(time.RFC3339) + `",` + ses + `}]`, true, ""},
		{"an energy run whose record is behind", `[{"Kind":2,"EnergyWh":50,"BaseWh":101,` + ses + `}]`, false, "its energy record is behind"},
		{"an energy run at its base", `[{"Kind":2,"EnergyWh":50,"BaseWh":100,` + ses + `}]`, true, ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			nb, v := read(c.book).At(t0, nil, s, false, request.Conversion{})
			if got := len(nb.Requests()) == 1; got != c.kept {
				t.Errorf("kept %v, want %v (lapsed %v)", got, c.kept, v.Lapsed)
			}
			if c.why != "" && (len(v.Lapsed) != 1 || v.Lapsed[0].Why != c.why) {
				t.Errorf("lapsed %v, want %q", v.Lapsed, c.why)
			}
		})
	}
}

// OBL-USABILITY-001.C1: a stated end is said as a person says it: across the
// turn of the year, within a year, with no year (near-miss); a year away,
// with it (boundary).
func TestAStatedEndNamesItsYearOnlyAYearOrMoreAway(t *testing.T) {
	now := time.Date(2026, 12, 31, 22, 0, 0, 0, time.UTC)
	s := request.Session{Start: now.Add(-time.Hour)}
	for until, want := range map[time.Time]string{
		time.Date(2027, 1, 1, 7, 0, 0, 0, time.UTC): "until 07:00 tomorrow",
		now.AddDate(1, 0, 0).Add(-time.Minute):      "until 21:59 on Fri 31 Dec",
		now.AddDate(1, 0, 0):                        "until 22:00 on Fri 31 Dec 2027",
	} {
		b, err := request.Book{}.Set(request.Request{Kind: request.Forced, W: 3000, Until: until}, now, s, true, request.Conversion{})
		if err != nil {
			t.Fatal(err)
		}
		_, v := b.At(now, nil, s, false, request.Conversion{})
		if !strings.HasPrefix(v.Ends, want+" ") && v.Ends != want {
			t.Errorf("an end at %v reads %q, want %q", until, v.Ends, want)
		}
	}
}

// OBL-USABILITY-001.C1: a stated end reads as minutes, never seconds, and as
// today, tomorrow or a dated day.
func TestAStatedEndReadsWithoutSecondsAsTodayTomorrowOrADay(t *testing.T) {
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	s := request.Session{Start: now.Add(-time.Hour)}
	for name, c := range map[string]struct {
		until time.Time
		want  string
	}{
		"same day with seconds": {time.Date(2026, 12, 19, 18, 5, 53, 0, time.UTC), "until 18:05 today"},
		"next day":              {time.Date(2026, 12, 20, 7, 30, 0, 0, time.UTC), "until 07:30 tomorrow"},
		"three days away":       {time.Date(2026, 12, 22, 7, 30, 9, 0, time.UTC), "until 07:30 on Tue 22 Dec"},
		"a year away":           {time.Date(2027, 12, 19, 10, 0, 0, 0, time.UTC), "until 10:00 on Sun 19 Dec 2027"},
	} {
		t.Run(name, func(t *testing.T) {
			b, err := request.Book{}.Set(request.Request{Kind: request.Forced, W: 3000, Until: c.until}, now, s, true, request.Conversion{})
			if err != nil {
				t.Fatal(err)
			}
			_, v := b.At(now, nil, s, false, request.Conversion{})
			if !strings.HasPrefix(v.Ends, c.want) {
				t.Errorf("an end at %v reads %q, want %q", c.until, v.Ends, c.want)
			}
		})
	}
}
