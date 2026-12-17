package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// The public repository's settings (DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC,
// PER-MAINTAINER-001.C6): one declared set that the apply writes and the
// read-back compares, through the same Gh seam the daily verdict uses, so
// no test needs the real platform.
//
// The ruleset on main makes the build check a merge gate for everyone, the
// owner included: no bypass actors, a pull request required with no
// approving review (the only maintainer cannot approve their own), merge
// commits the only method (DEC-MERGE-COMMITS-ONLY), the one build check
// required and the branch not required to be up to date (the run on main and
// the daily run catch a break two green changes cause together), force-push
// and deletion refused. Only the pull-request build check is required: the
// path-filtered demonstration workflow and the scheduled run never are,
// since a required check a path filter skips stays pending forever
// (DEC-CI-GITHUB-HOSTED-RUNNERS). Private vulnerability reporting is on
// because the security policy's report route depends on it
// (REQ-USER-REPORT-001.C3).

// RepoSettings is the declared set of the repository's settings.
type RepoSettings struct {
	// Repo is the repository the apply changes and the read-back reads,
	// owner/name, so neither depends on the clone it runs in.
	Repo string
	// Branch is the main branch the ruleset protects.
	Branch      string
	Description string
	Topics      []string
	// CheckWorkflow is the pull-request workflow file whose run produces the
	// required check; RequiredCheck is that check's name as the platform
	// reports it, and CheckApp the platform's own workflow runner, the only
	// source that may satisfy it.
	CheckWorkflow string
	RequiredCheck string
	CheckApp      int
	RulesetName   string
}

// declaredSettings is the one declared set. TestRequiredCheckNameMatchesWorkflows
// keeps RequiredCheck equal to the name the workflow files compose.
var declaredSettings = RepoSettings{
	Repo:          "Resident-X/solcharge",
	Branch:        "main",
	Description:   "Solar-aware scheduler for household loads.",
	Topics:        []string{"ev-charging", "golang", "heat-pump", "home-assistant", "mqtt", "ocpp", "solar"},
	CheckWorkflow: "ci.yml",
	RequiredCheck: "check-round / check:round (linux/amd64)",
	CheckApp:      15368,
	RulesetName:   "main merge gate",
}

// setting is one declared value: its plain name, its value as the platform
// takes and reports it, and where it lives.
type setting struct {
	plain string
	value any
}

// param is one declared parameter of a ruleset rule.
type param struct {
	key   string
	plain string
	value any
}

// rule is one declared rule of the ruleset.
type rule struct {
	kind   string
	plain  string
	params []param
}

func (s RepoSettings) api(path string) string { return "repos/" + s.Repo + path }

// repoFields are the repository's own flags and text, set by one PATCH.
func (s RepoSettings) repoFields() []struct {
	key string
	setting
} {
	return []struct {
		key string
		setting
	}{
		{"allow_merge_commit", setting{"merging with a merge commit", true}},
		{"allow_squash_merge", setting{"squash merging", false}},
		{"allow_rebase_merge", setting{"rebase merging", false}},
		{"has_wiki", setting{"the wiki", false}},
		{"has_projects", setting{"projects", false}},
		{"description", setting{"the description", s.Description}},
		// DEC-MERGE-COMMITS-ONLY: the merge commit's title is the only place the release notes
		// read a pull request's number from (REQ-RELEASE-001.C1); the platform takes the title
		// and message only as a pair, and the pull request body is the message it accepts beside it.
		{"merge_commit_title", setting{"the merge commit title", "PR_TITLE"}},
		{"merge_commit_message", setting{"the merge commit message", "PR_BODY"}},
	}
}

// securityFields are the secret-scanning settings under security_and_analysis.
var securityFields = []struct {
	key   string
	plain string
}{
	{"secret_scanning", "secret scanning"},
	{"secret_scanning_push_protection", "secret scanning push protection"},
}

// rules is the ruleset's declared rules, every one of them: a rule the
// platform reports that is not here is drift.
func (s RepoSettings) rules() []rule {
	check := map[string]any{"context": s.RequiredCheck, "integration_id": s.CheckApp}
	return []rule{
		{kind: "deletion", plain: "refusing deletion of " + s.Branch},
		{kind: "non_fast_forward", plain: "refusing force-push to " + s.Branch},
		{kind: "pull_request", plain: "requiring a pull request", params: []param{
			{"required_approving_review_count", "approving reviews required", 0},
			{"dismiss_stale_reviews_on_push", "dismissing stale reviews on push", false},
			{"require_code_owner_review", "code-owner review required", false},
			{"require_last_push_approval", "approval of the last push required", false},
			{"require_extra_approval_for_unattributed_changes", "extra approval for unattributed changes required", false},
			{"required_review_thread_resolution", "review threads resolved before merging", false},
			{"allowed_merge_methods", "merge methods allowed", []string{"merge"}},
		}},
		{kind: "required_status_checks", plain: "requiring the build check", params: []param{
			{"strict_required_status_checks_policy", "the branch up to date before merging", false},
			{"required_status_checks", "required checks", []any{check}},
		}},
	}
}

// rulesetBody is the ruleset as the apply sends it.
func (s RepoSettings) rulesetBody() map[string]any {
	var rules []any
	for _, r := range s.rules() {
		m := map[string]any{"type": r.kind}
		if len(r.params) > 0 {
			p := map[string]any{}
			for _, x := range r.params {
				p[x.key] = x.value
			}
			m["parameters"] = p
		}
		rules = append(rules, m)
	}
	return map[string]any{
		"name":          s.RulesetName,
		"target":        "branch",
		"enforcement":   "active",
		"bypass_actors": []any{},
		"conditions":    map[string]any{"ref_name": map[string]any{"include": []string{"~DEFAULT_BRANCH"}, "exclude": []string{}}},
		"rules":         rules,
	}
}

// RunGuard is how recent the required check's latest hosted run must be for
// the apply to set the ruleset.
type RunGuard struct {
	Now     time.Time
	Recency time.Duration
}

// ghRun is one workflow run as `gh run list --json` gives it.
type ghRun struct {
	DatabaseID int64     `json:"databaseId"`
	Status     string    `json:"status"`
	Conclusion string    `json:"conclusion"`
	CreatedAt  time.Time `json:"createdAt"`
	URL        string    `json:"url"`
}

// ghJob is one job of a run as `gh run view --json jobs` gives it.
type ghJob struct {
	Name       string `json:"name"`
	Conclusion string `json:"conclusion"`
	Steps      []struct {
		Conclusion string `json:"conclusion"`
	} `json:"steps"`
}

// ended reports whether a conclusion is one a run that executed reaches:
// success or failure. Cancelled, timed out, skipped and a refused start
// never count.
func ended(conclusion string) bool { return conclusion == "success" || conclusion == "failure" }

// checkRunWorks refuses, saying why, unless the latest hosted run of the
// required check started within the recency, and not after now, executed its steps and ended
// in success or failure: a required check that cannot run leaves every pull
// request pending and nothing merges (DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC).
// The latest run is the one judged; an older run never stands in for it.
func (s RepoSettings) checkRunWorks(gh Gh, g RunGuard) error {
	out, err := gh("run", "list", "--repo", s.Repo, "--workflow", s.CheckWorkflow, "--limit", "1",
		"--json", "databaseId,status,conclusion,createdAt,url")
	if err != nil {
		return fmt.Errorf("cannot read the runs of %s: %s", s.CheckWorkflow, firstLine(err.Error()))
	}
	var runs []ghRun
	if err := json.Unmarshal([]byte(out), &runs); err != nil {
		return fmt.Errorf("cannot read the runs of %s: %v", s.CheckWorkflow, err)
	}
	if len(runs) == 0 {
		return fmt.Errorf("%s has no hosted run yet", s.CheckWorkflow)
	}
	r := runs[0]
	age := g.Now.Sub(r.CreatedAt)
	if age < 0 {
		return fmt.Errorf("the latest run of %s (%s) started %s after now, so its time cannot be trusted", s.CheckWorkflow, r.URL, (-age).Round(time.Second))
	}
	if age > g.Recency {
		return fmt.Errorf("the latest run of %s (%s) started %s ago, longer ago than the %s allowed", s.CheckWorkflow, r.URL, age.Round(time.Second), g.Recency)
	}
	if r.Status != "completed" {
		return fmt.Errorf("the latest run of %s (%s) has not ended (%s); apply again once it has", s.CheckWorkflow, r.URL, r.Status)
	}
	if !ended(r.Conclusion) {
		return fmt.Errorf("the latest run of %s (%s) ended %s, not in success or failure", s.CheckWorkflow, r.URL, r.Conclusion)
	}
	return s.jobRan(gh, r)
}

// jobRan refuses unless the run's required-check job executed a step and
// ended in success or failure, however the platform reports the run: a job
// the platform refused to start reports a failure with no step run.
func (s RepoSettings) jobRan(gh Gh, r ghRun) error {
	out, err := gh("run", "view", strconv.FormatInt(r.DatabaseID, 10), "--repo", s.Repo, "--json", "jobs")
	if err != nil {
		return fmt.Errorf("cannot read the jobs of %s: %s", r.URL, firstLine(err.Error()))
	}
	var v struct {
		Jobs []ghJob `json:"jobs"`
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil {
		return fmt.Errorf("cannot read the jobs of %s: %v", r.URL, err)
	}
	for _, j := range v.Jobs {
		if j.Name != s.RequiredCheck {
			continue
		}
		if !ended(j.Conclusion) {
			return fmt.Errorf("the job %q of %s ended %s, not in success or failure", j.Name, r.URL, j.Conclusion)
		}
		for _, st := range j.Steps {
			if ended(st.Conclusion) {
				return nil
			}
		}
		return fmt.Errorf("the job %q of %s ran no step, so the platform did not run it", j.Name, r.URL)
	}
	return fmt.Errorf("the latest run of %s (%s) has no job %q", s.CheckWorkflow, r.URL, s.RequiredCheck)
}

// call is one write the apply makes: a method, a path and an optional body.
type call struct {
	method string
	path   string
	body   any
}

// writes is every call the apply makes before the ruleset, in order.
func (s RepoSettings) writes() []call {
	fields := map[string]any{}
	for _, f := range s.repoFields() {
		fields[f.key] = f.value
	}
	security := map[string]any{}
	for _, f := range securityFields {
		security[f.key] = map[string]any{"status": "enabled"}
	}
	return []call{
		{"PATCH", s.api(""), fields},
		{"PATCH", s.api(""), map[string]any{"security_and_analysis": security}},
		{"PUT", s.api("/topics"), map[string]any{"names": s.Topics}},
		{"PUT", s.api("/vulnerability-alerts"), nil},
		{"PUT", s.api("/private-vulnerability-reporting"), nil},
		{"PUT", s.api("/actions/permissions/fork-pr-contributor-approval"), map[string]any{"approval_policy": "all_external_contributors"}},
		{"PUT", s.api("/actions/permissions/workflow"), map[string]any{"default_workflow_permissions": "read", "can_approve_pull_request_reviews": false}},
	}
}

// send makes one call, its body through a temporary file (--input).
func send(gh Gh, c call) (string, error) {
	args := []string{"api", "-X", c.method, c.path}
	if c.body != nil {
		f, err := os.CreateTemp("", "repo-settings-*.json")
		if err != nil {
			return "", err
		}
		defer func() { _ = os.Remove(f.Name()) }()
		err = json.NewEncoder(f).Encode(c.body)
		if err = errors.Join(err, f.Close()); err != nil {
			return "", err
		}
		args = append(args, "--input", f.Name())
	}
	return gh(args...)
}

// rulesetSummary is one ruleset as the repository's ruleset list gives it.
type rulesetSummary struct {
	ID         int64  `json:"id"`
	Name       string `json:"name"`
	SourceType string `json:"source_type"`
}

// findRuleset gives the id of the repository's ruleset with the declared
// name, 0 when there is none, so the apply updates it rather than adding a
// second.
func (s RepoSettings) findRuleset(gh Gh) (int64, error) {
	out, err := gh("api", s.api("/rulesets?per_page=100"))
	if err != nil {
		return 0, fmt.Errorf("cannot read the rulesets: %s", firstLine(err.Error()))
	}
	var list []rulesetSummary
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return 0, fmt.Errorf("cannot read the rulesets: %v", err)
	}
	var ids []int64
	for _, r := range list {
		if r.Name == s.RulesetName && r.SourceType == "Repository" {
			ids = append(ids, r.ID)
		}
	}
	switch len(ids) {
	case 0:
		return 0, nil
	case 1:
		return ids[0], nil
	}
	return 0, fmt.Errorf("%d rulesets are named %q; remove all but one", len(ids), s.RulesetName)
}

// ApplySettings writes the declared set to the declared repository once the
// owner has confirmed it by naming that repository, and then reads it back.
// It refuses before any write unless the required check's latest hosted run
// executed; applying twice gives the same settings and one ruleset.
func ApplySettings(gh Gh, s RepoSettings, confirm string, g RunGuard) ([]string, bool) {
	if confirm != s.Repo {
		return []string{"refused: confirm the change by naming the repository, -confirm " + s.Repo}, false
	}
	if err := s.checkRunWorks(gh, g); err != nil {
		return []string{"refused: " + err.Error(), "the ruleset would require a check that cannot run, and nothing could merge"}, false
	}
	var lines []string
	for _, c := range s.writes() {
		if _, err := send(gh, c); err != nil {
			return append(lines, "failed: "+c.method+" "+c.path+": "+firstLine(err.Error())), false
		}
		lines = append(lines, "set: "+c.method+" "+c.path)
	}
	id, err := s.findRuleset(gh)
	if err != nil {
		return append(lines, "failed: "+err.Error()), false
	}
	c := call{"POST", s.api("/rulesets"), s.rulesetBody()}
	if id != 0 {
		c = call{"PUT", s.api("/rulesets/" + strconv.FormatInt(id, 10)), s.rulesetBody()}
	}
	if _, err := send(gh, c); err != nil {
		return append(lines, "failed: "+c.method+" "+c.path+": "+firstLine(err.Error())), false
	}
	lines = append(lines, "set: "+c.method+" "+c.path, "read back:")
	back := CheckSettings(gh, s)
	return append(lines, back...), back[0] == "match"
}

// readOut is a read-back's findings: each setting that differs or could not
// be read, as one plain line.
type readOut struct {
	differs []string
	unknown []string
}

func (o *readOut) differ(name, expected, actual string) {
	o.differs = append(o.differs, name+": expected "+expected+", actual "+actual)
}

func (o *readOut) cannot(name string, err error) {
	o.unknown = append(o.unknown, name+": unknown, cannot read it: "+firstLine(err.Error()))
}

// compare records a difference between a declared value and the value read.
func (o *readOut) compare(name string, want, got any) {
	if !sameJSON(want, got) {
		o.differ(name, plainValue(normal(want)), plainValue(got))
	}
}

// CheckSettings reads the declared repository's settings back and compares
// them with the declared set. Its first line is the verdict: match, differs
// or unknown. Each setting that differs follows with its expected and actual
// value, and each that could not be read as unknown: an unreadable answer is
// never a pass, and only a not-found answer from a status-only setting is
// read as off.
func CheckSettings(gh Gh, s RepoSettings) []string {
	var o readOut
	s.readRepo(gh, &o)
	s.readStatus(gh, &o, "dependency alerts", "/vulnerability-alerts", true)
	s.readJSON(gh, &o, "private vulnerability reporting", "/private-vulnerability-reporting", "enabled", true)
	s.readJSON(gh, &o, "approval for workflows from outside contributors", "/actions/permissions/fork-pr-contributor-approval", "approval_policy", "all_external_contributors")
	s.readJSON(gh, &o, "the default workflow token's permissions", "/actions/permissions/workflow", "default_workflow_permissions", "read")
	s.readJSON(gh, &o, "the workflow token approving pull requests", "/actions/permissions/workflow", "can_approve_pull_request_reviews", false)
	if id, ok := s.readRuleset(gh, &o); ok {
		s.readOtherRules(gh, &o, id)
	} else {
		o.cannot("other rulesets in force on "+s.Branch, errors.New("the repository's rulesets could not be read"))
	}
	s.readStatus(gh, &o, "classic branch protection on "+s.Branch, "/branches/"+s.Branch+"/protection", false)
	verdict := "match"
	switch {
	case len(o.differs) > 0:
		verdict = "differs"
	case len(o.unknown) > 0:
		verdict = "unknown"
	}
	return append(append([]string{verdict}, o.differs...), o.unknown...)
}

// notFound reports whether gh's error is the platform's not-found answer.
func notFound(err error) bool { return err != nil && strings.Contains(err.Error(), "HTTP 404") }

// getJSON reads one path into a map.
func (s RepoSettings) getJSON(gh Gh, path string) (map[string]any, error) {
	out, err := gh("api", s.api(path))
	if err != nil {
		return nil, err
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		return nil, fmt.Errorf("not a readable answer: %v", err)
	}
	return m, nil
}

// readRepo compares the repository's own flags, text, topics and secret
// scanning.
func (s RepoSettings) readRepo(gh Gh, o *readOut) {
	m, err := s.getJSON(gh, "")
	if err != nil {
		o.cannot("the repository's settings", err)
		return
	}
	for _, f := range s.repoFields() {
		o.field(m, f.plain, f.key, f.value)
	}
	if t, ok := m["topics"].([]any); ok {
		got := make([]string, 0, len(t))
		for _, x := range t {
			got = append(got, fmt.Sprint(x))
		}
		sort.Strings(got)
		want := slices.Sorted(slices.Values(s.Topics))
		o.compare("the topics", want, normal(got))
	} else {
		o.cannot("the topics", errors.New("the answer has no topics"))
	}
	sa, _ := m["security_and_analysis"].(map[string]any)
	for _, f := range securityFields {
		st, _ := sa[f.key].(map[string]any)
		status, ok := st["status"].(string)
		if !ok {
			o.cannot(f.plain, errors.New("the answer has no status for it"))
			continue
		}
		switch status {
		case "enabled", "disabled":
			o.compare(f.plain, true, status == "enabled")
		default:
			o.differ(f.plain, "on", strconv.Quote(status))
		}
	}
}

// field compares one key of an answer, or reports it unknown when absent.
func (o *readOut) field(m map[string]any, plain, key string, want any) {
	got, ok := m[key]
	if !ok {
		o.cannot(plain, fmt.Errorf("the answer has no %s", key))
		return
	}
	o.compare(plain, want, got)
}

// readStatus reads a status-only setting: an answer is on, a not-found
// answer is off, and any other error is unknown.
func (s RepoSettings) readStatus(gh Gh, o *readOut, plain, path string, want bool) {
	_, err := gh("api", s.api(path))
	switch {
	case err == nil:
		o.compare(plain, want, true)
	case notFound(err):
		o.compare(plain, want, false)
	default:
		o.cannot(plain, err)
	}
}

// readJSON compares one key of one path's answer.
func (s RepoSettings) readJSON(gh Gh, o *readOut, plain, path, key string, want any) {
	m, err := s.getJSON(gh, path)
	if err != nil {
		o.cannot(plain, err)
		return
	}
	o.field(m, plain, key, want)
}

// readRuleset compares the declared ruleset with the one the platform holds
// under its name, and gives that ruleset's id (0 when there is none), and
// false when the repository's rulesets cannot be read.
func (s RepoSettings) readRuleset(gh Gh, o *readOut) (int64, bool) {
	name := "the ruleset " + strconv.Quote(s.RulesetName)
	id, err := s.findRuleset(gh)
	if err != nil {
		o.cannot(name, err)
		return 0, false
	}
	if id == 0 {
		o.differ(name, "present", "absent")
		return 0, true
	}
	m, err := s.getJSON(gh, "/rulesets/"+strconv.FormatInt(id, 10))
	if err != nil {
		o.cannot(name, err)
		return id, true
	}
	want := s.rulesetBody()
	o.field(m, name+": enforcement", "enforcement", want["enforcement"])
	o.field(m, name+": target", "target", want["target"])
	o.field(m, name+": bypass actors", "bypass_actors", want["bypass_actors"])
	o.field(m, name+": the branches it applies to", "conditions", want["conditions"])
	rules, ok := m["rules"].([]any)
	if !ok {
		o.cannot(name+": rules", errors.New("the answer has no rules"))
		return id, true
	}
	s.compareRules(o, name, rules)
	return id, true
}

// compareRules compares each declared rule and its parameters, and reports
// a rule or a parameter the declared set does not hold when it adds a
// requirement.
func (s RepoSettings) compareRules(o *readOut, name string, rules []any) {
	got := map[string]map[string]any{}
	for _, r := range rules {
		m, _ := r.(map[string]any)
		kind, _ := m["type"].(string)
		params, _ := m["parameters"].(map[string]any)
		if params == nil {
			params = map[string]any{}
		}
		got[kind] = params
	}
	declared := map[string]bool{}
	for _, r := range s.rules() {
		declared[r.kind] = true
		params, ok := got[r.kind]
		if !ok {
			o.differ(name+": "+r.plain, "on", "off")
			continue
		}
		known := map[string]bool{}
		for _, p := range r.params {
			known[p.key] = true
			o.field(params, name+": "+r.plain+": "+p.plain, p.key, p.value)
		}
		for _, k := range sortedKeys(params) {
			if !known[k] && !zero(params[k]) {
				o.differ(name+": "+r.plain+": "+k, "unset", plainValue(params[k]))
			}
		}
	}
	for _, k := range sortedKeys(got) {
		if !declared[k] {
			o.differ(name+": the rule "+k, "absent", "present")
		}
	}
}

// readOtherRules reports every rule in force on the branch that another
// ruleset adds.
func (s RepoSettings) readOtherRules(gh Gh, o *readOut, ours int64) {
	plain := "other rulesets in force on " + s.Branch
	out, err := gh("api", s.api("/rules/branches/"+s.Branch))
	if err != nil {
		o.cannot(plain, err)
		return
	}
	var rules []struct {
		Type      string `json:"type"`
		RulesetID int64  `json:"ruleset_id"`
	}
	if err := json.Unmarshal([]byte(out), &rules); err != nil {
		o.cannot(plain, fmt.Errorf("not a readable answer: %v", err))
		return
	}
	for _, r := range rules {
		if r.RulesetID != ours || ours == 0 {
			o.differ(plain, "none", fmt.Sprintf("ruleset %d adds the rule %s", r.RulesetID, r.Type))
		}
	}
}

// normal gives a value as JSON decodes it, so a declared value compares with
// one read back.
func normal(v any) any {
	b, err := json.Marshal(v)
	if err != nil {
		return v
	}
	var out any
	if json.Unmarshal(b, &out) != nil {
		return v
	}
	return out
}

func sameJSON(want, got any) bool { return reflect.DeepEqual(normal(want), normal(got)) }

// zero reports whether a value adds nothing: false, zero, empty or null.
func zero(v any) bool {
	switch x := v.(type) {
	case nil:
		return true
	case bool:
		return !x
	case float64:
		return x == 0
	case string:
		return x == ""
	case []any:
		return len(x) == 0
	case map[string]any:
		return len(x) == 0
	}
	return false
}

// plainValue writes a value in plain terms: on or off, a number, quoted
// text, a list, or a required check with the source that may satisfy it.
func plainValue(v any) string {
	switch x := v.(type) {
	case nil:
		return "none"
	case bool:
		if x {
			return "on"
		}
		return "off"
	case float64:
		return strconv.FormatFloat(x, 'f', -1, 64)
	case string:
		return strconv.Quote(x)
	case []any:
		if len(x) == 0 {
			return "none"
		}
		parts := make([]string, len(x))
		for i, e := range x {
			parts[i] = plainValue(e)
		}
		return strings.Join(parts, ", ")
	case map[string]any:
		if c, ok := x["context"]; ok {
			return fmt.Sprintf("%s from app %s", plainValue(c), plainValue(x["integration_id"]))
		}
		b, _ := json.Marshal(x)
		return string(b)
	}
	return fmt.Sprint(v)
}

// repoSettings runs the repo-settings subcommand: apply (with -confirm and
// -recency) or check.
func repoSettings(args []string, gh Gh, now time.Time, stdout, stderr io.Writer) int {
	if len(args) < 1 || (args[0] != "apply" && args[0] != "check") {
		sayln(stderr, "usage: checks repo-settings apply -confirm <owner/name> -recency <duration> | check")
		return 2
	}
	fs := flag.NewFlagSet("repo-settings "+args[0], flag.ContinueOnError)
	fs.SetOutput(stderr)
	confirm := fs.String("confirm", "", "the repository's owner/name, to confirm the change (required)")
	recency := fs.Duration("recency", 0, "how recent the required check's latest hosted run must be (required)")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if err := noArgs(fs); err != nil {
		sayln(stderr, "checks repo-settings:", err)
		return 2
	}
	var lines []string
	ok := false
	if args[0] == "check" {
		if fs.NFlag() > 0 {
			sayln(stderr, "checks repo-settings check: takes no flags")
			return 2
		}
		lines = CheckSettings(gh, declaredSettings)
		ok = lines[0] == "match"
	} else {
		if err := required(fs, "confirm", "recency"); err != nil {
			sayln(stderr, "checks repo-settings apply:", err)
			return 2
		}
		if *recency <= 0 {
			sayln(stderr, "checks repo-settings apply: -recency must be above zero")
			return 2
		}
		lines, ok = ApplySettings(gh, declaredSettings, *confirm, RunGuard{Now: now, Recency: *recency})
	}
	for _, l := range lines {
		sayln(stdout, l)
	}
	if !ok {
		return 1
	}
	return 0
}
