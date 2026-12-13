// Command solcharge is the solar-aware load scheduler. Its validate command
// checks an installation configuration without controlling anything: it
// prints every problem, one per line, and exits with failure when the file is
// refused (DEC-INSTALLATION-CONFIG-STRICT-YAML, JRN-CONFIGURE-SITE-001.C1).
// Its run command is the control mode: it refuses the same files with the
// same report, and otherwise runs the control loop on the real clock over the
// loads' compiled drivers until it is stopped.
package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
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
	inst, err := config.ReadFile(path, device.Compiled())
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

// control runs the control loop over an accepted installation until it is
// stopped. The control mode holds no commissioning pass, so it starts and
// raises no load.
func control(path string, inst *config.Installation, stderr io.Writer) int {
	ds := map[string]load.Driver{}
	for _, l := range inst.Loads {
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
	loads, err := load.New(inst, clock.Real{}, noMeter{}, ds)
	if err != nil {
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	l := loop.New(loop.Options{Clock: clock.Real{}, Loads: loads.Control, Bound: inst.Tuning.DecisionBound, Log: stderr})
	l.Start()
	stopped()
	l.Stop()
	return exitOK
}

// noMeter is the site source of a version that reads no site meter yet: it
// has received no grid reading, so the site reading is never fresh and the
// gate starts and raises no load on it (REQ-RAISE-UNDER-CAP-001.C3).
type noMeter struct{}

func (noMeter) Grid() site.Reading { return site.Reading{} }
func (noMeter) PeakCapW() float64  { return 0 }

// say writes one message; a failed write to the terminal is not reported
// anywhere else, so the exit status alone carries the verdict.
func say(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}
