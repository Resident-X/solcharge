package main

import (
	"io"
	"math"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simprofile"
)

// Whole runs of the program against a simulated profile device (a heater
// carried over the broker) and, for the energy, a second load beside the
// charger: each is a run of the entry point over real links in virtual time on
// the one release rig, judged from what the simulated device received and what
// the program publishes (DEC-VERIFICATION-THROUGH-BEHAVIOUR-BOUNDARY,
// DEC-MULTI-LOAD-DAY-RUNS-IN-CONTROL-MODE-ON-THE-RELEASE-RIG). They are slow
// and run in the daily full run and on demand (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).

const (
	heaterAlertsTopic = "solcharge/load/heater/alerts/attributes"
	heaterSetTopic    = "home/heater/set"
	heaterRefresh     = "home/heater/keepalive"
)

// heaterFailSafeRun is one run of the program against a heater whose fail-safe is
// reported, or not, as the case sets, from its link being established.
type heaterFailSafeRun struct {
	r       *relRig
	t0      time.Time // the instant the heater's link was established
	confirm time.Duration
	arm     time.Duration // the offset from t0 at which the heater reported armed, -1 for never
	// alertAt is the offset from t0 at which the alert was first published, -1
	// for never.
	alertAt time.Duration
	cmds    []bridgeMsg // what the heater received on its command topic
	log     *pubLog
}

// alertedAtConfirm: the alert came at the confirmation time from the link's
// establishment, to within the virtual clock's first step.
func (u *heaterFailSafeRun) alertedAtConfirm() bool {
	return u.alertAt >= u.confirm && u.alertAt < u.confirm+time.Millisecond
}

// runUnconfirmedHeater runs the program over a commissioned heater with surplus
// that would start it. deviate sets how the device misreports its fail-safe from
// the link's establishment; at armAt (an offset from it, -1 for never) the
// device is put right and reports armed.
func runUnconfirmedHeater(t *testing.T, deviate func(*simprofile.Device), put func(*simprofile.Device), armAt func(confirm time.Duration) time.Duration, total func(confirm time.Duration) time.Duration) *heaterFailSafeRun {
	t.Helper()
	// The device reports as often as the site does, so every site measurement
	// is paired with the device's own, and the program decides at each second.
	r := twoLoadsTuned(t, shortDay().tuning+"\nreport_interval: 1s", time.Time{}, nil, nil)
	u := &heaterFailSafeRun{r: r, alertAt: -1}
	u.log = watchPublished(t, r)
	r.step, r.every = time.Second, time.Second
	r.solar = func(time.Time) float64 { return 9000 }
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("the check of the loads: exit %d\n%s", code, out)
	}
	inst, code := read(r.path, io.Discard, io.Discard)
	if inst == nil {
		t.Fatalf("the file is refused: %d", code)
	}
	for _, l := range inst.Loads() {
		if l.Name == "heater" {
			u.confirm = l.FailSafeConfirmTime
		}
	}
	if u.confirm == 0 {
		t.Fatal("the heater has no fail-safe confirmation time")
	}
	r.solar = func(time.Time) float64 { return 5000 }
	dev := r.bridge.fleet.Device("heater")
	// The check leaves the heater as it left it; it is switched off at the
	// device, as a user would, so the run starts from a heater that is off.
	if err := r.bridge.fleet.Publish(heaterSetTopic, []byte("OFF"), false, 0); err != nil {
		t.Fatal(err)
	}
	r.dial, r.pubOn = false, false
	r.advance(30 * time.Second) // the program is down: nothing is commanded
	r.dial, r.pubOn = true, true
	// Commissioned with the device normal; its misreport is set before the run.
	deviate(dev)
	u.arm = armAt(u.confirm)
	end := total(u.confirm)
	from := len(r.bridge.toldOn(heaterRefresh))
	code, logOut, _ := r.control(func() {
		r.settle()
		refreshes := r.bridge.toldOn(heaterRefresh)
		if len(refreshes) <= from {
			t.Fatal("the program sent the heater no fail-safe refresh as its link was established")
		}
		u.t0 = refreshes[from].at
		for at := time.Duration(0); at < end; at += time.Second {
			if u.arm >= 0 && at == u.arm {
				put(dev)
				dev.Report()
				r.settle()
			}
			if at > 0 {
				r.advance(time.Second)
			}
			if u.alertAt < 0 {
				for _, e := range u.log.live(0, heaterAlertsTopic) {
					if strings.Contains(e.payload, "fail-safe-unconfirmed") {
						u.alertAt = e.at.Sub(u.t0)
						break
					}
				}
			}
		}
	})
	if code != exitOK {
		t.Fatalf("the program exited %d:\n%s", code, logOut)
	}
	for _, m := range r.bridge.toldOn(heaterSetTopic) {
		if !m.at.Before(u.t0) {
			u.cmds = append(u.cmds, m)
		}
	}
	return u
}

// judgeHeld judges the hold from what the simulated heater received: of the
// commands it received at an offset for which held is true, none turns it on,
// and it never drew.
func (u *heaterFailSafeRun) judgeHeld(t *testing.T, held func(rel time.Duration) bool) {
	t.Helper()
	n := 0
	for _, c := range u.cmds {
		rel := c.at.Sub(u.t0)
		if !held(rel) {
			continue
		}
		n++
		if c.payload == "ON" {
			t.Errorf("at %s the heater received ON before its fail-safe was confirmed", rel)
		}
	}
	for _, s := range u.r.sample {
		if rel := s.at.Sub(u.t0); rel >= 0 && held(rel) && s.heaterW > 0 {
			t.Errorf("at %s the heater drew %.0f W before its fail-safe was confirmed", rel, s.heaterW)
		}
	}
	if n == 0 {
		t.Error("the heater received no command while it was to be held, so its hold shows nothing")
	}
}

// judgeReleased judges the release: the heater received ON at an offset for
// which released is true.
func (u *heaterFailSafeRun) judgeReleased(t *testing.T, released func(rel time.Duration) bool) {
	t.Helper()
	for _, c := range u.cmds {
		if released(c.at.Sub(u.t0)) && c.payload == "ON" {
			return
		}
	}
	t.Error("the heater received no ON once its fail-safe was confirmed")
}

// OBL-SAFETY-001.C10, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR,
// DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES (positive): a heater carried over the
// broker whose fail-safe is reported not armed on every report, or never
// reported, is held off throughout, and the program publishes the
// fail-safe-unconfirmed alert at the configured confirmation time after its
// link was established, not a second before it. A device that keeps reporting
// not armed starts no new establishment, so the time is not run out again.
func TestAProfileDeviceWhoseFailSafeIsNotConfirmedIsHeldOffAndReportedAtTheConfirmationTime(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	programRunSlow(t)
	for _, c := range []struct {
		name string
		set  func(*simprofile.Device)
	}{
		{"reports not armed on every report", func(d *simprofile.Device) { d.NeverArmed(true) }},
		{"never reports its fail-safe", func(d *simprofile.Device) { d.WithholdArmed(true) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			u := runUnconfirmedHeater(t, c.set, func(*simprofile.Device) {},
				func(time.Duration) time.Duration { return -1 }, func(d time.Duration) time.Duration { return d + 30*time.Second })
			if !u.alertedAtConfirm() {
				t.Errorf("the alert was published %v after the link was established, want %v", u.alertAt, u.confirm)
			}
			u.judgeHeld(t, func(time.Duration) bool { return true })
		})
	}
}

// OBL-SAFETY-001.C10, DEC-UNCONFIRMED-FAIL-SAFE-HOLDS-FLOOR (near-miss and
// boundary): a heater that reports armed one second before the confirmation
// time raises no alert and is turned on from surplus; one that reports it one
// second after is reported at the time, held through it, and released once it
// confirms, the alert cleared.
func TestAProfileDeviceConfirmedInTimeRaisesNoAlertAndIsReleased(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	programRunSlow(t)
	t.Run("near-miss: armed one second before the time", func(t *testing.T) {
		u := runUnconfirmedHeater(t, func(d *simprofile.Device) { d.WithholdArmed(true) }, func(d *simprofile.Device) { d.WithholdArmed(false) },
			func(c time.Duration) time.Duration { return c - time.Second }, func(c time.Duration) time.Duration { return c + 60*time.Second })
		if u.alertAt >= 0 {
			t.Errorf("the alert was published %v after the link, though the fail-safe was reported armed one second before %v", u.alertAt, u.confirm)
		}
		u.judgeHeld(t, func(rel time.Duration) bool { return rel < u.arm })
		u.judgeReleased(t, func(rel time.Duration) bool { return rel >= u.arm })
	})
	t.Run("near-miss: not armed on every report until one second before the time", func(t *testing.T) {
		u := runUnconfirmedHeater(t, func(d *simprofile.Device) { d.NeverArmed(true) }, func(d *simprofile.Device) { d.NeverArmed(false) },
			func(c time.Duration) time.Duration { return c - time.Second }, func(c time.Duration) time.Duration { return c + 60*time.Second })
		if u.alertAt >= 0 {
			t.Errorf("the alert was published %v after the link, though the fail-safe was reported armed one second before %v", u.alertAt, u.confirm)
		}
		u.judgeHeld(t, func(rel time.Duration) bool { return rel < u.arm })
		u.judgeReleased(t, func(rel time.Duration) bool { return rel >= u.arm })
	})
	// The run's offsets are counted so that a report put at arm lands one
	// second before arm on the program's clock: arm == the confirmation time is
	// the last report before the program counts the confirmation time, and arm
	// one second past it lands exactly at it, after the program has judged that
	// instant (the boundary case below).
	t.Run("boundary: armed on the last report before the program counts the time", func(t *testing.T) {
		u := runUnconfirmedHeater(t, func(d *simprofile.Device) { d.NeverArmed(true) }, func(d *simprofile.Device) { d.NeverArmed(false) },
			func(c time.Duration) time.Duration { return c }, func(c time.Duration) time.Duration { return c + 60*time.Second })
		if u.alertAt >= 0 {
			t.Errorf("the alert was published %v after the link, though the fail-safe was reported armed before %v", u.alertAt, u.confirm)
		}
		u.judgeHeld(t, func(rel time.Duration) bool { return rel < u.arm })
		u.judgeReleased(t, func(rel time.Duration) bool { return rel >= u.arm })
	})
	t.Run("boundary: armed one second past the time, held through it and cleared after", func(t *testing.T) {
		u := runUnconfirmedHeater(t, func(d *simprofile.Device) { d.NeverArmed(true) }, func(d *simprofile.Device) { d.NeverArmed(false) },
			func(c time.Duration) time.Duration { return c + time.Second }, func(c time.Duration) time.Duration { return c + 60*time.Second })
		if !u.alertedAtConfirm() {
			t.Errorf("reported armed one second after the time, the alert was published at %v, want %v", u.alertAt, u.confirm)
		}
		u.judgeHeld(t, func(rel time.Duration) bool { return rel < u.arm })
		if last, ok := u.log.last(heaterAlertsTopic); !ok || strings.Contains(last, "fail-safe-unconfirmed") {
			t.Errorf("after the heater confirmed, its alerts were %q, want the alert cleared", last)
		}
		u.judgeReleased(t, func(rel time.Duration) bool { return rel >= u.arm })
	})
}

// The heater's grant is in two windows with a gap between them that takes in the
// program's restart: while a window holds, the heater draws from solar and from
// import its grant entitles; where the grant lapses with the heater still
// drawing, it causes import it is not entitled to; and the second window has it
// drawing again after the restart, lapsing again as the surplus falls away.
const (
	heaterWindowA = "      days: [mon, tue, wed, thu, fri, sat, sun]\n      from: \"23:58\"\n      until: \"00:03\"\n"
	heaterWindowB = "      days: [mon, tue, wed, thu, fri, sat, sun]\n      from: \"00:05\"\n      until: \"00:06\"\n"
)

// twoLoadEnergyDay is a played day of the charger and the heater together, each
// under a standing grant of power smaller than its draw, so each takes solar,
// import its grant entitles and import it does not, across local midnight and a
// restart of the program. The heater's device reports every second, as the site
// does, so each site measurement is paired with it.
func twoLoadEnergyDay(t *testing.T) (*playedDay, *pubLog) {
	t.Helper()
	var log *pubLog
	day := accountingShortDay()
	day.tuning += "\nreport_interval: 1s"
	// Two loads are commissioned one after the other, which takes longer, so the
	// day starts earlier and midnight still falls in the first run's steady
	// stretch, as it does with one load.
	day.start = time.Date(2027, 3, 27, 23, 39, 50, 0, time.UTC)
	day.opts = []relOpt{{
		profiles: true,
		files:    map[string]string{"heater.yaml": dayHeaterProfile},
		cfg: func(cfg string) string {
			cfg = strings.Replace(cfg, "\nloads:\n", "\nprofiles:\n  heater: heater.yaml\nloads:\n"+dayHeaterLoad, 1)
			cfg = strings.Replace(cfg, "  import_limit_w: 500\n", "  import_limit_w: 5000\n", 1)
			return cfg + "\nstanding_policy:\n  demands:\n" +
				"    - name: allow\n      load: charger\n" + programWindow + "      minimum_power_w: 2300\n" +
				"    - name: keep\n      load: heater\n" + heaterWindowA + "      minimum_power_w: 2000\n" +
				"    - name: keep-again\n      load: heater\n" + heaterWindowB + "      minimum_power_w: 2000\n" +
				"  priority:\n    - {load: charger, demand: allow}\n    - {load: heater, demand: keep}\n    - {load: heater, demand: keep-again}\n"
		}}}
	day.onRig = func(r *relRig) { log = watchPublished(t, r) }
	return playReleaseDay(t, day), log
}

// heaterMeter is what the simulated heater's own meter reported while the
// program ran, as the device published it, in watt-hours.
func heaterMeter(t *testing.T, b *relBridge) []simcp.Metering {
	t.Helper()
	var out []simcp.Metering
	for _, m := range b.heardOn("home/heater/energy") {
		kwh, err := strconv.ParseFloat(strings.TrimSpace(m.payload), 64)
		if err != nil {
			t.Fatalf("the heater's meter reported %q, not a number", m.payload)
		}
		out = append(out, simcp.Metering{At: m.at, EnergyWh: kwh * 1000})
	}
	return out
}

// JRN-REVIEW-ENERGY-001.C2, REQ-IMPORT-CONSERVATION-001.C1, .C2, .C3,
// REQ-UNOBSERVED-ENERGY-001.C1, REQ-RECORDS-PERSIST-001.C2,
// DEC-LOAD-ENERGY-FOLLOWS-DEVICE-METER: over a played day of two loads, each
// drawing solar, intended import and other load-caused import, each load's
// published figures add up to what its own simulated meter last reported, to
// within one step of that register, across local midnight and a restart of the
// program, and neither load's classes carry the other's energy.
func TestEachLoadsPublishedEnergyClassesAddUpToItsOwnMeterWithTwoLoads(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	programRunSlow(t)
	p, log := twoLoadEnergyDay(t)
	b := p.r.bridge
	run1 := p.tap1.events()[0].at
	var chargerCheck time.Time
	for _, c := range p.r.cp.Calls() {
		if c.Action == "GetConfiguration" && c.At.Before(run1) {
			chargerCheck = c.At
		}
	}
	sets := b.toldOn(heaterSetTopic)
	if len(sets) == 0 {
		t.Fatal("the simulated heater was never commanded, so its check never ran")
	}
	var heaterPeak float64
	for _, s := range p.r.sample {
		heaterPeak = max(heaterPeak, s.heaterW)
	}
	heater, charger := heaterMeter(t, b), p.r.cp.Metered()
	t.Run("the charger", func(t *testing.T) {
		judgeLoadEnergy(t, p, log, "charger", charger, peakDrawW(p.r.sample), chargerCheck)
	})
	t.Run("the heater", func(t *testing.T) {
		judgeLoadEnergy(t, p, log, "heater", heater, heaterPeak, sets[0].at)
	})
	// Neither load carries the other's energy: each load's classes add up to its
	// own register above, so a load given the other's energy would exceed its
	// own. That shows only where the two registers differ, which is checked here.
	cp, hp := energyPoints(t, log, "charger", charger), energyPoints(t, log, "heater", heater)
	if len(cp) == 0 || len(hp) == 0 {
		t.Fatal("a load published no energy")
	}
	cRise, hRise := cp[len(cp)-1].register-cp[0].register, hp[len(hp)-1].register-hp[0].register
	if math.Abs(cRise-hRise) < 10*(registerStepWh+publishedRoundingWh) {
		t.Errorf("the two registers rose by %.1f and %.1f Wh, too alike to show that neither load carries the other's energy", cRise, hRise)
	}
}
