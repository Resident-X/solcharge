// Command bench scores a candidate against a baseline on generated days and
// reports per-scenario and total differences, noise as no change, and where
// the net-cost ranking differs across a range of import-to-export ratios
// (REQ-BENCH-COMPARE-001, JRN-TUNE-CONTROL-001.C6). It is a maintainer tool,
// not part of the shipped daemon.
//
//	bench -scenarios all|<class>/<seed>,... [-from 6h30m -to 11h] [-config file]
//	      [-baseline-set key=value,... | -baseline-file scores.json]
//	      [-candidate-set key=value,... | -candidate-file scores.json] [-write scores.json]
//
// A set is tuning values run in process; a side with neither is the built-in
// tuning. -write stores the candidate's scores. Exit status: 0 whenever a
// report is produced, whatever its verdicts; 1 for a bad configuration,
// unreadable input or a stale baseline; 2 for bad usage.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/Resident-X/solcharge/internal/bench"
	"github.com/Resident-X/solcharge/internal/scenario"
	"github.com/Resident-X/solcharge/internal/scenariorun"
)

func main() { os.Exit(run(os.Args[1:], os.Stdout, os.Stderr)) }

func run(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("bench", flag.ContinueOnError)
	fs.SetOutput(stderr)
	scen := fs.String("scenarios", "", "all, or comma-separated <class>/<seed> identifiers")
	from := fs.Duration("from", 0, "start of the window, from the day's start")
	to := fs.Duration("to", scenariorun.Day, "end of the window, from the day's start")
	cfgPath := fs.String("config", "", "benchmark configuration file (JSON); built-in values when empty")
	bSet := fs.String("baseline-set", "", "baseline tuning values, key=value,...")
	bFile := fs.String("baseline-file", "", "baseline score file")
	cSet := fs.String("candidate-set", "", "candidate tuning values, key=value,...")
	cFile := fs.String("candidate-file", "", "candidate score file")
	write := fs.String("write", "", "write the candidate's scores to this score file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if fs.NArg() > 0 || *scen == "" || (*bSet != "" && *bFile != "") || (*cSet != "" && *cFile != "") || *to <= *from {
		_, _ = fmt.Fprintln(stderr, "usage: bench -scenarios all|<id>,... [-from d -to d] [-config f] [-baseline-set k=v,...|-baseline-file f] [-candidate-set k=v,...|-candidate-file f] [-write f]")
		return 2
	}
	c, err := bench.ReadConfig(*cfgPath)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bench:", err)
		return 1
	}
	ids := ids(*scen)
	side := func(set, file string) ([]bench.Row, error) {
		if file != "" {
			b, err := os.ReadFile(file)
			if err != nil {
				return nil, err
			}
			return bench.Decode(b)
		}
		t, err := parseSet(set)
		if err != nil {
			return nil, err
		}
		return bench.Play(ids, *from, *to, t, c)
	}
	base, err := side(*bSet, *bFile)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bench: baseline:", err)
		return 1
	}
	cand, err := side(*cSet, *cFile)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bench: candidate:", err)
		return 1
	}
	if *write != "" {
		b, err := bench.Encode(cand)
		if err == nil {
			err = os.WriteFile(*write, append(b, '\n'), 0o644)
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "bench:", err)
			return 1
		}
	}
	rep := bench.Compare(base, cand, c)
	_, _ = fmt.Fprint(stdout, rep.Text())
	if len(rep.Stale) > 0 {
		return 1
	}
	return 0
}

// ids are the scenario identifiers named: every class at seed 1 for all.
func ids(s string) []string {
	if s != "all" {
		return strings.Split(s, ",")
	}
	var out []string
	for _, c := range scenario.Classes() {
		out = append(out, c.Name+"/"+strconv.Itoa(1))
	}
	return out
}

func parseSet(s string) (map[string]string, error) {
	if s == "" {
		return nil, nil
	}
	out := map[string]string{}
	for _, kv := range strings.Split(s, ",") {
		k, v, ok := strings.Cut(kv, "=")
		if !ok || k == "" || v == "" {
			return nil, fmt.Errorf("tuning value %q is not key=value", kv)
		}
		out[k] = v
	}
	return out, nil
}
