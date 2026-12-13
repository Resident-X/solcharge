package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// gateConfig is a configuration the gate accepts as main's.
const gateConfig = `{
  "version": "2",
  "run": {"tests": true},
  "linters": {
    "default": "none",
    "enable": ["errcheck", "gocyclo", "funlen", "staticcheck"],
    "settings": {
      "staticcheck": {"checks": ["all", "-ST1000"]},
      "errcheck": {"exclude-functions": ["fmt.Println"]},
      "gocyclo": {"min-complexity": 30},
      "funlen": {"lines": 100, "statements": -1, "ignore-comments": true}
    },
    "exclusions": {
      "generated": "disable",
      "rules": [
        {"path": "_test\\.go$", "linters": ["funlen", "gocyclo", "dupl"]},
        {"path": "old/", "linters": ["errcheck"]}
      ],
      "paths": ["old/"]
    }
  },
  "formatters": {"enable": ["gofmt"]},
  "issues": {"uniq-by-line": false, "max-issues-per-linter": 0, "max-same-issues": 0}
}`

// edited is gateConfig with edit applied to its generic form.
func edited(t *testing.T, edit func(c map[string]any)) *LintConfig {
	t.Helper()
	var c map[string]any
	if err := json.Unmarshal([]byte(gateConfig), &c); err != nil {
		t.Fatal(err)
	}
	edit(c)
	b, err := json.Marshal(c)
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(b)
	if err != nil {
		t.Fatalf("%s: %v", b, err)
	}
	return cfg
}

// at walks c to the object at keys.
func at(c map[string]any, keys ...string) map[string]any {
	for _, k := range keys {
		c = c[k].(map[string]any)
	}
	return c
}

// PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE: the linter's configuration
// may only tighten against the main branch's: each loosening fails on a line
// naming its key and main's value: a linter or formatter dropped, an
// exclusion rule, path or preset main lacks, a threshold raised or turned
// off, an exclusion added to a linter's settings or a disabled check added, a
// required value changed (tests unlinted, generated files skipped, findings
// folded or capped, another default linter set). Tightening passes: a lower
// threshold, a linter added, an exclusion removed. The fixed test-file bound
// rule is the only exclusion allowed where main has none, and a key the gate
// cannot judge is refused outright.
func TestLintConfigOnlyTightensAgainstMain(t *testing.T) {
	main := edited(t, func(map[string]any) {})
	if got := JudgeConfig(main, main); got != nil {
		t.Fatalf("main against itself: %q", got)
	}
	tighter := edited(t, func(c map[string]any) {
		l := at(c, "linters")
		l["enable"] = append(l["enable"].([]any), "dupl")
		at(c, "linters", "settings", "gocyclo")["min-complexity"] = 20
		at(c, "linters", "settings", "funlen")["statements"] = 50
		at(c, "linters", "settings", "errcheck")["exclude-functions"] = []any{}
		at(c, "linters", "settings", "staticcheck")["checks"] = []any{"all"}
		at(c, "linters", "settings")["dupl"] = map[string]any{"threshold": 500}
		e := at(c, "linters", "exclusions")
		e["rules"] = e["rules"].([]any)[:1]
		e["paths"] = []any{}
	})
	if got := JudgeConfig(tighter, main); got != nil {
		t.Errorf("tightened: %q", got)
	}

	const pre = "lint config .golangci.json "
	cases := []struct {
		name string
		edit func(c map[string]any)
		want string
	}{
		{"linter dropped", func(c map[string]any) {
			at(c, "linters")["enable"] = []any{"gocyclo", "funlen", "staticcheck"}
			delete(at(c, "linters", "settings"), "errcheck")
		},
			pre + `linters.enable: drops errcheck (main: ["errcheck","gocyclo","funlen","staticcheck"]): enabled linters only grow`},
		{"formatter dropped", func(c map[string]any) { at(c, "formatters")["enable"] = []any{} },
			pre + `formatters.enable: drops gofmt (main: ["gofmt"]): enabled linters only grow`},
		{"rule added", func(c map[string]any) {
			e := at(c, "linters", "exclusions")
			e["rules"] = append(e["rules"].([]any), map[string]any{"text": "Error return value"})
		}, pre + `linters.exclusions.rules: {"text":"Error return value"} is not on the main branch (main: [{"path":"_test\\.go$","linters":["funlen","gocyclo","dupl"]},{"path":"old/","linters":["errcheck"]}]): exclusions only shrink`},
		{"rule widened", func(c map[string]any) {
			at(c, "linters", "exclusions")["rules"].([]any)[1].(map[string]any)["linters"] = []any{"errcheck", "staticcheck"}
		}, `{"path":"old/","linters":["errcheck","staticcheck"]} is not on the main branch`},
		{"path added", func(c map[string]any) { at(c, "linters", "exclusions")["paths"] = []any{"old/", "internal/"} },
			pre + `linters.exclusions.paths: "internal/" is not on the main branch (main: ["old/"]): exclusions only shrink`},
		{"preset added", func(c map[string]any) { at(c, "linters", "exclusions")["presets"] = []any{"std-error-handling"} },
			pre + `linters.exclusions.presets: "std-error-handling" is not on the main branch (main: null): exclusions only shrink`},
		{"threshold raised", func(c map[string]any) { at(c, "linters", "settings", "gocyclo")["min-complexity"] = 31 },
			pre + `linters.settings.gocyclo.min-complexity: is 31, above the main branch's 30: thresholds only move down`},
		{"bound turned off", func(c map[string]any) { at(c, "linters", "settings", "funlen")["lines"] = 0 },
			pre + `linters.settings.funlen.lines: is 0, above the main branch's 100: thresholds only move down`},
		{"threshold unset", func(c map[string]any) { delete(at(c, "linters", "settings", "gocyclo"), "min-complexity") },
			pre + `linters.settings.gocyclo.min-complexity: is unset where the main branch sets 30: keep it`},
		{"function excluded", func(c map[string]any) {
			at(c, "linters", "settings", "errcheck")["exclude-functions"] = []any{"fmt.Println", "os.Remove"}
		}, pre + `linters.settings.errcheck.exclude-functions: is ["fmt.Println","os.Remove"] where the main branch sets ["fmt.Println"]: it adds os.Remove: exclusions only shrink`},
		{"check disabled", func(c map[string]any) {
			at(c, "linters", "settings", "staticcheck")["checks"] = []any{"all", "-ST1000", "-SA4006"}
		}, `linters.settings.staticcheck.checks: is ["all","-ST1000","-SA4006"] where the main branch sets ["all","-ST1000"]: it adds -SA4006: exclusions only shrink`},
		{"setting changed", func(c map[string]any) { at(c, "linters", "settings", "funlen")["ignore-comments"] = false },
			pre + `linters.settings.funlen.ignore-comments: is false where the main branch sets true: a setting other than a threshold or a list stays main's`},
		{"setting added", func(c map[string]any) { at(c, "linters", "settings", "errcheck")["check-blank"] = false },
			pre + `linters.settings.errcheck.check-blank: is false where the main branch sets nothing: a linter main enables keeps main's settings`},
		{"tests unlinted", func(c map[string]any) { at(c, "run")["tests"] = false }, pre + `run.tests: is false; the gate requires true`},
		{"generated skipped", func(c map[string]any) { at(c, "linters", "exclusions")["generated"] = "lax" },
			pre + `linters.exclusions.generated: is "lax"; the gate requires "disable"`},
		{"findings folded", func(c map[string]any) { at(c, "issues")["uniq-by-line"] = true }, pre + `issues.uniq-by-line: is true; the gate requires false`},
		{"findings capped", func(c map[string]any) { at(c, "issues")["max-same-issues"] = 3 }, pre + `issues.max-same-issues: is 3; the gate requires 0`},
		{"cap unset", func(c map[string]any) { delete(at(c, "issues"), "max-issues-per-linter") }, pre + `issues.max-issues-per-linter: is null; the gate requires 0`},
		{"default set", func(c map[string]any) { at(c, "linters")["default"] = "standard" }, pre + `linters.default: is "standard"; the gate requires "none"`},
		{"version", func(c map[string]any) { c["version"] = "1" }, pre + `version: is "1"; the gate requires "2"`},
	}
	for _, c := range cases {
		got := JudgeConfig(edited(t, c.edit), main)
		if len(got) != 1 || !strings.Contains(got[0], c.want) {
			t.Errorf("%s: %q\nwant one line holding %q", c.name, got, c.want)
		}
	}

	// Where main holds no configuration (the baseline), the required values
	// still hold, and the fixed test-file bound rule is the only exclusion.
	if got := JudgeConfig(edited(t, func(c map[string]any) {
		e := at(c, "linters", "exclusions")
		e["rules"] = e["rules"].([]any)[:1]
		delete(e, "paths")
	}), nil); got != nil {
		t.Errorf("baseline: %q", got)
	}
	got := JudgeConfig(main, nil)
	want := []string{
		pre + `linters.exclusions.rules: {"path":"old/","linters":["errcheck"]} is not on the main branch (main: null): exclusions only shrink`,
		pre + `linters.exclusions.paths: "old/" is not on the main branch (main: null): exclusions only shrink`,
	}
	if !slices.Equal(got, want) {
		t.Errorf("baseline with exclusions:\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}

	// A key the gate cannot judge is refused.
	for _, src := range []string{
		`{"run": {"skip-dirs": ["internal"]}}`,
		`{"issues": {"new-from-rev": "HEAD~1"}}`,
		`{"linters": {"disable": ["errcheck"]}}`,
		`{"linters": {"exclusions": {"warn-unused": true}}}`,
		`{"formatters": {"exclusions": {"paths": ["x"]}}}`,
		`{"severity": {"default": "info"}}`,
		`{"output": {"formats": {}}}`,
		`version: "2"`,
	} {
		if _, err := ParseConfig([]byte(src)); err == nil {
			t.Errorf("%s: parsed", src)
		}
	}

	// A file the linter would read differently from the gate is refused: a
	// key repeated (the linter keeps the last), a key in another case (the
	// linter lowercases it), settings for a linter not enabled, trailing data.
	body := strings.TrimSuffix(strings.TrimSpace(gateConfig), "}")
	for src, want := range map[string]string{
		body + `, "linters": {"default": "none", "enable": []}}`:                                               `key "linters" at linters repeats "linters"`,
		body + `, "Linters": {"default": "none", "enable": []}}`:                                               `key "Linters" at Linters repeats "linters"`,
		strings.Replace(gateConfig, `"errcheck": {"exclude-functions"`, `"ErrCheck": {"exclude-functions"`, 1): `key "ErrCheck" at linters.settings.ErrCheck is not lowercase`,
		strings.Replace(gateConfig, `"version"`, `"Version"`, 1):                                               `key "Version" at Version is not lowercase`,
		strings.Replace(gateConfig, `"settings": {`, `"settings": {"gocritic": {},`, 1):                        "linters.settings.gocritic is for a linter linters.enable does not hold",
		strings.Replace(gateConfig, `"run": {"tests": true}`, `"run": {"tests": true, "tests": false}`, 1):     `key "tests" at run.tests repeats "tests"`,
		gateConfig + ` {}`: "more than one JSON value",
	} {
		if _, err := ParseConfig([]byte(src)); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s:\n%v, want %q", src, err, want)
		}
	}
}

// PER-MAINTAINER-001.C6: the repository's own configuration is one the gate
// accepts as the baseline and against itself.
// DEC-STATIC-ANALYSIS-GATE
func TestRepositoryConfigIsTheGates(t *testing.T) {
	b, err := os.ReadFile(filepath.Join("..", "..", "..", lintConfig))
	if err != nil {
		t.Fatal(err)
	}
	cfg, err := ParseConfig(b)
	if err != nil {
		t.Fatal(err)
	}
	if got := JudgeConfig(cfg, nil); got != nil {
		t.Errorf("as the baseline: %q", got)
	}
	if got := JudgeConfig(cfg, cfg); got != nil {
		t.Errorf("against itself: %q", got)
	}
}
