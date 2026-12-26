// Command solcharge is the solar-aware load scheduler. Its validate command
// checks an installation configuration without controlling anything: it
// prints every problem, one per line, and exits with failure when the file is
// refused (DEC-INSTALLATION-CONFIG-STRICT-YAML, JRN-CONFIGURE-SITE-001.C1).
// Its commission command asks the running system, over its local installer-only
// channel, to check one or every load of the file against its device type's
// declaration while the other loads stay controlled, and prints a report; the
// running system keeps the result in the state file
// (REQ-COMMISSIONING-CHECK-001). Its run command is the control mode: it refuses the same files with the
// same report, and otherwise runs the control loop on the real clock over the
// loads' compiled drivers, on the site's measurements as the site's message
// broker delivers them, until it is stopped. Its simulate command is the
// simulation mode, started explicitly on the same file: the same control over
// the same drivers, with a simulated device for each load, reached over its
// own interface, and a simulated site meter (DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT).
package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"slices"
	"strconv"
	"sync"
	"syscall"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/ctlchan"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/ocpp"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/recorder"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/simstate"
	"github.com/Resident-X/solcharge/internal/sitelink"
	"github.com/Resident-X/solcharge/internal/state"
)

// Exit statuses.
const (
	exitOK      = 0
	exitRefused = 1
	exitUsage   = 2
)

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

// usage is the commands, as the artefact tells an installer.
const usage = `usage: solcharge validate <configuration file>
       solcharge commission <configuration file> [load]
       solcharge adopt <configuration file> <proposal>
       solcharge run <configuration file>
       solcharge simulate <configuration file>

validate  checks the file and lists every problem in it, controlling nothing
commission  asks the running system (run) to check each load (or the one
          named) against its device type's declaration and to prove its own
          fail-safe engages, while the system keeps controlling the other
          loads; the system keeps the result in the state file and starts and
          raises only a commissioned load. It needs the installer's access to
          the state directory, and exits 0 when every load checked passed and
          1 otherwise
adopt     asks the running system (run) to adopt the proposal a commission
          report names: it writes only that load's entry in the file, keeps
          the previous file beside it as <file>.previous, puts the result in
          force and holds the load until it is commissioned again; a proposal
          made against an earlier configuration, or one that would loosen a
          limit or protection, is refused and nothing changes. The system's
          user needs write access to the file's directory, and the command
          needs the installer's access to the state directory
run       controls the site's loads as the file describes them
simulate  runs the system on the same file against a simulated device for
          each load and a simulated site meter, for a site trial: it
          listens for chargers on this host's loopback address only, at the
          port of ocpp.listen, and reaches a profile device inside the
          process, so it never controls a real device`

// commands are the command words.
var commands = map[string]bool{"validate": true, "commission": true, "adopt": true, "run": true, "simulate": true}

func run(args []string, stdout, stderr io.Writer) int {
	// commission takes the load to check as an optional third word; adopt
	// takes the proposal as a required one.
	if len(args) < 2 || len(args) > 3 || !commands[args[0]] || len(args) == 3 && args[0] != "commission" && args[0] != "adopt" ||
		len(args) == 2 && args[0] == "adopt" {
		if len(args) > 0 && !commands[args[0]] {
			say(stderr, "unknown command %q\n", args[0])
		}
		say(stderr, "%s\n", usage)
		return exitUsage
	}
	inst, code := read(args[1], stdout, stderr)
	if inst == nil {
		return code
	}
	if args[0] == "validate" {
		// A file that asks for live simulation is also checked for any clash
		// with a real measurement or device (REQ-LIVE-SIMULATION-001.C2).
		if inst.Simulation().Live {
			for _, c := range inst.SimulationClashes(simstate.Dir(inst.StateDir())) {
				say(stdout, "%s: simulation.live: %s\n", args[1], c)
				code = exitRefused
			}
		}
		return code
	}
	switch args[0] {
	case "simulate":
		return simulate(args[1], inst, stderr)
	case "adopt":
		return adoptProposal(args[1], inst, args[2], stdout, stderr)
	case "commission":
		only := ""
		if len(args) == 3 {
			only = args[2]
		}
		return commissionLoads(args[1], inst, only, stdout, stderr)
	}
	return control(args[1], inst, stderr)
}

// read reads and checks one configuration file, and nothing else, reporting
// it as the validate command does; the control mode refuses the same files
// with the same report. It returns the installation of an accepted file.
func read(path string, stdout, stderr io.Writer) (*config.Installation, int) {
	inst, err := config.ReadFileEnv(path, device.Compiled(), getenv)
	var rep config.Report
	switch {
	case errors.As(err, &rep):
		for _, p := range rep {
			file := path
			if p.File != "" {
				file = p.File
			}
			say(stdout, "%s: %s\n", file, p)
		}
		say(stderr, "%s is refused: %d problem(s)\n", path, len(rep))
		return nil, exitRefused
	case err != nil:
		say(stderr, "%s: %v\n", path, err)
		return nil, exitRefused
	}
	say(stdout, "%s is valid\n", path)
	say(stdout, "%s: tuning.recording_reorder_window is %s\n", path, inst.Tuning().RecordingReorderWindow)
	return inst, exitOK
}

// Drivers make the drivers of every load of one device type in an
// installation, on the clock clk, listening at listen where the device
// connects to the system, and give what stops them.
type Drivers func(inst *config.Installation, clk clock.Clock, listen string, log io.Writer) (map[string]load.Driver, func(), error)

// drivers are the compiled drivers by device type.
var drivers = map[string]Drivers{
	device.Charger.Type: chargers,
}

// chargers are the drivers of the installation's chargers: one OCPP-J 1.6
// central system serving every charger load, listening at listen
// (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
func chargers(inst *config.Installation, clk clock.Clock, listen string, log io.Writer) (map[string]load.Driver, func(), error) {
	c := ocpp.New(inst, clk, log)
	ln, err := net.Listen("tcp", listen)
	if err != nil {
		return nil, nil, fmt.Errorf("cannot listen for chargers at %s: %w", listen, err)
	}
	srv := &http.Server{Handler: c, ReadHeaderTimeout: 10 * time.Second}
	go func() { _ = srv.Serve(ln) }()
	return c.Drivers(), func() {
		c.Close()
		_ = srv.Close()
	}, nil
}

// publisherMade is told the home-automation publisher of a control or
// simulate run once it exists, for a test that waits on its rounds (PER-MAINTAINER-001.C2). It does
// nothing in the daemon.
var publisherMade = func(*ha.Publisher) {}

// loopMade is told the control mode's control loop once it exists, for a test
// that waits on its writes of the state file (PER-MAINTAINER-001.C2). It does
// nothing in the daemon.
var loopMade = func(*loop.Loop) {}

// adapterMade is told the control mode's profile adapter once it exists, for a
// test that waits for the commands it has queued; nil where no load selects a
// device profile.
var adapterMade = func(*profiledev.Adapter) {}

// stateWrite, where set, is what the control loop's writer writes the state
// file with, for a test that holds a write to watch it pending
// (PER-MAINTAINER-001.C2). Nil, as in the daemon, writes the file itself.
var stateWrite func(dir string, f state.File) error

// stopped waits until the control mode is told to stop.
var stopped = func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
}

// closer is a connection the control mode closes when it stops.
type closer interface {
	Close()
	// Publish publishes one message, waiting at most the given time for the
	// broker (ha.Conn).
	Publish(topic string, payload []byte, retain bool, wait time.Duration) error
}

// connect connects to the site's message broker, handing each message it
// delivers to handle through its one intake.
var connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
	return broker.Connect(o, handle)
}

// clientID names this run's connection to the broker: a random suffix, so it
// never collides with another client on the same broker; the session is clean,
// so a fresh name each start leaves nothing behind.
func clientID() string {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		panic(err) // the system's random source failed: nothing safe to do
	}
	return "solcharge-" + hex.EncodeToString(b[:])
}

// brokerRetry is how long the link waits between attempts to reach the broker;
// zero for the link's default. A test shortens it.
var brokerRetry time.Duration

// getenv reads the environment.
var getenv = os.LookupEnv

// makeDrivers makes the driver of every load, each compiled device type's
// drivers once, listening at listen, and the one adapter's drivers of every
// load that selects a device profile; it gives the adapter (nil where no load
// selects a profile) and what stops them all
// (DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES).
func makeDrivers(path string, inst *config.Installation, clk clock.Clock, listen string, stderr io.Writer) (map[string]load.Driver, *profiledev.Adapter, func(), bool) {
	ds := map[string]load.Driver{}
	var stops []func()
	stop := func() {
		for _, s := range stops {
			s()
		}
	}
	made := map[string]bool{}
	for _, l := range inst.Loads() {
		t := l.Declaration.Type
		if l.Profile != "" || made[t] {
			continue
		}
		made[t] = true
		mk, ok := drivers[t]
		if !ok {
			say(stderr, "%s: load %s cannot be controlled: this version has no driver for device type %s yet\n", path, l.Name, t)
			stop()
			return nil, nil, nil, false
		}
		got, s, err := mk(inst, clk, listen, stderr)
		if err != nil {
			say(stderr, "%s: load %s cannot be controlled: %v\n", path, l.Name, err)
			stop()
			return nil, nil, nil, false
		}
		stops = append(stops, s)
		for n, d := range got {
			ds[n] = d
		}
	}
	a := profiledev.New(inst, clk)
	if !a.Serves() {
		return ds, nil, stop, true
	}
	stops = append(stops, a.Close)
	for n, d := range a.Drivers() {
		ds[n] = d
	}
	return ds, a, stop, true
}

// profileLink is what a mode that reads the loads from the broker adds to its
// one broker link for the loads that select a device profile: their topics, the
// intake of their messages and the start of a new establishment on every
// connection of the link. A mode with no such load gets a link that adds
// nothing.
type profileLink struct {
	a *profiledev.Adapter
}

// Topics are the broker topics the profile loads are read from.
func (p profileLink) Topics() []string {
	if p.a == nil {
		return nil
	}
	return p.a.Topics()
}

// Connected is told each connection of the link.
func (p profileLink) Connected() {
	if p.a != nil {
		p.a.Connected()
	}
}

// OnConnect is what a link that carries nothing else is told each connection
// by: nil where no load selects a profile.
func (p profileLink) OnConnect() func() {
	if p.a == nil {
		return nil
	}
	return p.a.Connected
}

// Receive reads one message of the link's one intake for the profile loads.
func (p profileLink) Receive(m broker.Message) {
	if p.a != nil {
		p.a.Receive(m)
	}
}

// Attach gives the adapter the link it publishes its commands and fail-safe
// refreshes on.
func (p profileLink) Attach(l closer) {
	if p.a != nil {
		p.a.Attach(l)
	}
}

// control runs the control loop over an accepted installation until it is
// stopped, on the site's measurements as the broker delivers them. It reads the
// commissioning passes the state file kept, so it starts and raises only a load
// a pass still covers. It never starts a simulator
// (DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT).
func control(path string, inst *config.Installation, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	b := inst.Broker()
	password, err := b.Password(getenv)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	clk, sleep := runClock()
	ds, profiles, stop, ok := makeDrivers(path, inst, clk, inst.OCPP().Listen, stderr)
	if !ok {
		return exitRefused
	}
	defer stop()
	adapterMade(profiles)
	prof := profileLink{profiles}
	src := sitelink.New(inst, clk)
	// The standing policy in force: the owner's last accepted change where the
	// state file kept one that fits, else the installation configuration's
	// section (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
	start, source, unfit := startPolicy(inst, stderr)
	host := &policyHost{inst: inst, book: config.NewPolicyBook(start), start: start, source: source}
	src.FollowPolicy(host.book)
	loads, err := load.New(inst, clk, src, ds)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	passes := keptPasses(path, inst, stderr)
	st := inst.Site()
	var l *loop.Loop
	var pub *ha.Publisher
	host.get = func() *loop.Loop { return l }
	intake := requestIntake(inst, clk, &lateLoop{get: host.get}, func() { pub.Refresh() }, stderr, host)
	pub = ha.New(ha.Options{Zone: st.Zone, Clock: clk, Names: inst.HomeAutomation(), Interval: inst.Tuning().PublishInterval(),
		Solar: site.Bounds{MaxAge: st.Solar.Freshness, Min: st.Solar.MinW, Max: st.Solar.MaxW}, HasSolar: st.Solar.Topic != "", Log: stderr, Requests: intake, Policy: intake})
	publisherMade(pub)
	record, stopRecording := startRecording(inst, clk, false, stderr)
	defer stopRecording()
	// REQ-COMMISSIONING-CHECK-001.C11: the finisher of a range the limits held
	// back watches what the gate passes and keeps its results through the
	// loop, as the check's are kept.
	fin := commission.NewFinisher(commission.FinisherOptions{Passes: passes, Path: loads.Control, Dir: inst.StateDir(),
		Keep:       func(sec commission.Section) error { return l.Keep(commission.SectionName, sec) },
		ConfigPath: path, Ended: func(name, failure string) { l.CheckEnded(name, failure) }})
	l = loop.New(loop.Options{Clock: clk, Loads: loads.Control, Log: stderr, Observe: fanOut(pub.Observe, record), Passes: passes, ConfigFile: path, Passed: fin.Passed,
		CheckedAt: func(name string) time.Time {
			if r, ok := passes.Get(name); ok && r.Passed {
				return r.CheckedAt
			}
			return time.Time{}
		},
		StateDir: inst.StateDir(), WriteInterval: inst.Tuning().StateWriteInterval, MaxUnaccounted: inst.Tuning().UnaccountedListLen, MaxSessions: inst.Tuning().SessionHistoryLen, MaxAlerts: inst.Tuning().AlertHistoryLen, Write: stateWrite, Policy: &start})
	if unfit != "" {
		l.KeptPolicyUnusable(unfit)
	}
	pub.ReadAlerts(l.Alerts)
	loopMade(l)
	// REQ-DECISION-TIMING-001.C1: each measurement that arrives is decided on
	// at once.
	src.OnArrival(l.Measured)
	l.Start()
	// The home-automation view rides the one broker link: the system's
	// availability is its retained will, and the home-automation system's
	// birth message is read through the same intake as the measurements. The
	// handler only hands off and returns (OBL-SAFETY-001.C11).
	link, err := connect(broker.Options{URL: b.URL, Username: b.Username, Password: password,
		ClientID: clientID(), Topics: append(append(append(src.Topics(), pub.Topics()...), intake.Topics()...), prof.Topics()...), Retry: brokerRetry, Log: stderr,
		KeepAlive: inst.Tuning().BrokerKeepAlive, Will: pub.Will(), OnConnect: func() {
			pub.Connected()
			prof.Connected()
		}}, func(m broker.Message) {
		if m.Topic == pub.BirthTopic() {
			pub.Receive(m)
			return
		}
		// A one-off request is judged and answered by its own intake, which
		// only hands off (OBL-SAFETY-001.C14).
		if intake.Handles(m.Topic) {
			intake.Receive(m)
			return
		}
		prof.Receive(m)
		src.Receive(m)
	})
	if err != nil {
		intake.Close()
		pub.Close()
		l.Stop()
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	intake.Attach(link)
	prof.Attach(link)
	// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM: the installer's local
	// channel, served for as long as the system runs.
	svc := &commissioner{inst: inst, path: path, loads: loads, passes: passes, loop: l, sleep: sleep}
	adopting := &adopter{inst: inst, path: path, loads: loads, passes: passes, loop: l, now: clk.Now, log: stderr}
	srv, err := ctlchan.Serve(inst.StateDir(), controlHandlers(svc, adopting))
	if err != nil {
		say(stderr, "%s: the control channel cannot be served, so no load can be commissioned while the system runs: %v\n", path, err)
	}
	// The system says it is online only once its control channel is served, so
	// whoever sees it online can commission at once; a channel that could not be
	// served is reported above and the system goes on.
	pub.Attach(link)
	stopped()
	// A check under way ends at its load's floor and is kept as failed, before
	// the links it is commanded over and the state writer close
	// (REQ-COMMISSIONING-CHECK-001.C3).
	if srv != nil {
		srv.Close()
	}
	// A clean disconnect does not fire the will, so the system says it is
	// offline itself, within a bounded wait, before it disconnects.
	intake.Close()
	pub.Close()
	link.Close()
	l.Stop()
	return exitOK
}

// The simulated site the simulation mode runs: a steady house load and solar
// generation.
const (
	simHouseW = 400
	simSolarW = 4000
)

// loopback is listen on this host's loopback address: the simulation mode
// listens nowhere a real device can reach (DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT).
func loopback(listen string) string {
	_, port, err := net.SplitHostPort(listen)
	if err != nil {
		return listen
	}
	return net.JoinHostPort("127.0.0.1", port)
}

// simulated is told of each simulated charge point before it connects; a
// test sets it to set a deviation.
var simulated = func(*simcp.ChargePoint) {}

// fleet is the simulated charge points of a run by load name, with the state a
// household set on them in an earlier run, which they start from
// (REQ-LIVE-SIMULATION-001.C9).
type fleet struct {
	saved simstate.Devices
	cps   map[string]*simcp.ChargePoint
	order []string
	// prof is the simulated profile devices and sat the names of those offered
	// the satisfied control, in configuration order.
	prof *simprofile.Fleet
	sat  []string
}

// snapshot is the household-set state of every simulated device now.
func (f *fleet) snapshot() simstate.Devices {
	out := simstate.Devices{}
	for n, cp := range f.cps {
		pct, _ := cp.SoC()
		out[n] = simstate.Device{Plugged: cp.Plugged(), SoCPct: pct}
	}
	for _, n := range f.sat {
		out[n] = simstate.Device{Satisfied: f.prof.Device(n).Satisfied()}
	}
	return out
}

// startSimulators connects a simulated charge point for each charger load,
// dialling the central system at addr, with its vehicle plugged in at the
// configured state of charge, or as the household left it in an earlier run
// (the fleet's saved state); it records each in f and gives what stops them.
// Only the simulation mode calls it.
var startSimulators = func(inst *config.Installation, clk clock.Clock, s *simsite.Site, addr string, f *fleet) (func(), error) {
	var cps []*simcp.ChargePoint
	stop := func() {
		for _, cp := range cps {
			cp.Close()
		}
	}
	v := inst.Simulation().Vehicle
	for _, l := range inst.Loads() {
		if l.Declaration.Protocol != device.OCPP16 {
			continue
		}
		cp := simcp.New(simcp.Options{URL: "ws://" + addr + "/ocpp", ID: l.ChargePointID, Password: l.Password,
			Clock: clk, MaxA: l.HardLimitA, MinA: l.Declaration.Min,
			Vehicle: simcp.Vehicle{BatteryWh: v.BatteryKWh * 1000, TaperFrom: v.TaperFrom, StartSoC: v.StartSoC}})
		s.Register(cp)
		plugged := true
		if d, ok := f.saved[l.Name]; ok {
			plugged = d.Plugged
			cp.SetSoC(d.SoCPct)
		}
		cp.Plug(plugged)
		simulated(cp)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := cp.Connect(ctx)
		cancel()
		if err != nil {
			stop()
			return nil, fmt.Errorf("the simulated charger of load %s could not connect: %w", l.Name, err)
		}
		cps = append(cps, cp)
		f.cps[l.Name] = cp
		f.order = append(f.order, l.Name)
	}
	return stop, nil
}

// simControls are the controls home automation sets each simulated charger's
// vehicle by: whether it is connected and its state of charge. A command
// changes the simulated device and keeps the state (REQ-LIVE-SIMULATION-001.C3).
func simControls(f *fleet, keep func()) []ha.Control {
	var cs []ha.Control
	for _, n := range f.order {
		cp := f.cps[n]
		cs = append(cs,
			ha.Control{Load: n, Key: "vehicle_connected", Name: "Vehicle connected", Kind: ha.Switch,
				SetOn: func(on bool) { cp.Plug(on); keep() },
				Get: func() (string, bool) {
					if cp.Plugged() {
						return "ON", true
					}
					return "OFF", true
				}},
			ha.Control{Load: n, Key: "state_of_charge", Name: "Vehicle state of charge", Kind: ha.Number, Min: 0, Max: 100, Unit: "%",
				SetNumber: func(v float64) { cp.SetSoC(v); keep() },
				Get: func() (string, bool) {
					pct, ok := cp.SoC()
					return strconv.FormatFloat(pct, 'f', 1, 64), ok
				}})
	}
	return cs
}

// satisfiable is whether a simulated load is offered the household control of
// whether it has all it needs: an on/off load driven by a profile whose device
// reports itself satisfied (REQ-LIVE-SIMULATION-001.C3,
// DEC-SIMULATION-EXERCISES-SYSTEM-NOT-DEVICE-MODEL).
func satisfiable(l config.Load) bool {
	if l.Profile == "" || l.Declaration.Shape != device.Discrete {
		return false
	}
	_, ok := l.Roles["satisfied"]
	return ok
}

// satisfiedControls are the controls home automation sets each simulated on/off
// profile load by: whether it has all it needs. A command changes the simulated
// device and keeps the state (REQ-LIVE-SIMULATION-001.C3, .C9).
func satisfiedControls(f *fleet, keep func()) []ha.Control {
	var cs []ha.Control
	for _, n := range f.sat {
		dv := f.prof.Device(n)
		cs = append(cs, ha.Control{Load: n, Key: "satisfied", Name: "Has all it needs", Kind: ha.Switch,
			SetOn: func(on bool) { dv.Satisfy(on); dv.Report(); keep() },
			Get: func() (string, bool) {
				if dv.Satisfied() {
					return "ON", true
				}
				return "OFF", true
			}})
	}
	return cs
}

// runClock is the one clock the control, commissioning and simulation modes run
// on, and the charger side with them, with how a check waits on it: the real
// clock, which a test replaces by a virtual one. It is a test seam, not a
// product setting.
var runClock = func() (clock.Clock, func(time.Duration)) {
	c := clock.Real{}
	return c, commission.RealSleep(c)
}

// simulate is the simulation mode: the control loop over the same drivers as
// the control mode, listening on the loopback address only, with a simulated
// device for each load dialling it over the device's own interface and a
// simulated site, whose reading counts the simulated devices' draw, as the site
// measurement (DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT, DEC-ONE-SIMULATED-SITE).
// The site is scripted unless the installation configuration explicitly asks
// for live measurements, when it is the real site's grid power from the broker
// plus the simulated draw (DEC-SIMULATE-LIVE-IS-EXPLICIT). It refuses to start
// on any clash with a real measurement or device. The run's view is published to
// home-automation with the simulated devices' controls, which are kept across a
// restart (DEC-SIMULATED-STATE-SURVIVES-RESTART). Before the loop controls them
// it runs the real commissioning check on each simulated device, so each is
// covered as a real one would be, and checks again each that has not passed
// (DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE); the passes it earns are
// held for this run only, so a trial never rewrites the site's state file.
// startSimMeter announces the simulation and, unless the site's readings are
// the real site's, starts the simulated site meter; the result stops it.
func startSimMeter(path string, sim config.Simulation, addr string, s *simsite.Site, decide func(), stderr io.Writer) func() {
	if sim.Live {
		say(stderr, "simulating %s: simulated devices are reached at %s; the site's measurements are the real site's, read live from the broker, with the simulated draw added\n", path, addr)
		return func() {}
	}
	say(stderr, "simulating %s: simulated devices are reached at %s; the site meter reads every %s\n", path, addr, sim.MeterInterval)
	stopMeter := s.Meter(sim.MeterInterval, func(site.Reading) { decide() })
	s.Measure()
	return stopMeter
}

// simPolicyHost holds the policy in force for a simulation: the site source and
// the simulated site both follow it (JRN-SET-POLICY-001.C4).
func simPolicyHost(inst *config.Installation, s *simsite.Site, src *sitelink.Site) *policyHost {
	host := &policyHost{inst: inst, book: config.NewPolicyBook(inst.Policy()), start: inst.Policy(), source: ha.SourceFile, sim: s}
	if src != nil {
		src.FollowPolicy(host.book)
	}
	host.followedBySim(inst.Policy())
	return host
}

func simulate(path string, inst *config.Installation, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	sim := inst.Simulation()
	simDir := simstate.Dir(inst.StateDir())
	if clashes := inst.SimulationClashes(simDir); len(clashes) > 0 {
		for _, c := range clashes {
			say(stderr, "%s: the simulation is refused: %s\n", path, c)
		}
		return exitRefused
	}
	b := inst.Broker()
	password, perr := b.Password(getenv)
	view := perr == nil
	if perr != nil {
		if sim.Live {
			say(stderr, "%s: %v\n", path, perr)
			return exitRefused
		}
		say(stderr, "%s: %v; the simulation runs without the home-automation view\n", path, perr)
	}
	clk, sleep := runClock()
	addr := loopback(inst.OCPP().Listen)
	ds, profiles, stop, ok := makeDrivers(path, inst, clk, addr, stderr)
	if !ok {
		return exitRefused
	}
	defer stop()
	s, src := newSimSite(inst, clk)
	host := simPolicyHost(inst, s, src)
	loads, err := load.New(inst, clk, s, ds)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	fl := &fleet{cps: map[string]*simcp.ChargePoint{}}
	saved, err := simstate.Read(simDir)
	if err != nil && !errors.Is(err, state.ErrMissing) {
		say(stderr, "%s: simulation state in %s: %v; the simulated devices start from their defaults\n", path, simDir, err)
	}
	fl.saved = saved
	stopSims, err := startSimulators(inst, clk, s, addr, fl)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	defer stopSims()
	defer startProfileDevices(inst, clk, s, profiles, fl)()
	keep, finish := keepSimulatedState(clk, inst, simDir, fl)
	defer finish()
	var pub *ha.Publisher
	var intake *ha.Intake
	var l *loop.Loop
	var observe func(loop.Observation)
	if view {
		host.get = func() *loop.Loop { return l }
		intake = requestIntake(inst, clk, &lateLoop{get: host.get}, func() { pub.Refresh() }, stderr, host)
		pub = simPublisher(inst, clk, stderr, fl, keep, intake)
		publisherMade(pub)
		observe = pub.Observe
	}
	record, stopRecording := startRecording(inst, clk, true, stderr)
	defer stopRecording()
	ctx, cancel := interrupted()
	defer cancel()
	passes := commission.NewCoverage(inst, commission.Section{})
	l = loop.New(loop.Options{Clock: clk, Loads: loads.Control, Log: stderr, Observe: fanOut(observe, record), Passes: passes, ConfigFile: path, MaxAlerts: inst.Tuning().AlertHistoryLen,
		Retrying: func() bool { return ctx.Err() == nil }})
	if pub != nil {
		pub.ReadAlerts(l.Alerts)
	}
	// The control loop decides only once every simulated device has been
	// checked: until then the site's reading is kept current for the check
	// alone.
	var mu sync.Mutex
	deciding := false
	decide := func() {
		mu.Lock()
		on := deciding
		mu.Unlock()
		if on {
			l.Measured()
		}
	}
	if view {
		closeView, err := connectSimView(path, inst, pub, intake, src, decide, password, stderr)
		if err != nil {
			return exitRefused
		}
		defer closeView()
	}
	defer startSimMeter(path, sim, addr, s, decide, stderr)()
	trial := &trialChecks{commissioner: commissioner{inst: inst, path: path, loads: loads, passes: passes, loop: l, sleep: sleep, simulated: true}, clk: clk, stderr: stderr}
	allPassed := trial.first(ctx)
	if ctx.Err() != nil {
		return exitOK
	}
	l.Start()
	mu.Lock()
	deciding = true
	mu.Unlock()
	sayControlled(stderr, sim.Live, allPassed)
	trial.retryWhile(ctx, cancel, stopped)
	l.Stop()
	return exitOK
}

// simulatedProfiles is told of the profile adapter and the simulated profile
// devices of a run before they connect; a test sets it to reach them.
var simulatedProfiles = func(*profiledev.Adapter, *simprofile.Fleet) {}

// startProfileDevices starts a simulated device for each load that selects a
// device profile, reached in-process through the profile adapter's own receive,
// attach and connected seam over the profile's topics, never on the site's
// broker (DEC-PROFILE-SIMULATOR-REACHED-IN-PROCESS). It gives what stops them.
// Only the simulation mode calls it.
func startProfileDevices(inst *config.Installation, clk clock.Clock, s *simsite.Site, a *profiledev.Adapter, fl *fleet) func() {
	if a == nil {
		return func() {}
	}
	f := simprofile.Start(inst, clk, s, a)
	fl.prof = f
	for _, l := range inst.Loads() {
		if !satisfiable(l) {
			continue
		}
		fl.sat = append(fl.sat, l.Name)
		// as the household left it, before the first report
		if fl.saved[l.Name].Satisfied {
			f.Device(l.Name).Satisfy(true)
		}
	}
	simulatedProfiles(a, f)
	a.Attach(f)
	f.Connect()
	return f.Close
}

// sayControlled says whether the simulated devices are controlled or one is
// held, and names the site as simulated only where it is
// (DEC-SIMULATE-LIVE-IS-EXPLICIT).
func sayControlled(stderr io.Writer, live, allPassed bool) {
	if !allPassed {
		say(stderr, "a simulated device has not passed its commissioning check: it is held at its floor, not controlled, and the check will be tried again\n")
		return
	}
	from := "the simulated site"
	if live {
		from = "the real site's measurements"
	}
	say(stderr, "controlling the simulated devices from %s\n", from)
}

// keepSimulatedState keeps the household-set state of the simulated devices when
// it is set and every state write interval after, so a restart finds the vehicle
// as it was (DEC-SIMULATED-STATE-SURVIVES-RESTART). It returns the keep function
// and the function that stops the keeping and writes the state a last time.
func keepSimulatedState(clk clock.Clock, inst *config.Installation, simDir string, fl *fleet) (keep, finish func()) {
	keeper := simstate.NewWriter(simDir)
	keep = func() {
		if len(fl.cps)+len(fl.sat) > 0 {
			keeper.Put(fl.snapshot())
		}
	}
	var every func()
	var tick clock.Timer
	var tmu sync.Mutex
	done := false
	every = func() {
		keep()
		tmu.Lock()
		defer tmu.Unlock()
		if !done {
			tick = clk.AfterFunc(inst.Tuning().StateWriteInterval, every)
		}
	}
	tmu.Lock()
	tick = clk.AfterFunc(inst.Tuning().StateWriteInterval, every)
	tmu.Unlock()
	return keep, func() {
		tmu.Lock()
		done = true
		tick.Stop()
		tmu.Unlock()
		keep()
		_ = keeper.Close()
	}
}

// fanOut hands each observation to every observer that is set, nil when none
// is. Each only enqueues (OBL-SAFETY-001.C11).
func fanOut(obs ...func(loop.Observation)) func(loop.Observation) {
	var set []func(loop.Observation)
	for _, o := range obs {
		if o != nil {
			set = append(set, o)
		}
	}
	switch len(set) {
	case 0:
		return nil
	case 1:
		return set[0]
	}
	return func(o loop.Observation) {
		for _, f := range set {
			f(o)
		}
	}
}

// startRecording starts the recording the installation configuration names
// (REQ-SITE-RECORDER-001.C1): nil and a no-op stop where it names none. A
// simulation on the scripted site records nothing and says so, since its
// measurements are not the site's (DEC-RECORD-ONLY-SITE-MEASUREMENTS); a live
// simulation records the real measurements apart from the simulated draw
// (REQ-LIVE-SIMULATION-001.C6). Recording never stops a run.
func startRecording(inst *config.Installation, clk clock.Clock, simulating bool, stderr io.Writer) (func(loop.Observation), func()) {
	rec := inst.Recording()
	if rec.Location == "" {
		return nil, func() {}
	}
	if simulating && !inst.Simulation().Live {
		say(stderr, "recording is off: the simulation runs on scripted measurements, which are not the site's\n")
		return nil, func() {}
	}
	now := clk.Now()
	r := recorder.New(recorder.Options{Dir: rec.Location, Retention: rec.RetentionDays, Zone: inst.Site().Zone, Clock: clk,
		RunID: fmt.Sprintf("%s-%d", now.UTC().Format("20060102T150405Z"), os.Getpid()), Simulated: simulating, Log: stderr, ReorderWindow: inst.Tuning().RecordingReorderWindow})
	return r.Observe, r.Close
}

// newSimSite is the simulated site: scripted house and solar, or the real site's
// measurements where the simulation is live (DEC-SIMULATE-LIVE-IS-EXPLICIT).
func newSimSite(inst *config.Installation, clk clock.Clock) (*simsite.Site, *sitelink.Site) {
	s := simsite.New(clk)
	if !inst.Simulation().Live {
		s.SetHouse(simsite.Constant(simHouseW))
		s.SetSolar(simsite.Constant(simSolarW))
		return s, nil
	}
	src := sitelink.New(inst, clk)
	g := inst.Site().Grid
	s.SetLive(src, site.Bounds{MaxAge: g.Freshness, Min: g.MinW, Max: g.MaxW})
	return s, src
}

// simPublisher is the run's view for home-automation, with the simulated
// devices' controls.
func simPublisher(inst *config.Installation, clk clock.Clock, stderr io.Writer, fl *fleet, keep func(), intake *ha.Intake) *ha.Publisher {
	st, sim := inst.Site(), inst.Simulation()
	o := ha.Options{Zone: st.Zone, Clock: clk, Names: inst.HomeAutomation(), Interval: inst.Tuning().PublishInterval(),
		Solar: site.Bounds{MaxAge: st.Solar.Freshness, Min: st.Solar.MinW, Max: st.Solar.MaxW}, HasSolar: sim.Live && st.Solar.Topic != "",
		Log: stderr, Simulation: &ha.Simulation{Live: sim.Live}, Controls: append(simControls(fl, keep), satisfiedControls(fl, keep)...)}
	if intake != nil {
		o.Requests, o.Policy = intake, intake
	}
	return ha.New(o)
}

// lateLoop is the control loop as the request intake reaches it: the intake is
// built before the loop, which the publisher's view needs, and no request
// arrives before the loop exists, since the broker link is made after it.
type lateLoop struct{ get func() *loop.Loop }

func (r *lateLoop) CheckRequest(name string, q request.Request) error {
	return r.get().CheckRequest(name, q)
}
func (r *lateLoop) Request(name string, q request.Request) error { return r.get().Request(name, q) }
func (r *lateLoop) Withdraw(name string, k request.Kind) error   { return r.get().Withdraw(name, k) }
func (r *lateLoop) PreviewRequest(name string, q request.Request) (loop.RequestPreview, error) {
	return r.get().PreviewRequest(name, q)
}
func (r *lateLoop) PreviewWithdraw(name string, k request.Kind) (loop.RequestPreview, error) {
	return r.get().PreviewWithdraw(name, k)
}

// Held is whether a request of the kind is in force on the load; before the
// loop exists none is.
func (r *lateLoop) Held(name string, k request.Kind) bool {
	l := r.get()
	return l != nil && l.Held(name, k)
}

// requestIntake is the intake of one-off requests the home-automation system
// makes, over the installation's loads and standing policy: each request is
// judged against their bounds and answered within the configured answer time
// (REQ-HA-REQUEST-ANSWER-001.C3).
func requestIntake(inst *config.Installation, clk clock.Clock, lp ha.RequestLoop, changed func(), stderr io.Writer, host *policyHost) *ha.Intake {
	var ls []ha.RequestLoad
	for i, ld := range inst.Loads() {
		floor, ceiling := inst.PowerLimits(i)
		ls = append(ls, ha.RequestLoad{Name: ld.Name, FloorW: floor, CeilingW: ceiling, Policy: host.start.OneOffOf(ld.Name)})
	}
	return ha.NewIntake(ha.RequestOptions{Clock: clk, Base: inst.HomeAutomation().BaseTopic, Loop: lp, Loads: ls,
		MaxTargetKWh: host.start.MaxTargetKWh, AnswerTime: inst.Tuning().AnswerTime, Log: stderr, Changed: changed,
		Policy: &ha.PolicyOptions{Start: host.start, Source: host.source, Check: inst.CheckPolicy, Apply: host.apply, Preview: host.preview}})
}

// policyHost is where the owner's change of the standing policy is put in
// force: the one book the site link reads, the simulated site where the run
// has one, the control loop, which keeps it in the state file
// (JRN-SET-POLICY-001.C1, JRN-SET-POLICY-001.C4, DEC-STATE-IN-ONE-ATOMIC-FILE).
type policyHost struct {
	inst   *config.Installation
	book   *config.PolicyBook
	start  config.Policy
	source string
	get    func() *loop.Loop
	// sim, where the run has a simulated site, is told the policy's cap and
	// battery threshold, as the site link reads them from the book.
	sim *simsite.Site
}

func (h *policyHost) followedBySim(p config.Policy) {
	if h.sim != nil {
		h.sim.SetPeakCap(p.PeakImportCapW)
		h.sim.SetBatteryThreshold(p.Battery.Threshold())
	}
}

// apply puts an accepted policy in force.
func (h *policyHost) apply(p config.Policy, doc json.RawMessage) {
	h.book.Set(p)
	h.followedBySim(p)
	h.get().SetPolicy(p, doc)
}

// preview is what an accepted policy would do today, asked of the control loop,
// which changes nothing (OBL-USABILITY-001.C3).
func (h *policyHost) preview(p config.Policy) []loop.TodayDemand {
	return h.get().PreviewPolicy(p)
}

// startPolicy is the standing policy the system starts from: the owner's last
// accepted change, read from the state file, when it fits the installation
// configuration, else the configuration's own section. A kept policy that does
// not fit is not used, and the reason is given for the site alert
// (DEC-STANDING-POLICY-STARTS-FROM-CONFIG-NEUTRAL-WHEN-UNSET).
func startPolicy(inst *config.Installation, stderr io.Writer) (p config.Policy, source, unfit string) {
	p, source = inst.Policy(), ha.SourceFile
	f, err := state.Read(inst.StateDir())
	if err != nil {
		return p, source, ""
	}
	var raw json.RawMessage
	// A section of a file that was read is always read as it is written.
	if ok, _ := f.Get(loop.PolicySection, &raw); !ok {
		return p, source, ""
	}
	// A kept policy that is not a group of named values holds nothing to judge.
	// The cause goes to the log and not to the owner (OBL-USABILITY-001.C1).
	if err := json.Unmarshal(raw, &map[string]json.RawMessage{}); err != nil {
		say(stderr, "the standing policy kept in the state file cannot be read: %v\n", err)
		return p, source, keptPolicyUnreadable()
	}
	kept, probs := inst.CheckPolicy(raw)
	if len(probs) > 0 {
		unfit = keptPolicyUnfit(probs)
		say(stderr, "%s\n", unfit)
		return p, source, unfit
	}
	say(stderr, "the standing policy is the owner's last accepted change, kept in the state file, not the installation configuration's standing_policy section\n")
	return kept, ha.SourceOwner, ""
}

// connectSimView connects the run to the broker for the home-automation view
// and, where the simulation is live, the real site's measurements, and returns
// what closes them; a failure is said and returned.
func connectSimView(path string, inst *config.Installation, pub *ha.Publisher, intake *ha.Intake, src *sitelink.Site, decide func(), password string, stderr io.Writer) (func(), error) {
	b := inst.Broker()
	topics := append(pub.Topics(), intake.Topics()...)
	if inst.Simulation().Live {
		src.OnArrival(decide)
		topics = append(topics, src.Topics()...)
	}
	link, err := connect(broker.Options{URL: b.URL, Username: b.Username, Password: password, ClientID: clientID(), Topics: topics,
		Retry: brokerRetry, Log: stderr, KeepAlive: inst.Tuning().BrokerKeepAlive, Will: pub.Will(), OnConnect: pub.Connected}, func(m broker.Message) {
		if pub.Handles(m.Topic) {
			pub.Receive(m)
			return
		}
		if intake.Handles(m.Topic) {
			intake.Receive(m)
			return
		}
		if src != nil {
			src.Receive(m)
		}
	})
	if err != nil {
		intake.Close()
		pub.Close()
		say(stderr, "%s: %v\n", path, err)
		return nil, err
	}
	pub.Attach(link)
	intake.Attach(link)
	return func() {
		intake.Close()
		pub.Close()
		link.Close()
	}, nil
}

// lockedWriter is a writer several goroutines (the drivers and the control
// loop's reporter) write log lines to, one whole write at a time.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// say writes one message; a failed write to the terminal is not reported
// anywhere else, so the exit status alone carries the verdict.
func say(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}

// keptPasses is the coverage of the commissioning passes the state file kept,
// read once as the system starts. A missing, unreadable or newer-versioned
// state file is reported once, and the system starts with no passes, so no load
// is started or raised until it is commissioned (REQ-COMMISSIONING-VALIDITY-001.C1,
// DEC-STATE-IN-ONE-ATOMIC-FILE).
func keptPasses(path string, inst *config.Installation, stderr io.Writer) *commission.Coverage {
	sec, _, err := commission.Read(inst.StateDir())
	if err != nil {
		say(stderr, "%s: state file %s: %v; starting with no commissioning passes, so no load is started or raised until it is commissioned\n",
			path, state.Path(inst.StateDir()), err)
	}
	return commission.NewCoverage(inst, sec)
}

// checkLoad runs one load's commissioning check; a test replaces it.
var checkLoad = commission.Run

// interrupted is the context the commission command runs under, ended when the
// artefact is told to stop; a test replaces it.
var interrupted = func() (context.Context, context.CancelFunc) {
	return signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
}

// controlHandlers is the table of the requests the installer's control channel
// serves, by kind. A gate reads its kinds and fails when one has no answered
// row (OBL-USABILITY-001.C4).
func controlHandlers(svc *commissioner, adopting *adopter) map[string]ctlchan.Handler {
	return map[string]ctlchan.Handler{commissionKind: svc.commission, adoptKind: adopting.adopt}
}

// commissionKind is the kind of request on the control channel that asks for a
// commissioning check.
const commissionKind = "commission"

// commissioner carries out the commissioning requests of the control channel
// inside the running system: it holds one load for the check, runs the check
// through the commissioning handle of the one gate, and has the running system,
// never the caller, write the result to the state record
// (DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM, DEC-STATE-IN-ONE-ATOMIC-FILE).
type commissioner struct {
	inst   *config.Installation
	path   string // the configuration file, named in the adopt command
	loads  load.Paths
	passes *commission.Coverage
	loop   *loop.Loop
	sleep  func(time.Duration)
	// simulated is whether the loads are a simulation run's: nothing a check
	// finds is kept to disk, and none of it asks for a change.
	simulated bool
}

// commission checks the load the request names, or each load of the file in
// turn, one at a time while the system keeps controlling the others
// (REQ-COMMISSIONING-CHECK-001.C6). A check ended by its caller going away or
// the system stopping ends as a failed check, the load at no more than its
// floor (REQ-COMMISSIONING-CHECK-001.C3).
func (c *commissioner) commission(ctx context.Context, req ctlchan.Request, send func(ctlchan.Message)) ctlchan.Message {
	var names []string
	for _, l := range c.inst.Loads() {
		if req.Load == "" || l.Name == req.Load {
			names = append(names, l.Name)
		}
	}
	if len(names) == 0 {
		return ctlchan.Message{Type: ctlchan.Refused, Text: fmt.Sprintf("there is no load %s to commission", req.Load)}
	}
	// DEC-STATE-IN-ONE-ATOMIC-FILE: a state file a newer version wrote, or one
	// that cannot be read, is never replaced by a check's result.
	dir := c.inst.StateDir()
	if _, _, err := commission.Read(dir); state.Protected(err) {
		return ctlchan.Message{Type: ctlchan.Refused, Text: fmt.Sprintf("state file %s: %v; it is not overwritten", state.Path(dir), err)}
	}
	all := true
	for _, name := range names {
		if ctx.Err() != nil {
			// The caller is gone: the load being checked was recorded as
			// failed, and the loads not reached keep the passes they had.
			all = false
			break
		}
		release, err := c.loads.Commissioning.Claim(name)
		if err != nil {
			if req.Load != "" {
				return ctlchan.Message{Type: ctlchan.Refused, Text: fmt.Sprintf("load %s: %v", name, err)}
			}
			send(ctlchan.Message{Type: ctlchan.Report, Text: fmt.Sprintf("load %s: not checked: %v\n", name, err)})
			all = false
			continue
		}
		send(ctlchan.Message{Type: ctlchan.Progress, Text: fmt.Sprintf("load %s is under commissioning: only the check commands it until the check ends", name)})
		rec := c.checkClaimed(ctx, name, release,
			func(l string) { send(ctlchan.Message{Type: ctlchan.Progress, Text: l}) },
			func(err error) {
				send(ctlchan.Message{Type: ctlchan.Report, Text: fmt.Sprintf("load %s: the result could not be kept: %v\n", name, err)})
			})
		send(ctlchan.Message{Type: ctlchan.Report, Text: commission.Report(name, rec, c.path)})
		if !rec.Passed {
			all = false
		}
	}
	return ctlchan.Message{Type: ctlchan.Done, Passed: all}
}

// check runs the check of one load and records what it found in the coverage
// the loop reads.
func (c *commissioner) check(ctx context.Context, name string, notify func(string)) (commission.Record, commission.Section) {
	rec := checkLoad(ctx, commission.Env{Path: c.loads.Commissioning, Load: name, Sleep: c.sleep, Notify: notify})
	if c.simulated {
		rec = rec.ForSimulation()
	}
	return rec, c.passes.Record(name, rec)
}

// checkClaimed checks a load the caller claimed from the running loop, and
// hands it back: the result is kept by the running system, whether or not the
// caller is still there to read it, except in a simulation, and the load is
// controlled again only if a pass now covers it. notKept is told of a result
// that could not be written.
func (c *commissioner) checkClaimed(ctx context.Context, name string, release func(), notify func(string), notKept func(error)) commission.Record {
	rec, sec := c.check(ctx, name, notify)
	if !c.simulated {
		if err := c.loop.Keep(commission.SectionName, sec); err != nil {
			notKept(err)
		}
	}
	if rec.Passed {
		// The pass measured the charger at the configured step.
		c.loop.ForgetObservedStep(name)
	}
	release()
	c.loop.CheckEnded(name, rec.FailureWith(c.path))
	c.loop.Measured()
	return rec
}

// notRunning is what the commission command says when no system serves the
// installation's control channel.
const notRunning = "%s: the system is not running on this installation, so no load can be commissioned: start it with: solcharge run %s, then run this command again\n"

// commissionLoads is the commission command: a client of the running system's
// local control channel. It asks the system to check each load of the file, or
// the one named, prints each progress line and report as they come, and exits 0
// when every load checked passed and 1 otherwise. The system, not this command,
// controls the load while it is checked and keeps the result; a command that is
// stopped ends its check as a failed one, the load at no more than its floor
// (REQ-COMMISSIONING-CHECK-001.C3, REQ-COMMISSIONING-CHECK-001.C6,
// JRN-CONFIGURE-SITE-001.C7). It never starts a simulator
// (DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE).
func commissionLoads(path string, inst *config.Installation, only string, stdout, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	if only != "" && !slices.ContainsFunc(inst.Loads(), func(l config.Load) bool { return l.Name == only }) {
		say(stderr, "%s: there is no load %s to commission\n", path, only)
		return exitRefused
	}
	ctx, cancel := interrupted()
	defer cancel()
	end, err := ctlchan.Call(ctx, inst.StateDir(), ctlchan.Request{Kind: commissionKind, Load: only}, func(m ctlchan.Message) {
		if m.Type == ctlchan.Report {
			say(stdout, "%s", m.Text)
			return
		}
		say(stdout, "%s\n", m.Text)
	})
	switch {
	case errors.Is(err, ctlchan.ErrNotRunning):
		say(stderr, notRunning, path, path)
		return exitRefused
	case errors.Is(err, ctlchan.ErrNoAccess):
		say(stderr, "%s: this caller has not the installer's access to the installation's control channel: %v\n", path, err)
		return exitRefused
	case err != nil:
		say(stderr, "%s: the check ended before it finished (%v): the system ends it as a failed check, the load at no more than its floor, and keeps that in its state record\n", path, err)
		return exitRefused
	case end.Type == ctlchan.Refused:
		say(stderr, "%s: %s\n", path, end.Text)
		return exitRefused
	case !end.Passed:
		return exitRefused
	}
	return exitOK
}
