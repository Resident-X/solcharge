// Command solcharge is the solar-aware load scheduler. Its validate command
// checks an installation configuration without controlling anything: it
// prints every problem, one per line, and exits with failure when the file is
// refused (DEC-INSTALLATION-CONFIG-STRICT-YAML, JRN-CONFIGURE-SITE-001.C1).
// Its run command is the control mode: it refuses the same files with the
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
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"sync"
	"syscall"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/ocpp"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
	"github.com/Resident-X/solcharge/internal/sitelink"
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
       solcharge run <configuration file>
       solcharge simulate <configuration file>

validate  checks the file and lists every problem in it, controlling nothing
run       controls the site's loads as the file describes them
simulate  runs the system on the same file against a simulated charger for
          each charger load and a simulated site meter, for a site trial: it
          listens for chargers on this host's loopback address only, at the
          port of ocpp.listen, so it never controls a real device`

// commands are the command words.
var commands = map[string]bool{"validate": true, "run": true, "simulate": true}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || !commands[args[0]] {
		if len(args) > 0 && !commands[args[0]] {
			say(stderr, "unknown command %q\n", args[0])
		}
		say(stderr, "%s\n", usage)
		return exitUsage
	}
	inst, code := read(args[1], stdout, stderr)
	if inst == nil || args[0] == "validate" {
		return code
	}
	if args[0] == "simulate" {
		return simulate(args[1], inst, stderr)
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
			say(stdout, "%s: %s\n", path, p)
		}
		say(stderr, "%s is refused: %d problem(s)\n", path, len(rep))
		return nil, exitRefused
	case err != nil:
		say(stderr, "%s: %v\n", path, err)
		return nil, exitRefused
	}
	say(stdout, "%s is valid\n", path)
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

// stopped waits until the control mode is told to stop.
var stopped = func() {
	ch := make(chan os.Signal, 1)
	signal.Notify(ch, os.Interrupt, syscall.SIGTERM)
	<-ch
}

// closer is a connection the control mode closes when it stops.
type closer interface{ Close() }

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

// makeDrivers makes the driver of every load, each device type's drivers
// once, listening at listen; it gives what stops them all.
func makeDrivers(path string, inst *config.Installation, clk clock.Clock, listen string, stderr io.Writer) (map[string]load.Driver, func(), bool) {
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
		if made[t] {
			continue
		}
		made[t] = true
		mk, ok := drivers[t]
		if !ok {
			say(stderr, "%s: load %s cannot be controlled: this version has no driver for device type %s yet\n", path, l.Name, t)
			stop()
			return nil, nil, false
		}
		got, s, err := mk(inst, clk, listen, stderr)
		if err != nil {
			say(stderr, "%s: load %s cannot be controlled: %v\n", path, l.Name, err)
			stop()
			return nil, nil, false
		}
		stops = append(stops, s)
		for n, d := range got {
			ds[n] = d
		}
	}
	return ds, stop, true
}

// control runs the control loop over an accepted installation until it is
// stopped, on the site's measurements as the broker delivers them. The control
// mode holds no commissioning pass, so it starts and raises no load. It never
// starts a simulator (DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT).
func control(path string, inst *config.Installation, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	b := inst.Broker()
	password, err := b.Password(getenv)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	ds, stop, ok := makeDrivers(path, inst, clock.Real{}, inst.OCPP().Listen, stderr)
	if !ok {
		return exitRefused
	}
	defer stop()
	src := sitelink.New(inst, clock.Real{})
	loads, err := load.New(inst, clock.Real{}, src, ds)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	l := loop.New(loop.Options{Clock: clock.Real{}, Loads: loads.Control, Log: stderr})
	// REQ-DECISION-TIMING-001.C1: each measurement that arrives is decided on
	// at once.
	src.OnArrival(l.Measured)
	l.Start()
	link, err := connect(broker.Options{URL: b.URL, Username: b.Username, Password: password,
		ClientID: clientID(), Topics: src.Topics(), Retry: brokerRetry, Log: stderr}, src.Receive)
	if err != nil {
		l.Stop()
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	stopped()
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

// meterEvery is how often the simulation mode's site meter reads.
var meterEvery = 5 * time.Second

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

// startSimulators connects a simulated charge point, with a vehicle plugged
// in, for each charger load, dialling the central system at addr; it gives
// what stops them. Only the simulation mode calls it.
var startSimulators = func(inst *config.Installation, clk clock.Clock, s *simsite.Site, addr string) (func(), error) {
	var cps []*simcp.ChargePoint
	stop := func() {
		for _, cp := range cps {
			cp.Close()
		}
	}
	for _, l := range inst.Loads() {
		if l.Declaration.Protocol != device.OCPP16 {
			continue
		}
		cp := simcp.New(simcp.Options{URL: "ws://" + addr + "/ocpp", ID: l.ChargePointID, Password: l.Password,
			Clock: clk, MaxA: l.Declaration.Max, MinA: l.Declaration.Min})
		s.Register(cp)
		cp.Plug(true)
		simulated(cp)
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := cp.Connect(ctx)
		cancel()
		if err != nil {
			stop()
			return nil, fmt.Errorf("the simulated charger of load %s could not connect: %w", l.Name, err)
		}
		cps = append(cps, cp)
	}
	return stop, nil
}

// simulate is the simulation mode: the control loop over the same drivers as
// the control mode, listening on the loopback address only, with a simulated
// device for each load dialling it over the device's own interface and a
// simulated site meter, whose reading counts the simulated devices' draw, as
// the site measurement (DEC-SIMULATOR-IS-A-MODE-OF-THE-ARTEFACT,
// DEC-ONE-SIMULATED-SITE).
func simulate(path string, inst *config.Installation, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	clk := clock.Real{}
	addr := loopback(inst.OCPP().Listen)
	ds, stop, ok := makeDrivers(path, inst, clk, addr, stderr)
	if !ok {
		return exitRefused
	}
	defer stop()
	s := simsite.New(clk)
	s.SetHouse(simsite.Constant(simHouseW))
	s.SetSolar(simsite.Constant(simSolarW))
	loads, err := load.New(inst, clk, s, ds)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	l := loop.New(loop.Options{Clock: clk, Loads: loads.Control, Log: stderr})
	stopSims, err := startSimulators(inst, clk, s, addr)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	defer stopSims()
	say(stderr, "simulating %s: simulated chargers dial %s; the site meter reads every %s\n", path, addr, meterEvery)
	stopMeter := s.Meter(meterEvery, func(site.Reading) { l.Measured() })
	defer stopMeter()
	l.Start()
	stopped()
	l.Stop()
	return exitOK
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
