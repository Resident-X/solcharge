package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// fakePlatform is the code-hosting platform as the read-back and the apply
// see it through gh: it keeps the settings it is given and answers reads
// from them, so an apply followed by a read-back is judged end to end.
type fakePlatform struct {
	repo       map[string]any
	alerts     bool
	reporting  bool
	approval   string
	token      map[string]any
	rulesets   map[int64]map[string]any
	nextID     int64
	protected  bool
	otherRules []map[string]any
	runs       string
	jobs       string
	fail       map[string]error  // the error a read of a path gives, as gh gives it
	raw        map[string]string // an answer to a read of a path in place of the settings
}

var errNotFound = errors.New("gh api: exit status 1: gh: Not Found (HTTP 404)")

// before is the public repository's state before any apply.
func before() *fakePlatform {
	return &fakePlatform{
		repo: map[string]any{
			"allow_merge_commit": true, "allow_squash_merge": false, "allow_rebase_merge": false,
			"has_wiki": false, "has_projects": true, "description": nil, "topics": []any{},
			"merge_commit_title": "PR_TITLE", "merge_commit_message": "PR_BODY",
			"security_and_analysis": map[string]any{
				"secret_scanning":                 map[string]any{"status": "disabled"},
				"secret_scanning_push_protection": map[string]any{"status": "disabled"},
			},
		},
		approval: "first_time_contributors",
		token:    map[string]any{"default_workflow_permissions": "read", "can_approve_pull_request_reviews": false},
		rulesets: map[int64]map[string]any{},
		runs:     runList(now.Add(-time.Hour), "completed", "success"),
		jobs:     jobList("success", "success", "success"),
		fail:     map[string]error{},
		raw:      map[string]string{},
	}
}

var now = time.Date(2026, 12, 17, 10, 0, 0, 0, time.UTC)

const recency = 72 * time.Hour

func runList(created time.Time, status, conclusion string) string {
	return fmt.Sprintf(`[{"databaseId":42,"status":%q,"conclusion":%q,"createdAt":%q,"url":"https://github.com/o/r/actions/runs/42"}]`,
		status, conclusion, created.Format(time.RFC3339))
}

// jobList is a run's jobs: the required check's job with its conclusion and
// one step per further conclusion given.
func jobList(conclusion string, steps ...string) string {
	var st []string
	for _, s := range steps {
		st = append(st, fmt.Sprintf(`{"name":"step","conclusion":%q}`, s))
	}
	return fmt.Sprintf(`{"jobs":[{"name":"other","conclusion":"success","steps":[{"conclusion":"success"}]},{"name":%q,"conclusion":%q,"steps":[%s]}]}`,
		declaredSettings.RequiredCheck, conclusion, strings.Join(st, ","))
}

func (p *fakePlatform) clone() *fakePlatform {
	b, _ := json.Marshal(map[string]any{"repo": p.repo, "token": p.token, "rulesets": p.rulesets})
	var c struct {
		Repo     map[string]any           `json:"repo"`
		Token    map[string]any           `json:"token"`
		Rulesets map[int64]map[string]any `json:"rulesets"`
	}
	_ = json.Unmarshal(b, &c)
	q := *p
	q.repo, q.token, q.rulesets = c.Repo, c.Token, c.Rulesets
	return &q
}

func (p *fakePlatform) answer(args []string, body string) (string, error) {
	if args[0] == "run" {
		if args[1] == "list" {
			return p.runs, p.fail["run list"]
		}
		return p.jobs, p.fail["run view"]
	}
	method, path := "GET", args[1]
	if args[1] == "-X" {
		method, path = args[2], args[3]
	}
	sub, ok := strings.CutPrefix(path, declaredSettings.api(""))
	if !ok {
		return "", fmt.Errorf("a call to another repository: %s", path)
	}
	var in map[string]any
	if body != "" {
		if err := json.Unmarshal([]byte(body), &in); err != nil {
			return "", err
		}
	}
	if method == "GET" {
		if err := p.fail[sub]; err != nil {
			return "", err
		}
		if a, ok := p.raw[sub]; ok {
			return a, nil
		}
		return p.read(sub)
	}
	return "", p.write(method, sub, in)
}

func (p *fakePlatform) write(method, sub string, in map[string]any) error {
	switch {
	case method == "PATCH" && sub == "":
		for k, v := range in {
			if k != "security_and_analysis" {
				p.repo[k] = v
				continue
			}
			sa := p.repo["security_and_analysis"].(map[string]any)
			maps.Copy(sa, v.(map[string]any))
		}
	case method == "PUT" && sub == "/topics":
		p.repo["topics"] = in["names"]
	case method == "PUT" && sub == "/vulnerability-alerts":
		p.alerts = true
	case method == "PUT" && sub == "/private-vulnerability-reporting":
		p.reporting = true
	case method == "PUT" && sub == "/actions/permissions/fork-pr-contributor-approval":
		p.approval = in["approval_policy"].(string)
	case method == "PUT" && sub == "/actions/permissions/workflow":
		p.token = in
	case method == "POST" && sub == "/rulesets":
		p.nextID++
		p.rulesets[p.nextID] = in
	case method == "PUT" && strings.HasPrefix(sub, "/rulesets/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(sub, "/rulesets/"), 10, 64)
		if _, ok := p.rulesets[id]; !ok {
			return errNotFound
		}
		p.rulesets[id] = in
	default:
		return fmt.Errorf("unexpected write %s %s", method, sub)
	}
	return nil
}

func (p *fakePlatform) read(sub string) (string, error) {
	js := func(v any) (string, error) { b, err := json.Marshal(v); return string(b), err }
	switch {
	case sub == "":
		return js(p.repo)
	case sub == "/vulnerability-alerts":
		if p.alerts {
			return "", nil
		}
		return "", errNotFound
	case sub == "/private-vulnerability-reporting":
		return js(map[string]any{"enabled": p.reporting})
	case sub == "/actions/permissions/fork-pr-contributor-approval":
		return js(map[string]any{"approval_policy": p.approval})
	case sub == "/actions/permissions/workflow":
		return js(p.token)
	case sub == "/rulesets?per_page=100":
		var list []map[string]any
		for _, id := range slices.Sorted(maps.Keys(p.rulesets)) {
			list = append(list, map[string]any{"id": id, "name": p.rulesets[id]["name"], "source_type": "Repository"})
		}
		return js(list)
	case strings.HasPrefix(sub, "/rulesets/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(sub, "/rulesets/"), 10, 64)
		r, ok := p.rulesets[id]
		if !ok {
			return "", errNotFound
		}
		return js(r)
	case sub == "/rules/branches/main":
		var in []map[string]any
		for _, id := range slices.Sorted(maps.Keys(p.rulesets)) {
			if p.rulesets[id]["enforcement"] != "active" {
				continue
			}
			for _, r := range p.rulesets[id]["rules"].([]any) {
				in = append(in, map[string]any{"type": r.(map[string]any)["type"], "ruleset_id": id})
			}
		}
		return js(append(in, p.otherRules...))
	case sub == "/branches/main/protection":
		if p.protected {
			return `{"required_status_checks":{"strict":true}}`, nil
		}
		return "", errNotFound
	}
	return "", fmt.Errorf("unexpected read %s", sub)
}

// applied is the platform once the declared set is applied.
func applied(t *testing.T) *fakePlatform {
	t.Helper()
	p := before()
	if lines, ok := ApplySettings((&fakeGh{platform: p}).run, declaredSettings, declaredSettings.Repo, RunGuard{now, recency}); !ok {
		t.Fatalf("apply: %q", lines)
	}
	return p
}

// writesAsked is each write call (method, path and body) the apply made.
func writesAsked(f *fakeGh) []string {
	var out []string
	for i, a := range f.asked {
		if a[0] == "api" && a[1] == "-X" {
			out = append(out, strings.TrimSpace(a[2]+" "+a[3]+" "+strings.TrimSpace(f.bodies[i])))
		}
	}
	return out
}

func compactJSON(t *testing.T, s string) string {
	t.Helper()
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		t.Fatalf("%s: %v", s, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC, PER-MAINTAINER-001.C6, DEC-MERGE-COMMITS-ONLY,
// REQ-USER-REPORT-001.C3: the apply makes exactly the declared writes to the declared
// repository and no other: merge commits only, wiki and projects off, the description and
// topics, secret scanning with push protection, dependency alerts, private vulnerability
// reporting, approval of every outside contributor's workflows, a read-only workflow token
// that cannot approve pull requests, and the ruleset on main with no bypass actors that
// requires a pull request with no approving review and the one build check from the
// platform's own runner, not up to date, and refuses force-push and deletion. Applying twice
// updates the ruleset by name and leaves the same settings, and the read-back then matches.
func TestApplySettingsWritesTheDeclaredSetOnce(t *testing.T) {
	r := "repos/Resident-X/solcharge"
	ruleset := `{"name":"main merge gate","target":"branch","enforcement":"active","bypass_actors":[],
		"conditions":{"ref_name":{"include":["~DEFAULT_BRANCH"],"exclude":[]}},
		"rules":[{"type":"deletion"},{"type":"non_fast_forward"},
		{"type":"pull_request","parameters":{"required_approving_review_count":0,"dismiss_stale_reviews_on_push":false,
			"require_code_owner_review":false,"require_last_push_approval":false,"require_extra_approval_for_unattributed_changes":false,"required_review_thread_resolution":false,
			"allowed_merge_methods":["merge"]}},
		{"type":"required_status_checks","parameters":{"strict_required_status_checks_policy":false,
			"required_status_checks":[{"context":"check-round / check:round (linux/amd64)","integration_id":15368}]}}]}`
	want := []string{
		`PATCH ` + r + ` {"allow_merge_commit":true,"allow_rebase_merge":false,"allow_squash_merge":false,"description":"Solar-aware scheduler for household loads.","has_projects":false,"has_wiki":false,"merge_commit_message":"PR_BODY","merge_commit_title":"PR_TITLE"}`,
		`PATCH ` + r + ` {"security_and_analysis":{"secret_scanning":{"status":"enabled"},"secret_scanning_push_protection":{"status":"enabled"}}}`,
		`PUT ` + r + `/topics {"names":["ev-charging","golang","heat-pump","home-assistant","mqtt","ocpp","solar"]}`,
		`PUT ` + r + `/vulnerability-alerts `,
		`PUT ` + r + `/private-vulnerability-reporting `,
		`PUT ` + r + `/actions/permissions/fork-pr-contributor-approval {"approval_policy":"all_external_contributors"}`,
		`PUT ` + r + `/actions/permissions/workflow {"can_approve_pull_request_reviews":false,"default_workflow_permissions":"read"}`,
	}
	p := before()
	gh := &fakeGh{platform: p}
	lines, ok := ApplySettings(gh.run, declaredSettings, "Resident-X/solcharge", RunGuard{now, recency})
	if !ok || lines[len(lines)-1] != "match" {
		t.Fatalf("first apply: %v %q", ok, lines)
	}
	got := writesAsked(gh)
	wantFirst := append(slices.Clone(want), "POST "+r+"/rulesets "+compactJSON(t, ruleset))
	for i := range wantFirst {
		wantFirst[i] = strings.TrimSpace(wantFirst[i])
	}
	if !slices.Equal(got, wantFirst) {
		t.Errorf("first apply wrote\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantFirst, "\n"))
	}
	for _, a := range gh.asked {
		path := a[1]
		if a[1] == "-X" {
			path = a[3]
		}
		if a[0] == "api" && !strings.HasPrefix(path, r) {
			t.Errorf("a call outside the declared repository: %q", a)
		}
		if a[0] == "run" && !slices.Contains(a, "Resident-X/solcharge") {
			t.Errorf("a run read outside the declared repository: %q", a)
		}
	}

	once := p.clone()
	gh2 := &fakeGh{platform: p}
	lines, ok = ApplySettings(gh2.run, declaredSettings, "Resident-X/solcharge", RunGuard{now, recency})
	if !ok || lines[len(lines)-1] != "match" {
		t.Fatalf("second apply: %v %q", ok, lines)
	}
	wantSecond := append(slices.Clone(wantFirst[:len(wantFirst)-1]), "PUT "+r+"/rulesets/1 "+compactJSON(t, ruleset))
	if got := writesAsked(gh2); !slices.Equal(got, wantSecond) {
		t.Errorf("second apply wrote\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(wantSecond, "\n"))
	}
	if len(p.rulesets) != 1 || !reflect.DeepEqual(once.clone(), p.clone()) {
		t.Errorf("applying twice changed the result: %d rulesets\n%+v\n%+v", len(p.rulesets), once, p)
	}
}

// DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC: the apply changes nothing until the owner confirms
// by naming the declared repository.
func TestApplySettingsNeedsTheOwnersConfirmation(t *testing.T) {
	for _, confirm := range []string{"", "yes", "Resident-X/other", "resident-x/solcharge"} {
		gh := &fakeGh{platform: before()}
		lines, ok := ApplySettings(gh.run, declaredSettings, confirm, RunGuard{now, recency})
		if ok || !strings.HasPrefix(lines[0], "refused: ") || len(gh.asked) != 0 {
			t.Errorf("confirm %q: %v %q, %d calls", confirm, ok, lines, len(gh.asked))
		}
	}
}

// DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC, PER-MAINTAINER-001.C6: the apply writes nothing,
// and says why, unless the latest hosted run of the required check started within the
// recency, executed its steps and ended in success or failure. A run whose job reports a
// failure with no step run (the platform refused it), a cancelled or timed-out run, a run
// still going, and an older run do not count. At the recency limit the run counts; one
// second past it, it does not; a run that started now counts, and one that started after now,
// by a second or more, does not. Jobs that cannot be read are a refusal, never a pass.
func TestApplySettingsRefusesUnlessTheLatestRunExecuted(t *testing.T) {
	cases := []struct {
		name    string
		runs    string
		jobs    string
		fail    error // the error reading the runs gives, or, when the runs are given, their jobs
		applies bool
		says    string
	}{
		{"a recent passing run", runList(now.Add(-time.Hour), "completed", "success"), jobList("success", "success"), nil, true, ""},
		{"a recent failing run that ran its steps", runList(now.Add(-time.Hour), "completed", "failure"), jobList("failure", "success", "failure"), nil, true, ""},
		{"at the recency limit", runList(now.Add(-recency), "completed", "success"), jobList("success", "success"), nil, true, ""},
		{"one second inside the limit", runList(now.Add(-recency+time.Second), "completed", "success"), jobList("success", "success"), nil, true, ""},
		{"one second past the limit", runList(now.Add(-recency-time.Second), "completed", "success"), jobList("success", "success"), nil, false, "longer ago than"},
		{"a failure whose job ran no step", runList(now.Add(-time.Hour), "completed", "failure"), jobList("failure"), nil, false, "ran no step"},
		{"a success whose job ran no step", runList(now.Add(-time.Hour), "completed", "success"), jobList("success"), nil, false, "ran no step"},
		{"a job whose steps were all skipped", runList(now.Add(-time.Hour), "completed", "failure"), jobList("failure", "skipped", "skipped"), nil, false, "ran no step"},
		{"a cancelled run", runList(now.Add(-time.Hour), "completed", "cancelled"), jobList("cancelled", "success"), nil, false, "ended cancelled"},
		{"a timed-out run", runList(now.Add(-time.Hour), "completed", "timed_out"), jobList("failure", "success"), nil, false, "ended timed_out"},
		{"a refused start", runList(now.Add(-time.Hour), "completed", "startup_failure"), jobList("failure"), nil, false, "ended startup_failure"},
		{"a cancelled job in a failed run", runList(now.Add(-time.Hour), "completed", "failure"), jobList("cancelled", "success"), nil, false, "ended cancelled"},
		{"a run still going", runList(now.Add(-time.Minute), "in_progress", ""), jobList("", "success"), nil, false, "has not ended"},
		{"no run yet", "[]", "", nil, false, "no hosted run yet"},
		{"runs unreadable", "", "", errors.New("HTTP 502\nmore"), false, "cannot read the runs"},
		{"runs not readable JSON", "<html>", "", nil, false, "cannot read the runs"},
		{"started now", runList(now, "completed", "success"), jobList("success", "success"), nil, true, ""},
		{"started one second after now", runList(now.Add(time.Second), "completed", "success"), jobList("success", "success"), nil, false, "after now"},
		{"started a day after now", runList(now.Add(24*time.Hour), "completed", "success"), jobList("success", "success"), nil, false, "after now"},
		{"jobs unreadable", runList(now.Add(-time.Hour), "completed", "success"), jobList("success", "success"), errors.New("HTTP 502\nmore"), false, "cannot read the jobs"},
		{"jobs not readable JSON", runList(now.Add(-time.Hour), "completed", "success"), "<html>", nil, false, "cannot read the jobs"},
		{"no job of the required check", runList(now.Add(-time.Hour), "completed", "success"), `{"jobs":[{"name":"other","conclusion":"success","steps":[{"conclusion":"success"}]}]}`, nil, false, "has no job"},
	}
	for _, c := range cases {
		p := before()
		p.runs, p.jobs = c.runs, c.jobs
		switch {
		case c.fail != nil && c.runs == "":
			p.fail["run list"] = c.fail
		case c.fail != nil:
			p.fail["run view"] = c.fail
		}
		gh := &fakeGh{platform: p}
		lines, ok := ApplySettings(gh.run, declaredSettings, declaredSettings.Repo, RunGuard{now, recency})
		wrote := len(writesAsked(gh)) > 0
		if ok != c.applies || wrote != c.applies {
			t.Errorf("%s: applied %v, wrote %v, want %v: %q", c.name, ok, wrote, c.applies, lines)
		}
		if !c.applies && (!strings.HasPrefix(lines[0], "refused: ") || !strings.Contains(lines[0], c.says)) {
			t.Errorf("%s: %q, want a refusal saying %q", c.name, lines, c.says)
		}
		if list := gh.asked[0]; !slices.Contains(list, "--limit") || list[slices.Index(list, "--limit")+1] != "1" {
			t.Errorf("%s: the run list %q does not judge the latest run alone", c.name, list)
		}
	}
}

// DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC, PER-MAINTAINER-001.C6: an apply whose read-back
// cannot read the ruleset by its id, gets a ruleset with no rules, cannot read the rules in
// force on main, or gets a repository answer with no topics does not report success: its
// read-back is unknown, never a pass.
func TestApplySettingsNeverPassesOnAnUnreadableReadBack(t *testing.T) {
	repo := maps.Clone(applied(t).repo)
	delete(repo, "topics")
	noTopics, _ := json.Marshal(repo)
	cases := []struct {
		name   string
		change func(p *fakePlatform)
	}{
		{"the ruleset unreadable by its id", func(p *fakePlatform) { p.fail["/rulesets/1"] = errors.New("HTTP 500") }},
		{"the ruleset answer with no rules", func(p *fakePlatform) { p.raw["/rulesets/1"] = `{"enforcement":"active","target":"branch"}` }},
		{"rules on main not readable JSON", func(p *fakePlatform) { p.raw["/rules/branches/main"] = "<html>" }},
		{"the repository answer with no topics", func(p *fakePlatform) { p.raw[""] = string(noTopics) }},
	}
	for _, c := range cases {
		p := before()
		c.change(p)
		lines, ok := ApplySettings((&fakeGh{platform: p}).run, declaredSettings, declaredSettings.Repo, RunGuard{now, recency})
		if ok || !slices.Contains(lines, "unknown") {
			t.Errorf("%s: applied %v: %q, want an unknown read-back that is not a pass", c.name, ok, lines)
		}
	}
}

// DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC, PER-MAINTAINER-001.C6, DEC-MERGE-COMMITS-ONLY,
// REQ-USER-REPORT-001.C3: the read-back's first line is its verdict, match, differs or
// unknown; each setting that differs follows in plain terms with its expected and actual
// value, including drift in the ruleset and any other ruleset or branch protection that adds
// a requirement on main, and a rule parameter the declared set does not hold that is set (on,
// a number other than zero, text or a list), while one left at off or zero matches. An answer
// it cannot read is unknown, never a pass, and only a not-found answer from a status-only
// setting is read as off.
func TestCheckSettingsVerdicts(t *testing.T) {
	ruleset := func(p *fakePlatform) map[string]any { return p.rulesets[1] }
	rule := func(p *fakePlatform, kind string) map[string]any {
		for _, r := range ruleset(p)["rules"].([]any) {
			if m := r.(map[string]any); m["type"] == kind {
				return m["parameters"].(map[string]any)
			}
		}
		t.Fatalf("no rule %s", kind)
		return nil
	}
	gate := `the ruleset "main merge gate"`
	cases := []struct {
		name    string
		change  func(p *fakePlatform)
		verdict string
		lines   []string
	}{
		{"all match", func(*fakePlatform) {}, "match", nil},
		{"one setting differs", func(p *fakePlatform) { p.repo["has_projects"] = true }, "differs",
			[]string{"projects: expected off, actual on"}},
		// REQ-RELEASE-001.C1, DEC-MERGE-COMMITS-ONLY: the merge title is what the notes read numbers from.
		{"merge title written the platform's other way", func(p *fakePlatform) { p.repo["merge_commit_title"] = "MERGE_MESSAGE" }, "differs",
			[]string{`the merge commit title: expected "PR_TITLE", actual "MERGE_MESSAGE"`}},
		{"merge message blank", func(p *fakePlatform) { p.repo["merge_commit_message"] = "BLANK" }, "differs",
			[]string{`the merge commit message: expected "PR_BODY", actual "BLANK"`}},
		{"merge title missing is unknown", func(p *fakePlatform) { delete(p.repo, "merge_commit_title") }, "unknown",
			nil},
		{"squash merging on", func(p *fakePlatform) { p.repo["allow_squash_merge"] = true }, "differs",
			[]string{"squash merging: expected off, actual on"}},
		{"the description", func(p *fakePlatform) { p.repo["description"] = "x" }, "differs",
			[]string{`the description: expected "Solar-aware scheduler for household loads.", actual "x"`}},
		{"a topic missing", func(p *fakePlatform) { p.repo["topics"] = []any{"solar"} }, "differs",
			[]string{`the topics: expected "ev-charging", "golang", "heat-pump", "home-assistant", "mqtt", "ocpp", "solar", actual "solar"`}},
		{"push protection off", func(p *fakePlatform) {
			p.repo["security_and_analysis"].(map[string]any)["secret_scanning_push_protection"] = map[string]any{"status": "disabled"}
		}, "differs", []string{"secret scanning push protection: expected on, actual off"}},
		{"dependency alerts not found is off", func(p *fakePlatform) { p.alerts = false }, "differs",
			[]string{"dependency alerts: expected on, actual off"}},
		{"private reporting off", func(p *fakePlatform) { p.reporting = false }, "differs",
			[]string{"private vulnerability reporting: expected on, actual off"}},
		{"first-time contributors only", func(p *fakePlatform) { p.approval = "first_time_contributors" }, "differs",
			[]string{`approval for workflows from outside contributors: expected "all_external_contributors", actual "first_time_contributors"`}},
		{"a writing token", func(p *fakePlatform) { p.token["default_workflow_permissions"] = "write" }, "differs",
			[]string{`the default workflow token's permissions: expected "read", actual "write"`}},
		{"a token that approves", func(p *fakePlatform) { p.token["can_approve_pull_request_reviews"] = true }, "differs",
			[]string{"the workflow token approving pull requests: expected off, actual on"}},
		{"a bypass actor", func(p *fakePlatform) {
			ruleset(p)["bypass_actors"] = []any{map[string]any{"actor_id": 5, "actor_type": "RepositoryRole", "bypass_mode": "always"}}
		}, "differs", []string{gate + `: bypass actors: expected none, actual {"actor_id":5,"actor_type":"RepositoryRole","bypass_mode":"always"}`}},
		{"the ruleset disabled", func(p *fakePlatform) { ruleset(p)["enforcement"] = "disabled" }, "differs",
			[]string{gate + `: enforcement: expected "active", actual "disabled"`}},
		{"an extra required check", func(p *fakePlatform) {
			rp := rule(p, "required_status_checks")
			rp["required_status_checks"] = append(rp["required_status_checks"].([]any), map[string]any{"context": "clean-host / release:clean-host (linux/amd64)", "integration_id": 15368.0})
		}, "differs", []string{gate + `: requiring the build check: required checks: expected "check-round / check:round (linux/amd64)" from app 15368, actual "check-round / check:round (linux/amd64)" from app 15368, "clean-host / release:clean-host (linux/amd64)" from app 15368`}},
		{"the check satisfiable by any source", func(p *fakePlatform) {
			rule(p, "required_status_checks")["required_status_checks"] = []any{map[string]any{"context": declaredSettings.RequiredCheck}}
		}, "differs", []string{gate + `: requiring the build check: required checks: expected "check-round / check:round (linux/amd64)" from app 15368, actual "check-round / check:round (linux/amd64)" from app none`}},
		{"up to date required", func(p *fakePlatform) {
			rule(p, "required_status_checks")["strict_required_status_checks_policy"] = true
		}, "differs",
			[]string{gate + ": requiring the build check: the branch up to date before merging: expected off, actual on"}},
		{"an approving review required", func(p *fakePlatform) { rule(p, "pull_request")["required_approving_review_count"] = 1.0 }, "differs",
			[]string{gate + ": requiring a pull request: approving reviews required: expected 0, actual 1"}},
		{"squash allowed in the ruleset", func(p *fakePlatform) { rule(p, "pull_request")["allowed_merge_methods"] = []any{"merge", "squash"} }, "differs",
			[]string{gate + `: requiring a pull request: merge methods allowed: expected "merge", actual "merge", "squash"`}},
		{"a parameter the declared set does not hold, set", func(p *fakePlatform) { rule(p, "pull_request")["required_reviewers"] = []any{"x"} }, "differs",
			[]string{gate + `: requiring a pull request: required_reviewers: expected unset, actual "x"`}},
		{"a parameter the declared set does not hold, unset", func(p *fakePlatform) { rule(p, "pull_request")["automatic_copilot_code_review_enabled"] = false }, "match", nil},
		{"a numeric parameter the declared set does not hold, set", func(p *fakePlatform) { rule(p, "pull_request")["required_review_count"] = 1.0 }, "differs",
			[]string{gate + ": requiring a pull request: required_review_count: expected unset, actual 1"}},
		{"a numeric parameter the declared set does not hold, zero", func(p *fakePlatform) { rule(p, "pull_request")["required_review_count"] = 0.0 }, "match", nil},
		{"a boolean parameter the declared set does not hold, on", func(p *fakePlatform) { rule(p, "pull_request")["automatic_copilot_code_review_enabled"] = true }, "differs",
			[]string{gate + ": requiring a pull request: automatic_copilot_code_review_enabled: expected unset, actual on"}},
		{"an extra rule", func(p *fakePlatform) {
			ruleset(p)["rules"] = append(ruleset(p)["rules"].([]any), map[string]any{"type": "required_signatures"})
		}, "differs", []string{gate + ": the rule required_signatures: expected absent, actual present"}},
		{"force-push allowed", func(p *fakePlatform) {
			rs := ruleset(p)["rules"].([]any)
			ruleset(p)["rules"] = slices.DeleteFunc(slices.Clone(rs), func(r any) bool { return r.(map[string]any)["type"] == "non_fast_forward" })
		}, "differs", []string{gate + ": refusing force-push to main: expected on, actual off"}},
		{"no ruleset", func(p *fakePlatform) { delete(p.rulesets, 1) }, "differs", []string{gate + ": expected present, actual absent"}},
		{"another ruleset on main", func(p *fakePlatform) {
			p.otherRules = []map[string]any{{"type": "required_linear_history", "ruleset_id": 9.0}}
		}, "differs", []string{"other rulesets in force on main: expected none, actual ruleset 9 adds the rule required_linear_history"}},
		{"classic branch protection", func(p *fakePlatform) { p.protected = true }, "differs",
			[]string{"classic branch protection on main: expected off, actual on"}},
		{"the repository unreadable", func(p *fakePlatform) { p.fail[""] = errors.New("HTTP 502: bad gateway") }, "unknown",
			[]string{"the repository's settings: unknown, cannot read it: HTTP 502: bad gateway"}},
		{"secret scanning not reported", func(p *fakePlatform) { delete(p.repo, "security_and_analysis") }, "unknown",
			[]string{"secret scanning: unknown, cannot read it: the answer has no status for it",
				"secret scanning push protection: unknown, cannot read it: the answer has no status for it"}},
		{"dependency alerts forbidden is not off", func(p *fakePlatform) { p.fail["/vulnerability-alerts"] = errors.New("HTTP 403: forbidden") }, "unknown",
			[]string{"dependency alerts: unknown, cannot read it: HTTP 403: forbidden"}},
		{"private reporting not found is not off", func(p *fakePlatform) { p.fail["/private-vulnerability-reporting"] = errNotFound }, "unknown",
			[]string{"private vulnerability reporting: unknown, cannot read it: gh api: exit status 1: gh: Not Found (HTTP 404)"}},
		{"branch protection forbidden is not off", func(p *fakePlatform) { p.fail["/branches/main/protection"] = errors.New("HTTP 403") }, "unknown",
			[]string{"classic branch protection on main: unknown, cannot read it: HTTP 403"}},
		{"bypass actors not shown", func(p *fakePlatform) { delete(ruleset(p), "bypass_actors") }, "unknown",
			[]string{gate + ": bypass actors: unknown, cannot read it: the answer has no bypass_actors"}},
		{"rulesets unreadable", func(p *fakePlatform) { p.fail["/rulesets?per_page=100"] = errors.New("HTTP 500") }, "unknown",
			[]string{gate + ": unknown, cannot read it: cannot read the rulesets: HTTP 500",
				"other rulesets in force on main: unknown, cannot read it: the repository's rulesets could not be read"}},
		{"the ruleset unreadable by its id", func(p *fakePlatform) { p.fail["/rulesets/1"] = errors.New("HTTP 500") }, "unknown",
			[]string{gate + ": unknown, cannot read it: HTTP 500"}},
		{"the ruleset answer with no rules", func(p *fakePlatform) {
			r := maps.Clone(ruleset(p))
			delete(r, "rules")
			b, _ := json.Marshal(r)
			p.raw["/rulesets/1"] = string(b)
		}, "unknown", []string{gate + ": rules: unknown, cannot read it: the answer has no rules"}},
		{"rules on main not readable JSON", func(p *fakePlatform) { p.raw["/rules/branches/main"] = "<html>" }, "unknown",
			[]string{"other rulesets in force on main: unknown, cannot read it: not a readable answer: invalid character '<' looking for beginning of value"}},
		{"the repository answer with no topics", func(p *fakePlatform) { delete(p.repo, "topics") }, "unknown",
			[]string{"the topics: unknown, cannot read it: the answer has no topics"}},
		{"rules on main unreadable", func(p *fakePlatform) { p.fail["/rules/branches/main"] = errors.New("HTTP 500") }, "unknown",
			[]string{"other rulesets in force on main: unknown, cannot read it: HTTP 500"}},
		{"an unreadable answer", func(p *fakePlatform) { p.raw["/actions/permissions/workflow"] = "<html>" }, "unknown", []string{
			"the default workflow token's permissions: unknown, cannot read it: not a readable answer: invalid character '<' looking for beginning of value",
			"the workflow token approving pull requests: unknown, cannot read it: not a readable answer: invalid character '<' looking for beginning of value"}},
		{"an empty answer", func(p *fakePlatform) { p.raw["/private-vulnerability-reporting"] = "{}" }, "unknown",
			[]string{"private vulnerability reporting: unknown, cannot read it: the answer has no enabled"}},
		{"a difference beside an unknown", func(p *fakePlatform) {
			p.repo["has_wiki"] = true
			p.fail["/vulnerability-alerts"] = errors.New("HTTP 500")
		}, "differs", []string{"the wiki: expected off, actual on", "dependency alerts: unknown, cannot read it: HTTP 500"}},
	}
	for _, c := range cases {
		p := applied(t)
		c.change(p)
		got := CheckSettings((&fakeGh{platform: p}).run, declaredSettings)
		if got[0] != c.verdict {
			t.Errorf("%s: verdict %q, want %q: %q", c.name, got[0], c.verdict, got)
		}
		if c.lines != nil && !slices.Equal(got[1:], c.lines) {
			t.Errorf("%s:\n%s\nwant\n%s", c.name, strings.Join(got[1:], "\n"), strings.Join(c.lines, "\n"))
		}
		if c.verdict == "match" && len(got) != 1 {
			t.Errorf("%s: a match with findings %q", c.name, got)
		}
		if c.verdict != "match" && len(got) < 2 {
			t.Errorf("%s: %s names no setting", c.name, c.verdict)
		}
	}
}

// DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC: the task file runs the apply with the owner's
// confirmation and the recency, both required, and the read-back with no flags; the
// read-back exits non-zero unless the settings match.
func TestRepoSettingsCommand(t *testing.T) {
	cases := []struct {
		args []string
		p    func() *fakePlatform
		code int
		out  string
	}{
		{nil, before, 2, ""},
		{[]string{"show"}, before, 2, ""},
		{[]string{"check"}, func() *fakePlatform { return applied(t) }, 0, "match\n"},
		{[]string{"check"}, before, 1, "differs\n"},
		{[]string{"check", "-confirm", "Resident-X/solcharge"}, before, 2, ""},
		{[]string{"apply", "-recency", "72h"}, before, 2, ""},
		{[]string{"apply", "-confirm", "Resident-X/solcharge"}, before, 2, ""},
		{[]string{"apply", "-confirm", "Resident-X/solcharge", "-recency", "0s"}, before, 2, ""},
		{[]string{"apply", "-confirm", "Resident-X/solcharge", "-recency", "72h", "extra"}, before, 2, ""},
		{[]string{"apply", "-confirm", "someone/else", "-recency", "72h"}, before, 1, "refused: "},
		{[]string{"apply", "-confirm", "Resident-X/solcharge", "-recency", "72h"}, before, 0, "set: "},
	}
	for _, c := range cases {
		gh := &fakeGh{platform: c.p()}
		var out, errOut bytes.Buffer
		code := repoSettings(c.args, gh.run, now, &out, &errOut)
		if code != c.code || !strings.HasPrefix(out.String(), c.out) {
			t.Errorf("%q: exit %d, want %d; out %q, want it to start %q; stderr %q", c.args, code, c.code, out.String(), c.out, errOut.String())
		}
		if code == 2 && len(gh.asked) != 0 {
			t.Errorf("%q: a refused command called gh %q", c.args, gh.asked)
		}
	}
	if code := run([]string{"repo-settings"}, &bytes.Buffer{}, &bytes.Buffer{}); code != 2 {
		t.Errorf("repo-settings with no action: exit %d", code)
	}
}
