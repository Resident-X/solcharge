package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/state"
)

// ctlProfile is a synthetic on/off device that reports its identity; ctl2Profile
// is another that does not. Neither names a real device.
const ctlProfile = `declaration:
  shape: discrete
  unit: W
  min: 2000
  max: 2000
  resolution: 1
  response_time: 20s
  protections:
    min_on: 1s
    min_off: 1s
  fail_safe:
    after: 5m
    max_level: 0
  reports:
    run_state: true
    availability: true
    fault: true
    fail_safe_armed: true
    draw: true
    voltage: false
    energy: false
  variants:
    - name: fixed
      nominal_v: 230
      min_v: 200
      max_v: 255
roles:
  run_state:
    topic: state
    field: mode
    states: {"on": running, "off": stopped}
  availability:
    topic: avail
    states: {online: available, offline: unavailable}
  fault:
    topic: fault
    states: {"0": ok, "1": faulted}
  fail_safe_armed:
    topic: armed
    states: {"1": armed, "0": not-armed}
  draw:
    topic: power
    unit: W
  command:
    topic: set
    on_payload: ON
    off_payload: OFF
  fail_safe_refresh:
    topic: keepalive
    payload: refresh
  identity:
    topic: serial
`

// ctl2Profile is ctlProfile without the identity role.
var ctl2Profile = strings.Replace(ctlProfile, "  identity:\n    topic: serial\n", "", 1)

const ctlLoad = `  - name: NAME
    profile: PROFILE
    base_topic: BASE
    variant: fixed
    hard_limit_a: 10
    fail_safe_confirm_time: 90s
    draw:
      freshness: 25s
      plausible:
        min_w: -50
        max_w: 3000
`

// ctlSite is a configuration of three on/off loads, in the priority order given
// (hc, ha, hb): ha and hb select the profile ctl at different base topics and hc
// selects ctl2. A load that is not covered is never started, and holds back the
// lower ones in priority, so a test that judges one load puts it last.
func ctlSite(t *testing.T, stateDir string, order ...string) profileSite {
	t.Helper()
	if len(order) == 0 {
		order = []string{"hc", "ha", "hb"}
	}
	all := map[string][3]string{"ha": {"ha", "ctl", "home/a/"}, "hb": {"hb", "ctl", "home/b/"}, "hc": {"hc", "ctl2", "home/c/"}}
	loads := ""
	for _, n := range order {
		l := all[n]
		loads += strings.NewReplacer("NAME", l[0], "PROFILE", l[1], "BASE", l[2]).Replace(ctlLoad)
	}
	head := strings.Replace(siteHead, "state_dir: /var/lib/solcharge", "state_dir: "+stateDir, 1)
	return profileSite{
		config: head + "profiles:\n  ctl: ctl.yaml\n  ctl2: ctl2.yaml\nloads:\n" + loads,
		files:  map[string]string{"ctl.yaml": ctlProfile, "ctl2.yaml": ctl2Profile},
	}
}

// devLink is the broker link the control mode is given in these tests: it
// records what is published to the broker and tells the simulated devices.
type devLink struct {
	mu   sync.Mutex
	pubs []sentMsg
	on   func(sentMsg)
}

type sentMsg struct {
	Topic, Payload string
	Retain         bool
}

func (l *devLink) Close() {}

func (l *devLink) Publish(topic string, payload []byte, retain bool, _ time.Duration) error {
	m := sentMsg{topic, string(payload), retain}
	l.mu.Lock()
	l.pubs = append(l.pubs, m)
	f := l.on
	l.mu.Unlock()
	if f != nil {
		f(m)
	}
	return nil
}

func (l *devLink) sent() []sentMsg {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]sentMsg(nil), l.pubs...)
}

// simDevice is one simulated device that follows its profile's own topics.
type simDevice struct {
	name   string
	roles  map[string]config.Role
	serial string
	on     bool
	armed  bool
}

// payload is what the device publishes for a role holding the meaning.
func (d *simDevice) payload(role, meaning string) string {
	r := d.roles[role]
	var raw string
	keys := make([]string, 0, len(r.States))
	for k := range r.States {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		if r.States[k] == meaning {
			raw = k
		}
	}
	return wrap(r, fmt.Sprintf("%q", raw))
}

// wrap is a payload carrying the quoted-or-bare JSON value v in the role's
// field.
func wrap(r config.Role, v string) string {
	if r.Field == "" {
		return strings.Trim(v, `"`)
	}
	return `{"` + r.Field + `":` + v + `}`
}

// ctlRun is one run of the control mode.
type ctlRun struct {
	t     *testing.T
	log   *safeBuf
	link  *devLink
	devs  []*simDevice
	count map[string]int
}

// started reports whether a command to run was published to the named load's
// command topic.
func (c *ctlRun) started(name string) bool {
	for _, dv := range c.devs {
		for _, m := range c.link.sent() {
			if dv.name == name && m.Topic == dv.roles["command"].Topic && m.Payload == dv.roles["command"].OnPayload {
				return true
			}
		}
	}
	return false
}

// uncovered reports whether the log names the load as uncommissioned for a
// reason that begins as given, and that it was neither started nor raised.
func (c *ctlRun) uncovered(name, reason string) bool {
	return strings.Contains(c.log.String(), "load "+name+" is uncommissioned ("+reason) && !c.started(name)
}

// runFor is how long each run lasts, in virtual time: long enough for every load
// that is covered to have been started in turn.
const runFor = 4 * time.Minute

// ctlOpts are how the simulated devices behave: the serial a device reports
// where it is not "SN-" and its name, and a device that says nothing ("silent")
// or only what the broker holds retained ("replayed"), or one that reads live
// but gives its identity only as retained ("identity-replayed") or not at all
// ("identity-silent").
type ctlOpts struct {
	serial map[string]string
	quiet  map[string]string
}

// runControl runs the control mode on the site, whose state directory holds
// the passes earned before it, for runFor of virtual time, with a simulated
// device for each profile load following the site's own profiles, and a site
// that exports 9 kW before the loads' own draw.
func runControl(t *testing.T, s profileSite, o ctlOpts) *ctlRun {
	t.Helper()
	path := s.write(t)
	passwordSet(t)
	inst, err := config.ReadFile(path, device.Compiled())
	if err != nil {
		t.Fatalf("the run's configuration is refused: %v", err)
	}
	vclk := simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))
	c := &ctlRun{t: t, log: &safeBuf{}, link: &devLink{}, count: map[string]int{}}
	var mu sync.Mutex
	for _, l := range inst.Loads() {
		serial := "SN-" + l.Name
		if v, ok := o.serial[l.Name]; ok {
			serial = v
		}
		c.devs = append(c.devs, &simDevice{name: l.Name, roles: l.Roles, serial: serial})
	}
	c.link.on = func(m sentMsg) {
		mu.Lock()
		defer mu.Unlock()
		for _, dv := range c.devs {
			switch m.Topic {
			case dv.roles["command"].Topic:
				dv.on = m.Payload == dv.roles["command"].OnPayload
			case dv.roles["fail_safe_refresh"].Topic:
				dv.armed = true
			}
		}
	}
	var opts broker.Options
	var handle func(broker.Message)
	wasConnect, wasClock, wasStop := connect, runClock, stopped
	t.Cleanup(func() { connect, runClock, stopped = wasConnect, wasClock, wasStop })
	connect = func(o broker.Options, h func(broker.Message)) (closer, error) {
		opts, handle = o, h
		return c.link, nil
	}
	runClock = func() (clock.Clock, func(time.Duration)) { return vclk, func(time.Duration) {} }
	stopped = func() {
		if opts.OnConnect != nil {
			opts.OnConnect()
		}
		for done := time.Duration(0); done < runFor; done += 5 * time.Second {
			vclk.Advance(2500 * time.Millisecond)
			mu.Lock()
			drawn := 0.0
			for _, dv := range c.devs {
				r := dv.roles
				if o.quiet[dv.name] == "silent" {
					continue
				}
				deliver := func(topic, payload string) {
					handle(broker.Message{Topic: topic, Payload: []byte(payload), Replayed: o.quiet[dv.name] == "replayed"})
				}
				identityHeard := func(topic, payload string) {
					switch o.quiet[dv.name] {
					case "identity-silent":
					case "identity-replayed":
						handle(broker.Message{Topic: topic, Payload: []byte(payload), Replayed: true})
					default:
						deliver(topic, payload)
					}
				}
				deliver(r["availability"].Topic, dv.payload("availability", "available"))
				deliver(r["fault"].Topic, dv.payload("fault", "ok"))
				if dv.armed {
					deliver(r["fail_safe_armed"].Topic, dv.payload("fail_safe_armed", "armed"))
				}
				run := "stopped"
				w := 0.0
				if dv.on {
					run, w = "running", 2000
				}
				drawn += w
				deliver(r["run_state"].Topic, dv.payload("run_state", run))
				deliver(r["draw"].Topic, fmt.Sprintf("%g", w))
				if id, ok := r["identity"]; ok {
					identityHeard(id.Topic, dv.serial)
				}
			}
			mu.Unlock()
			handle(broker.Message{Topic: "meter/grid", Payload: []byte(fmt.Sprintf(`{"power": %g}`, -9000+drawn))})
			time.Sleep(3 * time.Millisecond)
			vclk.Advance(2500 * time.Millisecond)
			time.Sleep(3 * time.Millisecond)
		}
	}
	var out bytes.Buffer
	if code := run([]string{"run", path}, &out, c.log); code != exitOK {
		t.Fatalf("exit %d: %s%s", code, out.String(), c.log.String())
	}
	return c
}

// passesFor is the state directory content: a passed check for each load of the
// site as it stood, reporting the identity given for it.
func passesFor(t *testing.T, s profileSite, ids map[string]string, covered ...string) {
	t.Helper()
	path := s.write(t)
	inst, err := config.ReadFile(path, device.Compiled())
	if err != nil {
		t.Fatal(err)
	}
	sec := commission.Section{Loads: map[string]commission.Record{}}
	for _, l := range inst.Loads() {
		keep := len(covered) == 0
		for _, c := range covered {
			keep = keep || c == l.Name
		}
		if !keep {
			continue
		}
		sec.Loads[l.Name] = commission.Record{DeviceType: l.Declaration.Type, Identity: ids[l.Name], Entry: commission.EntryOf(l),
			CheckedAt: time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), Passed: true, Steps: []commission.Step{}, Findings: []commission.Finding{}}
	}
	dir := inst.StateDir()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := state.Empty()
	if err := keep(dir, file, sec); err != nil {
		t.Fatal(err)
	}
}

// ids are the identities the passes were earned under: the serials the
// simulated devices report, and the fallback identity of the profile without one.
func passIdentities() map[string]string {
	return map[string]string{"ha": "SN-ha", "hb": "SN-hb", "hc": profiledev.FallbackIdentity("ctl2", "home/c/")}
}

// withEdit is the site with ctl.yaml (or another profile file) edited.
func (s profileSite) editing(t *testing.T, file, old, to string) profileSite {
	return s.with(t, file, old, to)
}

// slow marks a test that runs the control mode over virtual minutes against
// simulated devices, several times: it runs on demand and in the daily full
// run, not in a build.
func slow(t *testing.T) {
	t.Helper()
	if testing.Short() {
		t.Skip("slow: runs the control mode over virtual minutes against simulated profile devices several times, about 0.5s each; runs in the daily full run and on demand")
	}
}

// scenario earns passes on the site as it stands, then runs the control mode on
// the site as edit leaves it, and gives the run.
func scenario(t *testing.T, edit func(profileSite) profileSite, o ctlOpts, ids map[string]string, order ...string) *ctlRun {
	t.Helper()
	dir := t.TempDir()
	s := ctlSite(t, dir, order...)
	passesFor(t, s, ids)
	if edit != nil {
		s = edit(s)
	}
	return runControl(t, s, o)
}

const profileChanged = "its configuration changed since it was commissioned: the device profile it selects changed"

// REQ-COMMISSIONING-VALIDITY-001.C2,
// REQ-DEVICE-PROFILE-001.C1: through the control mode started on a state record
// holding the passes of three loads, two serving one profile and a third
// another, an edit to the profile is a change to every load that selects it.
func TestEditToWhereAValueIsFoundWithdrawsEveryPassOfTheLoadsThatSelectTheProfile(t *testing.T) {
	slow(t)
	// control: nothing edited, every load is covered and started, so a load
	// not started below was held for its pass
	c := scenario(t, nil, ctlOpts{}, passIdentities())
	for _, n := range []string{"ha", "hb", "hc"} {
		if !c.started(n) {
			t.Fatalf("with every pass kept, load %s was not started:\n%s", n, c.log.String())
		}
	}
	// positive: where a value is found
	c = scenario(t, func(s profileSite) profileSite {
		return s.editing(t, "ctl.yaml", "  draw:\n    topic: power\n", "  draw:\n    topic: draw\n")
	}, ctlOpts{}, passIdentities())
	for _, n := range []string{"ha", "hb"} {
		if !c.uncovered(n, profileChanged) {
			t.Errorf("load %s: its pass was not withdrawn, naming the profile change, or it was started:\n%s", n, c.log.String())
		}
	}
	// boundary: the third load, selecting another profile, keeps its pass
	if !c.started("hc") || strings.Contains(c.log.String(), "load hc is uncommissioned (its configuration") {
		t.Errorf("the load that selects another profile lost its pass:\n%s", c.log.String())
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: every other kind of edit to what the profile
// says withdraws the passes too.
func TestEditToWhatAProfileSaysOtherThanTighteningItsDeclarationWithdrawsThePasses(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	slow(t)
	for _, e := range []struct{ name, old, to string }{
		{"a unit or scale", "  draw:\n    topic: power\n    unit: W\n", "  draw:\n    topic: power\n    unit: kW\n"},
		{"a state meaning", "states: {\"on\": running, \"off\": stopped}", "states: {\"yes\": running, \"off\": stopped}"},
		{"how the device is commanded", "    on_payload: ON\n", "    on_payload: START\n"},
		{"how the fail-safe is refreshed", "    payload: refresh\n", "    payload: keep\n"},
		{"a declaration loosened in one item: a longer fail-safe time", "    after: 5m\n", "    after: 6m\n"},
		{"a declaration loosened in one item: a shorter protection", "    min_on: 1s\n", "    min_on: 500ms\n"},
		{"a tightened item and a loosened one", "    min_on: 1s\n    min_off: 1s\n", "    min_on: 2s\n    min_off: 500ms\n"},
	} {
		t.Run(e.name, func(t *testing.T) {
			c := scenario(t, func(s profileSite) profileSite { return s.editing(t, "ctl.yaml", e.old, e.to) }, ctlOpts{}, passIdentities())
			for _, n := range []string{"ha", "hb"} {
				if !c.uncovered(n, profileChanged) {
					t.Errorf("load %s: the pass was not withdrawn for %s:\n%s", n, e.name, c.log.String())
				}
			}
			if !c.started("hc") {
				t.Errorf("the load of another profile was held:\n%s", c.log.String())
			}
		})
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: through the control mode, removing a
// protection from the profile's declaration withdraws the passes, whichever way
// the number moves (positive); shortening one that stays keeps them (near-miss);
// adding one keeps them (boundary). The configuration refuses a declaration
// with no fail-safe time, so only the limit on stops can be removed here.
func TestRemovingAProtectionFromAProfileDeclarationWithdrawsThePasses(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	slow(t)
	const stops = "    min_off: 1s\n"
	withStops := stops + "    max_stops: 4\n    stop_period: 1h\n"
	for _, e := range []struct {
		name       string
		base, from string
		to         string
		keep       bool
	}{
		{"the limit on stops removed", withStops, withStops, stops, false},
		{"the fail-safe time shortened", "", "    after: 5m\n", "    after: 1m\n", true},
		{"the limit on stops tightened", withStops, "    max_stops: 4\n", "    max_stops: 2\n", true},
		{"the limit on stops added", "", stops, withStops, true},
	} {
		t.Run(e.name, func(t *testing.T) {
			s := ctlSite(t, t.TempDir())
			if e.base != "" {
				s = s.editing(t, "ctl.yaml", stops, e.base)
			}
			passesFor(t, s, passIdentities())
			c := runControl(t, s.editing(t, "ctl.yaml", e.from, e.to), ctlOpts{})
			for _, n := range []string{"ha", "hb"} {
				switch {
				case e.keep && !c.started(n):
					t.Errorf("load %s lost its pass to %s:\n%s", n, e.name, c.log.String())
				case !e.keep && !c.uncovered(n, profileChanged):
					t.Errorf("load %s: the pass was not withdrawn for %s:\n%s", n, e.name, c.log.String())
				}
			}
		})
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: through the control mode, a fail-safe
// level of zero is the tightest level, not an absent one: lowering the level to
// zero while the fail-safe time stays keeps the passes (positive), raising it
// from zero withdraws them (near-miss), and zero kept is no change (boundary).
func TestAFailSafeLevelOfZeroIsTheTightestNotAbsent(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	slow(t)
	const zero, six = "    max_level: 0\n", "    max_level: 6\n"
	for _, e := range []struct {
		name       string
		base, edit string
		keep       bool
	}{
		{"the level lowered to zero", six, zero, true},
		{"the level raised from zero", zero, six, false},
		{"the level kept at zero", zero, zero, true},
	} {
		t.Run(e.name, func(t *testing.T) {
			s := ctlSite(t, t.TempDir())
			if e.base != zero {
				s = s.editing(t, "ctl.yaml", zero, e.base)
			}
			passesFor(t, s, passIdentities())
			c := runControl(t, s.editing(t, "ctl.yaml", e.base, e.edit), ctlOpts{})
			for _, n := range []string{"ha", "hb"} {
				switch {
				case e.keep && !c.started(n):
					t.Errorf("load %s lost its pass to %s:\n%s", n, e.name, c.log.String())
				case !e.keep && !c.uncovered(n, profileChanged):
					t.Errorf("load %s: the pass was not withdrawn for %s:\n%s", n, e.name, c.log.String())
				}
			}
		})
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: an edit that only tightens the declaration
// (a shorter fail-safe time, a longer protection), and an edit that leaves the
// profile's content unchanged (a comment), keep every pass.
func TestEditThatOnlyTightensTheDeclarationOrLeavesItsContentKeepsThePasses(t *testing.T) {
	slow(t)
	for _, e := range []struct {
		name string
		edit func(*testing.T, profileSite) profileSite
	}{
		{"a shorter fail-safe time and longer protections", func(t *testing.T, s profileSite) profileSite {
			s = s.editing(t, "ctl.yaml", "    after: 5m\n", "    after: 4m\n")
			return s.editing(t, "ctl.yaml", "    min_on: 1s\n    min_off: 1s\n", "    min_on: 2s\n    min_off: 2s\n")
		}},
		{"a comment", func(t *testing.T, s profileSite) profileSite {
			s = s.editing(t, "ctl.yaml", "declaration:\n", "# only a comment changes\ndeclaration:\n")
			return s.editing(t, "ctl2.yaml", "roles:\n", "roles:  # and here\n")
		}},
	} {
		t.Run(e.name, func(t *testing.T) {
			c := scenario(t, func(s profileSite) profileSite { return e.edit(t, s) }, ctlOpts{}, passIdentities())
			for _, n := range []string{"ha", "hb", "hc"} {
				if !c.started(n) {
					t.Errorf("load %s lost its pass to %s:\n%s", n, e.name, c.log.String())
				}
			}
			if strings.Contains(c.log.String(), "its configuration changed since") {
				t.Errorf("a pass was reported withdrawn:\n%s", c.log.String())
			}
		})
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: a load
// whose profile declares an identity role reports what the device reports
// there: a different serial withdraws the pass, the same one keeps it, and two
// loads sharing the profile at different base topics are covered or withdrawn on
// their own device's serial, whichever is last in priority.
func TestADifferentReportedIdentityWithdrawsThePassOfThatLoadOnly(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	slow(t)
	// the control: every serial as it was, every load is started
	c := scenario(t, nil, ctlOpts{serial: map[string]string{"hb": "SN-hb"}}, passIdentities())
	for _, n := range []string{"ha", "hb", "hc"} {
		if !c.started(n) {
			t.Fatalf("with the serials unchanged, load %s was not started:\n%s", n, c.log.String())
		}
	}
	for _, swap := range [][]string{{"hc", "ha", "hb"}, {"hc", "hb", "ha"}} {
		last, other := swap[2], swap[1]
		c = scenario(t, nil, ctlOpts{serial: map[string]string{last: "SN-" + last + "-swapped"}}, passIdentities(), swap...)
		if c.started(last) || strings.Contains(c.log.String(), "load "+last+" is covered") {
			t.Errorf("a swapped unit behind %s did not withdraw its pass:\n%s", last, c.log.String())
		}
		if !c.started(other) || !c.started("hc") {
			t.Errorf("the pass of a load whose unit was not swapped was withdrawn (last %s):\n%s", last, c.log.String())
		}
	}
}

// A pass whose identity is another device's is not the device's: the reason a
// load is not covered is named by the coverage.
func TestCoverageNamesAnIdentityThatIsNotTheCommissionedOne(t *testing.T) {
	dir := t.TempDir()
	s := ctlSite(t, dir)
	passesFor(t, s, passIdentities())
	inst, err := config.ReadFile(s.write(t), device.Compiled())
	if err != nil {
		t.Fatal(err)
	}
	sec, _, err := commission.Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	cov := commission.NewCoverage(inst, sec)
	for _, c := range []struct {
		id  string
		ok  bool
		why string
	}{{"SN-ha", true, ""}, {"SN-ha ", false, "its device is not the one that was commissioned"}, {"", false, "its device has not reported its identity yet"}} {
		if ok, why := cov.Covers("ha", load.Report{Identity: c.id}); ok != c.ok || why != c.why {
			t.Errorf("identity %q: covered %v (%s), want %v (%s)", c.id, ok, why, c.ok, c.why)
		}
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: a profile with no identity role gives its
// name with the load's base topic, so a pass earned under it is kept; two loads
// sharing such a profile at different base topics are judged on their own.
func TestAProfileWithoutAnIdentityRoleReportsItsNameWithTheBaseTopic(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	slow(t)
	// ha and hb both select ctl2, which declares none
	both := func(s profileSite) profileSite {
		s.config = strings.ReplaceAll(s.config, "    profile: ctl\n", "    profile: ctl2\n")
		return s
	}
	for _, order := range [][]string{{"hc", "ha", "hb"}, {"hc", "hb", "ha"}} {
		last := order[2]
		ids := map[string]string{"ha": profiledev.FallbackIdentity("ctl2", "home/a/"), "hb": profiledev.FallbackIdentity("ctl2", "home/b/"),
			"hc": profiledev.FallbackIdentity("ctl2", "home/c/")}
		run := func(ids map[string]string) *ctlRun {
			dir := t.TempDir()
			s := both(ctlSite(t, dir, order...))
			passesFor(t, s, ids)
			return runControl(t, s, ctlOpts{})
		}
		// unchanged fallback identities keep every pass
		c := run(ids)
		for _, n := range order {
			if !c.started(n) {
				t.Fatalf("an unchanged fallback identity withdrew the pass of %s:\n%s", n, c.log.String())
			}
		}
		// a pass earned at another base topic is another device's
		ids[last] = profiledev.FallbackIdentity("ctl2", "home/elsewhere/")
		c = run(ids)
		if c.started(last) {
			t.Errorf("%s was started on a pass earned at another base topic:\n%s", last, c.log.String())
		}
		for _, n := range order[:2] {
			if !c.started(n) {
				t.Errorf("%s lost its pass to %s's:\n%s", n, last, c.log.String())
			}
		}
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: a load
// that is read live in every other role but whose identity role is only
// replayed or never heard is uncovered and never started, without the load being
// unreadable.
func TestAnIdentityRoleHeardOnlyAsAReplayLeavesTheLoadUncovered(t *testing.T) {
	slow(t)
	for _, quiet := range []string{"identity-silent", "identity-replayed"} {
		t.Run(quiet, func(t *testing.T) {
			c := scenario(t, nil, ctlOpts{quiet: map[string]string{"hb": quiet}}, passIdentities())
			if !c.uncovered("hb", "its device has not reported its identity yet") {
				t.Errorf("a load whose identity was not heard live is not uncovered:\n%s", c.log.String())
			}
			if c.started("hb") {
				t.Errorf("a load with no live identity was started:\n%s", c.log.String())
			}
			if !c.started("hc") || !c.started("ha") {
				t.Errorf("another load was held:\n%s", c.log.String())
			}
		})
	}
}

// REQ-COMMISSIONING-VALIDITY-001.C2: until a message that is not a replay has
// arrived since the establishment began, the load has no identity and is
// uncovered, as for any load; so is one that only hears the broker's retained
// messages.
func TestALoadWithNoLiveMessageSinceTheEstablishmentIsUncovered(t *testing.T) {
	slow(t)
	for _, quiet := range []string{"silent", "replayed"} {
		t.Run(quiet, func(t *testing.T) {
			c := scenario(t, nil, ctlOpts{quiet: map[string]string{"hb": quiet}}, passIdentities())
			if !c.uncovered("hb", "its device has not reported its identity yet") {
				t.Errorf("a load with no live message is not uncovered:\n%s", c.log.String())
			}
			if !c.started("hc") || !c.started("ha") {
				t.Errorf("another load was held:\n%s", c.log.String())
			}
		})
	}
}

// DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES, DEC-SITE-MEASUREMENTS-FROM-THE-BROKER:
// the control mode serves a load that selects a profile through the one adapter
// on the one broker link: it subscribes the load's value topics beside the site's
// (never the topics it publishes to), hands every message through the one
// intake, starts a new establishment on each connection, and publishes the
// fail-safe refresh at its start without the retain flag.
func TestControlServesProfileLoadsOnTheOneBrokerLink(t *testing.T) {
	passwordSet(t)
	s := ctlSite(t, t.TempDir())
	path := s.write(t)
	link := &devLink{}
	var opts broker.Options
	var handle func(broker.Message)
	wasConnect, wasStop := connect, stopped
	t.Cleanup(func() { connect, stopped = wasConnect, wasStop })
	connect = func(o broker.Options, h func(broker.Message)) (closer, error) {
		opts, handle = o, h
		return link, nil
	}
	stopped = func() {
		if opts.OnConnect == nil {
			t.Error("the broker link is not told of each connection, so a profile load's link is never established")
			return
		}
		opts.OnConnect()
		until(t, "each profile load's fail-safe is refreshed on connection", func() bool {
			n := 0
			for _, m := range link.sent() {
				if strings.HasSuffix(m.Topic, "/keepalive") {
					n++
				}
			}
			return n >= 3
		})
		opts.OnConnect() // a reconnection is another establishment
		until(t, "a reconnection refreshes each fail-safe again", func() bool {
			n := 0
			for _, m := range link.sent() {
				if strings.HasSuffix(m.Topic, "/keepalive") {
					n++
				}
			}
			return n >= 6
		})
		handle(broker.Message{Topic: "home/a/power", Payload: []byte("0")})
		handle(broker.Message{Topic: "unrelated/topic", Payload: []byte("0")})
	}
	var out bytes.Buffer
	log := &safeBuf{}
	if code := run([]string{"run", path}, &out, log); code != exitOK {
		t.Fatalf("exit %d: %s%s", code, out.String(), log.String())
	}
	for _, want := range []string{"meter/grid", "home/a/power", "home/a/state", "home/a/avail", "home/a/fault", "home/a/armed", "home/a/serial", "home/b/serial", "home/c/power"} {
		if !contains(opts.Topics, want) {
			t.Errorf("the broker link does not subscribe %s: %v", want, opts.Topics)
		}
	}
	for _, not := range []string{"home/a/set", "home/a/keepalive", "home/c/set"} {
		if contains(opts.Topics, not) {
			t.Errorf("the broker link subscribes %s, a topic the adapter publishes to", not)
		}
	}
	if contains(opts.Topics, "home/c/serial") {
		t.Error("the broker link subscribes an identity topic for a profile that declares none")
	}
	devices := 0
	for _, m := range link.sent() {
		if strings.HasPrefix(m.Topic, "home/") {
			devices++
			if m.Retain {
				t.Errorf("%+v was published to a device retained", m)
			}
		}
	}
	if devices == 0 {
		t.Error("nothing was published to a device")
	}
}

func contains(xs []string, x string) bool {
	for _, y := range xs {
		if y == x {
			return true
		}
	}
	return false
}

// The running system serves a profile load's check through the same adapter
// as it controls it: its topics are on the system's one link, the connection
// starts the establishment, and what the adapter publishes goes out on that
// link while the check runs.
func TestCommissionServesProfileLoadsOnTheSystemsBrokerLink(t *testing.T) {
	passwordSet(t)
	s := ctlSite(t, shortDir(t))
	path := s.write(t)
	link := &devLink{}
	var opts broker.Options
	wasConnect, wasCheck := connect, checkLoad
	t.Cleanup(func() { connect, checkLoad = wasConnect, wasCheck })
	connect = func(o broker.Options, h func(broker.Message)) (closer, error) {
		opts = o
		return link, nil
	}
	checkLoad = func(_ context.Context, e commission.Env) commission.Record {
		if opts.OnConnect == nil {
			t.Error("the system's link is not told of its connection")
		} else {
			opts.OnConnect()
			until(t, "the fail-safe is refreshed for the check", func() bool {
				for _, m := range link.sent() {
					if m.Topic == "home/a/keepalive" || m.Topic == "home/b/keepalive" || m.Topic == "home/c/keepalive" {
						return true
					}
				}
				return false
			})
		}
		return commission.Record{Passed: true, DeviceType: "ctl", Steps: []commission.Step{}, Findings: []commission.Finding{}}
	}
	r := commissionRunning(t, path, "ha")
	if r.code != exitOK {
		t.Fatalf("exit %d: %s%s%s", r.code, r.out, r.errOut, r.runLog)
	}
	if !contains(opts.Topics, "home/a/power") || !contains(opts.Topics, "meter/grid") {
		t.Errorf("the system's link subscribes %v", opts.Topics)
	}
}
