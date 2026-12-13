package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
)

// LintConfig is the linter's configuration, as the gate allows it to be
// written. A key the gate does not know is refused, so no setting it cannot
// judge (an excluded directory, a new-code-only mode, a severity filter) can
// loosen the gate unseen (DEC-STATIC-ANALYSIS-GATE).
type LintConfig struct {
	Version string `json:"version"`
	Run     struct {
		Tests *bool `json:"tests"`
	} `json:"run"`
	Linters struct {
		Default string   `json:"default"`
		Enable  []string `json:"enable"`
		// Settings are each linter's settings, by linter.
		Settings   map[string]map[string]any `json:"settings"`
		Exclusions struct {
			Generated string          `json:"generated"`
			Rules     []ExclusionRule `json:"rules"`
			Paths     []string        `json:"paths"`
			Presets   []string        `json:"presets"`
		} `json:"exclusions"`
	} `json:"linters"`
	Formatters struct {
		Enable []string `json:"enable"`
	} `json:"formatters"`
	Issues struct {
		UniqByLine         *bool `json:"uniq-by-line"`
		MaxIssuesPerLinter *int  `json:"max-issues-per-linter"`
		MaxSameIssues      *int  `json:"max-same-issues"`
	} `json:"issues"`
}

// ExclusionRule is one rule that excludes findings from the linter's report.
type ExclusionRule struct {
	Path       string   `json:"path,omitempty"`
	PathExcept string   `json:"path-except,omitempty"`
	Linters    []string `json:"linters,omitempty"`
	Text       string   `json:"text,omitempty"`
	Source     string   `json:"source,omitempty"`
}

func (r ExclusionRule) String() string {
	b, _ := json.Marshal(r)
	return string(b)
}

// testBoundRule is the one exclusion the gate itself defines: a test reads as
// one scenario from top to bottom, so the size, complexity and duplication
// bounds hold for the code under test only, while every correctness analyser
// still checks the tests.
var testBoundRule = ExclusionRule{Path: `_test\.go$`, Linters: []string{"funlen", "gocyclo", "dupl"}}

// thresholds are the settings that bound a function's size, complexity or
// duplication; each may only move down. A value of zero or below turns the
// bound off, which is the loosest.
var thresholds = map[string]map[string]bool{
	"gocyclo": {"min-complexity": true},
	"funlen":  {"lines": true, "statements": true},
	"dupl":    {"threshold": true},
}

// ParseConfig reads the linter's configuration, refusing a key the gate does
// not know, a key spelled other than in plain lowercase, a key repeated in
// one object, and settings for a linter the configuration does not enable:
// each would let the linter read the file differently from the gate
// (DEC-STATIC-ANALYSIS-GATE).
func ParseConfig(b []byte) (*LintConfig, error) {
	if err := CheckKeys(b, true); err != nil {
		return nil, fmt.Errorf("not a configuration the gate can judge: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	dec.UseNumber()
	var c LintConfig
	if err := dec.Decode(&c); err != nil {
		return nil, fmt.Errorf("not a configuration the gate can judge: %w", err)
	}
	for _, linter := range sortedKeys(c.Linters.Settings) {
		if !slices.Contains(c.Linters.Enable, linter) {
			return nil, fmt.Errorf("not a configuration the gate can judge: linters.settings.%s is for a linter linters.enable does not hold", linter)
		}
	}
	return &c, nil
}

// JudgeConfig returns a failure line for each way cfg is looser than the gate
// allows: a required value changed or missing, an exclusion other than
// testBoundRule; and, when the main branch holds a configuration (main is not
// nil), a linter or formatter main enables that cfg does not, an exclusion
// main lacks, a threshold above main's, and any other setting of a linter
// both enable that differs from main's. Each line names the key and main's
// value (PER-MAINTAINER-001.C6, DEC-STATIC-ANALYSIS-GATE).
func JudgeConfig(cfg, main *LintConfig) []string {
	var failed []string
	fail := func(key, format string, a ...any) {
		failed = append(failed, fmt.Sprintf("lint config %s %s: %s", lintConfig, key, fmt.Sprintf(format, a...)))
	}
	show := func(v any) string {
		b, _ := json.Marshal(v)
		return string(b)
	}
	for _, r := range []struct {
		key       string
		got, want any
	}{
		{"version", cfg.Version, "2"},
		{"run.tests", cfg.Run.Tests, true},
		{"linters.default", cfg.Linters.Default, "none"},
		{"linters.exclusions.generated", cfg.Linters.Exclusions.Generated, "disable"},
		{"issues.uniq-by-line", cfg.Issues.UniqByLine, false},
		{"issues.max-issues-per-linter", cfg.Issues.MaxIssuesPerLinter, 0},
		{"issues.max-same-issues", cfg.Issues.MaxSameIssues, 0},
	} {
		if show(r.got) != show(r.want) {
			fail(r.key, "is %s; the gate requires %s", show(r.got), show(r.want))
		}
	}
	var mainRules []ExclusionRule
	var mainPaths, mainPresets []string
	if main != nil {
		mainRules, mainPaths, mainPresets = main.Linters.Exclusions.Rules, main.Linters.Exclusions.Paths, main.Linters.Exclusions.Presets
	}
	for _, r := range cfg.Linters.Exclusions.Rules {
		if !reflect.DeepEqual(r, testBoundRule) && !slices.ContainsFunc(mainRules, func(m ExclusionRule) bool { return reflect.DeepEqual(r, m) }) {
			fail("linters.exclusions.rules", "%s is not on the main branch (main: %s): exclusions only shrink", r, show(mainRules))
		}
	}
	for _, l := range []struct {
		key       string
		got, main []string
	}{{"linters.exclusions.paths", cfg.Linters.Exclusions.Paths, mainPaths}, {"linters.exclusions.presets", cfg.Linters.Exclusions.Presets, mainPresets}} {
		for _, v := range l.got {
			if !slices.Contains(l.main, v) {
				fail(l.key, "%s is not on the main branch (main: %s): exclusions only shrink", show(v), show(l.main))
			}
		}
	}
	if main == nil {
		return failed
	}
	for _, l := range []struct {
		key       string
		got, main []string
	}{{"linters.enable", cfg.Linters.Enable, main.Linters.Enable}, {"formatters.enable", cfg.Formatters.Enable, main.Formatters.Enable}} {
		for _, v := range l.main {
			if !slices.Contains(l.got, v) {
				fail(l.key, "drops %s (main: %s): enabled linters only grow", v, show(l.main))
			}
		}
	}
	for _, linter := range main.Linters.Enable {
		if !slices.Contains(cfg.Linters.Enable, linter) {
			continue // reported as dropped; its settings went with it
		}
		failed = append(failed, judgeSettings(linter, cfg.Linters.Settings[linter], main.Linters.Settings[linter], show)...)
	}
	return failed
}

// judgeSettings compares one linter's settings with main's: a threshold may
// only move down, a list of excluded or disabled entries may only shrink and
// one of enabled entries only grow, and every other setting stays main's.
func judgeSettings(linter string, got, main map[string]any, show func(any) string) []string {
	var failed []string
	keys := map[string]any{}
	for k := range got {
		keys[k] = nil
	}
	for k := range main {
		keys[k] = nil
	}
	for _, k := range sortedKeys(keys) {
		g, gok := got[k]
		m, mok := main[k]
		key := "linters.settings." + linter + "." + k
		fail := func(format string, a ...any) {
			failed = append(failed, fmt.Sprintf("lint config %s %s: %s", lintConfig, key, fmt.Sprintf(format, a...)))
		}
		switch {
		case !mok:
			fail("is %s where the main branch sets nothing: a linter main enables keeps main's settings", show(g))
		case !gok:
			fail("is unset where the main branch sets %s: keep it", show(m))
		case thresholds[linter][k]:
			if bound(g) > bound(m) {
				fail("is %s, above the main branch's %s: thresholds only move down", show(g), show(m))
			}
		default:
			if why := looser(k, g, m); why != "" {
				fail("is %s where the main branch sets %s: %s", show(g), show(m), why)
			}
		}
	}
	return failed
}

// sortedKeys is m's keys in order.
func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// bound reads a threshold, a value of zero or below (the bound off) as the
// loosest; an unreadable one is the loosest too.
func bound(v any) float64 {
	n, ok := v.(json.Number)
	if !ok {
		return inf
	}
	f, err := n.Float64()
	if err != nil || f <= 0 {
		return inf
	}
	return f
}

const inf = 1e308

// looser says why setting k's value got is looser than main's m, or "". In a
// list, entries whose key names an exclusion (exclude…, ignore…) or that
// start with "-" (a disabled check) may only be removed, and other entries
// only added; anything else must equal main's.
func looser(k string, got, m any) string {
	gl, gok := stringList(got)
	ml, mok := stringList(m)
	if !gok || !mok {
		if reflect.DeepEqual(got, m) {
			return ""
		}
		return "a setting other than a threshold or a list stays main's"
	}
	excluding := strings.HasPrefix(k, "exclude") || strings.HasPrefix(k, "ignore")
	for _, v := range gl {
		if (excluding || strings.HasPrefix(v, "-")) && !slices.Contains(ml, v) {
			return "it adds " + v + ": exclusions only shrink"
		}
	}
	for _, v := range ml {
		if !excluding && !strings.HasPrefix(v, "-") && !slices.Contains(gl, v) {
			return "it drops " + v + ": enabled checks only grow"
		}
	}
	return ""
}

// stringList reads v as a list of strings.
func stringList(v any) ([]string, bool) {
	l, ok := v.([]any)
	if !ok {
		return nil, false
	}
	out := make([]string, 0, len(l))
	for _, e := range l {
		s, ok := e.(string)
		if !ok {
			return nil, false
		}
		out = append(out, s)
	}
	return out, true
}
