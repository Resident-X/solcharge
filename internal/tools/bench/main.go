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
// tuning. -write stores the candidate's scores. When SOLCHARGE_REAL_DAYS names
// a directory of recorded days, each side also runs them whole (the window
// flags select generated days only), they are compared apart from the
// generated ones under "recorded total", and one line says whether they rank
// the change as the generated days do; with it unset the recorded runs are
// reported as skipped (REQ-RECORDED-DATA-PRIVATE-001.C1). A multi-load
// scenario (loads of both control shapes, demands of every allowance, share
// groups) also gets a verdict section after the score table: one line saying
// PASS or FAIL and one per finding in plain words, with the cause of any
// miss or breach; a day with deadline demands carries a deadlines-met score.
// A FAIL verdict never changes the exit status. Exit status: 0 whenever a
// report is produced, whatever its verdicts; 1 for a bad configuration,
// unreadable input or a stale baseline; 2 for bad usage.
//
// The configuration file (JSON) may set import_value, export_value, tolerance
// (per score), reference_solar_wh, the ratio range, share_tolerance and priority_sustained_s, the
// most a share group's measured split of spare surplus may differ from its
// weights (default 0.1, ten points). A total's allowance is a
// score's tolerance scaled by the solar the baseline used on the days the
// candidate changes that score, relative to reference_solar_wh (default 20000)
// and never below one day's, so a set's verdict is the share of solar it loses
// (DEC-BENCH-TOTAL-NOISE-FOLLOWS-SHARED-SOLAR); a larger reference makes the
// same difference read as a change.
package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/Resident-X/solcharge/internal/bench"
	"github.com/Resident-X/solcharge/internal/realdays"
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
	dir := os.Getenv(realdays.Env)
	var days []realdays.Day
	if dir != "" {
		if days, err = realdays.Days(dir); err != nil {
			_, _ = fmt.Fprintln(stderr, "bench:", err)
			return 1
		}
	}
	// side is one side's generated rows and, when recorded days are in use,
	// its recorded rows: run in process, or split from a score file by the
	// recorded prefix.
	side := func(set, file string) (gen, rec []bench.Row, vs []bench.MultiVerdict, err error) {
		if file != "" {
			b, err := os.ReadFile(file)
			if err != nil {
				return nil, nil, nil, err
			}
			rows, err := bench.Decode(b)
			for _, r := range rows {
				switch {
				case !strings.HasPrefix(r.ID, bench.RecordedPrefix):
					gen = append(gen, r)
				case dir != "":
					rec = append(rec, r)
				}
			}
			return gen, rec, nil, err
		}
		t, err := parseSet(set)
		if err != nil {
			return nil, nil, nil, err
		}
		if gen, vs, err = bench.PlayJudged(ids, *from, *to, t, c); err != nil {
			return nil, nil, nil, err
		}
		if dir != "" {
			rec, err = bench.PlayRecorded(days, t, c)
		}
		return gen, rec, vs, err
	}
	base, baseRec, _, err := side(*bSet, *bFile)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bench: baseline:", err)
		return 1
	}
	cand, candRec, verdicts, err := side(*cSet, *cFile)
	if err != nil {
		_, _ = fmt.Fprintln(stderr, "bench: candidate:", err)
		return 1
	}
	if *write != "" {
		b, err := bench.Encode(append(append([]bench.Row(nil), cand...), candRec...))
		if err == nil {
			err = os.WriteFile(*write, append(b, '\n'), 0o644)
		}
		if err != nil {
			_, _ = fmt.Fprintln(stderr, "bench:", err)
			return 1
		}
	}
	rep := bench.Compare(base, cand, c)
	_, _ = fmt.Fprint(stdout, bench.ReferenceText(c))
	_, _ = fmt.Fprint(stdout, rep.Text())
	// the multi-load verdicts of the candidate's days: a failing verdict is
	// printed with its causes and never changes the exit status
	_, _ = fmt.Fprint(stdout, bench.MultiText(verdicts))
	stale := len(rep.Stale) > 0
	if dir == "" {
		_, _ = fmt.Fprintf(stdout, "recorded days\tskipped\t%s is unset\n", realdays.Env)
	} else {
		recRep := bench.CompareTotal(baseRec, candRec, c, "recorded total")
		_, _ = fmt.Fprint(stdout, recRep.Text())
		_, _ = fmt.Fprint(stdout, bench.Judge(rep, recRep).Text())
		stale = stale || len(recRep.Stale) > 0
	}
	if stale {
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
