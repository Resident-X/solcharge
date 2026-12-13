// Command solcharge is the solar-aware load scheduler. Its validate command
// checks an installation configuration without controlling anything: it
// prints every problem, one per line, and exits with failure when the file is
// refused (DEC-INSTALLATION-CONFIG-STRICT-YAML, JRN-CONFIGURE-SITE-001.C1).
// Its run command is the control mode: it refuses the same files with the
// same report, and otherwise runs the control loop on the real clock over the
// loads' compiled drivers, on the site's measurements as the site's message
// broker delivers them, until it is stopped.
package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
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

const usage = "usage: solcharge validate <configuration file>\n       solcharge run <configuration file>"

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) != 2 || args[0] != "validate" && args[0] != "run" {
		if len(args) > 0 && args[0] != "validate" && args[0] != "run" {
			say(stderr, "unknown command %q\n", args[0])
		}
		say(stderr, "%s\n", usage)
		return exitUsage
	}
	inst, code := read(args[1], stdout, stderr)
	if inst == nil || args[0] == "validate" {
		return code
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

// drivers are the compiled drivers by device type: each gives a load's
// driver. None is compiled in yet, so the control mode can control no load.
var drivers = map[string]func(config.Load) (load.Driver, error){}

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

// control runs the control loop over an accepted installation until it is
// stopped, on the site's measurements as the broker delivers them. The control
// mode holds no commissioning pass, so it starts and raises no load.
func control(path string, inst *config.Installation, stderr io.Writer) int {
	ds := map[string]load.Driver{}
	for _, l := range inst.Loads() {
		mk, ok := drivers[l.Declaration.Type]
		if !ok {
			say(stderr, "%s: load %s cannot be controlled: this version has no driver for device type %s yet\n", path, l.Name, l.Declaration.Type)
			return exitRefused
		}
		d, err := mk(l)
		if err != nil {
			say(stderr, "%s: load %s cannot be controlled: %v\n", path, l.Name, err)
			return exitRefused
		}
		ds[l.Name] = d
	}
	b := inst.Broker()
	password, err := b.Password(getenv)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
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

// say writes one message; a failed write to the terminal is not reported
// anywhere else, so the exit status alone carries the verdict.
func say(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}
