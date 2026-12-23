package main

import (
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
)

// The not-responding alert is walked through the whole program with the bridged
// on/off heater, read where the household reads it: the load's state and its
// alert count and kind. The heater is sent its command on every decision, so
// nothing outside the program marks a restart; each restart waits on the start
// rules and the reading phase, so the walk places the alert by the readings it
// can time itself, never to one control step from the first command.

const (
	outageState  = "solcharge/load/heater/state"
	outageAlerts = "solcharge/load/heater/alerts"
	// outageBaseInterval is the walk's configured retry interval; outageShift
	// is the whole number of reading intervals the boundary case changes it by.
	outageBaseInterval = 3 * time.Minute
	outageShift        = 30 * time.Second
	outageRetryCount   = 2
	outageAlertTime    = 20 * time.Second
)

var outageResponse = regexp.MustCompile(`(?m)^  response_time: (\S+)$`)

// outageMode is how the heater is made not to respond.
type outageMode int

const (
	// outageNeverDraws: told to start from off, it refuses every command.
	outageNeverDraws outageMode = iota
	// outageIgnoresRestart: running, it stops by itself and refuses every command.
	outageIgnoresRestart
	// outageFollowsRestart: running, it stops by itself and follows its restart.
	outageFollowsRestart
)

// outageTiming is every value the walk judges by, read back from the
// configuration it gave and the device declaration it ran.
type outageTiming struct {
	interval, alertTime, startTime, report, meter, response time.Duration
	count                                                   int
}

func outageTimingOf(t *testing.T, w *policyWalk) outageTiming {
	t.Helper()
	inst, err := config.ReadFileEnv(w.r.path, device.Compiled(), getenv)
	if err != nil {
		t.Fatal(err)
	}
	tu := inst.Tuning()
	m := outageResponse.FindStringSubmatch(dayHeaterProfile)
	if m == nil {
		t.Fatal("the heater's declaration states no response time")
	}
	resp, err := time.ParseDuration(m[1])
	if err != nil {
		t.Fatal(err)
	}
	return outageTiming{interval: tu.RetryInterval, count: tu.RetryCount, alertTime: tu.AlertTime,
		startTime: tu.StartTime, report: tu.ReportInterval, meter: w.r.every, response: resp}
}

// outageSeen is what one run of a case shows.
type outageSeen struct {
	timing outageTiming
	// anchor is the time the load was told to start (never draws) or stopped by
	// itself (the others), judged within a step; first is the earliest time the
	// load can first be judged not responding and last the latest.
	anchor, first, last time.Time
	// notResponding and alert are when the state and the alert count were first
	// read as such, zero where never within the stretch watched.
	notResponding, alert time.Time
	// early lists what was read before first plus the configured count times
	// the interval.
	early []string
	kind  string
	// drawW is the load's draw at the end of the watched stretch
	drawW float64
}

// outageRun walks one case: the heater made not to respond in the mode given,
// the retry interval as given, and the household's view stepped at the control
// step until the alert is read or the longest stretch it can come in has passed.
func outageRun(t *testing.T, mode outageMode, interval time.Duration) outageSeen {
	t.Helper()
	w := newPolicyWalk(t, filePolicy)
	writeTuning(t, w.r.path, "  alert_time: "+outageAlertTime.String()+"\n  retry_interval: "+interval.String()+"\n  retry_count: "+strconv.Itoa(outageRetryCount)+"\n")
	tm := outageTimingOf(t, w)
	r := w.r
	var mu sync.Mutex
	var readings []time.Time
	c := mqtt.NewClient(mqtt.NewClientOptions().AddBroker(r.b.URL).SetClientID("outage-readings").SetCleanSession(true))
	if tok := c.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		t.Fatal("the readings watcher cannot connect")
	}
	t.Cleanup(func() { c.Disconnect(100) })
	var advance func(time.Duration)
	// firstReadingAfter is the first reading of the heater's draw after t.
	firstReadingAfter := func(after time.Time) time.Time {
		mu.Lock()
		defer mu.Unlock()
		for _, at := range readings {
			if at.After(after) {
				return at
			}
		}
		return time.Time{}
	}
	var s outageSeen
	s.timing = tm
	w.run(func() {
		// A reading is stamped by the watcher when it is delivered to it, which can
		// be after the virtual clock has moved on. The rig counts what its devices
		// put on the broker, so after every move of the clock the walk waits until
		// the watcher has been delivered all that the devices sent since it
		// subscribed; every reading is then stamped with the time it was taken.
		var delivered atomic.Int64
		for topic := range r.bridge.fromDevice {
			isPower := topic == "home/heater/power"
			if tok := c.Subscribe(topic, 1, func(_ mqtt.Client, _ mqtt.Message) {
				if isPower {
					mu.Lock()
					readings = append(readings, r.vclk.Now())
					mu.Unlock()
				}
				delivered.Add(1)
			}); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
				t.Fatalf("the readings watcher cannot subscribe to %s", topic)
			}
		}
		r.settle()
		sentBefore := r.bridge.sent.Load()
		advance = func(d time.Duration) {
			r.advance(d)
			for end := time.Now().Add(10 * time.Second); delivered.Load() < r.bridge.sent.Load()-sentBefore; {
				if time.Now().After(end) {
					t.Fatalf("the readings watcher was delivered %d of the %d device messages", delivered.Load(), r.bridge.sent.Load()-sentBefore)
				}
				time.Sleep(100 * time.Microsecond)
			}
		}
		r.pubOn = true
		card := newCard(w)
		heater := r.bridge.fleet.Device("heater")
		// the charger is not plugged in, so the heater has the surplus
		r.cp.Plug(false)
		w.solarOf(0)
		advance(5 * time.Minute)
		before := len(heater.Commands())
		switch mode {
		case outageNeverDraws:
			heater.RefuseCommands(true)
			w.solarOf(4000)
			for i := 0; i < 100 && len(heater.Commands()) == before; i++ {
				advance(r.step)
			}
			if len(heater.Commands()) == before {
				t.Fatalf("the heater was never told to start")
			}
			// told to start within the step that has just passed
			s.anchor = r.vclk.Now()
			s.first = firstReadingAfter(s.anchor.Add(-r.step).Add(tm.response))
		default:
			w.solarOf(4000)
			advance(5 * time.Minute)
			if got, ok := card.is(outageState, func(v string) bool { return v == "running" }); !ok || r.heaterDrawW(r.vclk.Now()) < 1900 {
				t.Fatalf("the heater is %q and draws %.0f W before it stops by itself", got, r.heaterDrawW(r.vclk.Now()))
			}
			if mode == outageIgnoresRestart {
				heater.RefuseCommands(true)
			}
			heater.ChangeByItself(false)
			s.anchor = r.vclk.Now()
			if got := r.heaterDrawW(s.anchor); got != 0 {
				t.Fatalf("the heater draws %.0f W when it has stopped by itself", got)
			}
			// its first reading of no draw is the first one after it stopped
			s.first = firstReadingAfter(s.anchor)
		}
		// a reading is seen once it has been taken: step on to it
		for s.first.IsZero() {
			advance(r.step)
			if mode == outageNeverDraws {
				s.first = firstReadingAfter(s.anchor.Add(-r.step).Add(tm.response))
			} else {
				s.first = firstReadingAfter(s.anchor)
			}
		}
		earliest := s.first.Add(time.Duration(tm.count) * tm.interval)
		// the latest the alert can come: the readings after the response time
		// are at most one report interval later than the first possible, each
		// restart waits at most the start time and a reading, and the alert is
		// shown once the last site measurement has been taken and a step has
		// passed; the alert time bounds the alert from the state instead
		var latestJudge time.Time
		if mode == outageNeverDraws {
			latestJudge = firstReadingAfter(s.anchor.Add(tm.response))
		} else {
			latestJudge = s.first
		}
		if latestJudge.IsZero() {
			latestJudge = s.first.Add(tm.report)
		}
		perRestart := tm.startTime + tm.report
		s.last = latestJudge.Add(time.Duration(tm.count)*(tm.interval+perRestart) + tm.meter + r.step)
		for r.vclk.Now().Before(s.last.Add(2 * time.Minute)) {
			advance(r.step)
			time.Sleep(3 * time.Millisecond)
			now := r.vclk.Now()
			st, al := card.view.get(outageState), card.view.get(outageAlerts)
			if s.notResponding.IsZero() && st == "not responding" {
				s.notResponding = now
			}
			if s.alert.IsZero() && al != "" && al != "0" {
				s.alert = now
				s.kind = card.view.get(outageAlerts + "/attributes")
			}
			if now.Before(earliest) && (st == "not responding" || (al != "" && al != "0")) {
				s.early = append(s.early, now.Sub(s.first).String()+" state "+st+" alerts "+al)
			}
			if mode == outageFollowsRestart && !now.Before(s.last) {
				s.drawW = r.heaterDrawW(now)
				break
			}
			if !s.alert.IsZero() {
				break
			}
		}
	})
	return s
}

// outageSlow skips a walk under -short: a whole run of the program over a test
// broker in virtual time, run in the daily full run and on demand
// (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
func outageSlow(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: whole runs of the program over a test broker in virtual time; runs in the daily full run and on demand")
	}
}

// outageAlerted walks the case at the configured retry interval and at that
// interval changed by whole reading intervals, and judges the alert.
func outageAlerted(t *testing.T, mode outageMode) {
	outageSlow(t)
	var seen [2]outageSeen
	for i, iv := range []time.Duration{outageBaseInterval, outageBaseInterval + outageShift} {
		iv := iv
		t.Run(iv.String(), func(t *testing.T) {
			s := outageRun(t, mode, iv)
			seen[i] = s
			count := time.Duration(s.timing.count)
			if s.timing.count != outageRetryCount || s.timing.interval != iv || s.timing.alertTime != outageAlertTime {
				t.Fatalf("the configuration reads back as %+v, want count %d, interval %v, alert time %v", s.timing, outageRetryCount, iv, outageAlertTime)
			}
			// near-miss: before the first moment the load can be judged not
			// responding plus the configured count of intervals, no alert and the
			// load is not reported as not responding
			if len(s.early) > 0 {
				t.Errorf("before %v after the first judgeable reading the household was shown: %v", count*s.timing.interval, s.early)
			}
			// positive: the alert is shown, and no later than that moment plus the
			// alert time and the delay the start rules and the reading phase add
			if s.alert.IsZero() {
				t.Fatalf("no alert was shown by %v after the load stopped responding", s.last.Sub(s.anchor))
			}
			if s.alert.After(s.last) {
				t.Errorf("the alert was shown %v after the load was last told to run, later than the %v the configuration allows", s.alert.Sub(s.anchor), s.last.Sub(s.anchor))
			}
			if s.alert.Before(s.first.Add(count * s.timing.interval)) {
				t.Errorf("the alert was shown %v before the configured count of intervals had passed", s.first.Add(count*s.timing.interval).Sub(s.alert))
			}
			if !strings.Contains(s.kind, `"kind":"not-responding"`) || !strings.Contains(s.kind, "not responding to its commands") {
				t.Errorf("the alert is %s, want the not-responding kind in words", s.kind)
			}
			// presented within the configured alert time of the condition being
			// detected, the detection being the moment the household first sees
			// the load not responding; and not before it
			if s.notResponding.IsZero() {
				t.Fatalf("the load was never shown not responding, the alert at %v", s.alert)
			}
			if s.alert.After(s.notResponding.Add(s.timing.alertTime)) {
				t.Errorf("the alert came %v after the load was shown not responding, later than the configured %v", s.alert.Sub(s.notResponding), s.timing.alertTime)
			}
			if s.alert.Before(s.notResponding) {
				t.Errorf("the alert came %v before the load was shown not responding", s.notResponding.Sub(s.alert))
			}
		})
	}
	if seen[0].alert.IsZero() || seen[1].alert.IsZero() {
		return
	}
	// boundary: the configured interval, not a constant, sets when the alert
	// comes: changed by whole reading intervals, it moves the alert, from the
	// moment the load stopped, by the configured count times the change. The
	// alert is placed from the stop, which the walk makes itself, and not from
	// the load's first reading: that reading falls on the simulated device's
	// report grid, whose phase against the rig's control step differs by a step
	// from run to run (the device starts reporting when the program connects),
	// while the program counts its retries on its own decision grid, so the
	// alert does not follow that phase.
	got := seen[1].alert.Sub(seen[1].anchor) - seen[0].alert.Sub(seen[0].anchor)
	if want := time.Duration(outageRetryCount) * outageShift; got != want {
		t.Errorf("the retry interval changed by %v moved the alert by %v, want %v (the count times the change)", outageShift, got, want)
	}
}

// JRN-OUTAGE-001.C2, REQ-SELF-STOPPED-LOAD-001.C2, REQ-HA-ALERTS-001.C1,
// DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY (positive, near-miss, boundary):
// a load told to start from off that never draws is shown not responding, with an
// alert on its device, no sooner than the configured count of retry intervals
// after it can first be judged not responding and within the alert time and the
// start delay after; the same case at a retry interval changed by whole reading
// intervals is alerted that count times the change later.
func TestWalkALoadToldToStartThatNeverDrawsIsAlertedAtTheConfiguredTimes(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	outageAlerted(t, outageNeverDraws)
}

// JRN-OUTAGE-001.C2, REQ-SELF-STOPPED-LOAD-001.C2, REQ-HA-ALERTS-001.C1,
// DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY (positive, near-miss, boundary):
// a running load that stops by itself and ignores its restart is alerted on the
// same terms.
func TestWalkARunningLoadThatStopsAndIgnoresItsRestartIsAlertedAtTheConfiguredTimes(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	outageAlerted(t, outageIgnoresRestart)
}

// JRN-OUTAGE-001.C2, REQ-SELF-STOPPED-LOAD-001.C2 (near-miss): a running load
// that stops by itself and follows its restart is never shown not responding and
// has no alert, through the first judgeable reading plus the configured count of
// retry intervals, the alert time and the start delay, and is drawing again.
func TestWalkARunningLoadThatStopsAndFollowsItsRestartIsNotAlerted(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	outageSlow(t)
	s := outageRun(t, outageFollowsRestart, outageBaseInterval)
	if !s.notResponding.IsZero() || !s.alert.IsZero() || len(s.early) > 0 {
		t.Errorf("a load that followed its restart was shown not responding at %v, alerted at %v (%v)", s.notResponding, s.alert, s.early)
	}
	if s.drawW < 1900 {
		t.Errorf("the load that followed its restart draws %.0f W at the end", s.drawW)
	}
}
