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
	Event      string `json:"event"`
	HeadBranch string `json:"headBranch"`
	HeadSha    string `json:"headSha"`
}

// counts reports whether a run is a full run of main: started by the
// schedule or by hand (workflow_dispatch) with main as its branch. A run
// started by hand from another branch reports that branch and never counts.
// (DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY).
func (r Run) counts() bool {
	return r.HeadBranch == "main" && (r.Event == "schedule" || r.Event == "workflow_dispatch")
}

// started names how a counted run was started: by the schedule or by hand.
func (r Run) started() string {
	if r.Event == "schedule" {
		return "scheduled"
	}
	return "started by hand"
}

// Gh runs a gh command and returns its standard output.
type Gh func(args ...string) (string, error)

// Daily gives the verdict of the latest completed full run on main, started
// by the schedule or by hand, one line each: first green, red, none (no run
// yet) or unknown (the runs cannot be read); on red, the run's link and one
// line per failing test naming its platform, package and test name. On green
// and red the second line also names how the run was started, scheduled or
// started by hand, so the output shows which kind of run it read. A run
// that was cancelled or skipped has no verdict and is passed over for the one
// before it, so a run started by hand after a fix clears a red verdict.
func Daily(gh Gh, workflow string) []string {
	r, lines := latestFullRun(gh, workflow)
	if lines != nil {
		return lines
	}
	if r.Conclusion == "success" {
		return []string{"green", r.URL + " (" + r.started() + ")"}
	}
	out := []string{"red", r.URL + " (" + r.started() + ")"}
	log, err := gh("run", "view", strconv.FormatInt(r.DatabaseID, 10), "--log-failed")
	if err != nil {
		return append(out, "cannot read the failing tests: "+firstLine(err.Error()))
	}
	failed := FailuresInLog(log)
	if len(failed) == 0 {
		return append(out, "no failing test is named in the run's log; see the run")
	}
	return append(out, failed...)
}

// latestFullRun selects the run the daily verdict and a release both read:
// the latest completed full run of main with a verdict (success, or a
// failure, timeout or startup failure), passing over cancelled and skipped
// runs and runs that do not count. When no such run can be had it returns
// the verdict's first lines instead (unknown or none, with the reason).
func latestFullRun(gh Gh, workflow string) (Run, []string) {
	out, err := gh("run", "list", "--workflow", workflow, "--branch", "main",
		"--status", "completed", "--limit", "20", "--json", "databaseId,conclusion,url,event,headBranch,headSha")
	if err != nil && strings.Contains(err.Error(), "not found on the default branch") {
		return Run{}, []string{"none", "the full-run workflow " + workflow + " is not on main yet"}
	}
	if err != nil {
		return Run{}, []string{"unknown", "cannot read the full runs: " + firstLine(err.Error())}
	}
	var runs []Run
	if err := json.Unmarshal([]byte(out), &runs); err != nil {
		return Run{}, []string{"unknown", "cannot read the full runs: " + err.Error()}
	}
	for _, r := range runs {
		if !r.counts() {
			continue
		}
		switch r.Conclusion {
		case "success", "failure", "timed_out", "startup_failure":
			return r, nil
		}
	}
	return Run{}, []string{"none", "no completed full run of " + workflow + " on main, scheduled or started by hand"}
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
