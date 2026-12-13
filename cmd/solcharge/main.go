// Command solcharge is the solar-aware load scheduler. Its validate command
// checks an installation configuration without controlling anything: it
// prints every problem, one per line, and exits with failure when the file is
// refused (DEC-INSTALLATION-CONFIG-STRICT-YAML, JRN-CONFIGURE-SITE-001.C1).
package main

import (
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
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

const usage = "usage: solcharge validate <configuration file>"

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		say(stderr, "%s\n", usage)
		return exitUsage
	}
	switch args[0] {
	case "validate":
		if len(args) != 2 {
			say(stderr, "%s\n", usage)
			return exitUsage
		}
		return validate(args[1], stdout, stderr)
	default:
		say(stderr, "unknown command %q\n%s\n", args[0], usage)
		return exitUsage
	}
}

// validate reads and checks one configuration file, and nothing else.
func validate(path string, stdout, stderr io.Writer) int {
	_, err := config.ReadFile(path, device.Compiled())
	var rep config.Report
	switch {
	case errors.As(err, &rep):
		for _, p := range rep {
			say(stdout, "%s: %s\n", path, p)
		}
		say(stderr, "%s is refused: %d problem(s)\n", path, len(rep))
		return exitRefused
	case err != nil:
		say(stderr, "%s: %v\n", path, err)
		return exitRefused
	}
	say(stdout, "%s is valid\n", path)
	return exitOK
}

// say writes one message; a failed write to the terminal is not reported
// anywhere else, so the exit status alone carries the verdict.
func say(w io.Writer, format string, a ...any) {
	_, _ = fmt.Fprintf(w, format, a...)
}
