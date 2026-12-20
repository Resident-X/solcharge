package main

import (
	"fmt"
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
func TestReleaseWalkJourneysOnTheReleasedProgram(t *testing.T) {
	if why := walkSkipReason(testing.Short(), runtime.GOOS, runtime.GOARCH); why != "" {
		t.Skip(why)
	}
	root := walkRepoRoot(t)
	active, err := siteRoleJourneys(root)
	if err != nil {
		t.Fatal(err)
	}
	if m := missingWalks(active); len(m) != 0 {
		t.Fatalf("a site-role journey active at release has no walk: %v", m)
	}
	rel := unpackRelease(t, root)
	t.Logf("walked release: SHA256SUMS digest %s, from %s; built at commit %s", rel.sums, rel.source, commitBuilt(root))

	// The installer commissions the site first: the check leaves its passes in
	// the state directory, which the other journeys' sites start from, as a
	// site does that has been commissioned.
	seed := &walkSeed{home: t.TempDir()}
	t.Run("JRN-CONFIGURE-SITE-001", func(t *testing.T) { journeyWalks["JRN-CONFIGURE-SITE-001"](t, rel, seed) })
	if t.Failed() {
		t.Fatal("the installer's journey failed, so there is no commissioned site to walk the others on")
	}
	t.Run("people", func(t *testing.T) {
		for _, id := range active {
			if id == "JRN-CONFIGURE-SITE-001" {
				continue
			}
			t.Run(id, func(t *testing.T) {
				t.Parallel()
				journeyWalks[id](t, rel, seed)
			})
		}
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

// walkHeaterFirst is a standing policy that serves the heater before the charger.
const walkHeaterFirst = "standing_policy:\n  demands:\n" +
	"    - name: warm\n      load: heater\n" + walkDays + "      from: \"00:00\"\n      until: \"00:00\"\n" +
	"  priority:\n    - {load: heater, demand: warm}\n"

// ---- JRN-CONFIGURE-SITE-001: the installer

// JRN-CONFIGURE-SITE-001.C1, JRN-CONFIGURE-SITE-001.C2: the installer writes the
// configuration, has it refused with every problem named, has it accepted at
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

	// Control starts; no load is raised until it is commissioned.
	w.startControl()
	code, out = runCmd(t, rel.bin, "commission", w.cfg)
	if code != exitOK || strings.Count(out, "commissioning check PASSED") != 2 {
		t.Fatalf("the commissioning check did not pass both loads (exit %d):\n%s", code, out)
	}
	// The loads appear in the home-automation system with their state, and the
	// check is no longer holding them.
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
	w.stopControl()
	// What the check left is what the other journeys' sites start from.
	kept := filepath.Join(seed.home, "state")
	if err := copyTree(w.dir, kept); err != nil {
		t.Fatal(err)
	}
	seed.set(kept)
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

// JRN-REVIEW-ENERGY-001.C1: each load shows its current state and reason in
// plain words, and the words change with what the load is doing.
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
	w.until("the charger draws", 120*time.Second, func() bool { return w.chargerW() >= 1300 })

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
	// The system returns: it resumes the charger at no more than its floor.
	w.setSolar(0)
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
	h.ChangeByItself(false)
	w2.until("the owner is alerted to the heater", 300*time.Second, func() bool {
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

// ---- JRN-UNATTENDED-DAY-001: a short real-time stretch of the day

// JRN-UNATTENDED-DAY-001.C1, .C3, .C4: surplus arrives and the highest
// priority demand starts; at its target the surplus moves to the next demand;
// a deadline that cannot be met is reported before it passes, and after it the
// load keeps drawing and is shown overdue.
func walkShortDay(t *testing.T, rel walkedRelease, seed *walkSeed) {
	now := time.Now().UTC()
	begins := now.Add(3 * time.Minute).Truncate(time.Minute).Add(time.Minute)
	deadline := begins.Add(2 * time.Minute)
	ends := deadline.Add(3 * time.Minute)
	hhmm := func(x time.Time) string { return x.Format("15:04") }
	policy := "standing_policy:\n  demands:\n" +
		"    - name: first\n      load: charger\n" + walkDays + "      from: \"00:00\"\n      until: \"00:00\"\n      target_kwh: 0.06\n" +
		"    - name: late\n      load: heater\n" + walkDays + "      from: \"" + hhmm(begins) + "\"\n      until: \"" + hhmm(ends) + "\"\n      target_kwh: 5\n      deadline: \"" + hhmm(deadline) + "\"\n" +
		"  priority:\n    - {load: charger, demand: first}\n    - {load: heater, demand: late}\n"
	w := newWalkSite(t, rel, policy)
	w.rewriteZone("UTC")
	w.beginFrom(seed)

	w.setSolar(4400)
	w.until("the highest priority demand starts from surplus", 120*time.Second, func() bool { return w.chargerW() >= 1300 })
	w.until("the charger's target is reached and it stops drawing", 240*time.Second, func() bool {
		return w.val("solcharge/load/charger/state") == "reached" && w.chargerW() < 100
	})
	w.until("the deadline that cannot be met is reported before it passes", 300*time.Second, func() bool {
		return time.Now().Before(deadline) && w.val("solcharge/load/heater/expectation") == "will miss its deadline" &&
			strings.Contains(w.val("solcharge/load/heater/alerts/attributes"), "deadline")
	})
	w.until("the load keeps drawing past the deadline and is shown overdue", 360*time.Second, func() bool {
		return time.Now().After(deadline) && w.val("solcharge/load/heater/overdue") == "ON" && w.heaterW() >= 1900
	})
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
	w.newSession()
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
	w.newSession()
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
	// There is no surplus (the site has no solar), yet it draws at the power asked.
	w.until("the forced run draws regardless of surplus", 60*time.Second, func() bool { return w.chargerW() >= 2700 && w.chargerW() <= 3000+115 })
	w.until("the load returns to its demands when the minute has passed", 150*time.Second, func() bool {
		return time.Since(t0) > time.Minute && w.chargerW() < 100
	})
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
