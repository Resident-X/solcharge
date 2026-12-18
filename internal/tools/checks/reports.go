package main

import (
	"encoding/json"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strings"
)

// reportKinds are the labels a form puts on a report; an issue without one is not
// a report (DEC-PUBLIC-REPO-TAKES-REPORTS-NOT-PULL-REQUESTS).
var reportKinds = []string{"problem", "request", "question"}

// reportOutcomes are the published outcomes (README), and the ones whose closing
// comment must name the requirement or work the report became.
var (
	reportOutcomes   = []string{"accepted", "accepted in part", "reframed", "declined", "already covered", "needs information"}
	outcomesNamingID = []string{"accepted", "accepted in part", "reframed"}
	nodeToken        = regexp.MustCompile(`\b(?:REQ|OBL|JRN|PER|DEC|DEF|SOL|TSK|DEL|RM)(?:-[A-Z0-9]+)+(?:\.C[0-9]+)?\b`)
)

// reportListLimit is how many closed issues one read asks for; a full page may
// have left some unread, so it is never taken as a pass.
const reportListLimit = 500

type reportIssue struct {
	Number int `json:"number"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
	Comments []struct {
		AuthorAssociation string `json:"authorAssociation"`
		Body              string `json:"body"`
	} `json:"comments"`
}

// maintainerAssociations are the comment author associations that speak for the
// project; any other or missing association never provides the closing comment.
var maintainerAssociations = []string{"OWNER", "MEMBER", "COLLABORATOR"}

// JudgeClosedReports judges the closed issues as gh lists them (JSON with number,
// labels and comments with their author association). Only an issue carrying a kind label is a report. A report
// fails with no outcome label or more than one, with no non-empty closing comment
// (the last one written by an owner, member or collaborator), and, for an outcome that says what the report became, when that
// comment names no node. The first line is match, differs or unknown; then one line
// per failing report (REQ-USER-REPORT-001.C2).
func JudgeClosedReports(listing string) []string {
	var issues []reportIssue
	if err := json.Unmarshal([]byte(listing), &issues); err != nil {
		return []string{"unknown", "the closed issues could not be read: " + err.Error()}
	}
	var problems []string
	for _, is := range issues {
		var names []string
		for _, l := range is.Labels {
			names = append(names, l.Name)
		}
		if !slices.ContainsFunc(names, func(n string) bool { return slices.Contains(reportKinds, n) }) {
			continue
		}
		var outcomes []string
		for _, n := range names {
			if slices.Contains(reportOutcomes, n) {
				outcomes = append(outcomes, n)
			}
		}
		closing := ""
		for i := len(is.Comments) - 1; i >= 0; i-- {
			if slices.Contains(maintainerAssociations, is.Comments[i].AuthorAssociation) {
				closing = strings.TrimSpace(is.Comments[i].Body)
				break
			}
		}
		var why []string
		if len(outcomes) != 1 {
			why = append(why, fmt.Sprintf("%d outcome labels, want exactly one", len(outcomes)))
		}
		if closing == "" {
			why = append(why, "no closing comment with a reason")
		} else if len(outcomes) == 1 && slices.Contains(outcomesNamingID, outcomes[0]) && !nodeToken.MatchString(closing) {
			why = append(why, "closed "+outcomes[0]+" but the closing comment names no requirement or work")
		}
		if len(why) > 0 {
			problems = append(problems, fmt.Sprintf("#%d: %s", is.Number, strings.Join(why, "; ")))
		}
	}
	if len(problems) > 0 {
		return append([]string{"differs"}, problems...)
	}
	if len(issues) >= reportListLimit {
		return []string{"unknown", fmt.Sprintf("%d closed issues read, the most one read returns; some may be unjudged", len(issues))}
	}
	return []string{"match"}
}

// CheckReports reads the repository's closed issues through gh and judges them.
func CheckReports(gh Gh, repo string) []string {
	out, err := gh("issue", "list", "--repo", repo, "--state", "closed", "--limit", fmt.Sprint(reportListLimit),
		"--json", "number,labels,comments")
	if err != nil {
		return []string{"unknown", "the closed issues could not be read: " + firstLine(err.Error())}
	}
	return JudgeClosedReports(out)
}

// reportsCmd runs the reports subcommand: it takes no arguments and fails unless
// every closed report is judged to match.
func reportsCmd(args []string, gh Gh, stdout, stderr io.Writer) int {
	if len(args) != 0 {
		sayln(stderr, "usage: checks reports")
		return 2
	}
	lines := CheckReports(gh, declaredSettings.Repo)
	for _, l := range lines {
		sayln(stdout, l)
	}
	if lines[0] != "match" {
		return 1
	}
	return 0
}
