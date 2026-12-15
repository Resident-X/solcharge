package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// REQ-SELF-CONTAINED-ARTEFACT-001.C1, DEC-CI-GITHUB-HOSTED-RUNNERS: the clean-host demonstration runs on a pull
// request exactly when the pull request can change its outcome. Its workflow's path filter names each Go package
// the binary is built from, and no other, every file the release task copies in or the demonstration mounts, and
// the module, task and workflow files; test files are excluded. A package the binary starts to import, or a file
// the release starts to take, fails here until the filter names it, so the demonstration is never skipped on a
// change that reaches the release.
func TestCleanHostTriggerCoversTheRelease(t *testing.T) {
	root := filepath.Join("..", "..")
	paths := cleanHostTriggerPaths(t, root)
	has := func(p string) bool { return slices.Contains(paths, p) }

	out, err := exec.Command("go", "list", "-deps", "-f", "{{if not .Standard}}{{.ImportPath}}{{end}}", ".").Output()
	if err != nil {
		t.Fatalf("go list: %v", err)
	}
	const module = "github.com/Resident-X/solcharge/"
	var want []string
	for _, pkg := range strings.Fields(string(out)) {
		if dir, ok := strings.CutPrefix(pkg, module); ok {
			want = append(want, dir+"/*")
		}
	}
	var got []string
	for _, p := range paths {
		if strings.HasPrefix(p, "cmd/") || strings.HasPrefix(p, "internal/") {
			got = append(got, p)
		}
	}
	for _, p := range want {
		if !slices.Contains(got, p) {
			t.Errorf("the binary is built from %s but the clean-host trigger does not name it", p)
		}
	}
	for _, p := range got {
		if !slices.Contains(want, p) {
			t.Errorf("the clean-host trigger names %s, which the binary is not built from", p)
		}
	}

	for _, p := range releaseInputs(t, root) {
		if !has(p) {
			t.Errorf("the release takes %s but the clean-host trigger does not name it", p)
		}
	}
	for _, p := range []string{"!**/*_test.go", "go.mod", "go.sum", "Taskfile.yml",
		".github/workflows/clean-host.yml", ".github/workflows/checks.yml"} {
		if !has(p) {
			t.Errorf("the clean-host trigger does not name %s", p)
		}
	}
}

// cleanHostTriggerPaths reads the pull-request path filter of the clean-host workflow.
func cleanHostTriggerPaths(t *testing.T, root string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, ".github", "workflows", "clean-host.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var wf struct {
		On struct {
			PullRequest struct {
				Paths []string `yaml:"paths"`
			} `yaml:"pull_request"`
		} `yaml:"on"`
	}
	if err := yaml.Unmarshal(b, &wf); err != nil {
		t.Fatal(err)
	}
	if len(wf.On.PullRequest.Paths) == 0 {
		t.Fatal("the clean-host workflow has no pull-request path filter")
	}
	return wf.On.PullRequest.Paths
}

// releaseInputs reads, from the task file, the repository files the release task copies into the release and
// the files the clean-host task mounts into its container beside the release.
func releaseInputs(t *testing.T, root string) []string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(root, "Taskfile.yml"))
	if err != nil {
		t.Fatal(err)
	}
	var tf struct {
		Tasks map[string]struct {
			Cmds []any `yaml:"cmds"` // a command is a shell line or a map (a call of another task)
		} `yaml:"tasks"`
	}
	if err := yaml.Unmarshal(b, &tf); err != nil {
		t.Fatal(err)
	}
	lines := func(task string) []string {
		var ls []string
		for _, c := range tf.Tasks[task].Cmds {
			if s, ok := c.(string); ok {
				ls = append(ls, s)
			}
		}
		return ls
	}
	var inputs []string
	for _, cmd := range lines("release") {
		if f := strings.Fields(cmd); len(f) > 2 && f[0] == "cp" {
			inputs = append(inputs, f[1:len(f)-1]...)
		}
	}
	mount := regexp.MustCompile(`-v "\$PWD/([^:"]+):`)
	for _, cmd := range lines("release:clean-host") {
		for _, m := range mount.FindAllStringSubmatch(cmd, -1) {
			if !strings.HasPrefix(m[1], "dist/") {
				inputs = append(inputs, m[1])
			}
		}
	}
	if len(inputs) == 0 {
		t.Fatal("found no release inputs in the task file")
	}
	return inputs
}
