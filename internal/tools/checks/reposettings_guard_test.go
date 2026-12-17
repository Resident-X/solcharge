package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// workflowDir is where the platform reads a repository's workflows from, relative to the
// repository root and as a reusable workflow's caller names it.
const workflowDir = ".github/workflows"

// requiredCheckProblems judges the repository's workflow files, by file name, against the
// required check: the pull-request workflow (ci) and the reusable workflow it calls (checks),
// which together compose the required check's name, against an allowlist of their whole shape
// (DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC): the triggers, the job set of each file, which is
// exactly the one job that produces the check, and that job's keys, runner labels and matrix
// source may hold only what is known to produce the check on every pull request, and anything
// else is a problem without having to be named first. The call itself must be one the platform
// starts. The names are composed only from that structure, and the declared name must be one
// of them. Every other workflow file is judged too: none of its jobs may be named, or compose
// to, the required check. A skipped, rerouted, renamed or impersonated job can satisfy a
// required check as well as leave it pending, so each departure would let a merge through or
// hold every pull request.
func requiredCheckProblems(files map[string][]byte, ciFile, checksFile, want string) []string {
	reusable := "./" + workflowDir + "/" + checksFile
	var cw, kw workflow
	if err := yaml.Unmarshal(files[ciFile], &cw); err != nil {
		return []string{"the pull-request workflow: " + err.Error()}
	}
	if err := yaml.Unmarshal(files[checksFile], &kw); err != nil {
		return []string{"the reusable workflow: " + err.Error()}
	}
	problems := topLevelProblems("the pull-request workflow", files[ciFile])
	problems = append(problems, topLevelProblems("the reusable workflow", files[checksFile])...)
	problems = append(problems, triggerProblems("the pull-request workflow", cw.On, pullRequestEvents, "pull_request")...)
	problems = append(problems, triggerProblems("the reusable workflow", kw.On, reusableEvents, "workflow_call")...)
	problems = append(problems, jobSetProblems("the pull-request workflow", cw.Jobs, want)...)
	problems = append(problems, jobSetProblems("the reusable workflow", kw.Jobs, want)...)
	for _, id := range sortedKeys(kw.Jobs) {
		problems = append(problems, reusableJobProblems(id, kw.Jobs[id])...)
	}
	produced := map[string]int{}
	for _, id := range sortedKeys(cw.Jobs) {
		job, _ := cw.Jobs[id].(map[string]any)
		if job["uses"] != reusable {
			problems = append(problems, "the pull-request workflow's job "+id+" does not call the reusable workflow")
			continue
		}
		with, entries, ps := callerJobProblems(id, job)
		problems = append(problems, ps...)
		problems = append(problems, callProblems(id, job, cw.Permissions, kw)...)
		prefix := id
		if n, ok := job["name"].(string); ok {
			prefix = n
		}
		for _, jid := range sortedKeys(kw.Jobs) {
			job, _ := kw.Jobs[jid].(map[string]any)
			names, ps := composedNames(prefix, jid, job, with, entries)
			problems = append(problems, ps...)
			for _, n := range names {
				produced[n]++
			}
		}
	}
	switch {
	case produced[want] == 0:
		problems = append(problems, fmt.Sprintf("the declared required check %q is not a name the workflows produce: %q", want, sortedKeys(produced)))
	case produced[want] > 1:
		problems = append(problems, fmt.Sprintf("more than one job composes to the required check %q", want))
	}
	for _, name := range sortedKeys(files) {
		if name != ciFile && name != checksFile {
			problems = append(problems, otherWorkflowProblems(name, files[name], want)...)
		}
	}
	return problems
}

// workflow is the part of a workflow file the guard reads.
type workflow struct {
	On          any            `yaml:"on"`
	Permissions any            `yaml:"permissions"`
	Jobs        map[string]any `yaml:"jobs"`
}

// topLevelKeys are the top-level keys a producing workflow may hold: its name, triggers,
// token permissions, environment variables, concurrency group and jobs. Anything else is
// refused: a default shell or working directory, for one, changes what every step runs.
var topLevelKeys = []string{"name", "on", "permissions", "env", "concurrency", "jobs"}

// concurrencyKeys are the keys a producing workflow's concurrency may hold.
var concurrencyKeys = []string{"group", "cancel-in-progress"}

// perPullRequest is the one shape of expression that keeps a concurrency group to its own pull
// request: the pull request's number or ref first, then only plain context values as fallbacks
// for other events. The first is set on every pull request, so no fallback is read there.
var perPullRequest = regexp.MustCompile(`^\s*github\.(event\.pull_request\.number|ref)(\s*\|\|\s*[A-Za-z_][\w.-]*)*\s*$`)

// topLevelProblems judges a producing workflow's top-level keys against the allowlist, and that
// its concurrency group, when it has one, holds the pull request's own number or ref: a group
// shared across pull requests lets one pull request's run cancel, or hold pending, another's
// required check, as a concurrency group on the producing job would.
func topLevelProblems(which string, data []byte) []string {
	var top map[string]any
	if err := yaml.Unmarshal(data, &top); err != nil {
		return []string{which + ": " + err.Error()}
	}
	problems := keyProblems(which, top, topLevelKeys...)
	c, ok := top["concurrency"]
	if !ok {
		return problems
	}
	group, isString := c.(string)
	if m, isMap := c.(map[string]any); isMap {
		problems = append(problems, keyProblems(which+"'s concurrency", m, concurrencyKeys...)...)
		group, isString = m["group"].(string)
	}
	if !isString {
		return append(problems, which+"'s concurrency group is not text")
	}
	for _, e := range anyExpression.FindAllString(group, -1) {
		if perPullRequest.MatchString(strings.TrimSuffix(strings.TrimPrefix(e, "${{"), "}}")) {
			return problems
		}
	}
	return append(problems, fmt.Sprintf("%s's concurrency group %q does not keep to the pull request's own number or ref", which, group))
}

// otherWorkflowProblems judges a workflow file other than the two that produce the required
// check: none of its jobs may be named, or compose to, the required check, since any of them
// would post a check under that name from the same app, passing or holding a pull request
// whatever the producer found. A file that runs only when called is left to its callers: its
// jobs' names are always composed under a caller's, which is judged here in its own file.
func otherWorkflowProblems(file string, data []byte, want string) []string {
	var w workflow
	if err := yaml.Unmarshal(data, &w); err != nil {
		return []string{"the workflow " + file + ": " + err.Error()}
	}
	if ev := triggerEvents(w.On); len(ev) == 1 {
		if _, called := ev["workflow_call"]; called {
			return nil
		}
	}
	var problems []string
	for _, id := range sortedKeys(w.Jobs) {
		job, _ := w.Jobs[id].(map[string]any)
		name, ok := job["name"].(string)
		if !ok {
			name = id
		}
		if mayCompose(name, want) {
			problems = append(problems, "the workflow "+file+"'s job "+id+" is named, or may compose to, the required check")
		}
	}
	return problems
}

var anyExpression = regexp.MustCompile(`\$\{\{.*?\}\}`)

// mayCompose reports whether a job named name (its id when it has none) can post the required
// check want, or a name it is composed from: the name itself, a caller's name that a called
// job's name is joined to after " / ", or a name the platform appends matrix values to in
// parentheses. An expression in the name may give any text.
func mayCompose(name, want string) bool {
	parts := anyExpression.Split(name, -1)
	for i, p := range parts {
		parts[i] = regexp.QuoteMeta(p)
	}
	pattern := regexp.MustCompile("^" + strings.Join(parts, ".*") + "$")
	if pattern.MatchString(want) {
		return true
	}
	for i := range want {
		if (strings.HasPrefix(want[i:], " / ") || strings.HasPrefix(want[i:], " (")) && pattern.MatchString(want[:i]) {
			return true
		}
	}
	return false
}

// jobSetProblems judges a workflow's whole job set: it holds exactly the one job that produces
// the required check, and no job is named the required check by itself or by a name an
// expression composes. Any other job, whatever it runs, could post a check under the required
// name from the same app, or stop the one that should.
func jobSetProblems(which string, jobs map[string]any, want string) []string {
	var problems []string
	if len(jobs) != 1 {
		problems = append(problems, fmt.Sprintf("%s holds the jobs %q, not exactly the one job that produces the required check", which, sortedKeys(jobs)))
	}
	for _, id := range sortedKeys(jobs) {
		job, _ := jobs[id].(map[string]any)
		name, ok := job["name"].(string)
		if !ok {
			name = id
		}
		if _, calls := job["uses"]; calls || len(jobs) == 1 {
			continue
		}
		if name == want || strings.Contains(name, "${{") || strings.HasPrefix(want, name+" (") {
			problems = append(problems, which+"'s job "+id+" is named, or may compose to, the required check")
		}
	}
	return problems
}

// keyProblems reports every key of m that the allowlist does not hold.
func keyProblems(which string, m map[string]any, allowed ...string) []string {
	var problems []string
	for _, k := range sortedKeys(m) {
		if !slices.Contains(allowed, k) {
			problems = append(problems, which+" has "+k+", which the required-check allowlist does not hold")
		}
	}
	return problems
}

// pullRequestEvents are the events the pull-request workflow may run on, each with the keys
// its trigger may hold. The pull_request trigger may hold only its activity types, so no path
// or branch filter can skip it; a push or a manual run never produces the pull request's
// check, so their filters cannot strand it. Any other event (pull_request_target among them,
// which would run the check from the base branch's code) is refused.
var pullRequestEvents = map[string][]string{
	"pull_request":      {"types"},
	"push":              {"branches", "branches-ignore", "tags", "tags-ignore", "paths", "paths-ignore"},
	"workflow_dispatch": {"inputs"},
}

// reusableEvents: the reusable workflow runs only when called, so its jobs' names are always
// composed with the caller's.
var reusableEvents = map[string][]string{
	"workflow_call": {"inputs", "outputs", "secrets"},
}

// triggerProblems judges a workflow's triggers against the events allowed for it, and that
// it holds the event it must run on. A pull_request trigger that lists activity types must
// keep every one that a new or updated pull request raises.
func triggerProblems(which string, on any, allowed map[string][]string, must string) []string {
	events := triggerEvents(on)
	var problems []string
	if _, ok := events[must]; !ok {
		problems = append(problems, which+" does not run on "+must)
	}
	for _, event := range sortedKeys(events) {
		keys, ok := allowed[event]
		if !ok {
			problems = append(problems, which+" runs on "+event+", which the required-check allowlist does not hold")
			continue
		}
		if events[event] == nil {
			continue
		}
		trigger, ok := events[event].(map[string]any)
		if !ok {
			problems = append(problems, which+"'s "+event+" trigger is not a map")
			continue
		}
		problems = append(problems, keyProblems(which+"'s "+event+" trigger", trigger, keys...)...)
		if types, ok := trigger["types"]; ok && event == "pull_request" {
			list, _ := types.([]any)
			for _, t := range []string{"opened", "synchronize", "reopened"} {
				if !slices.Contains(list, any(t)) {
					problems = append(problems, which+" does not run on a pull request's "+t+" activity")
				}
			}
		}
	}
	return problems
}

// triggerEvents gives a workflow's events, each with its trigger, from any of the forms `on`
// may take.
func triggerEvents(on any) map[string]any {
	events := map[string]any{}
	switch v := on.(type) {
	case string:
		events[v] = nil
	case []any:
		for _, e := range v {
			events[fmt.Sprint(e)] = nil
		}
	case map[string]any:
		events = v
	}
	return events
}

// hostedRunner allows only the labels of the platform's own hosted runners; any other label
// or a runner group can reach a machine the project does not control
// (DEC-CI-GITHUB-HOSTED-RUNNERS).
var hostedRunner = regexp.MustCompile(`^(ubuntu|macos|windows)-[\w.-]+$`)

// callerJobKeys are the keys a job calling the reusable workflow may hold: no condition, no
// needs, no matrix and no concurrency group, any of which could skip, multiply or cancel it.
var callerJobKeys = []string{"name", "uses", "with", "secrets", "permissions"}

// callerInputs are the inputs the caller may pass. A ref is not among them: the check must
// run on the pull request's own code, never on a branch the caller names.
var callerInputs = []string{"task", "platforms", "cross-vet", "timeout-minutes"}

// platformKeys are the keys each platform entry may hold.
var platformKeys = []string{"platform", "runner"}

// callerJobProblems judges a caller job's keys and inputs, and returns its inputs and the
// platform entries its literal platforms list gives. No input may be an expression, so the
// names composed from them are the names the platform composes.
func callerJobProblems(id string, job map[string]any) (map[string]any, []map[string]any, []string) {
	which := "the pull-request workflow's job " + id
	problems := keyProblems(which, job, callerJobKeys...)
	with, _ := job["with"].(map[string]any)
	problems = append(problems, keyProblems(which+"'s inputs", with, callerInputs...)...)
	for _, k := range sortedKeys(with) {
		if s, ok := with[k].(string); ok && strings.Contains(s, "${{") {
			problems = append(problems, which+"'s input "+k+" is an expression")
		}
	}
	s, _ := with["platforms"].(string)
	var raw []map[string]any
	if err := json.Unmarshal([]byte(s), &raw); err != nil {
		return with, nil, append(problems, which+"'s platforms is not a literal JSON list of platforms: "+fmt.Sprint(err))
	}
	for i, entry := range raw {
		problems = append(problems, keyProblems(fmt.Sprintf("%s's platform %d", which, i), entry, platformKeys...)...)
		if r, _ := entry["runner"].(string); !hostedRunner.MatchString(r) {
			problems = append(problems, fmt.Sprintf("%s's platform %d runs on %q, not a GitHub-hosted runner label", which, i, fmt.Sprint(entry["runner"])))
		}
	}
	return with, raw, problems
}

// callProblems judges that the platform starts the call, so the required check appears: the
// caller passes every input the reusable workflow declares required, and only inputs it
// declares, each with the declared type as far as its literal shows; it passes every secret
// the reusable workflow declares required (or inherits them all), and only secrets it
// declares; and neither the reusable workflow nor any of its jobs asks for a permission beyond
// the caller's. A call the platform will not start leaves the check absent.
func callProblems(id string, job map[string]any, workflowPerms any, kw workflow) []string {
	which := "the pull-request workflow's job " + id
	with, _ := job["with"].(map[string]any)
	call, _ := triggerEvents(kw.On)["workflow_call"].(map[string]any)
	inputs, _ := call["inputs"].(map[string]any)
	var problems []string
	for _, name := range sortedKeys(inputs) {
		input, _ := inputs[name].(map[string]any)
		v, passed := with[name]
		if !passed {
			if input["required"] == true {
				problems = append(problems, which+" does not pass "+name+", which the reusable workflow requires")
			}
			continue
		}
		if typ, _ := input["type"].(string); !literalHasType(typ, v) {
			problems = append(problems, fmt.Sprintf("%s passes %s as %v, not the declared %s", which, name, v, typ))
		}
	}
	for _, name := range sortedKeys(with) {
		if _, ok := inputs[name]; !ok {
			problems = append(problems, which+" passes "+name+", which the reusable workflow does not declare")
		}
	}
	problems = append(problems, secretProblems(which, job["secrets"], call["secrets"])...)
	perms, ok := job["permissions"]
	if !ok {
		perms = workflowPerms
	}
	caller, err := parseGrant(perms)
	if err != nil {
		return append(problems, which+"'s permissions: "+err.Error())
	}
	asked := map[string]any{}
	if kw.Permissions != nil {
		asked["the reusable workflow"] = kw.Permissions
	}
	for _, jid := range sortedKeys(kw.Jobs) {
		j, _ := kw.Jobs[jid].(map[string]any)
		if p, ok := j["permissions"]; ok {
			asked["the reusable workflow's job "+jid] = p
		}
	}
	for _, who := range sortedKeys(asked) {
		callee, err := parseGrant(asked[who])
		if err != nil {
			problems = append(problems, who+"'s permissions: "+err.Error())
			continue
		}
		problems = append(problems, callee.beyond(caller, who)...)
	}
	return problems
}

// secretProblems judges the secrets a caller passes against those the reusable workflow
// declares: every required one is passed, unless the caller inherits all of its own, and none
// is passed that the reusable workflow does not declare.
func secretProblems(which string, passed, declared any) []string {
	if passed == "inherit" {
		return nil
	}
	given, _ := passed.(map[string]any)
	wanted, _ := declared.(map[string]any)
	var problems []string
	for _, name := range sortedKeys(wanted) {
		secret, _ := wanted[name].(map[string]any)
		if _, ok := given[name]; !ok && secret["required"] == true {
			problems = append(problems, which+" does not pass the secret "+name+", which the reusable workflow requires")
		}
	}
	for _, name := range sortedKeys(given) {
		if _, ok := wanted[name]; !ok {
			problems = append(problems, which+" passes the secret "+name+", which the reusable workflow does not declare")
		}
	}
	return problems
}

// literalHasType reports whether a caller's literal input value has the declared input type.
// A type the guard does not know is left to the platform.
func literalHasType(typ string, v any) bool {
	switch typ {
	case "boolean":
		_, ok := v.(bool)
		return ok
	case "string":
		_, ok := v.(string)
		return ok
	case "number":
		switch v.(type) {
		case int, float64:
			return true
		}
		return false
	}
	return true
}

// permissionLevels orders a token permission's levels.
var permissionLevels = map[string]int{"none": 0, "read": 1, "write": 2}

// grant is a token's permissions: a level for every scope, raised for the scopes named.
// A caller with no permissions at all is taken to grant none: its token's permissions are
// then the repository's default, which the guard cannot read.
type grant struct {
	all    int
	scopes map[string]int
}

func parseGrant(v any) (grant, error) {
	g := grant{scopes: map[string]int{}}
	switch p := v.(type) {
	case nil:
	case string:
		switch p {
		case "read-all":
			g.all = 1
		case "write-all":
			g.all = 2
		default:
			return g, fmt.Errorf("%q is not read-all, write-all or a map of scopes", p)
		}
	case map[string]any:
		for _, s := range sortedKeys(p) {
			l, ok := permissionLevels[fmt.Sprint(p[s])]
			if !ok {
				return g, fmt.Errorf("%s is %v, not none, read or write", s, p[s])
			}
			g.scopes[s] = l
		}
	default:
		return g, fmt.Errorf("%v is not read-all, write-all or a map of scopes", v)
	}
	return g, nil
}

func (g grant) level(scope string) int {
	return max(g.all, g.scopes[scope])
}

// beyond reports each permission g asks for that the caller does not grant.
func (g grant) beyond(caller grant, which string) []string {
	var problems []string
	if g.all > caller.all {
		problems = append(problems, which+" asks for every permission at a level the caller does not grant")
	}
	for _, s := range sortedKeys(g.scopes) {
		if g.scopes[s] > caller.level(s) {
			problems = append(problems, which+" asks for "+s+" beyond the caller's permissions")
		}
	}
	return problems
}

// reusableJobKeys are the keys a job of the reusable workflow may hold. Anything else is
// refused: a condition or needs can skip it, continue-on-error can pass it on a failure, an
// environment can hold it waiting, a container, services or a nested call can change where
// and what runs.
var reusableJobKeys = []string{"name", "strategy", "runs-on", "timeout-minutes", "steps", "permissions"}

// strategyKeys are the strategy keys allowed beside the matrix: fail-fast only cancels the
// other platforms' jobs once one has failed, and a cancelled job does not satisfy a required
// check; max-parallel only limits how many run at once, and every one still runs.
var strategyKeys = []string{"matrix", "fail-fast", "max-parallel"}

// platformsMatrix is the one matrix source allowed: the caller's platforms, entry for entry.
const platformsMatrix = "${{ fromJSON(inputs.platforms) }}"

// matrixRunner is the one runs-on expression allowed: the runner of the caller's platform entry.
const matrixRunner = "${{ matrix.runner }}"

// reusableJobProblems judges a reusable job's keys, its strategy, whose matrix must be exactly
// the caller's platforms list, and its runner, which must be the platform entry's runner or a
// hosted label.
func reusableJobProblems(id string, v any) []string {
	which := "the reusable workflow's job " + id
	job, ok := v.(map[string]any)
	if !ok {
		return []string{which + " is not a map"}
	}
	problems := keyProblems(which, job, reusableJobKeys...)
	if s, ok := job["strategy"]; ok {
		strategy, ok := s.(map[string]any)
		if !ok {
			return append(problems, which+"'s strategy is not a map")
		}
		problems = append(problems, keyProblems(which+"'s strategy", strategy, strategyKeys...)...)
		matrix, ok := strategy["matrix"].(map[string]any)
		switch {
		case !ok:
			problems = append(problems, which+"'s matrix is not the map {include: "+platformsMatrix+"}")
		default:
			problems = append(problems, keyProblems(which+"'s matrix", matrix, "include")...)
			if matrix["include"] != platformsMatrix {
				problems = append(problems, fmt.Sprintf("%s's matrix includes %v, not %s", which, matrix["include"], platformsMatrix))
			}
		}
	}
	runner, ok := job["runs-on"].(string)
	_, hasStrategy := job["strategy"]
	switch {
	case !ok:
		problems = append(problems, fmt.Sprintf("%s runs on %v, not a GitHub-hosted runner label", which, job["runs-on"]))
	case runner == matrixRunner && !hasStrategy:
		problems = append(problems, which+" runs on "+matrixRunner+" with no matrix")
	case runner != matrixRunner && !hostedRunner.MatchString(runner):
		problems = append(problems, which+" runs on "+runner+", not a GitHub-hosted runner label")
	}
	return problems
}

var expression = regexp.MustCompile(`\$\{\{\s*(inputs|matrix)\.([\w-]+)\s*\}\}`)

// composedNames gives each check name a caller job produces through one reusable job,
// "<caller> / <job name>", the job name's inputs and matrix values filled in from the
// caller's inputs and platform entries (one run when the job has no matrix). A name that
// reads anything else, or an input or matrix value the caller does not give, is a problem.
func composedNames(prefix, id string, job, with map[string]any, entries []map[string]any) ([]string, []string) {
	tmpl, ok := job["name"].(string)
	if !ok {
		tmpl = id
	}
	if _, ok := job["strategy"]; !ok {
		entries = []map[string]any{{}}
	}
	var names, problems []string
	for _, entry := range entries {
		name := expression.ReplaceAllStringFunc(tmpl, func(e string) string {
			m := expression.FindStringSubmatch(e)
			source := map[string]map[string]any{"inputs": with, "matrix": entry}[m[1]]
			v, ok := source[m[2]]
			if !ok {
				problems = append(problems, "the reusable workflow's job "+id+" name reads "+m[1]+"."+m[2]+", which the caller does not give")
			}
			return fmt.Sprint(v)
		})
		if strings.Contains(name, "${{") {
			problems = append(problems, "the reusable workflow's job "+id+" name reads an expression other than the caller's inputs and platforms")
		}
		names = append(names, prefix+" / "+name)
	}
	return names, problems
}

// checksWorkflow is the reusable workflow the pull-request workflow calls.
const checksWorkflow = "checks.yml"

// workflowFiles reads every workflow file the platform reads, by file name.
func workflowFiles(t *testing.T) map[string][]byte {
	t.Helper()
	dir := filepath.Join("..", "..", "..", filepath.FromSlash(workflowDir))
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	files := map[string][]byte{}
	for _, e := range entries {
		if e.IsDir() || (filepath.Ext(e.Name()) != ".yml" && filepath.Ext(e.Name()) != ".yaml") {
			continue
		}
		data, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		files[e.Name()] = data
	}
	return files
}

// ciConcurrencyGroup and ciConcurrency are the pull-request workflow's concurrency group and
// its whole concurrency block, as the edits below find them.
const (
	ciConcurrencyGroup = "  group: ci-${{ github.event.pull_request.number || github.sha }}\n"
	ciConcurrency      = "concurrency:\n" + ciConcurrencyGroup + "  cancel-in-progress: ${{ github.event_name == 'pull_request' }}\n"
)

// workflowEdit is one edit to a workflow file: old replaced by new, or, with old empty, a new
// file holding new.
type workflowEdit struct {
	name     string
	file     string
	old, new string
}

// withEdit applies an edit to files, calls judge, and restores files.
func withEdit(t *testing.T, files map[string][]byte, e workflowEdit, judge func()) {
	t.Helper()
	orig, existed := files[e.file]
	switch {
	case e.old == "" && existed:
		t.Fatalf("%s: the workflow %s already exists", e.name, e.file)
	case e.old == "":
		files[e.file] = []byte(e.new)
	case !strings.Contains(string(orig), e.old):
		t.Fatalf("%s: the workflow %s no longer holds %q", e.name, e.file, e.old)
	default:
		files[e.file] = []byte(strings.Replace(string(orig), e.old, e.new, 1))
	}
	judge()
	if existed {
		files[e.file] = orig
	} else {
		delete(files, e.file)
	}
}

// PER-MAINTAINER-001.C6, DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC, DEC-CI-GITHUB-HOSTED-RUNNERS:
// the required check's declared name is the name the pull-request workflow and the reusable
// workflow it calls compose, and both run it on every pull request with no filter or
// condition, on the platform's hosted runner, so a rename or a filter fails a build instead
// of leaving every pull request waiting or letting a skipped check through.
func TestRequiredCheckNameMatchesWorkflows(t *testing.T) {
	files := workflowFiles(t)
	for _, p := range requiredCheckProblems(files, declaredSettings.CheckWorkflow, checksWorkflow, declaredSettings.RequiredCheck) {
		t.Error(p)
	}
}

// PER-MAINTAINER-001.C6, DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC, DEC-CI-GITHUB-HOSTED-RUNNERS:
// each way a workflow edit could strand, skip or reroute the required check fails the guard,
// whether or not the allowlist names it: a renamed job, task or platform, a filter on either
// workflow, a condition or needs on either producing job, activity types that leave out a
// push, no pull-request trigger, another event, a matrix source other than the caller's
// platforms, a runner that is not a hosted label, a ref the caller names, any key the
// allowlist does not hold, any job beside the one that produces the check in either workflow
// (one named the required check among them), a call the platform would not start (a
// required input dropped or not passed, an input of the wrong type or one the reusable
// workflow does not declare, a required secret not passed or one not declared, or the
// reusable workflow or a job of it asking for permissions beyond the caller's), a top-level
// key the allowlist does not hold or a concurrency group on either workflow that does not keep
// to the pull request's own number or ref, and a job in any other workflow file, new or
// existing, that is named, or composes to, the required check by its name, its caller id, its
// matrix or an expression.
func TestRequiredCheckGuardCatchesEachEdit(t *testing.T) {
	files := workflowFiles(t)
	ci, checks := declaredSettings.CheckWorkflow, checksWorkflow
	grp, block := ciConcurrencyGroup, ciConcurrency
	edits := []workflowEdit{
		{"the caller job renamed", ci, "  check-round:\n", "  check-round-2:\n"},
		{"the task renamed", ci, "task: check:round", "task: check:round2"},
		{"the platform renamed", ci, `"platform":"linux/amd64"`, `"platform":"linux/x86_64"`},
		{"the job name template changed", checks, "name: ${{ inputs.task }} (${{ matrix.platform }})", "name: ${{ inputs.task }} on ${{ matrix.platform }}"},
		{"a path filter on pull requests", ci, "  pull_request:\n", "  pull_request:\n    paths: ['cmd/**']\n"},
		{"a paths-ignore filter on pull requests", ci, "  pull_request:\n", "  pull_request:\n    paths-ignore: ['docs/**']\n"},
		{"a branch filter on pull requests", ci, "  pull_request:\n", "  pull_request:\n    branches: [main]\n"},
		{"activity types without a push", ci, "  pull_request:\n", "  pull_request:\n    types: [opened, reopened]\n"},
		{"no pull-request trigger", ci, "  pull_request:\n", ""},
		{"a condition on the caller job", ci, "    uses: ./.github/workflows/checks.yml\n", "    if: github.actor != 'x'\n    uses: ./.github/workflows/checks.yml\n"},
		{"a condition on the reusable job", checks, "    runs-on: ${{ matrix.runner }}\n", "    if: inputs.task != 'x'\n    runs-on: ${{ matrix.runner }}\n"},
		{"a path filter on the reusable workflow", checks, "  workflow_call:\n", "  pull_request:\n    paths: ['cmd/**']\n  workflow_call:\n"},
		{"a self-hosted runner", ci, `"runner":"ubuntu-24.04"`, `"runner":"self-hosted"`},
		{"a custom runner label", ci, `"runner":"ubuntu-24.04"`, `"runner":"my-runner"`},
		{"a hosted-looking label on a self-hosted pool", ci, `"runner":"ubuntu-24.04"`, `"runner":"x ubuntu-24.04"`},
		{"a runner group", checks, "    runs-on: ${{ matrix.runner }}\n", "    runs-on:\n      group: pool\n"},
		{"a needs on the caller job", ci, "    uses: ./.github/workflows/checks.yml\n", "    needs: other\n    uses: ./.github/workflows/checks.yml\n"},
		{"a needs on the reusable job", checks, "    runs-on: ${{ matrix.runner }}\n", "    needs: other\n    runs-on: ${{ matrix.runner }}\n"},
		{"a matrix exclude of linux/amd64", checks, "        include: ${{ fromJSON(inputs.platforms) }}\n", "        include: ${{ fromJSON(inputs.platforms) }}\n        exclude:\n          - platform: linux/amd64\n"},
		{"a literal matrix include", checks, "        include: ${{ fromJSON(inputs.platforms) }}\n", "        include: [{platform: darwin/arm64, runner: macos-15}]\n"},
		{"a matrix include from another input", checks, "        include: ${{ fromJSON(inputs.platforms) }}\n", "        include: ${{ fromJSON(inputs.ref) }}\n"},
		{"the whole matrix as an expression", checks, "      matrix:\n        include: ${{ fromJSON(inputs.platforms) }}\n", "      matrix: ${{ fromJSON(inputs.ref) }}\n"},
		{"an unknown key on the reusable job", checks, "    runs-on: ${{ matrix.runner }}\n", "    continue-on-error: true\n    runs-on: ${{ matrix.runner }}\n"},
		{"an unknown strategy key", checks, "      fail-fast: false\n", "      fail-fast: false\n      unknown: true\n"},
		{"an unknown key on the caller job", ci, "    uses: ./.github/workflows/checks.yml\n", "    concurrency: x\n    uses: ./.github/workflows/checks.yml\n"},
		{"a ref the caller names", ci, "      task: check:round\n", "      task: check:round\n      ref: main\n"},
		{"an expression as a caller input", ci, "      task: check:round\n", "      task: ${{ github.event_name == 'x' && 'check:round' || 'none' }}\n"},
		{"an unknown key on a platform entry", ci, `"runner":"ubuntu-24.04"}`, `"runner":"ubuntu-24.04","exclude":true}`},
		{"a pull_request_target trigger", ci, "  pull_request:\n", "  pull_request:\n  pull_request_target:\n"},
		{"an unknown key on the pull_request trigger", ci, "  pull_request:\n", "  pull_request:\n    unknown: x\n"},
		{"the reusable job's name reads another expression", checks, "name: ${{ inputs.task }} (${{ matrix.platform }})", "name: ${{ inputs.task }} (${{ matrix.platform }})${{ github.ref }}"},
		{"another job named the required check", ci, "      timeout-minutes: 10\n", "      timeout-minutes: 10\n  fake:\n    name: check-round / check:round (linux/amd64)\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"another job with a harmless name", ci, "      timeout-minutes: 10\n", "      timeout-minutes: 10\n  other:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"a second caller job", ci, "      timeout-minutes: 10\n", "      timeout-minutes: 10\n  check-round-2:\n    name: check-round\n    uses: ./.github/workflows/checks.yml\n    with:\n      task: check:round\n      platforms: '[{\"platform\":\"linux/amd64\",\"runner\":\"ubuntu-24.04\"}]'\n      timeout-minutes: 10\n"},
		{"the caller job replaced by a job that runs the check itself", ci, "    uses: ./.github/workflows/checks.yml\n", "    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"another job in the reusable workflow", checks, "jobs:\n", "jobs:\n  other:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"another reusable job composing to the required check", checks, "jobs:\n", "jobs:\n  fake:\n    name: check:round (linux/amd64)\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"a required input the caller drops", ci, "      timeout-minutes: 10\n", ""},
		{"a required input the caller passes as the wrong type", ci, "      timeout-minutes: 10\n", "      timeout-minutes: \"10\"\n"},
		{"an optional input the caller passes as the wrong type", ci, "      cross-vet: true\n", "      cross-vet: \"yes\"\n"},
		{"a new required input the caller does not pass", checks, "    inputs:\n", "    inputs:\n      extra:\n        required: true\n        type: string\n"},
		{"reusable job permissions beyond the caller's", checks, "    runs-on: ${{ matrix.runner }}\n", "    permissions:\n      contents: write\n    runs-on: ${{ matrix.runner }}\n"},
		{"a reusable job scope the caller does not grant", checks, "    runs-on: ${{ matrix.runner }}\n", "    permissions:\n      pull-requests: read\n    runs-on: ${{ matrix.runner }}\n"},
		{"reusable job permissions as read-all", checks, "    runs-on: ${{ matrix.runner }}\n", "    permissions: read-all\n    runs-on: ${{ matrix.runner }}\n"},
		{"reusable workflow permissions beyond the caller's", checks, "name: checks\n", "name: checks\n\npermissions:\n  contents: write\n"},
		{"reusable workflow permissions as read-all", checks, "name: checks\n", "name: checks\n\npermissions: read-all\n"},
		{"a required secret the caller does not pass", checks, "    inputs:\n", "    secrets:\n      token:\n        required: true\n    inputs:\n"},
		{"a secret the caller passes that the reusable workflow does not declare", ci, "      timeout-minutes: 10\n", "      timeout-minutes: 10\n    secrets:\n      token: ${{ secrets.TOKEN }}\n"},
		{"an input the caller passes that the reusable workflow no longer declares", checks, "      cross-vet:\n        description: Also vet and build every package for darwin/arm64\n        required: false\n        type: boolean\n        default: false\n", ""},
		{"a constant concurrency group on the pull-request workflow", ci, grp, "  group: ci\n"},
		{"a constant concurrency group in text form", ci, block, "concurrency: ci\n"},
		{"a concurrency group of another expression", ci, grp, "  group: ci-${{ github.workflow }}\n"},
		{"a concurrency group that names the pull request but is constant", ci, grp, "  group: ci-${{ github.event.pull_request.number && 'x' || 'x' }}\n"},
		{"a concurrency group that names the pull request outside an expression", ci, grp, "  group: ci-github.event.pull_request.number\n"},
		{"a concurrency group that is not text", ci, grp, "  group: [ci]\n"},
		{"an unknown concurrency key", ci, grp, grp + "  queue: max\n"},
		{"an unknown top-level key on the pull-request workflow", ci, "permissions:\n  contents: read\n", "permissions:\n  contents: read\n\ndefaults:\n  run:\n    shell: sh\n"},
		{"a constant concurrency group on the reusable workflow", checks, "name: checks\n", "name: checks\n\nconcurrency:\n  group: checks\n  cancel-in-progress: true\n"},
		{"an unknown top-level key on the reusable workflow", checks, "name: checks\n", "name: checks\n\ndefaults:\n  run:\n    shell: sh\n"},
		{"a stand-in for the required check in the daily workflow", "daily.yml", "jobs:\n", "jobs:\n  fake:\n    name: check-round / check:round (linux/amd64)\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"a stand-in for the required check in a new workflow", "impostor.yml", "", "on: pull_request\njobs:\n  fake:\n    name: check-round / check:round (linux/amd64)\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"a copy of the pull-request workflow in a new file", "ci-copy.yml", "", string(files[ci])},
		{"another workflow's caller job under the required check's caller id", "clean-host.yml", "  clean-host:\n", "  check-round:\n"},
		{"another workflow's caller job under the required check's caller name", "daily.yml", "  check-full:\n", "  check-full:\n    name: check-round\n"},
		{"a job the platform names the required check by its matrix", "impostor.yml", "", "on: pull_request\njobs:\n  fake:\n    name: check-round / check:round\n    strategy:\n      matrix:\n        platform: [linux/amd64]\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"a job whose name an expression may compose to the required check", "impostor.yml", "", "on: pull_request\njobs:\n  fake:\n    name: check-round / ${{ github.head_ref }}\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
	}
	for _, e := range edits {
		withEdit(t, files, e, func() {
			if p := requiredCheckProblems(files, ci, checks, declaredSettings.RequiredCheck); len(p) == 0 {
				t.Errorf("%s: the guard passed", e.name)
			}
		})
	}
	if p := requiredCheckProblems(files, ci, checks, "check-round / check:round (darwin/arm64)"); len(p) == 0 {
		t.Error("a declared name the workflows do not produce passed the guard")
	}
}

// DEC-BRANCH-PROTECTION-WAITS-FOR-PUBLIC: the allowlist is not stricter than the check needs:
// each edit it holds as harmless (a push, tag or manual trigger, activity types that keep
// every push, fail-fast either way, a parallel limit, a literal hosted runner, a job
// timeout, permissions on the caller, reusable workflow and job permissions within the
// caller's, a new optional input or secret, a required secret the caller passes or inherits,
// a step in the one reusable job, a workflow-level variable, no concurrency group or one kept
// to the pull request's number or ref on either workflow, and in another workflow a job of
// another name, one whose name only starts like the caller's, or a called job whose name its
// callers compose) leaves the guard passing.
func TestRequiredCheckGuardPassesHarmlessEdits(t *testing.T) {
	files := workflowFiles(t)
	ci, checks := declaredSettings.CheckWorkflow, checksWorkflow
	grp, block := ciConcurrencyGroup, ciConcurrency
	edits := []workflowEdit{
		{"activity types that keep every push", ci, "  pull_request:\n", "  pull_request:\n    types: [opened, synchronize, reopened, labeled]\n"},
		{"a manual trigger", ci, "  push:\n", "  workflow_dispatch:\n  push:\n"},
		{"a tag filter on push", ci, "    branches: [main]\n", "    branches: [main]\n    tags: ['v*']\n"},
		{"fail-fast on", checks, "      fail-fast: false\n", "      fail-fast: true\n"},
		{"a parallel limit", checks, "      fail-fast: false\n", "      fail-fast: false\n      max-parallel: 1\n"},
		{"permissions on the caller job", ci, "    uses: ./.github/workflows/checks.yml\n", "    permissions:\n      contents: read\n    uses: ./.github/workflows/checks.yml\n"},
		{"a literal hosted runner", checks, "    runs-on: ${{ matrix.runner }}\n", "    runs-on: ubuntu-24.04\n"},
		{"reusable job permissions equal to the caller's", checks, "    runs-on: ${{ matrix.runner }}\n", "    permissions:\n      contents: read\n    runs-on: ${{ matrix.runner }}\n"},
		{"reusable job permissions of none", checks, "    runs-on: ${{ matrix.runner }}\n", "    permissions: {}\n    runs-on: ${{ matrix.runner }}\n"},
		{"a new optional input the caller does not pass", checks, "    inputs:\n", "    inputs:\n      extra:\n        required: false\n        type: string\n        default: \"\"\n"},
		{"a step added to the one reusable job", checks, "      - name: Run task ${{ inputs.task }}\n", "      - name: Show the Go version\n        run: go version\n      - name: Run task ${{ inputs.task }}\n"},
		{"a workflow-level environment variable", ci, "permissions:\n  contents: read\n", "permissions:\n  contents: read\n\nenv:\n  GOFLAGS: -mod=readonly\n"},
		{"reusable workflow permissions within the caller's", checks, "name: checks\n", "name: checks\n\npermissions:\n  contents: read\n"},
		{"an optional secret the caller does not pass", checks, "    inputs:\n", "    secrets:\n      token:\n        required: false\n    inputs:\n"},
		{"no concurrency group", ci, block, ""},
		{"a concurrency group by the pull request's ref", ci, grp, "  group: ci-${{ github.ref }}\n"},
		{"a per-pull-request concurrency group in text form", ci, block, "concurrency: ci-${{ github.event.pull_request.number || github.sha }}\n"},
		{"a per-pull-request concurrency group on the reusable workflow", checks, "name: checks\n", "name: checks\n\nconcurrency:\n  group: checks-${{ github.event.pull_request.number || github.sha }}\n"},
		{"an unrelated job in the daily workflow", "daily.yml", "jobs:\n", "jobs:\n  lint:\n    name: lint\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"a new pull-request workflow whose job name only starts like the caller's", "extra.yml", "", "on: pull_request\njobs:\n  check-round-extra:\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"a new pull-request workflow with a matrix job of another name", "extra.yml", "", "on: pull_request\njobs:\n  check:\n    strategy:\n      matrix:\n        platform: [linux/amd64]\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
		{"a new reusable workflow whose job name is composed by its callers", "extra.yml", "", "on:\n  workflow_call:\njobs:\n  check:\n    name: ${{ inputs.task }} (${{ matrix.platform }})\n    runs-on: ubuntu-24.04\n    steps:\n      - run: \"true\"\n"},
	}
	for _, e := range edits {
		withEdit(t, files, e, func() {
			for _, p := range requiredCheckProblems(files, ci, checks, declaredSettings.RequiredCheck) {
				t.Errorf("%s: %s", e.name, p)
			}
		})
	}
	required := workflowEdit{"a required secret", checks, "    inputs:\n", "    secrets:\n      token:\n        required: true\n    inputs:\n"}
	for _, pass := range []workflowEdit{
		{"the caller inherits its secrets", ci, "      timeout-minutes: 10\n", "      timeout-minutes: 10\n    secrets: inherit\n"},
		{"the caller passes the secret", ci, "      timeout-minutes: 10\n", "      timeout-minutes: 10\n    secrets:\n      token: ${{ secrets.TOKEN }}\n"},
	} {
		withEdit(t, files, required, func() {
			withEdit(t, files, pass, func() {
				for _, p := range requiredCheckProblems(files, ci, checks, declaredSettings.RequiredCheck) {
					t.Errorf("%s and %s: %s", required.name, pass.name, p)
				}
			})
		})
	}
}
