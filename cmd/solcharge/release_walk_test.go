package main

import (
	"fmt"
	"math"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestReleaseWalkJourneysOnTheReleasedProgram walks the installer, owner and
// household-member journeys on the program as the release ships it: unpacked
// from the release directory, checked against its checksum file, and run as its
// own process in real time against a simulated charger, a simulated heater and
// a simulated site, all outside it. Each journey acts as the role it names
// through the documented surfaces only (the configuration file, the validate
// and commission commands, and the commands and readings on the documented
// broker topics) and observes its outcome from the program's reports and the
// simulated devices' own draw and received commands. It is slow: it runs on
// demand (task test:slow PKG=./cmd/solcharge) and in the daily full run, and is
// skipped, with the reason, in the fast suite and on any platform the release
// does not target (DEC-RELEASE-WALK-RUNS-THE-RELEASED-BINARY-IN-REAL-TIME,
// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY, DEC-SUPPORTED-PLATFORMS).
//
// JRN-OUTAGE-001.C1: its outage walk takes the home-automation system away and
// asserts the charger's draw goes on. JRN-SESSION-TARGET-001.C4: its session
// walk asks a stop and asserts the load is held off for the rest of the session.
func TestReleaseWalkJourneysOnTheReleasedProgram(t *testing.T) {
	if why := walkSkipReason(testing.Short(), runtime.GOOS, runtime.GOARCH); why != "" {
		t.Skip(why)
	}
	// It runs in real time on the released program and reads nothing of this
	// binary's, so the package's other slow tests run beside it.
	t.Parallel()
	root := walkRepoRoot(t)
	active, err := siteRoleJourneys(root)
	if err != nil {
		t.Fatal(err)
	}
	if m := missingWalks(active); len(m) != 0 {
		t.Fatalf("a site-role journey active at release has no walk: %v", m)
	}
	rel := unpackRelease(t, root)
	t.Logf("walked release: SHA256SUMS digest %s, from %s; built at commit %s", rel.sums, rel.source, rel.commit)

	// The installer commissions the site first: the check leaves its passes in
	// the state directory, which the other journeys' sites start from, as a
	// site does that has been commissioned.
	seed := &walkSeed{home: t.TempDir()}
	t.Run("JRN-CONFIGURE-SITE-001", func(t *testing.T) { journeyWalks["JRN-CONFIGURE-SITE-001"](t, rel, seed) })
	if t.Failed() {
		t.Fatal("the installer's journey failed, so there is no commissioned site to walk the others on")
	}
	t.Run("people", func(t *testing.T) {
		// Every journey and every near-miss lane runs at once, beside the others,
		// so the walk's wall time is its longest journey's: each is a subtest
		// started on a goroutine of its own, which the test runner's limit on
		// parallel tests, set by the host's cores, does not queue.
		var wg sync.WaitGroup
		run := func(name string, f func(*testing.T)) {
			wg.Add(1)
			go func() {
				defer wg.Done()
				t.Run(name, f)
			}()
		}
		for _, id := range active {
			if id == "JRN-CONFIGURE-SITE-001" {
				continue
			}
			run(id, func(t *testing.T) { journeyWalks[id](t, rel, seed) })
		}
		// A journey's near-misses that need a site of their own run beside the
		// journeys.
		for _, l := range journeyLanes {
			run(l.name, func(t *testing.T) { l.walk(t, rel, seed) })
		}
		wg.Wait()
	})
}

// walkSeed is the state directory the installer's commissioning left.
type walkSeed struct {
	mu   sync.Mutex
	dir  string
	home string // where it is kept, outliving the installer's journey
}

func (s *walkSeed) set(dir string) { s.mu.Lock(); s.dir = dir; s.mu.Unlock() }

func (s *walkSeed) get() string { s.mu.Lock(); defer s.mu.Unlock(); return s.dir }

// journeyWalks are the walks, by the journey each walks.
var journeyWalks = map[string]func(*testing.T, walkedRelease, *walkSeed){
	"JRN-CONFIGURE-SITE-001": walkInstaller,
	"JRN-SET-POLICY-001":     walkOwnerSetsPolicy,
	"JRN-REVIEW-ENERGY-001":  walkOwnerReviews,
	"JRN-OUTAGE-001":         walkOutage,
	"JRN-UNATTENDED-DAY-001": walkShortDay,
	"JRN-SESSION-TARGET-001": walkSessionTarget,
	"JRN-OVERRIDE-001":       walkForcedRun,
}

// journeyLanes are the walks of a journey's near-misses that run on a site of
// their own, beside the journeys.
var journeyLanes = []struct {
	name string
	walk func(*testing.T, walkedRelease, *walkSeed)
}{
	// Longest first: the lanes outnumber the walk's parallel slots, so the
	// longest start first and the walk's wall time stays near its longest.
	{"JRN-UNATTENDED-DAY-001-meetable-deadline", walkMeetableDeadline},
	{"JRN-CONFIGURE-SITE-001-commission-fails", walkCommissionFails},
	{"JRN-UNATTENDED-DAY-001-overdue-ends-with-window", walkOverdueEndsWithWindow},
	{"JRN-UNATTENDED-DAY-001-overdue-ends-at-target", walkOverdueEndsAtTarget},
	{"JRN-CONFIGURE-SITE-001-shortest-timings", walkShortestTimings},
	{"JRN-SESSION-TARGET-001-target-and-raise", walkTargetAndRaise},
	{"JRN-OUTAGE-001-heater-follows", walkHeaterFollows},
	{"JRN-OVERRIDE-001-ends-and-surplus", walkForcedRunEndsAndSurplus},
	{"JRN-REVIEW-ENERGY-001-protection-hold", walkProtectionHold},
	{"JRN-SESSION-TARGET-001-level-and-withdraw", walkLevelAndWithdraw},
	{"JRN-UNATTENDED-DAY-001-handoff", walkHandoff},
	{"JRN-OVERRIDE-001-requests-not-allowed", walkRequestsNotAllowed},
	{"JRN-OVERRIDE-001-site-limit", walkForcedRunSiteLimit},
}

// beginFrom starts the released program on a site that has been commissioned.
func (w *rwSite) beginFrom(seed *walkSeed) {
	w.t.Helper()
	dir := seed.get()
	if dir == "" {
		w.t.Fatal("the installer's commissioning left no state to start from")
	}
	if err := copyTree(dir, w.dir); err != nil {
		w.t.Fatal(err)
	}
	w.startControl()
	w.inControl()
}

func walkBegin(t *testing.T, rel walkedRelease, seed *walkSeed, policy string) *rwSite {
	t.Helper()
	w := newWalkSite(t, rel, policy)
	w.beginFrom(seed)
	return w
}

const walkDays = "      days: [mon, tue, wed, thu, fri, sat, sun]\n"

// walkKeepDemands is a standing policy of one open demand for each load: each
// takes what surplus allows, at least its floor, all day.
const walkKeepDemands = "standing_policy:\n  demands:\n" +
	"    - name: keep\n      load: charger\n" + walkDays + "      from: \"00:00\"\n      until: \"00:00\"\n\n" +
	"    - name: warm\n      load: heater\n" + walkDays + "      from: \"00:00\"\n      until: \"00:00\"\n" +
	"  priority:\n    - {load: charger, demand: keep}\n    - {load: heater, demand: warm}\n"

// walkRetryInterval is the retry interval the walk's site is configured with,
// read from the tuning the rig writes.
func walkRetryInterval(t *testing.T) time.Duration {
	t.Helper()
	_, after, ok := strings.Cut(rwTuning, "retry_interval: ")
	if !ok {
		t.Fatal("the rig's tuning has no retry interval")
	}
	d, err := time.ParseDuration(strings.Fields(after)[0])
	if err != nil {
		t.Fatalf("the rig's retry interval is no duration: %v", err)
	}
	return d
}

// walkHeaterFirst is a standing policy that serves the heater before the charger.
const walkHeaterFirst = "standing_policy:\n  demands:\n" +
	"    - name: warm\n      load: heater\n" + walkDays + "      from: \"00:00\"\n      until: \"00:00\"\n" +
	"  priority:\n    - {load: heater, demand: warm}\n"

// ---- JRN-CONFIGURE-SITE-001: the installer

// JRN-CONFIGURE-SITE-001.C1, JRN-CONFIGURE-SITE-001.C2: the installer writes the
// configuration, has it refused with every problem named (and control not
// started on it), has it accepted at
// the shortest stated timings that validate, then has the running system
// check each load against its declaration, and the loads appear in the
// home-automation system.
func walkInstaller(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := newWalkSite(t, rel, "")
	good := readFile(t, w.cfg)
	edit := func(name string, subs ...string) string {
		text := good
		for i := 0; i < len(subs); i += 2 {
			if !strings.Contains(text, subs[i]) {
				t.Fatalf("the configuration has no %q", subs[i])
			}
			text = strings.Replace(text, subs[i], subs[i+1], 1)
		}
		p := w.cfg + "." + name
		writeFile(t, p, text)
		return p
	}

	if code, out := runCmd(t, rel.bin, "validate", w.cfg); code != exitOK {
		t.Fatalf("validate refused the installer's configuration (exit %d):\n%s", code, out)
	}
	// The refusal names each problem, never only the first: a fail-safe time
	// that is not longer than the response time plus the report interval, and a
	// time that is no duration.
	code, out := runCmd(t, rel.bin, "validate", edit("two", "fail_safe_after: 20s", "fail_safe_after: 3s", "import_limit_time: 30s", "import_limit_time: banana"))
	if code != exitRefused || !strings.Contains(out, "fail_safe_after") || !strings.Contains(out, "import_limit_time") {
		t.Fatalf("validate did not refuse the configuration naming both problems (exit %d):\n%s", code, out)
	}
	// The boundary of the stated timings: with a response time of 5 s and a
	// report interval of 2 s, a fail-safe time of 7 s is not longer than their
	// sum and is refused; 8 s is the shortest that passes.
	if code, out := runCmd(t, rel.bin, "validate", edit("at", "fail_safe_after: 20s", "fail_safe_after: 7s")); code != exitRefused || !strings.Contains(out, "fail_safe_after") {
		t.Fatalf("a fail-safe time equal to the response time plus the report interval was not refused (exit %d):\n%s", code, out)
	}
	if code, out := runCmd(t, rel.bin, "validate", edit("over", "fail_safe_after: 20s", "fail_safe_after: 8s")); code != exitOK {
		t.Fatalf("the shortest fail-safe time that is longer than the sum was refused (exit %d):\n%s", code, out)
	}

	// A refused file does not start control: the program exits, naming each
	// problem, and neither device is commanded.
	w.refusedRun(edit("run", "fail_safe_after: 20s", "fail_safe_after: 3s", "import_limit_time: 30s", "import_limit_time: banana"), "fail_safe_after", "import_limit_time")

	// Control starts; no load is raised until it is commissioned.
	w.startControl()
	w.commissionBoth()
	w.stopControl()
	// What the check left is what the other journeys' sites start from.
	kept := filepath.Join(seed.home, "state")
	if err := copyTree(w.dir, kept); err != nil {
		t.Fatal(err)
	}
	seed.set(kept)
}

// commissionBoth has the running system check each load against its
// declaration: both pass, and the loads appear in the home-automation system
// with their state, the check no longer holding them.
func (w *rwSite) commissionBoth() {
	w.t.Helper()
	code, out := runCmd(w.t, w.rel.bin, "commission", w.cfg)
	if code != exitOK || strings.Count(out, "commissioning check PASSED") != 2 {
		w.t.Fatalf("the commissioning check did not pass both loads (exit %d):\n%s", code, out)
	}
	w.until("each load appears with its state and controls", 60*time.Second, func() bool {
		for _, l := range []string{"charger", "heater"} {
			if w.val("homeassistant/sensor/solcharge_"+l+"/state/config") == "" || w.val("homeassistant/switch/solcharge_"+l+"/stop/config") == "" {
				return false
			}
			if s := w.val("solcharge/load/" + l + "/state"); s == "" || s == "under commissioning" {
				return false
			}
		}
		return true
	})
}

// JRN-CONFIGURE-SITE-001.C1, JRN-CONFIGURE-SITE-001.C2: the program runs, not
// only validates, on the shortest stated timings that pass validation: it is
// commissioned, and it controls a load from surplus.
func walkShortestTimings(t *testing.T, rel walkedRelease, _ *walkSeed) {
	w := newWalkSiteTimed(t, rel, rwShortest, walkKeepDemands)
	if code, out := runCmd(t, rel.bin, "validate", w.cfg); code != exitOK {
		t.Fatalf("validate refused the shortest passing timings (exit %d):\n%s", code, out)
	}
	w.startControl()
	w.commissionBoth()
	w.inControl()
	w.setSolar(4400)
	w.until("the charger draws from surplus on the shortest timings", 150*time.Second, func() bool { return w.chargerW() >= 1300 })
	w.stopControl()
}

// ---- JRN-SET-POLICY-001: the owner changes the standing policy

const walkPolicyKeep = `{"demands":[{"name":"keep","load":"charger","days":["mon","tue","wed","thu","fri","sat","sun"],"from":"00:00","until":"00:00"}],` +
	`"priority":[{"load":"charger","demand":"keep"}],"one_off_requests":[{"load":"charger","forced_runs_allowed":true,"forced_run_max_w":%d,"stops_allowed":true}]}`

// JRN-SET-POLICY-001.C2, JRN-SET-POLICY-001.C3: the owner previews and makes a
// change; an invalid change is refused with every problem named and the policy
// in force stays; a limit at exactly the configured hard limit is accepted and
// one watt over refused; an accepted change governs at once and is still in
// force after the system restarts.
func walkOwnerSetsPolicy(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, "")
	w.until("the policy in force is read", 30*time.Second, func() bool { return w.val("solcharge/site/policy/source") == "the installation configuration" })
	before := w.val("solcharge/site/policy")

	const hard = 7360
	// The owner previews first; the preview changes nothing.
	pv := w.askPolicyID("owner-1", fmt.Sprintf(walkPolicyKeep, hard), true)
	if !pv.Accepted || !pv.Preview {
		t.Fatalf("a valid change was not previewed: %s", pv.raw)
	}
	if w.val("solcharge/site/policy") != before {
		t.Fatal("a preview changed the policy in force")
	}
	// Two problems at once: an unknown load and a negative cap. Each is named
	// and the policy in force is untouched.
	bad := w.askPolicy(`{"peak_import_cap_w":-5,"demands":[{"name":"x","load":"toaster","days":["mon"],"from":"00:00","until":"00:00","minimum_power_w":1000}],"priority":[{"load":"toaster","demand":"x"}]}`, false)
	if bad.Accepted || !strings.Contains(bad.reasonsText(), "toaster") || !strings.Contains(bad.reasonsText(), "peak_import_cap_w") {
		t.Fatalf("an invalid change was not refused with every problem named: %s", bad.raw)
	}
	if w.val("solcharge/site/policy") != before {
		t.Fatal("a refused change altered the policy in force")
	}
	// The boundary of the installation's limit: one watt over is refused, the
	// limit itself accepted (the same document, the same id, now for real).
	if over := w.askPolicy(fmt.Sprintf(walkPolicyKeep, hard+1), false); over.Accepted || !strings.Contains(over.reasonsText(), "hard limit") {
		t.Fatalf("a forced-run limit over the load's hard limit was not refused: %s", over.raw)
	}
	if w.val("solcharge/site/policy") != before {
		t.Fatal("a refused change altered the policy in force")
	}
	ok := w.askPolicyID("owner-1", fmt.Sprintf(walkPolicyKeep, hard), false)
	if !ok.Accepted || ok.Preview {
		t.Fatalf("a standing policy at exactly the configured limit was refused: %s", ok.raw)
	}
	owners := func() bool {
		return w.val("solcharge/site/policy/source") == "the owner's last accepted change" && strings.Contains(w.val("solcharge/site/policy"), `"keep"`)
	}
	w.until("the policy in force is the owner's", 30*time.Second, owners)
	// It governs from the next decision, with no restart: surplus is served.
	w.setSolar(4400)
	w.until("the charger draws under the new standing demand", 120*time.Second, func() bool { return w.chargerW() >= 1300 })
	// The policy in force before a restart still applies after it.
	w.setSolar(0)
	w.stopControl()
	w.startControl()
	w.inControl()
	w.until("the owner's policy is still in force", 30*time.Second, owners)
}

// ---- JRN-REVIEW-ENERGY-001: the owner reviews

// JRN-REVIEW-ENERGY-001.C1: each load shows its current state, draw and the
// reason it is held or run in plain words, and the words change with what binds
// it: surplus, measurements gone out of date (and a device protection, in its
// own lane).
func walkOwnerReviews(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, walkKeepDemands)
	states := map[string]bool{"faulted": true, "not responding": true, "under commissioning": true, "reached": true, "idle": true, "running": true, "held": true, "off": true}
	plain := func(l string) string {
		r := w.val("solcharge/load/" + l + "/reason")
		if len(r) < 8 || strings.ContainsAny(r, "{}") || !strings.Contains(r, " ") {
			t.Fatalf("%s's reason is not plain words: %q", l, r)
		}
		if s := w.val("solcharge/load/" + l + "/state"); !states[s] {
			t.Fatalf("%s's state %q is not one the contract names", l, s)
		}
		return r
	}
	w.until("each load shows a reason", 60*time.Second, func() bool {
		return w.val("solcharge/load/charger/reason") != "" && w.val("solcharge/load/heater/reason") != "" &&
			w.val("solcharge/load/charger/state") != "under commissioning"
	})
	plain("charger")
	// Surplus arrives: the charger runs, and its words say so differently.
	w.setSolar(4400)
	w.until("the charger runs", 120*time.Second, func() bool { return w.val("solcharge/load/charger/state") == "running" && w.chargerW() >= 1300 })
	// What it says while running is not what it said while held back.
	if r := plain("charger"); strings.Contains(r, "does not leave enough surplus") || strings.Contains(r, "waiting for every load") {
		t.Fatalf("the charger's reason did not change when it began to run: %q", r)
	}
	plain("heater")

	// The draw it shows is the load's own draw.
	w.until("the draw shown is the load's own draw", 40*time.Second, func() bool {
		d, ok := w.num("solcharge/load/charger/draw_w")
		return ok && w.chargerW() >= 1300 && math.Abs(d-w.chargerW()) <= 200
	})
	// The site's measurements go out of date: what binds the load is said so, in
	// words that are not the surplus's, and it says no more once they are fresh.
	w.pubOn.Store(false)
	w.until("the reason says a measurement is out of date", 150*time.Second, func() bool {
		return strings.Contains(w.val("solcharge/load/charger/reason"), "out of date")
	})
	plain("charger")
	w.until("the draw falls to the lowest its grid allowance permits", 60*time.Second, func() bool { return w.chargerW() <= 1500 })
	w.pubOn.Store(true)
	w.until("the reason no longer says so once the measurements are fresh", 90*time.Second, func() bool {
		r := w.val("solcharge/load/charger/reason")
		return !strings.Contains(r, "out of date") && strings.Contains(r, " ")
	})
}

// ---- JRN-OUTAGE-001: a dependency fails and the loads stay safe

// JRN-OUTAGE-001.C1: the home-automation system goes and comes back while
// control goes on and the view is caught up; the program killed leaves the
// charger at its device fail-safe, and it resumes from no more than its floor.
// JRN-OUTAGE-001.C2: a load that does not respond to commands it should follow
// is alerted to the owner, and the alert ends when it responds.
func walkOutage(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, walkKeepDemands)
	w.setSolar(4400)
	// A charge the program commanded: it reports the charger running with a
	// reason, the charger's last received limit is at least its floor (6 A),
	// and it draws.
	w.until("the program reports the charger running and it draws its commanded limit", 120*time.Second, func() bool {
		limits := w.cp.LimitsSeen()
		return w.val("solcharge/load/charger/state") == "running" && w.val("solcharge/load/charger/reason") != "" &&
			len(limits) > 0 && limits[len(limits)-1] >= 6 && w.chargerW() >= 1300
	})

	// The home-automation system fails: it announces itself gone and its
	// connection ends; control goes on.
	w.b.Publish(t, "homeassistant/status", []byte("offline"), false)
	w.obs.Disconnect(100)
	w.holds("control goes on without the home-automation system", 20*time.Second, func() bool { return w.chargerW() >= 1300 })
	// It returns and announces itself: the system catches the view up.
	w.watch()
	t0 := time.Now()
	w.b.Publish(t, "homeassistant/status", []byte("online"), false)
	w.until("the view is announced again", 30*time.Second, func() bool {
		return len(w.since("homeassistant/sensor/solcharge_charger/state/config", t0)) > 0
	})

	// The program ends as a crash ends it: the charger's device fail-safe takes
	// it down to its lowest draw.
	w.proc.kill()
	w.until("the charger is at its device fail-safe", 90*time.Second, func() bool { return w.chargerW() <= 1400 })
	// The system returns with surplus plentiful, so that a resume at the power it
	// had before would stand: it resumes the charger at no more than its floor.
	w.setSolar(4400)
	w.startControl()
	w.holds("the charger resumes at no more than its floor", 8*time.Second, func() bool { return w.chargerW() <= 1400 })
	w.stopControl()

	// A load that should be drawing stops by itself and takes no command.
	w2 := newWalkSite(t, rel, walkHeaterFirst)
	w2.cp.Plug(false) // nothing else takes the surplus
	w2.beginFrom(seed)
	w2.setSolar(4400)
	w2.until("the heater draws", 120*time.Second, func() bool { return w2.heaterW() >= 1900 })
	h := w2.bridge.fleet.Device("heater")
	// The heater stops by itself, still reports running, and takes the resume it
	// is sent an hour late.
	h.SetSlowResponse(time.Hour)
	h.FlipRunState(true)
	stopped := time.Now()
	h.ChangeByItself(false)
	// The load is given its resume and the time to follow it first: no alert in
	// the first 15 s. Then the alert comes once the resume has been spent, well
	// inside a minute, not whenever.
	w2.holds("no alert before the load has been given its resume", 15*time.Second, func() bool {
		return w2.val("solcharge/load/heater/alerts") != "1" && !strings.Contains(w2.val("solcharge/load/heater/alerts/attributes"), "not-responding")
	})
	w2.until("the owner is alerted to the heater within a minute", time.Minute-time.Since(stopped), func() bool {
		return strings.Contains(w2.val("solcharge/load/heater/alerts/attributes"), "not-responding")
	})
	if w2.val("solcharge/load/heater/alerts") != "1" || !strings.Contains(w2.val("solcharge/load/heater/alerts/attributes"), "not responding to its commands") {
		t.Fatalf("the alert is not in plain words: %s", w2.val("solcharge/load/heater/alerts/attributes"))
	}
	h.SetSlowResponse(0)
	h.FlipRunState(false)
	h.ChangeByItself(true)
	w2.until("the alert ends once the load follows its commands", 300*time.Second, func() bool {
		return w2.val("solcharge/load/heater/alerts") == "0" && strings.Contains(w2.val("solcharge/site/alert_history/attributes"), "not-responding")
	})
}

// JRN-OUTAGE-001.C2 (near-miss and boundary), REQ-SELF-STOPPED-LOAD-001.C2: a
// heater that stops by itself and follows the resume it is sent within its
// configured response time raises no alert. The alert is judged on the resume
// being spent with the load still not following (the configured retry interval
// after it), not on the response time, so the discriminating cases are a
// follower that draws again inside the retry interval, however late for its
// response time (no alert), and one that draws again only beyond it (alerted
// while it does not follow, cleared when it does). Each case is judged from its
// own session: the retry count starts again with each session, so a case does
// not inherit the resume an earlier one spent. The exact decision step of the
// bound is held in virtual time, not here. The far side, a load that never
// follows, is walked in the outage.
func walkHeaterFollows(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := newWalkSite(t, rel, walkHeaterFirst)
	w.cp.Plug(false) // nothing else takes the surplus
	w.beginFrom(seed)
	w.setSolar(4400)
	w.until("the heater draws", 120*time.Second, func() bool { return w.heaterW() >= 1900 })
	h := w.bridge.fleet.Device("heater")
	alerted := func() bool {
		return w.val("solcharge/load/heater/alerts") == "1" || strings.Contains(w.val("solcharge/load/heater/alerts/attributes"), "not-responding")
	}
	noAlert := func() {
		w.t.Helper()
		if alerted() {
			w.t.Fatalf("a heater that follows its commands was alerted: %s", w.val("solcharge/load/heater/alerts/attributes"))
		}
	}
	// newSession ends the heater's session and opens another: it is unavailable
	// for longer than the configured session absence, and draws in the new one.
	newSession := func() {
		w.t.Helper()
		h.SetSlowResponse(0)
		h.FlipRunState(false)
		h.SetUnavailable(true)
		w.until("the heater's session ends", 90*time.Second, func() bool {
			return !strings.Contains(w.val("solcharge/load/heater/recent_sessions/attributes"), `"current":true`) && w.heaterW() < 100
		})
		h.SetUnavailable(false)
		w.until("a new session opens", 60*time.Second, func() bool {
			return strings.Contains(w.val("solcharge/load/heater/recent_sessions/attributes"), `"current":true`)
		})
		w.until("the heater draws in its new session", 180*time.Second, func() bool { return w.heaterW() >= 1900 })
		w.holds("no alert is raised for a heater that follows", 5*time.Second, func() bool { noAlert(); return w.heaterW() >= 1900 })
	}

	// It stops by itself and then follows the resume 2 s late, inside the 5 s
	// response time (the session the walk began in).
	h.SetSlowResponse(2 * time.Second)
	h.ChangeByItself(false)
	w.until("the heater is drawing again after the resume", 180*time.Second, func() bool {
		noAlert()
		return w.heaterW() >= 1900
	})
	w.holds("no alert is raised for a heater that follows", 15*time.Second, func() bool { noAlert(); return w.heaterW() >= 1900 })

	// In its own session it follows 12 s late: past its response time, well
	// inside the retry interval. It reports running while it draws nothing, as
	// the stuck heater of the outage does, so only its lateness differs.
	newSession()
	h.SetSlowResponse(12 * time.Second)
	h.FlipRunState(true)
	h.ChangeByItself(false)
	w.until("the late heater draws again", 60*time.Second, func() bool {
		noAlert()
		if w.heaterW() >= 1900 {
			h.FlipRunState(false)
			return true
		}
		return false
	})
	w.holds("no alert is raised for a heater that follows within the retry interval", 15*time.Second, func() bool { noAlert(); return w.heaterW() >= 1900 })

	// In its own session it follows 100 s late: far beyond the retry interval, so
	// it is alerted while it is still not following, and the alert ends once it
	// does. The heater draws again a response time (and the simulator's 2.5 s)
	// after the first resume it takes, whatever later resumes follow. The resume
	// lands at most 30 s after the stop (10-25 s observed: the program waits for
	// its start rules) and the alert is due a retry interval after it, so the
	// heater follows after the resume's landing plus the retry interval, with
	// margin. The alert is judged from the stop, with a deadline that a re-sent
	// resume cannot move: within 30 s + the retry interval + 25 s of the stop. It
	// is accepted only after the program has sent the heater a resume since the
	// stop, and fails if it comes after the heater has followed.
	newSession()
	h.SetSlowResponse(100 * time.Second)
	h.FlipRunState(true)
	given := len(h.Commands())
	t0 := time.Now()
	h.ChangeByItself(false)
	window := 30*time.Second + walkRetryInterval(t) + 25*time.Second
	resumed := false
	w.until("the heater that does not follow its resume is alerted", window, func() bool {
		cmds := h.Commands()
		for _, c := range cmds[given:] {
			if strings.Contains(c, "ON") {
				resumed = true
				break
			}
		}
		if !alerted() {
			return false
		}
		if w.heaterW() >= 100 {
			w.t.Fatalf("the alert came after the heater followed, %.0f s after the stop", time.Since(t0).Seconds())
		}
		if !resumed {
			w.t.Fatalf("the heater was alerted %.0f s after the stop without the program sending it a resume (ON) command", time.Since(t0).Seconds())
		}
		return true
	})
	w.until("the alert ends once the heater follows", 150*time.Second, func() bool {
		if w.heaterW() >= 1900 {
			h.FlipRunState(false)
		}
		return w.heaterW() >= 1900 && w.val("solcharge/load/heater/alerts") == "0"
	})
	w.stopControl()
}

// ---- JRN-UNATTENDED-DAY-001: a short real-time stretch of the day

// JRN-UNATTENDED-DAY-001.C1, .C3, .C4: surplus arrives and the highest
// priority demand starts; at its target the surplus moves to the next demand;
// a deadline that cannot be met is reported before it passes, and after it the
// load keeps drawing and is shown overdue.
func walkShortDay(t *testing.T, rel walkedRelease, seed *walkSeed) {
	walkAvoidMidnight(10 * time.Minute)
	w := newWalkSite(t, rel, "")
	w.rewriteZone("UTC")
	w.beginFrom(seed)
	// The day's times are fixed once the program is in control, with margin for
	// the charger's demand to be served first, and the owner states the policy.
	begins := time.Now().UTC().Add(2 * time.Minute).Truncate(time.Minute).Add(time.Minute)
	deadline := begins.Add(2 * time.Minute)
	ends := deadline.Add(3 * time.Minute)
	pol := walkDayPolicy("first", "charger", "00:00", "00:00", 0.06, "") + "," +
		walkDayPolicy("late", "heater", begins.Format("15:04"), ends.Format("15:04"), 5, deadline.Format("15:04"))
	if a := w.askPolicy(`{"demands":[`+pol+`],"priority":[{"load":"charger","demand":"first"},{"load":"heater","demand":"late"}]}`, false); !a.Accepted {
		t.Fatalf("the day's policy was refused: %s", a.raw)
	}

	w.setSolar(4400)
	w.until("the highest priority demand starts from surplus", 120*time.Second, func() bool { return w.chargerW() >= 1300 })
	w.until("the charger's target is reached and it stops drawing", 240*time.Second, func() bool {
		return w.val("solcharge/load/charger/state") == "reached" && w.chargerW() < 100
	})
	w.until("the deadline that cannot be met is reported before it passes", 300*time.Second, func() bool {
		before := time.Now().Before(deadline)
		// Not overdue at any time before the deadline.
		if before && w.val("solcharge/load/heater/overdue") == "ON" {
			t.Fatal("the load was shown overdue before its deadline")
		}
		return before && w.val("solcharge/load/heater/expectation") == "will miss its deadline" &&
			strings.Contains(w.val("solcharge/load/heater/alerts/attributes"), "deadline")
	})
	if w.val("solcharge/load/heater/overdue") != "OFF" {
		t.Fatalf("before its deadline the load is not shown as not overdue: %q", w.val("solcharge/load/heater/overdue"))
	}
	w.until("the load keeps drawing past the deadline and is shown overdue", 360*time.Second, func() bool {
		if time.Now().Before(deadline.Add(-time.Second)) && w.val("solcharge/load/heater/overdue") == "ON" {
			t.Fatal("the load was shown overdue before its deadline")
		}
		return time.Now().After(deadline) && w.val("solcharge/load/heater/overdue") == "ON" && w.heaterW() >= 1900
	})
}

// walkDayPolicy is one demand of the owner's policy document, open every day
// between from and until, with a target and optionally a deadline.
func walkDayPolicy(name, load, from, until string, kwh float64, deadline string) string {
	d := ""
	if deadline != "" {
		d = `,"deadline":"` + deadline + `"`
	}
	return fmt.Sprintf(`{"name":%q,"load":%q,"days":["mon","tue","wed","thu","fri","sat","sun"],"from":%q,"until":%q,"target_kwh":%v%s}`,
		name, load, from, until, kwh, d)
}

// JRN-UNATTENDED-DAY-001.C3, .C4 (near-miss): a deadline that can be met is
// never reported as missed and never shown overdue, not before it, at it or
// after it, and the load reaches its target by it.
func walkMeetableDeadline(t *testing.T, rel walkedRelease, seed *walkSeed) {
	walkAvoidMidnight(8 * time.Minute)
	w := newWalkSite(t, rel, "")
	w.rewriteZone("UTC")
	w.cp.Plug(false) // nothing else takes the surplus
	w.beginFrom(seed)
	deadline := time.Now().UTC().Add(4 * time.Minute).Truncate(time.Minute).Add(time.Minute)
	pol := walkDayPolicy("easy", "heater", "00:00", "00:00", 0.05, deadline.Format("15:04"))
	if a := w.askPolicy(`{"demands":[`+pol+`],"priority":[{"load":"heater","demand":"easy"}]}`, false); !a.Accepted {
		t.Fatalf("the day's policy was refused: %s", a.raw)
	}
	w.setSolar(4400)
	var sawOff, sawMeet bool
	check := func() {
		t.Helper()
		if w.val("solcharge/load/heater/expectation") == "will miss its deadline" ||
			strings.Contains(w.val("solcharge/load/heater/alerts/attributes"), "deadline") {
			t.Fatalf("a deadline that can be met was reported as missed: %q %s", w.val("solcharge/load/heater/expectation"), w.val("solcharge/load/heater/alerts/attributes"))
		}
		switch w.val("solcharge/load/heater/overdue") {
		case "ON":
			t.Fatal("a load that is meeting its deadline was shown overdue")
		case "OFF":
			sawOff = true
		}
		if w.val("solcharge/load/heater/expectation") == "expected by its deadline" {
			sawMeet = true
		}
	}
	w.until("the heater reaches its target before the deadline", 300*time.Second, func() bool {
		check()
		return w.val("solcharge/load/heater/state") == "reached" && time.Now().Before(deadline)
	})
	// Right up to the deadline and just past it, the load is not overdue.
	for time.Now().Before(deadline.Add(20 * time.Second)) {
		check()
		time.Sleep(250 * time.Millisecond)
	}
	if !sawOff || !sawMeet {
		t.Fatalf("the load was never shown as not overdue (%v) and expected by its deadline (%v)", sawOff, sawMeet)
	}
}

// rewriteZone states the installer's time zone in the file, as an installer does.
func (w *rwSite) rewriteZone(zone string) {
	w.t.Helper()
	text := readFile(w.t, w.cfg)
	if !strings.Contains(text, "zone: Europe/London") {
		w.t.Fatal("the configuration has no zone")
	}
	writeFile(w.t, w.cfg, strings.Replace(text, "zone: Europe/London", "zone: "+zone, 1))
}

// ---- JRN-SESSION-TARGET-001: a household member's session

// JRN-SESSION-TARGET-001.C1, JRN-SESSION-TARGET-001.C4: a session with a target
// is served from surplus and ends at its target, with the target shown as
// reached; a stop request holds the load off for the rest of the session, and a
// new session starts without it.
func walkSessionTarget(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, "")
	// The car is plugged in afresh, so the session is the walk's own.
	w.newSession()
	w.setSolar(4400)
	target := func(kwh float64) func() bool {
		return func() bool { return w.ask("charger", map[string]any{"command": "target", "kwh": kwh}).Accepted }
	}
	w.until("a target is accepted for the session", 90*time.Second, target(0.05))
	w.until("the session is served from surplus", 120*time.Second, func() bool { return w.chargerW() >= 1300 })
	w.until("the session ends at its target, shown as reached", 240*time.Second, func() bool {
		return w.val("solcharge/load/charger/state") == "reached" && w.chargerW() < 100
	})

	// The car is unplugged and plugged in: a new session. A stop request holds
	// the charger off while surplus is plentiful.
	w.replug()
	w.until("a target is accepted for the new session", 120*time.Second, target(1))
	w.until("the new session draws", 120*time.Second, func() bool { return w.chargerW() >= 1300 })
	if s := w.ask("charger", map[string]any{"command": "stop"}); !s.Accepted {
		t.Fatalf("a stop was refused: %s", s.raw)
	}
	w.until("the charger is held off", 60*time.Second, func() bool { return w.chargerW() < 100 })
	w.holds("the stop holds with surplus plentiful", 45*time.Second, func() bool { return w.chargerW() < 100 })
	if r := w.val("solcharge/load/charger/reason"); !strings.Contains(r, "Stopped at the household's request") {
		t.Fatalf("the reason does not say the load was stopped: %q", r)
	}
	// The session ends and the stop goes with it.
	w.replug()
	w.until("a target is accepted after the stop's session", 120*time.Second, target(1))
	w.until("the new session is no longer held off", 120*time.Second, func() bool { return w.chargerW() >= 1300 })
}

// ---- JRN-OVERRIDE-001: a forced run

const walkOverridePolicy = "standing_policy:\n  one_off_requests:\n    - load: charger\n      forced_runs_allowed: true\n      forced_run_max_w: 3000\n      stops_allowed: true\n"

// JRN-OVERRIDE-001.C1, JRN-OVERRIDE-001.C4: a forced run at the standing policy's bound is accepted,
// and just outside it refused with the reason; it draws whatever the surplus
// and then returns the load to its demands; it can be cancelled at once.
func walkForcedRun(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, walkOverridePolicy)
	var a rwAnswer
	// The charger draws what its fail-safe gives from the time it connects until
	// the program's first limit lands, so the walk asks only once that limit, a
	// pause, is in force on the charger, the program says the load is off and
	// the charger draws nothing. "Off" and no draw alone are also true before
	// the charger has connected.
	w.until("the load is held off before a forced run is asked", 90*time.Second, func() bool {
		limit, _ := w.cp.LimitNow()
		return w.cp.Connected() && limit == 0 && w.val("solcharge/load/charger/state") == "off" && w.chargerW() < 100
	})
	w.until("a forced run is refused just over the bound", 90*time.Second, func() bool {
		a = w.ask("charger", map[string]any{"command": "forced_run", "power_w": 3001, "minutes": 1})
		return !a.Accepted && !strings.Contains(a.reasonsText(), "No session")
	})
	if !strings.Contains(a.reasonsText(), "limit") {
		t.Fatalf("the refusal does not give the limit: %s", a.raw)
	}
	if w.chargerW() > 100 {
		t.Fatal("a refused forced run drew")
	}
	// The preview, then the same id for real, at the bound itself.
	pv := w.askID("charger", "fr-1", map[string]any{"command": "forced_run", "power_w": 3000, "minutes": 1, "preview": true})
	if !pv.Accepted || !pv.Preview {
		t.Fatalf("a preview of a forced run at the bound was not accepted: %s", pv.raw)
	}
	if w.chargerW() > 100 {
		t.Fatal("a preview drew")
	}
	t0 := time.Now()
	ok := w.askID("charger", "fr-1", map[string]any{"command": "forced_run", "power_w": 3000, "minutes": 1})
	if !ok.Accepted || ok.Preview {
		t.Fatalf("a forced run at exactly the bound was refused: %s", ok.raw)
	}
	// There is no surplus (the site has no solar), yet it draws at the power asked,
	// and holds it, still the request's, until just before the minute is out (the
	// request is accepted after t0, so the minute ends no earlier than t0+60 s).
	// The next step holds the draw and the request's reason together, so the wait
	// is for both: the reason is published after the draw begins.
	w.until("the forced run draws regardless of surplus", 40*time.Second, func() bool {
		return w.chargerW() >= 2700 && w.chargerW() <= 3000+115 && strings.Contains(w.val("solcharge/load/charger/reason"), "one-off request")
	})
	w.holds("the forced run keeps its draw until its minute is nearly out", time.Until(t0.Add(55*time.Second)), func() bool {
		return w.chargerW() >= 2700 && strings.Contains(w.val("solcharge/load/charger/reason"), "one-off request")
	})
	// Soon after the minute the request no longer sets the load, and it has left
	// its draw.
	w.until("the load returns to its demands soon after the minute", 25*time.Second, func() bool {
		return !strings.Contains(w.val("solcharge/load/charger/reason"), "one-off request")
	})
	w.until("the load, with no demand, stops drawing", 150*time.Second, func() bool { return w.chargerW() < 100 })
	// Cancelled at once.
	if r := w.ask("charger", map[string]any{"command": "forced_run", "power_w": 3000, "minutes": 10}); !r.Accepted {
		t.Fatalf("a second forced run was refused: %s", r.raw)
	}
	w.until("the second forced run draws", 60*time.Second, func() bool { return w.chargerW() >= 2700 })
	if r := w.ask("charger", map[string]any{"command": "withdraw", "request": "forced_run"}); !r.Accepted {
		t.Fatalf("the withdrawal was refused: %s", r.raw)
	}
	// It returns to its demands at once: the request no longer sets the load.
	// The load then leaves its floor once its hold time has passed.
	w.until("the load returns to its demands at once", 20*time.Second, func() bool {
		return !strings.Contains(w.val("solcharge/load/charger/reason"), "one-off request")
	})
	w.until("the load, with no demand, stops drawing", 150*time.Second, func() bool { return w.chargerW() < 100 })
}

// ---- JRN-OVERRIDE-001.C4, JRN-SESSION-TARGET-001.C4: requests the policy forbids

// walkForbidsRequests is a standing policy that serves the charger from surplus
// and allows it neither a forced run nor a stop.
const walkForbidsRequests = walkKeepDemandCharger +
	"  one_off_requests:\n    - load: charger\n      forced_runs_allowed: false\n      stops_allowed: false\n"

const walkKeepDemandCharger = "standing_policy:\n  demands:\n" +
	"    - name: keep\n      load: charger\n" + walkDays + "      from: \"00:00\"\n      until: \"00:00\"\n" +
	"  priority:\n    - {load: charger, demand: keep}\n"

// JRN-OVERRIDE-001.C4, JRN-SESSION-TARGET-001.C4 (near-miss): where the standing
// policy allows a load neither forced runs nor stops, a forced run well within
// the load's limits and a stop are each refused with the reason shown, the
// refused forced run draws nothing, and the refused stop does not hold the
// load off.
func walkRequestsNotAllowed(t *testing.T, rel walkedRelease, seed *walkSeed) {
	w := walkBegin(t, rel, seed, walkForbidsRequests)
	w.newSession()
	// No surplus: the load sits at its floor, well below the forced run's power.
	var a rwAnswer
	w.until("a forced run is refused where the policy forbids it", 120*time.Second, func() bool {
		a = w.ask("charger", map[string]any{"command": "forced_run", "power_w": 3000, "minutes": 5})
		return !a.Accepted && !strings.Contains(a.reasonsText(), "No session")
	})
	if !strings.Contains(a.reasonsText(), "Forced runs are not allowed for") {
		t.Fatalf("the refusal does not say forced runs are not allowed: %s", a.raw)
	}
	w.holds("a refused forced run draws nothing", 25*time.Second, func() bool {
		return w.chargerW() < 2700 && !strings.Contains(w.val("solcharge/load/charger/reason"), "one-off request")
	})

	// Surplus is plentiful and the load draws; the refused stop must not hold it off.
	w.setSolar(4400)
	w.until("the session is served from surplus", 120*time.Second, func() bool {
		return w.val("solcharge/load/charger/state") == "running" && w.chargerW() >= 1300
	})
	s := w.ask("charger", map[string]any{"command": "stop"})
	if s.Accepted || !strings.Contains(s.reasonsText(), "Stop requests are not allowed for") {
		t.Fatalf("a stop was not refused for the reason that stops are not allowed: %s", s.raw)
	}
	w.holds("a refused stop does not hold the load off", 40*time.Second, func() bool {
		return w.chargerW() >= 1300 && !strings.Contains(w.val("solcharge/load/charger/reason"), "Stopped at the household's request")
	})

	// The mirrors, on the same running site: each is a change of the standing
	// policy the owner makes, and the requests are previewed (a preview is
	// judged exactly as the real request, and draws and holds nothing). What a
	// policy allows is read for each kind of request and each load by itself.
	preview := func(load string, cmd map[string]any) rwAnswer {
		w.t.Helper()
		cmd["preview"] = true
		return w.ask(load, cmd)
	}
	forced := func(watts int) map[string]any {
		return map[string]any{"command": "forced_run", "power_w": watts, "minutes": 5}
	}
	stop := map[string]any{"command": "stop"}
	policy := func(charger, heater string) {
		w.t.Helper()
		doc := `{"demands":[` + walkDayPolicy("keep", "charger", "00:00", "00:00", 50, "") + `],"priority":[{"load":"charger","demand":"keep"}],"one_off_requests":[` +
			`{"load":"charger",` + charger + `},{"load":"heater",` + heater + `}]}`
		if a := w.askPolicy(doc, false); !a.Accepted {
			w.t.Fatalf("the owner's policy change was refused: %s", a.raw)
		}
	}
	refused := func(a rwAnswer, why string) {
		w.t.Helper()
		if a.Accepted || !strings.Contains(a.reasonsText(), why) {
			w.t.Fatalf("a request was not refused with %q: %s", why, a.raw)
		}
	}
	accepted := func(a rwAnswer) {
		w.t.Helper()
		if !a.Accepted || !a.Preview {
			w.t.Fatalf("a request the policy allows was not previewed as accepted: %s", a.raw)
		}
	}
	// Forced runs allowed with no bound stated, stops forbidden: the bound is the
	// load's hard limit (32 A, 7360 W), exactly accepted and one watt over refused.
	policy(`"forced_runs_allowed":true,"stops_allowed":false`, `"forced_runs_allowed":false,"stops_allowed":false`)
	accepted(preview("charger", forced(7360)))
	refused(preview("charger", forced(7361)), "limit")
	refused(preview("charger", stop), "Stop requests are not allowed for")
	// Forced runs forbidden, stops allowed.
	policy(`"forced_runs_allowed":false,"stops_allowed":true`, `"forced_runs_allowed":false,"stops_allowed":false`)
	refused(preview("charger", forced(3000)), "Forced runs are not allowed for")
	accepted(preview("charger", stop))
	// One load allowed while another is not.
	policy(`"forced_runs_allowed":false,"stops_allowed":false`, `"forced_runs_allowed":true,"stops_allowed":true`)
	refused(preview("charger", forced(3000)), "Forced runs are not allowed for")
	refused(preview("charger", stop), "Stop requests are not allowed for")
	accepted(preview("heater", forced(2000)))
	accepted(preview("heater", stop))
	if w.chargerW() < 1300 {
		t.Fatal("a refused or previewed request changed what the charger draws")
	}
}
