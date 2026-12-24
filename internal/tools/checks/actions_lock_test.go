package main

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// releasedAction is another repository's action named by a full release version.
var releasedAction = regexp.MustCompile(`^[\w.-]+/[\w.-]+(/[\w./-]+)?@v\d+\.\d+\.\d+$`)

var lockedCommit = regexp.MustCompile(`^sha1-[0-9a-f]{40}$|^sha256-[0-9a-f]{64}$`)

// actionProblems judges that every action of another repository a workflow uses
// is named by a full release version, listed by the lockfile for that workflow
// and held there to a commit, and that Dependabot proposes updates to actions
// and Go modules. Whether a locked action is safe is not judged.
func actionProblems(files map[string][]byte, lockfile, dependabot []byte) []string {
	var lock struct {
		Workflows    map[string][]string `yaml:"workflows"`
		Dependencies map[string]struct {
			Commit string `yaml:"commit"`
		} `yaml:"dependencies"`
	}
	if err := yaml.Unmarshal(lockfile, &lock); err != nil {
		return []string{"the lockfile: " + err.Error()}
	}
	var problems []string
	for _, name := range sortedKeys(files) {
		var doc any
		if err := yaml.Unmarshal(files[name], &doc); err != nil {
			problems = append(problems, name+": "+err.Error())
			continue
		}
		for _, uses := range allUses(doc) {
			if strings.HasPrefix(uses, "./") {
				continue
			}
			listed := lock.Workflows[workflowDir+"/"+name]
			switch {
			case !releasedAction.MatchString(uses):
				problems = append(problems, name+" names "+uses+" by other than a full release version")
			case !slices.Contains(listed, lockName(uses)):
				problems = append(problems, "the lockfile does not list "+uses+" for "+name)
			case !lockedCommit.MatchString(lock.Dependencies[lockName(uses)].Commit):
				problems = append(problems, "the lockfile holds no commit for "+uses)
			}
		}
	}
	return append(problems, dependabotProblems(dependabot)...)
}

// lockName is the name the lockfile lists an action by: its repository and
// version, without the path of an action inside the repository.
func lockName(uses string) string {
	name, version, _ := strings.Cut(uses, "@")
	parts := strings.Split(name, "/")
	return strings.Join(parts[:min(2, len(parts))], "/") + "@" + version
}

// allUses is every uses value of a workflow, of a step or of a calling job.
func allUses(v any) []string {
	var out []string
	switch v := v.(type) {
	case map[string]any:
		for _, k := range sortedKeys(v) {
			if s, ok := v[k].(string); ok && k == "uses" {
				out = append(out, s)
				continue
			}
			out = append(out, allUses(v[k])...)
		}
	case []any:
		for _, e := range v {
			out = append(out, allUses(e)...)
		}
	}
	return out
}

// dependabotProblems holds dependabot.yml to its reviewed copy: an ignore or
// allow list, a limit or a changed target can each switch updates off, so no
// entry is judged by rule.
func dependabotProblems(data []byte) []string {
	golden, err := os.ReadFile("testdata/dependabot.yml.golden")
	if err != nil {
		return []string{err.Error()}
	}
	var got, want any
	if err := yaml.Unmarshal(data, &got); err != nil {
		return []string{"dependabot.yml: " + err.Error()}
	}
	if err := yaml.Unmarshal(golden, &want); err != nil {
		return []string{"dependabot.yml.golden: " + err.Error()}
	}
	if !reflect.DeepEqual(got, want) {
		return []string{"dependabot.yml differs from testdata/dependabot.yml.golden"}
	}
	return nil
}

// DEC-RELEASE-PROVENANCE-FROM-ISOLATED-BUILDER: every action is named at a full
// release version and locked to its commit, and Dependabot keeps actions and Go
// modules current; each way of losing that fails.
func TestEveryActionIsLockedAndKeptCurrent(t *testing.T) {
	files := workflowFiles(t)
	read := func(path string) []byte {
		b, err := os.ReadFile("../../../.github/" + path)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	lock, dependabot := read("workflows/actions.lock"), read("dependabot.yml")
	for _, p := range actionProblems(files, lock, dependabot) {
		t.Error(p)
	}
	edit := func(b []byte, old, new string) []byte {
		if !strings.Contains(string(b), old) {
			t.Fatalf("no longer holds %q", old)
		}
		return []byte(strings.Replace(string(b), old, new, 1))
	}
	// The versions and the commit are read from the committed files, so that an
	// update needs no change here.
	used := func(workflow, action string) string {
		var doc any
		if err := yaml.Unmarshal(files[workflow], &doc); err != nil {
			t.Fatal(err)
		}
		for _, uses := range allUses(doc) {
			if strings.HasPrefix(uses, action+"@") {
				return uses
			}
		}
		t.Fatalf("%s no longer uses %s", workflow, action)
		return ""
	}
	checkout := used(checksWorkflow, "actions/checkout")
	_, version, _ := strings.Cut(checkout, "@")
	major, rest, _ := strings.Cut(version, ".")
	minor, _, _ := strings.Cut(rest, ".")
	var locked struct {
		Dependencies map[string]struct {
			Commit string `yaml:"commit"`
		} `yaml:"dependencies"`
	}
	if err := yaml.Unmarshal(lock, &locked); err != nil {
		t.Fatal(err)
	}
	sha := locked.Dependencies[checkout].Commit
	for _, e := range []workflowEdit{
		{"a major tag", checksWorkflow, checkout, "actions/checkout@" + major},
		{"a minor tag", checksWorkflow, checkout, "actions/checkout@" + major + "." + minor},
		{"a branch", checksWorkflow, checkout, "actions/checkout@main"},
		{"a commit", checksWorkflow, checkout, "actions/checkout@" + strings.TrimPrefix(sha, "sha1-")},
		{"a pre-release", checksWorkflow, checkout, checkout + "-rc1"},
		{"a container image", checksWorkflow, checkout, "docker://example.test/image:3"},
		{"a version the lockfile does not list", checksWorkflow, checkout, "actions/checkout@v999.0.0"},
		{"an action listed for another workflow only", checksWorkflow, checkout, used(releaseBuild, "actions/attest")},
		{"a new workflow the lockfile does not list", "other.yml", "", "on: push\njobs:\n  x:\n    steps:\n      - uses: " + checkout + "\n"},
		{"a calling job of another repository", "other.yml", "", "on: push\njobs:\n  x:\n    uses: example/other/.github/workflows/x.yml@main\n"},
	} {
		withEdit(t, files, e, func() {
			if len(actionProblems(files, lock, dependabot)) == 0 {
				t.Errorf("%s: accepted", e.name)
			}
		})
	}
	commit := "        commit: '" + sha + "'\n"
	for name, l := range map[string][]byte{
		"a dependency with no commit": edit(lock, commit, ""),
		"a commit that is a tag":      edit(lock, commit, "        commit: 'v7.0.1'\n"),
		"no dependency entry":         edit(lock, "    '"+checkout+"':\n        ref:", "    'actions/other@"+version+"':\n        ref:"),
	} {
		if len(actionProblems(files, l, dependabot)) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
	for name, d := range map[string][]byte{
		"no actions updates":   edit(dependabot, "package-ecosystem: github-actions", "package-ecosystem: npm"),
		"no module updates":    edit(dependabot, "package-ecosystem: gomod", "package-ecosystem: npm"),
		"another directory":    edit(dependabot, "directory: /\n", "directory: /sub\n"),
		"no schedule":          edit(dependabot, "      interval: weekly\n", ""),
		"updates turned off":   edit(dependabot, "    directory: /\n", "    directory: /\n    open-pull-requests-limit: 0\n"),
		"everything ignored":   edit(dependabot, "    directory: /\n", "    directory: /\n    ignore:\n      - dependency-name: \"*\"\n"),
		"actions ignored":      edit(dependabot, "    directory: /\n", "    directory: /\n    ignore:\n      - dependency-name: \"actions/*\"\n"),
		"all names ignored":    edit(dependabot, "    directory: /\n", "    directory: /\n    ignore:\n      - dependency-name: \"**\"\n"),
		"only nothing allowed": edit(dependabot, "    directory: /\n", "    directory: /\n    allow:\n      - dependency-name: \"example/none\"\n"),
		"no file to speak of":  nil,
	} {
		if len(actionProblems(files, lock, d)) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}
