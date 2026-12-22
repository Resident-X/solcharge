package main

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// rwSite is the simulated side of one walk: a simulated site, charger and
// heater on the real clock, a loopback broker, and the people's side (the
// observer that reads what the program reports and the commands a person
// sends), all outside the walked program. The program is the released one, run
// as its own process (DEC-ONE-SIMULATED-SITE,
// DEC-RELEASE-WALK-RUNS-THE-RELEASED-BINARY-IN-REAL-TIME).
type rwSite struct {
	t   *testing.T
	rel walkedRelease

	b    *brokertest.Broker
	dir  string // the state directory
	cfg  string // the configuration file
	port string // the program's charger listener

	site   *simsite.Site
	cp     *simcp.ChargePoint
	bridge *relBridge
	solarW atomic.Uint64
	houseW atomic.Uint64
	// pubOn is whether the site's meter publishes; dial whether the charger dials.
	pubOn, dial atomic.Bool
	cancel      context.CancelFunc

	obs  mqtt.Client
	mu   sync.Mutex
	last map[string]string
	hist []rwMsg
	seq  atomic.Int64

	proc *rwProc
}

// rwMsg is one message the observer saw.
type rwMsg struct {
	at      time.Time
	topic   string
	payload string
	retain  bool
}

// rwTimings are the timings an installer's configuration states.
type rwTimings struct{ failSafe, report, response string }

// rwStated are the timings the walk runs the program on: a fail-safe time of
// 20 s, a report interval of 2 s and a response time of 5 s, the ones the
// clean-host demonstration has run commissioning on in a minute or so. The
// shortest the validation still passes is judged by validate itself in the
// installer's walk.
var rwStated = rwTimings{failSafe: "20s", report: "2s", response: "5s"}

// rwShortest are the shortest timings the validation passes with that report
// interval and response time: a fail-safe time just longer than their sum.
var rwShortest = rwTimings{failSafe: "8s", report: "2s", response: "5s"}

const rwTuning = `
tuning:
  report_interval: %s
  start_time: 20s
  evidence_per_a: 500ms
  evidence_min: 4s
  evidence_full: 20s
  min_off_hold: 30s
  floor_hold_time: 1m
  smooth_window: 10s
  max_gap: 20s
  deadline_margin: 1m
  state_write_interval: 1s
  session_absence: 8s
  retry_interval: 20s
`

// walkConfigText is the installer's configuration, written from the release's
// own commented example as an installer would write it: the broker, the state
// directory and the listener of this host, the stated timings of the charger,
// and a second load, a heater, through a device profile. policy is the
// standing policy section, possibly empty.
func walkConfigText(rel walkedRelease, url, stateDir, listen string, tm rwTimings, policy string) (string, error) {
	b, err := os.ReadFile(filepath.Join(rel.dir, "examples", "ocpp-charger.yaml"))
	if err != nil {
		return "", err
	}
	cfg := string(b)
	for _, e := range [][2]string{
		{"tcp://broker.example:1883", url},
		{"  password_file: /etc/solcharge/broker-password\n", ""},
		{"state_dir: /var/lib/solcharge", "state_dir: " + stateDir},
		{`listen: ":8887"`, `listen: "` + listen + `"`},
		{"    fail_safe_confirm_time: 2m\n", "    fail_safe_confirm_time: 2m\n    fail_safe_after: " + tm.failSafe + "\n    response_time: " + tm.response + "\n"},
		{"\nloads:\n", "\nprofiles:\n  heater: heater.yaml\nloads:\n" + walkHeaterLoad()},
	} {
		if !strings.Contains(cfg, e[0]) {
			return "", fmt.Errorf("the release's example has no %q", e[0])
		}
		cfg = strings.Replace(cfg, e[0], e[1], 1)
	}
	return cfg + fmt.Sprintf(rwTuning, tm.report) + "\n" + policy, nil
}

// walkHeaterProfile is the heater's device profile, on the walk's timings.
func walkHeaterProfile() string {
	p := strings.Replace(dayHeaterProfile, "response_time: 20s", "response_time: 5s", 1)
	p = strings.Replace(p, "after: 5m", "after: 20s", 1)
	// The heater reports its energy and not a progress of its own, so the
	// commissioning check does not hold it for the time a slow progress takes.
	p = strings.Replace(p, "  progress_unit: kWh\n", "", 1)
	return strings.Replace(p, "  progress:\n    topic: progress\n", "", 1)
}

// walkHeaterLoad is the heater's entry of the configuration.
func walkHeaterLoad() string {
	return strings.Replace(dayHeaterLoad, "    progress_rate:\n      min_per_hour: 2\n      max_per_hour: 20\n", "", 1)
}

// newWalkSite starts the simulated side: broker, site, charger (not yet
// dialling), heater and observer, with the program's configuration written.
func newWalkSite(t *testing.T, rel walkedRelease, policy string) *rwSite {
	t.Helper()
	return newWalkSiteTimed(t, rel, rwStated, policy)
}

// newWalkSiteTimed is newWalkSite on the timings the installer states.
func newWalkSiteTimed(t *testing.T, rel walkedRelease, tm rwTimings, policy string) *rwSite {
	t.Helper()
	w := &rwSite{t: t, rel: rel, last: map[string]string{}}
	w.b = brokertest.Start(t)
	w.dir = shortDir(t)
	w.port = freePort(t)
	cfg, err := walkConfigText(rel, w.b.URL, w.dir, "127.0.0.1:"+w.port, tm, policy)
	if err != nil {
		t.Fatal(err)
	}
	w.cfg = filepath.Join(t.TempDir(), "site.yaml")
	if err := os.WriteFile(w.cfg, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(filepath.Dir(w.cfg), "heater.yaml"), []byte(walkHeaterProfile()), 0o600); err != nil {
		t.Fatal(err)
	}
	w.site = simsite.New(clock.Real{})
	w.houseW.Store(math.Float64bits(relHouseW))
	w.site.SetHouse(func(time.Time) float64 { return math.Float64frombits(w.houseW.Load()) })
	w.site.SetSolar(func(time.Time) float64 { return math.Float64frombits(w.solarW.Load()) })
	w.cp = simcp.New(simcp.Options{URL: "ws://127.0.0.1:" + w.port + "/ocpp", ID: "wallbox", Clock: clock.Real{}, MaxA: 32, MinA: 6})
	w.site.Register(w.cp)
	w.cp.Plug(true)
	w.bridge = startBridge(t, w.cfg, clock.Real{}, w.site, w.b.URL, func(topic string, payload []byte) { w.b.Publish(t, topic, payload, false) }, nil)

	w.watch()
	ctx, cancel := context.WithCancel(context.Background())
	w.cancel = cancel
	t.Cleanup(cancel)
	t.Cleanup(func() { w.obs.Disconnect(100) })
	go w.meter(ctx)
	go w.dialer(ctx)
	// Every fatal stop of a walk, whichever line made it, leaves the broker's
	// history and what the charger received and sent in the log.
	t.Cleanup(func() {
		if t.Failed() {
			w.dump()
		}
	})
	return w
}

// watch connects the observer, who reads every topic the program reports on.
func (w *rwSite) watch() {
	w.t.Helper()
	w.obs = mqtt.NewClient(mqtt.NewClientOptions().AddBroker(w.b.URL).SetClientID("walk-observer").SetCleanSession(true))
	if tok := w.obs.Connect(); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		w.t.Fatal("the observer cannot connect")
	}
	tok := w.obs.Subscribe("#", 1, func(_ mqtt.Client, m mqtt.Message) {
		w.mu.Lock()
		defer w.mu.Unlock()
		p := string(m.Payload())
		w.last[m.Topic()] = p
		w.hist = append(w.hist, rwMsg{at: time.Now(), topic: m.Topic(), payload: p, retain: m.Retained()})
	})
	if !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		w.t.Fatal("the observer cannot subscribe")
	}
}

// meter publishes the simulated site's grid power on the walk's own publish interval while it is on.
func (w *rwSite) meter(ctx context.Context) {
	tick := time.NewTicker(walkMeterEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if !w.pubOn.Load() {
				continue
			}
			now := time.Now()
			payload := fmt.Sprintf(`{"power": %.1f, "time": %q}`, w.site.GridW(), now.Format(time.RFC3339Nano))
			w.b.Publish(w.t, "site/grid", []byte(payload), false)
		}
	}
}

// dialer has the simulated charger dial the program whenever it is down, as a
// charger does.
func (w *rwSite) dialer(ctx context.Context) {
	tick := time.NewTicker(500 * time.Millisecond)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if w.dial.Load() && !w.cp.Connected() {
				c, cancel := context.WithTimeout(ctx, 2*time.Second)
				_ = w.cp.Connect(c)
				cancel()
			}
		}
	}
}

func (w *rwSite) setSolar(watts float64) { w.solarW.Store(math.Float64bits(watts)) }

// val is the latest payload the observer saw on a topic, empty if none.
func (w *rwSite) val(topic string) string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.last[topic]
}

// since is every message on a topic the observer saw after t0.
func (w *rwSite) since(topic string, t0 time.Time) []rwMsg {
	w.mu.Lock()
	defer w.mu.Unlock()
	var out []rwMsg
	for _, m := range w.hist {
		if m.topic == topic && m.at.After(t0) {
			out = append(out, m)
		}
	}
	return out
}

// until polls a condition in real time and fails the walk with what it saw if
// it has not held within the limit. The limit only reports a failure: a
// condition that holds sooner passes the same (DEC-BUILD-TIME-REPORTED-NOT-JUDGED).
func (w *rwSite) until(what string, within time.Duration, cond func() bool) {
	w.t.Helper()
	start := time.Now()
	if w.waitFor(within, cond) {
		// What each wait that passed saw, so a draw that was only passing
		// through is told from one that held.
		w.t.Logf("UNTIL passed %q after %.1fs: charger %.0f W, heater %.0f W, charger state %q", what, time.Since(start).Seconds(), w.chargerW(), w.heaterW(), w.val("solcharge/load/charger/state"))
	} else {
		w.t.Fatalf("%s: not so within %s\ncharger %.0f W, %q / %q; heater %.0f W, %q / %q\n%s", what, within, w.chargerW(), w.val("solcharge/load/charger/state"), w.val("solcharge/load/charger/reason"),
			w.heaterW(), w.val("solcharge/load/heater/state"), w.val("solcharge/load/heater/reason"), w.proc.log())
	}
}

func (w *rwSite) waitFor(within time.Duration, cond func() bool) bool {
	for end := time.Now().Add(within); ; time.Sleep(250 * time.Millisecond) {
		if cond() {
			return true
		}
		if !time.Now().Before(end) {
			return false
		}
	}
}

// holds checks a condition stays true for a stretch of real time.
func (w *rwSite) holds(what string, for_ time.Duration, cond func() bool) {
	w.t.Helper()
	for end := time.Now().Add(for_); time.Now().Before(end); time.Sleep(250 * time.Millisecond) {
		if !cond() {
			w.t.Fatalf("%s: stopped holding\ncharger %.0f W, %q / %q\n%s", what, w.chargerW(), w.val("solcharge/load/charger/state"), w.val("solcharge/load/charger/reason"), w.proc.log())
		}
	}
}

func (w *rwSite) chargerW() float64 { return w.cp.DrawW(time.Now()) }
func (w *rwSite) heaterW() float64  { return w.bridge.fleet.Device("heater").DrawW(time.Now()) }

// ---- the program as its own process

// rwProc is the released program run as its own process.
type rwProc struct {
	t    *testing.T
	cmd  *exec.Cmd
	out  safeBuf
	done chan struct{}
	code int
}

func startProc(t *testing.T, bin string, args ...string) *rwProc {
	t.Helper()
	p := &rwProc{t: t, done: make(chan struct{})}
	p.cmd = exec.Command(bin, args...)
	p.cmd.Env = []string{"PATH=" + os.Getenv("PATH"), config.PasswordEnv + "=unused", "TZ=UTC"}
	p.cmd.Stdout, p.cmd.Stderr = &p.out, &p.out
	if err := p.cmd.Start(); err != nil {
		t.Fatalf("the released program cannot be started: %v", err)
	}
	go func() {
		err := p.cmd.Wait()
		p.code = p.cmd.ProcessState.ExitCode()
		_ = err
		close(p.done)
	}()
	t.Cleanup(func() { p.kill() })
	return p
}

func (p *rwProc) running() bool {
	select {
	case <-p.done:
		return false
	default:
		return true
	}
}

// stop asks the program to stop as an operator does and waits for it.
func (p *rwProc) stop() int {
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.done:
	case <-time.After(30 * time.Second):
		p.t.Error("the program did not stop within 30 s of being asked to")
		p.kill()
	}
	return p.code
}

// kill ends the program at once, as a crash does.
func (p *rwProc) kill() {
	_ = p.cmd.Process.Kill()
	<-p.done
}

func (p *rwProc) log() string { return "the program's output:\n" + p.out.String() }

// runCmd runs one of the released program's commands to its end, as an
// installer does at a prompt, and gives its exit code and all it printed.
func runCmd(t *testing.T, bin string, args ...string) (int, string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), config.PasswordEnv + "=unused", "TZ=UTC"}
	out, err := cmd.CombinedOutput()
	code := 0
	if err != nil {
		var ee *exec.ExitError
		if !asExit(err, &ee) {
			t.Fatalf("%v", err)
		}
		code = ee.ExitCode()
	}
	return code, string(out)
}

func asExit(err error, ee **exec.ExitError) bool {
	e, ok := err.(*exec.ExitError)
	*ee = e
	return ok
}

// startControl runs the released program's control mode on the walk's file,
// with the simulated devices up: the charger dials, the heater reports and the
// site meter publishes. It waits for the system to say it is online.
func (w *rwSite) startControl() {
	w.t.Helper()
	w.proc = startProc(w.t, w.rel.bin, "run", w.cfg)
	w.bridge.on.Store(true)
	w.bridge.fleet.Connect()
	for _, n := range w.bridge.fleet.Names() {
		w.bridge.fleet.Device(n).Report()
	}
	w.dial.Store(true)
	w.pubOn.Store(true)
	w.until("the system says it is online", 30*time.Second, func() bool {
		return w.val("solcharge/status") == "online" && w.proc.running()
	})
	w.until("the charger is connected to the system", 30*time.Second, func() bool { return w.cp.Connected() })
}

// inControl waits until the program has taken control of both loads: each
// shows a state that is neither the commissioning check's nor a lost load's,
// and, with no surplus, neither draws.
func (w *rwSite) inControl() {
	w.t.Helper()
	w.until("the program has both loads under control", 120*time.Second, func() bool {
		for _, l := range []string{"charger", "heater"} {
			switch w.val("solcharge/load/" + l + "/state") {
			case "", "under commissioning", "not responding":
				return false
			}
		}
		return w.chargerW() < 100 && w.heaterW() < 100
	})
}

// stopControl stops the program as an operator does and has the simulated
// devices see its end.
func (w *rwSite) stopControl() {
	w.t.Helper()
	w.dial.Store(false)
	if code := w.proc.stop(); code != exitOK {
		w.t.Errorf("the program exited %d when stopped\n%s", code, w.proc.log())
	}
	w.bridge.on.Store(false)
}

// ---- the people's side: commands and answers on the documented topics

// rwAnswer is the answer to a command or policy change.
type rwAnswer struct {
	ID       string   `json:"id"`
	Load     string   `json:"load"`
	Command  string   `json:"command"`
	Accepted bool     `json:"accepted"`
	Reasons  []string `json:"reasons"`
	Preview  bool     `json:"preview"`
	Words    string   `json:"words"`
	raw      string
}

// ask publishes a command to a load, as the card does, and waits for its answer.
func (w *rwSite) ask(load string, cmd map[string]any) rwAnswer {
	w.t.Helper()
	return w.send("solcharge/load/"+load+"/command", cmd)
}

// askID is ask with an id of the sender's own, so a preview and the real
// command can carry the same one.
func (w *rwSite) askID(load, id string, cmd map[string]any) rwAnswer {
	w.t.Helper()
	cmd["id"] = id
	return w.send("solcharge/load/"+load+"/command", cmd)
}

// askPolicy publishes a whole-policy change and waits for its answer.
func (w *rwSite) askPolicy(policy string, preview bool) rwAnswer {
	w.t.Helper()
	return w.askPolicyID("", policy, preview)
}

// askPolicyID is askPolicy under an id of the sender's own.
func (w *rwSite) askPolicyID(id, policy string, preview bool) rwAnswer {
	w.t.Helper()
	return w.policyChange(id, policy, preview)
}

func (w *rwSite) policyChange(id, policy string, preview bool) rwAnswer {
	w.t.Helper()
	var doc any
	if err := json.Unmarshal([]byte(policy), &doc); err != nil {
		w.t.Fatalf("the policy document is not JSON: %v", err)
	}
	m := map[string]any{"policy": doc}
	if id != "" {
		m["id"] = id
	}
	if preview {
		m["preview"] = true
	}
	return w.send("solcharge/site/policy/command", m)
}

// send publishes a command with an id of its own (or the one it carries) and
// waits for its answer on the answer topic.
func (w *rwSite) send(topic string, m map[string]any) rwAnswer {
	w.t.Helper()
	id, _ := m["id"].(string)
	if id == "" {
		id = fmt.Sprintf("walk-%d", w.seq.Add(1))
		m["id"] = id
	}
	payload, _ := json.Marshal(m)
	t0 := time.Now()
	if tok := w.obs.Publish(topic, 1, false, payload); !tok.WaitTimeout(5*time.Second) || tok.Error() != nil {
		w.t.Fatalf("the command cannot be published to %s", topic)
	}
	var got rwAnswer
	w.until("the command "+string(payload)+" is answered", 30*time.Second, func() bool {
		for _, a := range w.since("solcharge/answer", t0) {
			var x rwAnswer
			if json.Unmarshal([]byte(a.payload), &x) == nil && x.ID == id {
				got = x
				got.raw = a.payload
				return true
			}
		}
		return false
	})
	return got
}

// reasonsText is every reason of a refused answer in one text.
func (a rwAnswer) reasonsText() string { return strings.Join(a.Reasons, " | ") }

func readFile(t testing.TB, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func writeFile(t testing.TB, p, s string) {
	t.Helper()
	if err := os.WriteFile(p, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
}

// walkMeterEvery is the walk's own publish interval of the site's grid power:
// longer than the loads' report interval, so each load reports between two
// readings, as a site's meter that is slower than its devices does.
const walkMeterEvery = 6 * time.Second

// walkChargerCallsWindow is how far back dump reports the calls the program
// made to the simulated charger.
const walkChargerCallsWindow = 3 * time.Minute

// dump logs the last stretch of the program's and the site's messages, and the
// calls the program made to the simulated charger (limits, starts, stops), to
// see what a walk that did not come out was looking at and what the program
// commanded the charger (JRN-OUTAGE-001.C1).
func (w *rwSite) dump() {
	end := time.Now()
	// The charger's own meter reports, by the times it sent them, beside what
	// the program published, to tell a slipped report cadence of the simulated
	// charger from the program judging the report late (the release walk's
	// forced-run failures).
	for _, m := range w.cp.Metered() {
		if end.Sub(m.At) > walkChargerCallsWindow {
			continue
		}
		w.t.Logf("DUMP charger sent meter values %6.1fs ago %.0f W %s", end.Sub(m.At).Seconds(), m.PowerW, m.Status)
	}
	lim, off := w.cp.LimitNow()
	w.t.Logf("DUMP charger limit in force %.1f A, profiles installed %v, clock offset %v", lim, w.cp.Profiles(), off)
	w.t.Logf("DUMP charger now: %.0f W, connected %v; since the walk began %d meter reports", w.chargerW(), w.cp.Connected(), len(w.cp.Metered()))
	for _, c := range w.cp.Calls() {
		if end.Sub(c.At) > walkChargerCallsWindow {
			continue
		}
		w.t.Logf("DUMP charger received %6.1fs ago %s %.700s", end.Sub(c.At).Seconds(), c.Action, c.Payload)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, m := range w.hist {
		if end.Sub(m.at) > 20*time.Second || strings.HasPrefix(m.topic, "homeassistant/") || strings.Contains(m.topic, "availability") {
			continue
		}
		w.t.Logf("DUMP %5.1fs ago %s = %.80s", end.Sub(m.at).Seconds(), m.topic, m.payload)
	}
}

// newSession has the car unplugged until the system has ended its session, and
// plugged in again: the session that follows is the walk's own.
func (w *rwSite) newSession() {
	w.t.Helper()
	w.cp.Plug(false)
	w.until("the session ends", 90*time.Second, func() bool {
		return strings.Contains(w.val("solcharge/load/charger/recent_sessions/attributes"), `"end"`) && w.chargerW() < 100
	})
	w.cp.Plug(true)
	w.until("a session opens", 60*time.Second, func() bool {
		return strings.Contains(w.val("solcharge/load/charger/recent_sessions/attributes"), `"current":true`)
	})
}
