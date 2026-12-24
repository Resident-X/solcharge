package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"slices"
	"strings"
	"testing"
)

// closedReport is an issue with comments written by the project's owner; a comment
// starting "reporter:" is an outside reporter's (association NONE), "self:" the
// owner's own, "fresh:" one with no association given, "odd:" an unknown one.
func closedReport(n int, labels []string, comments ...string) string {
	var ls, cs []string
	for _, l := range labels {
		ls = append(ls, fmt.Sprintf(`{"name":%q}`, l))
	}
	for _, c := range comments {
		assoc := "OWNER"
		for prefix, a := range map[string]string{"reporter:": "NONE", "contrib:": "CONTRIBUTOR", "first:": "FIRST_TIME_CONTRIBUTOR", "member:": "MEMBER", "collab:": "COLLABORATOR", "missing:": "", "odd:": "SOMETHING_NEW"} {
			if rest, ok := strings.CutPrefix(c, prefix); ok {
				assoc, c = a, rest
				break
			}
		}
		cs = append(cs, fmt.Sprintf(`{"authorAssociation":%q,"body":%q}`, assoc, c))
	}
	return fmt.Sprintf(`{"number":%d,"labels":[%s],"comments":[%s]}`, n, strings.Join(ls, ","), strings.Join(cs, ","))
}

func judge(issues ...string) []string {
	return JudgeClosedReports("[" + strings.Join(issues, ",") + "]")
}

// REQ-USER-REPORT-001.C2: a closed report is judged on exactly one published
// outcome label, a closing comment with a reason, and, for an outcome that says what
// it became, a named requirement or work; each clause has a positive, a near-miss
// and a boundary case.
func TestClosedReportJudgement(t *testing.T) {
	cases := []struct {
		name  string
		issue string
		want  string // "" for a pass, else a substring of the failing line
	}{
		{"declined with a reason passes", closedReport(1, []string{"problem", "declined"}, "Holds for one site only."), ""},
		{"accepted naming work passes", closedReport(1, []string{"request", "accepted"}, "Taken up as SOL-X-1."), ""},
		{"accepted naming a criterion passes", closedReport(1, []string{"request", "accepted in part"}, "See REQ-USER-REPORT-001.C2 for the part."), ""},
		{"reframed naming work passes", closedReport(1, []string{"question", "reframed"}, "Becomes SOL-EXAMPLE."), ""},
		{"needs information needs no node", closedReport(1, []string{"question", "needs information"}, "Which load?"), ""},
		{"already covered needs no node", closedReport(1, []string{"question", "already covered"}, "It does that."), ""},
		{"no outcome label", closedReport(1, []string{"problem"}, "Reason."), "0 outcome labels"},
		{"a non-outcome label is no outcome", closedReport(1, []string{"problem", "bug"}, "Reason."), "0 outcome labels"},
		{"two outcome labels", closedReport(1, []string{"problem", "declined", "reframed"}, "Reason SOL-X."), "2 outcome labels"},
		{"no comment", closedReport(1, []string{"problem", "declined"}), "no closing comment"},
		{"blank comment", closedReport(1, []string{"problem", "declined"}, " \n\t "), "no closing comment"},
		{"closing comment is the last maintainer one", closedReport(1, []string{"request", "accepted"}, "SOL-X-1", "Thanks, closing."), "names no requirement or work"},
		{"a reporter's trailing thanks leaves the maintainer's reason", closedReport(1, []string{"request", "accepted"}, "Taken up as SOL-X-1.", "reporter:Thanks!"), ""},
		{"only the reporter's own comment is no closing comment", closedReport(1, []string{"problem", "declined"}, "reporter:I will drop it."), "no closing comment"},
		{"an owner closing their own report passes", closedReport(1, []string{"request", "accepted"}, "Taken up as SOL-X-1."), ""},
		{"a member's reason counts", closedReport(1, []string{"request", "accepted"}, "member:Taken up as SOL-X-1."), ""},
		{"a collaborator's reason counts", closedReport(1, []string{"request", "accepted"}, "collab:Taken up as SOL-X-1."), ""},
		{"a contributor's comment is no closing comment", closedReport(1, []string{"problem", "declined"}, "contrib:Reason."), "no closing comment"},
		{"a first-time contributor's comment is no closing comment", closedReport(1, []string{"problem", "declined"}, "first:Reason."), "no closing comment"},
		{"a missing association fails closed", closedReport(1, []string{"problem", "declined"}, "missing:Reason."), "no closing comment"},
		{"an unknown association fails closed", closedReport(1, []string{"problem", "declined"}, "odd:Reason."), "no closing comment"},
		{"a reporter's id is no closing reason", closedReport(1, []string{"request", "accepted"}, "reporter:see SOL-X-1"), "no closing comment"},
		{"SOL-X-Y is a node", closedReport(1, []string{"request", "accepted"}, "Becomes SOL-X-Y."), ""},
		{"UTF-8 is not a node", closedReport(1, []string{"request", "accepted"}, "It reads UTF-8."), "names no requirement or work"},
		{"ISO-8601 is not a node", closedReport(1, []string{"request", "accepted"}, "Uses ISO-8601 times."), "names no requirement or work"},
		{"TCP-IP is not a node", closedReport(1, []string{"request", "accepted"}, "Over TCP-IP."), "names no requirement or work"},
		{"a prefix alone is not a node", closedReport(1, []string{"request", "accepted"}, "See REQ for it."), "names no requirement or work"},
		{"an evidence id is not a pointer", closedReport(1, []string{"request", "accepted"}, "See EVD-X-1."), "names no requirement or work"},
		{"accepted without a node", closedReport(1, []string{"request", "accepted"}, "Will do."), "names no requirement or work"},
		{"accepted in part without a node", closedReport(1, []string{"request", "accepted in part"}, "Part."), "names no requirement or work"},
		{"reframed without a node", closedReport(1, []string{"request", "reframed"}, "Different need."), "names no requirement or work"},
		{"lowercase id is not a node", closedReport(1, []string{"request", "accepted"}, "see maint-x-1"), "names no requirement or work"},
		{"single letters are not a node", closedReport(1, []string{"request", "accepted"}, "see A-1"), "names no requirement or work"},
		{"an issue without a kind label is no report", closedReport(1, []string{"documentation"}), ""},
		{"an unlabelled issue is no report", closedReport(1, nil), ""},
	}
	for _, c := range cases {
		got := judge(c.issue)
		if c.want == "" {
			if !slices.Equal(got, []string{"match"}) {
				t.Errorf("%s: %q, want match", c.name, got)
			}
			continue
		}
		if len(got) != 2 || got[0] != "differs" || !strings.HasPrefix(got[1], "#1: ") || !strings.Contains(got[1], c.want) {
			t.Errorf("%s: %q, want differs naming %q", c.name, got, c.want)
		}
	}
}

// REQ-USER-REPORT-001.C2: an issue closed with an outcome label but no kind label is
// not a report and is skipped by design, however it was closed.
func TestClosedIssueWithoutKindLabelIsNoReport(t *testing.T) {
	if got := judge(closedReport(1, []string{"declined"})); !slices.Equal(got, []string{"match"}) {
		t.Errorf("%q, want match", got)
	}
}

// REQ-USER-REPORT-001.C2: the judge reads a recorded listing, and names each failing
// report by number, the passing and non-report ones not at all.
func TestClosedReportsFixture(t *testing.T) {
	b, err := os.ReadFile("testdata/closed-reports.json")
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"differs",
		"#6: 0 outcome labels, want exactly one",
		"#7: 2 outcome labels, want exactly one",
		"#8: no closing comment with a reason",
		"#9: closed reframed but the closing comment names no requirement or work"}
	if got := JudgeClosedReports(string(b)); !slices.Equal(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
}

// REQ-USER-REPORT-001.C2: an unreadable or possibly incomplete listing is never a pass.
func TestClosedReportsUnreadableIsUnknown(t *testing.T) {
	if got := JudgeClosedReports("not json"); got[0] != "unknown" {
		t.Errorf("malformed: %q", got)
	}
	ok := func(n int) string {
		var is []string
		for i := 1; i <= n; i++ {
			is = append(is, closedReport(i, []string{"question", "declined"}, "Reason."))
		}
		return "[" + strings.Join(is, ",") + "]"
	}
	if got := JudgeClosedReports(ok(reportListLimit - 1)); !slices.Equal(got, []string{"match"}) {
		t.Errorf("one under the limit: %q", got)
	}
	if got := JudgeClosedReports(ok(reportListLimit)); got[0] != "unknown" {
		t.Errorf("at the limit: %q", got)
	}
	bad := "[" + closedReport(1, []string{"question"}, "x") + strings.Repeat(","+closedReport(2, []string{"documentation"}), reportListLimit) + "]"
	if got := JudgeClosedReports(bad); got[0] != "differs" {
		t.Errorf("a failing report beats the limit: %q", got)
	}
}

// REQ-USER-REPORT-001.C2: the reports command lists the closed reports it is
// given, and exits apart on an error.
func TestReportsCommand(t *testing.T) {
	fixture, _ := os.ReadFile("testdata/closed-reports.json")
	cases := []struct {
		args []string
		out  string
		err  error
		code int
		line string
	}{
		{[]string{"extra"}, "", nil, 2, ""},
		{nil, "[]", nil, 0, "match\n"},
		{nil, string(fixture), nil, 1, "differs\n"},
		{nil, "", errors.New("gh: HTTP 401"), 1, "unknown\n"},
	}
	for _, c := range cases {
		var asked [][]string
		gh := func(a ...string) (string, error) { asked = append(asked, a); return c.out, c.err }
		var out, errOut bytes.Buffer
		code := reportsCmd(c.args, gh, &out, &errOut)
		if code != c.code || !strings.HasPrefix(out.String(), c.line) {
			t.Errorf("%q: exit %d out %q", c.args, code, out.String())
		}
		if code == 2 && len(asked) != 0 {
			t.Errorf("a refused command called gh")
		}
		if len(asked) == 1 && !slices.Contains(asked[0], "--state") {
			t.Errorf("read does not ask for closed issues: %q", asked[0])
		}
	}
}
