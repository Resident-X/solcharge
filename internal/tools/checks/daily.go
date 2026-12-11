package main

import (
	"encoding/json"
	"strconv"
	"strings"
)

// Run is one workflow run as `gh run list --json` gives it.
type Run struct {
	DatabaseID int64  `json:"databaseId"`
	Conclusion string `json:"conclusion"`
	URL        string `json:"url"`
}

// Gh runs a gh command and returns its standard output.
type Gh func(args ...string) (string, error)

// Daily gives the latest completed scheduled run's verdict on main, one line
// each: first green, red, none (no run yet) or unknown (the runs cannot be
// read); on red, the run's link and one line per failing test naming its
// platform, package and test name. A run that was cancelled or skipped has no
// verdict and is passed over for the one before it.
func Daily(gh Gh, workflow string) []string {
	out, err := gh("run", "list", "--workflow", workflow, "--branch", "main", "--event", "schedule",
		"--status", "completed", "--limit", "20", "--json", "databaseId,conclusion,url")
	if err != nil && strings.Contains(err.Error(), "not found on the default branch") {
		return []string{"none", "the scheduled workflow " + workflow + " is not on main yet"}
	}
	if err != nil {
		return []string{"unknown", "cannot read the scheduled runs: " + firstLine(err.Error())}
	}
	var runs []Run
	if err := json.Unmarshal([]byte(out), &runs); err != nil {
		return []string{"unknown", "cannot read the scheduled runs: " + err.Error()}
	}
	for _, r := range runs {
		switch r.Conclusion {
		case "success":
			return []string{"green", r.URL}
		case "failure", "timed_out", "startup_failure":
			lines := []string{"red", r.URL}
			log, err := gh("run", "view", strconv.FormatInt(r.DatabaseID, 10), "--log-failed")
			if err != nil {
				return append(lines, "cannot read the failing tests: "+firstLine(err.Error()))
			}
			failed := FailuresInLog(log)
			if len(failed) == 0 {
				return append(lines, "no failing test is named in the run's log; see the run")
			}
			return append(lines, failed...)
		}
	}
	return []string{"none", "no completed scheduled run of " + workflow + " on main"}
}

// FailuresInLog finds the failure lines a run's log holds, without
// duplicates, as "platform package.TestName".
func FailuresInLog(log string) []string {
	var out []string
	seen := map[string]bool{}
	for _, line := range strings.Split(log, "\n") {
		i := strings.Index(line, marker)
		if i < 0 {
			continue
		}
		f := strings.TrimSpace(line[i+len(marker):])
		if f != "" && !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out
}

func firstLine(s string) string {
	s, _, _ = strings.Cut(strings.TrimSpace(s), "\n")
	return s
}
