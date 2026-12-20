package simprofile_test

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// quiet is a driver whose run state, once silenced, is unknown with no
// condition raised: a driver the declaration says reports it that does not say.
type quiet struct {
	load.Driver
	mu     sync.Mutex
	silent bool
}

func (q *quiet) silence(on bool) { q.mu.Lock(); q.silent = on; q.mu.Unlock() }

func (q *quiet) Report() load.Report {
	r := q.Driver.Report()
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.silent {
		r.RunState, r.Conditions = protect.Unknown, nil
	}
	return r
}

// lagging is a driver whose run state is the one its load had lag ago.
type lagging struct {
	load.Driver
	now  func() time.Time
	lag  time.Duration
	mu   sync.Mutex
	seen []struct {
		at time.Time
		rs protect.Found
	}
}

func (l *lagging) Report() load.Report {
	r := l.Driver.Report()
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.seen = append(l.seen, struct {
		at time.Time
		rs protect.Found
	}{now, r.RunState})
	r.RunState = l.seen[0].rs
	for _, s := range l.seen {
		if !s.at.After(now.Add(-l.lag)) {
			r.RunState = s.rs
		}
	}
	return r
}

// REQ-COMMISSIONING-CHECK-001.C8, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES: a run
// state the declaration says is reported that is missing is treated as missing:
// a load that never reports it is not ready and is not controlled, and one that
// stops reporting it during the check ends the check as interrupted, for both
// control shapes; neither passes with the comparison unmade.
func TestARunStateTheDeclarationSaysIsReportedButIsMissingIsNotPassed(t *testing.T) {
	for _, name := range []string{"wa", "sw"} {
		for _, when := range []string{"from the start", "during the check"} {
			t.Run(name+" "+when, func(t *testing.T) {
				qs := map[string]*quiet{}
				r := newRigWrapping(t, func(n string, d load.Driver) load.Driver {
					qs[n] = &quiet{Driver: d}
					return qs[n]
				})
				start := r.clk.Now()
				silenced := when == "from the start"
				qs[name].silence(silenced)
				rec := commission.Run(context.Background(), commission.Env{Path: r.paths.Commissioning, Load: name, Sleep: func(d time.Duration) {
					r.sleep(d)
					if !silenced && r.clk.Now().Sub(start) > 50*time.Second {
						silenced = true
						qs[name].silence(true)
					}
				}})
				if rec.Passed {
					t.Fatalf("the check passed with no run state reported\n%s", commission.Report(name, rec, "site.yaml"))
				}
				want := commission.KindNotReady
				if when == "during the check" {
					want = commission.KindInterrupted
				} else if len(rec.Steps) > 0 {
					t.Errorf("the load was commanded %d times though its run state was never reported", len(rec.Steps))
				}
				if !has(rec, want) {
					t.Errorf("want %s, got %v", want, kinds(rec))
				}
			})
		}
	}
}

// REQ-COMMISSIONING-CHECK-001.C8: a reported state that has not yet caught up
// with the draw is given two report intervals: one lagging by less passes, one
// that does not catch up within them is reported.
func TestRunStateIsGivenTwoReportIntervalsToCatchUp(t *testing.T) {
	for _, name := range []string{"wa", "sw"} {
		for _, c := range []struct {
			lag  time.Duration
			want bool // a run-state finding
		}{{5 * time.Second, false}, {15 * time.Second, false}, {45 * time.Second, true}} {
			t.Run(name+" "+c.lag.String(), func(t *testing.T) {
				var r *rig
				var l *lagging
				r = newRigWrapping(t, func(n string, d load.Driver) load.Driver {
					lg := &lagging{Driver: d, lag: c.lag, now: func() time.Time { return r.clk.Now() }}
					if n == name {
						l = lg
					}
					return lg
				})
				_ = l
				rec := r.check(name)
				if got := has(rec, commission.KindRunState); got != c.want {
					t.Errorf("a run state lagging %s: run-state finding %v, want %v: %v\n%s", c.lag, got, c.want, kinds(rec), commission.Report(name, rec, "site.yaml"))
				}
			})
		}
	}
}

// REQ-COMMISSIONING-CHECK-001.C9: a progress that moves, but at well below the
// configured minimum, and one just above the maximum are judged with one
// reported step allowed either way: inside that step passes, outside is
// reported. A fall of exactly one step is not "fell" but is still below the
// minimum; a fall of two is reported as a fall. Rates are per hour; the
// simulated device moves at the middle (40) by default.
func TestProgressNearMissesAndTheAllowedStep(t *testing.T) {
	const mid = 40.0
	for _, c := range []struct {
		name string
		rate float64 // percent per hour; the configured range is 20 to 60
		want string  // a finding kind, empty for a pass
		says string  // text of the finding
	}{
		{"moving at 0.4 of the minimum", 8, commission.KindProgress, "below the configured minimum of 20"},
		{"just under the minimum, inside the allowed step", 18, "", ""},
		{"just above the maximum, inside the allowed step", 63, "", ""},
		{"above the maximum by more than the allowed step", 78, commission.KindProgress, "above the configured maximum of 60"},
		{"a fall of exactly one step", -8, commission.KindProgress, "moved by -1"},
		{"a fall of two steps", -14, commission.KindProgress, "fell by 2"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.fleet.Device("wa").SetProgressRate(c.rate / mid)
			rec := r.check("wa")
			if c.want == "" {
				if !rec.Passed {
					t.Fatalf("a progress inside the allowed step failed: %v\n%s", kinds(rec), commission.Report("wa", rec, "site.yaml"))
				}
				return
			}
			if rec.Passed || !has(rec, c.want) || !strings.Contains(commission.Report("wa", rec, "site.yaml"), c.says) {
				t.Errorf("want a %s finding saying %q: passed %v, %v\n%s", c.want, c.says, rec.Passed, kinds(rec), commission.Report("wa", rec, "site.yaml"))
			}
		})
	}
}

// REQ-DEVICE-SIMULATOR-001.C2: the deviations the check guards against that an
// on/off load can have are each set on a simulated on/off device and reported.
func TestEveryGuardedDeviationOfAnOnOffLoadIsReported(t *testing.T) {
	cases := []struct {
		name string
		set  func(d *simprofile.Device)
		want []string
		says string // text of the first wanted finding, where it is one
	}{
		{"a load that stays on when commanded off", func(d *simprofile.Device) { d.ChangeByItself(true); d.RefuseCommands(true) },
			[]string{commission.KindNotStopped}, "commanded off but still drew"},
		{"refused commands", func(d *simprofile.Device) { d.RefuseCommands(true) }, []string{commission.KindProgressStuck, commission.KindCoarseResolution}, ""},
		{"an ignored fail-safe", func(d *simprofile.Device) { d.IgnoreFailSafe(true) }, []string{commission.KindFailSafe}, ""},
		{"a slow response", func(d *simprofile.Device) { d.SetSlowResponse(20 * time.Second) }, []string{commission.KindSlowResponse}, ""},
		{"a draw the site does not see", func(d *simprofile.Device) { d.SetDrawAtSite(0.2) }, []string{commission.KindSiteDisagrees}, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			c.set(r.fleet.Device("sw"))
			r.sleep(12 * time.Second)
			rec := r.check("sw")
			if rec.Passed {
				t.Fatalf("the deviation was not reported: the check passed\n%s", commission.Report("sw", rec, "site.yaml"))
			}
			if c.name == "refused commands" {
				// REQ-COMMISSIONING-CHECK-001.C1, .C4: a device that ignores a
				// command is named as not following, a fault, with no proposal.
				text := commission.Report("sw", rec, "site.yaml")
				if len(rec.Faults) == 0 || rec.Proposal != nil || !strings.Contains(text, "did not follow") {
					t.Errorf("a refusing device: faults %+v proposal %+v, want a fault, no proposal and steps reading did not follow\n%s", rec.Faults, rec.Proposal, text)
				}
			}
			for _, w := range c.want {
				if has(rec, w) {
					if c.says != "" && !strings.Contains(commission.Report("sw", rec, "site.yaml"), c.says) {
						t.Errorf("the %s finding does not say %q\n%s", w, c.says, commission.Report("sw", rec, "site.yaml"))
					}
					return
				}
			}
			t.Errorf("want one of %v, got %v\n%s", c.want, kinds(rec), commission.Report("sw", rec, "site.yaml"))
		})
	}
}

// mute is a driver that drops one reported reading its declaration says it
// reports, leaving the rest of the load's report as it is; it passes on the
// check's handle to stop the refreshing.
type mute struct {
	load.Driver
	progress, energy bool
}

func (m *mute) SetRefreshing(on bool) {
	if r, ok := m.Driver.(load.Refresher); ok {
		r.SetRefreshing(on)
	}
}

func (m *mute) Report() load.Report {
	r := m.Driver.Report()
	if m.progress {
		r.Progress = site.Reading{}
	}
	if m.energy {
		r.Energy = site.Reading{}
	}
	return r
}

// REQ-COMMISSIONING-CHECK-001.C9 and .C10: a reading the declaration says the
// load reports, that never arrives, is reported as no reading, and the check
// does not pass with the comparison unmade.
func TestAReadingTheDeclarationSaysIsReportedButNeverArrivesIsReported(t *testing.T) {
	for _, c := range []struct {
		name, role, says string
	}{
		{"progress", "progress", "reports its progress"},
		{"energy", "energy", "no cumulative energy"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := newRigWrapping(t, func(n string, d load.Driver) load.Driver {
				if n != "wa" {
					return d
				}
				return &mute{Driver: d, progress: c.role == "progress", energy: c.role == "energy"}
			})
			rec := r.check("wa")
			if rec.Passed || !has(rec, commission.KindNoReading) || !strings.Contains(commission.Report("wa", rec, "site.yaml"), c.says) {
				t.Errorf("want a %s finding saying %q: passed %v, %v\n%s", commission.KindNoReading, c.says, rec.Passed, kinds(rec), commission.Report("wa", rec, "site.yaml"))
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C8: the run state is given two report intervals
// (30 s here) to catch up with the draw, counted from the moment the check
// first judges it, which is after the load's response time. A state lagging the
// draw by exactly the most the window allows passes; one second more is
// reported. The lags are the draw-to-state lag at that boundary for each shape
// (the window plus the time the check waits for the response before judging).
func TestRunStateLagBoundaryIsTwoReportIntervals(t *testing.T) {
	for _, name := range []string{"wa", "sw"} {
		edge := map[string]time.Duration{"wa": 21 * time.Second, "sw": 31 * time.Second}[name]
		for _, c := range []struct {
			lag  time.Duration
			want bool
		}{{edge, false}, {edge + time.Second, true}} {
			t.Run(name+" "+c.lag.String(), func(t *testing.T) {
				var r *rig
				r = newRigWrapping(t, func(n string, d load.Driver) load.Driver {
					return &lagging{Driver: d, lag: c.lag, now: func() time.Time { return r.clk.Now() }}
				})
				rec := r.check(name)
				if got := has(rec, commission.KindRunState); got != c.want {
					t.Errorf("a run state lagging %s: run-state finding %v, want %v: %v\n%s", c.lag, got, c.want, kinds(rec), commission.Report(name, rec, "site.yaml"))
				}
			})
		}
	}
}

// scripted is a driver whose reported progress is a count of scripted changes:
// it reads its base value until the load first draws at the top of its range,
// then goes up by one at each offset from that moment, as received. The check
// holds the load at the top of its range from that moment, so the offsets are
// the progress's own times within the hold.
type scripted struct {
	load.Driver
	offs    []time.Duration
	trigger time.Time
}

func (s *scripted) SetRefreshing(on bool) {
	if r, ok := s.Driver.(load.Refresher); ok {
		r.SetRefreshing(on)
	}
}

func (s *scripted) Report() load.Report {
	r := s.Driver.Report()
	if r.Draw.Received.IsZero() {
		return r
	}
	if s.trigger.IsZero() && r.Draw.Value >= 4000 {
		s.trigger = r.Draw.Received
	}
	v := 10.0
	if !s.trigger.IsZero() {
		for _, o := range s.offs {
			if !r.Draw.Received.Before(s.trigger.Add(o)) {
				v++
			}
		}
	}
	r.Progress.Value, r.Progress.Received = v, r.Draw.Received
	return r
}

// checkScripted is the check of the continuous load with its progress changing
// at the offsets given from the start of its hold at the top of its range.
func checkScripted(t *testing.T, offs ...time.Duration) commission.Record {
	t.Helper()
	r := newRigWrapping(t, func(n string, d load.Driver) load.Driver {
		if n != "wa" {
			return d
		}
		return &scripted{Driver: d, offs: offs}
	})
	return r.check("wa")
}

// REQ-COMMISSIONING-CHECK-001.C9: a progress that moves exactly once within
// the bound is not "did not move": it is judged by the rate it moved at, which
// over the whole hold is below the configured minimum, and reported as such.
func TestProgressThatMovesOnceWithinTheBoundIsJudgedByItsRate(t *testing.T) {
	rec := checkScripted(t, 10*time.Second)
	rep := commission.Report("wa", rec, "site.yaml")
	if rec.Passed || has(rec, commission.KindProgressStuck) || !has(rec, commission.KindProgress) ||
		!strings.Contains(rep, "moved by 1") || !strings.Contains(rep, "below the configured minimum of 20") {
		t.Errorf("want a %s finding that the one change is below the minimum rate: passed %v, %v\n%s", commission.KindProgress, rec.Passed, kinds(rec), rep)
	}
}

// REQ-COMMISSIONING-CHECK-001.C9: the time the configured minimum rate needs to
// move the progress two steps, with two report intervals, is the bound (here
// 6 min and 2 x 10 s from the start of the hold): a second change received just
// inside it and exactly at it are counted and the load passes; one received at
// the first moment after it is not counted, and is reported.
func TestASecondProgressChangeIsCountedUpToTheBoundAndNotAfter(t *testing.T) {
	const bound = 380 * time.Second
	for _, c := range []struct {
		name   string
		second time.Duration
		pass   bool
	}{
		{"near-miss: a second inside the bound", bound - time.Second, true},
		{"boundary: a second exactly at the bound", bound, true},
		{"boundary: a second at the first moment after it", bound + time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			rec := checkScripted(t, 10*time.Second, c.second)
			rep := commission.Report("wa", rec, "site.yaml")
			if c.pass && !rec.Passed {
				t.Fatalf("a second change inside the bound was not counted: %v\n%s", kinds(rec), rep)
			}
			if !c.pass && (rec.Passed || !has(rec, commission.KindProgress) || !strings.Contains(rep, "moved by 1")) {
				t.Errorf("a second change after the bound was counted: passed %v, %v\n%s", rec.Passed, kinds(rec), rep)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C9, REQ-COMMISSIONING-CHECK-001.C10: where a limit
// holds the sweep short of the top of the load's range, the progress is not
// compared, which the record says by the range not reached and the limit that
// held it: the load passes with no progress finding, even where its progress
// does not move. The same load with no limit holding it is reported as stuck.
func TestALimitHeldSweepRecordsTheRangeNotReachedAndMakesNoProgressFinding(t *testing.T) {
	held := newRig(t, [3]string{"site.yaml", "  import_limit_w: 0", "  import_limit_w: 500"})
	// Solar that lets the load draw 2300 W within the import limit of 500 W: it holds the
	// sweep short of the top of the load's range.
	held.site.SetSolar(simsite.Constant(2300))
	held.fleet.Device("wa").SetProgressRate(0)
	rec := held.check("wa")
	if !rec.Passed || len(rec.Findings) != 0 {
		t.Fatalf("a limit-held sweep did not pass without a finding: %v\n%s", kinds(rec), commission.Report("wa", rec, "site.yaml"))
	}
	if rec.Unreached == nil || rec.Unreached.Limit != "the site's import limit" || !(rec.Unreached.FromW < rec.Unreached.ToW) {
		t.Errorf("the range not reached and its limit were not recorded: %+v", rec.Unreached)
	}

	free := newRig(t)
	free.fleet.Device("wa").SetProgressRate(0)
	if rec := free.check("wa"); !has(rec, commission.KindProgressStuck) || rec.Unreached != nil {
		t.Errorf("the same load with no limit holding it was not reported stuck: %v, unreached %+v", kinds(rec), rec.Unreached)
	}
}

// tooOld is a driver that, once set, refuses every command as past its
// deadline, so the one gate holds each command back as too late and delivers
// none.
type tooOld struct {
	load.Driver
	mu sync.Mutex
	on bool
}

func (d *tooOld) set(on bool) { d.mu.Lock(); d.on = on; d.mu.Unlock() }

func (d *tooOld) Send(p load.Passed) error {
	d.mu.Lock()
	on := d.on
	d.mu.Unlock()
	if on {
		return load.ErrExpired
	}
	return d.Driver.Send(p)
}

// REQ-COMMISSIONING-CHECK-001.C4, DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE:
// the gate holding back the command to stop an on/off load ends the check as
// interrupted at once: it carries no proposal and no fault, and it ends rather
// than hangs.
func TestCheckEndsInterruptedWhenTheGateRefusesTheStop(t *testing.T) {
	var d *tooOld
	r := newRigWrapping(t, func(n string, x load.Driver) load.Driver {
		if n != "sw" {
			return x
		}
		d = &tooOld{Driver: x}
		return d
	})
	r.sleep(12 * time.Second)
	d.set(true)
	done := make(chan commission.Record, 1)
	go func() { done <- r.check("sw") }()
	var rec commission.Record
	select {
	case rec = <-done:
	case <-time.After(60 * time.Second):
		t.Fatal("the check did not end")
	}
	if rec.Passed || len(rec.Findings) != 1 || rec.Findings[0].Kind != commission.KindInterrupted {
		t.Fatalf("want one %s finding, got passed=%v %v", commission.KindInterrupted, rec.Passed, rec.Findings)
	}
	if !strings.Contains(rec.Findings[0].Message, "command to stop the load was not given") {
		t.Errorf("the finding %q does not say the stop was not given", rec.Findings[0].Message)
	}
	if rec.Proposal != nil || len(rec.Faults) != 0 {
		t.Errorf("an incomplete check carries a proposal %+v or faults %+v", rec.Proposal, rec.Faults)
	}
}
