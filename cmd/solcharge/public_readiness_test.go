package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

func readRepoFile(t *testing.T, rel ...string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(append([]string{"..", ".."}, rel...)...))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

var outcomeLabels = []string{"accepted", "accepted in part", "reframed", "declined", "already covered", "needs information"}

// REQ-USER-REPORT-001.C1, REQ-USER-REPORT-001.C3: a report form exists for a
// problem, a request and a question; blank issues are off; each form asks only
// the named fields in user terms, requires about four at most, offers the area as
// a dropdown in user language, warns against site identifiers and links the
// private security route; the problem form asks how to reproduce it. Each form
// asks the area, optionally.
func TestReportFormsAskForTheNeedInUserTermsAndLinkThePrivateRoute(t *testing.T) {
	var cfg struct {
		Blank *bool `yaml:"blank_issues_enabled"`
		Links []struct {
			URL string `yaml:"url"`
		} `yaml:"contact_links"`
	}
	if err := yaml.Unmarshal([]byte(readRepoFile(t, ".github", "ISSUE_TEMPLATE", "config.yml")), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Blank == nil || *cfg.Blank || len(cfg.Links) != 1 || !strings.HasSuffix(cfg.Links[0].URL, "/security/advisories/new") {
		t.Errorf("config: blank issues must be off with the private route linked: %+v", cfg)
	}
	allowed := []string{"goal", "happened", "reproduce", "blocked", "question", "impact", "area", "version", "device", "suggestion", "excerpt"}
	areas := []string{"Sharing solar between loads", "EV charging", "Hot water", "Setup and commissioning",
		"Home-automation and broker", "Configuration", "Installing and releases", "Something else"}
	graphWords := regexp.MustCompile(`(?i:\b(requirement|criterion|criteria|obligation|decision|roadmap|epic|graph)\b)|\b[A-Z]{2,4}-[A-Z0-9-]+\b`)
	for _, f := range []struct {
		file, kind string
		mustAsk    []string
	}{
		{"problem.yml", "problem", []string{"goal", "happened", "reproduce", "impact"}},
		{"request.yml", "request", []string{"goal", "blocked", "impact"}},
		{"question.yml", "question", []string{"goal", "question"}},
	} {
		raw := readRepoFile(t, ".github", "ISSUE_TEMPLATE", f.file)
		var form struct {
			Labels []string `yaml:"labels"`
			Body   []struct {
				Type       string `yaml:"type"`
				ID         string `yaml:"id"`
				Attributes struct {
					Label       string   `yaml:"label"`
					Description string   `yaml:"description"`
					Placeholder string   `yaml:"placeholder"`
					Value       string   `yaml:"value"`
					Options     []string `yaml:"options"`
				} `yaml:"attributes"`
				Validations struct {
					Required bool `yaml:"required"`
				} `yaml:"validations"`
			} `yaml:"body"`
		}
		if err := yaml.Unmarshal([]byte(raw), &form); err != nil {
			t.Fatalf("%s: %v", f.file, err)
		}
		if !slices.Equal(form.Labels, []string{f.kind}) {
			t.Errorf("%s: labels %v, want its kind label", f.file, form.Labels)
		}
		required, asked := 0, []string{}
		warned, linked := false, false
		for _, b := range form.Body {
			if b.Type == "markdown" {
				warned = strings.Contains(b.Attributes.Value, "addresses, hostnames, serial numbers, credentials")
				linked = strings.Contains(b.Attributes.Value, "/security/advisories/new")
				continue
			}
			if !slices.Contains(allowed, b.ID) {
				t.Errorf("%s: asks %q, which is not a field of the brief", f.file, b.ID)
			}
			if graphWords.MatchString(b.Attributes.Label) {
				t.Errorf("%s: label %q uses the graph's terms", f.file, b.Attributes.Label)
			}
			for _, text := range append([]string{b.Attributes.Description, b.Attributes.Placeholder}, b.Attributes.Options...) {
				if graphWords.MatchString(text) {
					t.Errorf("%s: field %q text %q uses the graph's terms", f.file, b.ID, text)
				}
			}
			asked = append(asked, b.ID)
			if b.Validations.Required {
				required++
			}
		}
		for _, p := range areaFieldProblems(raw, areas) {
			t.Errorf("%s: %s", f.file, p)
		}
		for _, id := range f.mustAsk {
			if !slices.Contains(asked, id) {
				t.Errorf("%s: does not ask %q", f.file, id)
			}
		}
		if required != len(f.mustAsk) || required > 4 {
			t.Errorf("%s: %d required fields, want %d (about four at most)", f.file, required, len(f.mustAsk))
		}
		if !warned || !linked {
			t.Errorf("%s: warns against site identifiers %v, links the private route %v", f.file, warned, linked)
		}
		if f.kind != "problem" && strings.Contains(raw, "id: reproduce") {
			t.Errorf("%s: only a problem asks how to reproduce it", f.file)
		}
	}
}

// REQ-USER-REPORT-001.C3: the security policy names private vulnerability reporting
// as the route, and the code owners name the maintainer for every path without a
// required review.
func TestSecurityPolicyAndCodeOwnersNameTheRouteAndTheMaintainer(t *testing.T) {
	sec := readRepoFile(t, ".github", "SECURITY.md")
	if !strings.Contains(sec, "private vulnerability reporting") || !strings.Contains(sec, "/security/advisories/new") {
		t.Error("SECURITY.md does not name private vulnerability reporting and its route")
	}
	owners := regexp.MustCompile(`(?m)^\*\s+@\S+\s*$`)
	if !owners.MatchString(readRepoFile(t, ".github", "CODEOWNERS")) {
		t.Error("CODEOWNERS does not name an owner for every path")
	}
}

// REQ-USER-REPORT-001.C1: the licence is the standard Apache-2.0 text, and the README
// tells a stranger what the system does, its status, the safety and no-warranty
// note, how to build and test with the Go toolchain alone, how to report, what each
// outcome label means and that pull requests are not accepted; it lists no graph
// node and names no step of a site.
func TestLicenceAndReadmeAreWrittenForAStranger(t *testing.T) {
	lic := readRepoFile(t, "LICENSE")
	for _, s := range []string{"Apache License", "Version 2.0, January 2004", "TERMS AND CONDITIONS FOR USE, REPRODUCTION, AND DISTRIBUTION",
		"Disclaimer of Warranty", "Limitation of Liability", "END OF TERMS AND CONDITIONS"} {
		if !strings.Contains(lic, s) {
			t.Errorf("LICENSE lacks %q", s)
		}
	}
	readme := readRepoFile(t, "README.md")
	for _, s := range []string{"## Status", "## Safety and no warranty", "no warranty and no liability", "Apache License 2.0",
		"## Build and test", "go test -short ./...", "## Reporting", "SECURITY.md", "Pull requests are not accepted yet"} {
		if !strings.Contains(readme, s) {
			t.Errorf("README lacks %q", s)
		}
	}
	for _, l := range outcomeLabels {
		if !strings.Contains(readme, "**"+l+"**") {
			t.Errorf("README does not explain the outcome %q", l)
		}
	}
	if m := regexp.MustCompile(`\b(REQ|OBL|JRN|DEC|DEF|TSK|SOL|DEL|RM|PER)-[A-Z0-9-]+`).FindString(readme); m != "" {
		t.Errorf("README lists a graph node: %s", m)
	}
}

// REQ-USER-REPORT-001.C2: the triage skill is repo-owned and named in AGENTS.md, carries
// every outcome label, separates judging from authoring, and cites no work item.
func TestTriageSkillCarriesTheOutcomesAndTheJudgement(t *testing.T) {
	skill := readRepoFile(t, ".claude", "skills", "repo-report-triage", "SKILL.md")
	for _, l := range outcomeLabels {
		if !strings.Contains(skill, "`"+l+"`") {
			t.Errorf("the skill lacks the label %q", l)
		}
	}
	for _, s := range []string{"## Part A", "## Part B", "needs information", "value", "altitude", "maintenance lane", "owner", "DEC-PUBLIC-REPO-TAKES-REPORTS-NOT-PULL-REQUESTS"} {
		if !strings.Contains(skill, s) {
			t.Errorf("the skill lacks %q", s)
		}
	}
	if m := regexp.MustCompile(`\b(TSK|SOL|RM)-[A-Z0-9-]+`).FindString(skill); m != "" {
		t.Errorf("the skill cites a work item: %s", m)
	}
	agents := readRepoFile(t, "AGENTS.md")
	if !strings.Contains(agents, "/repo-report-triage") || strings.Contains(agents, "/usage-issue-triage") {
		t.Error("AGENTS.md must name repo-report-triage in place of usage-issue-triage")
	}
}

// REQ-USER-REPORT-001.C2: the skill states its routing once, as one outcome table in
// which every outcome has a row, the owner row is checked before decline, and a
// reframed need authors like an accepted one; the maintainer's answer is awaited.
func TestTriageSkillRoutesEveryOutcomeThroughOneTable(t *testing.T) {
	skill := readRepoFile(t, ".claude", "skills", "repo-report-triage", "SKILL.md")
	rows := map[string]string{}
	for _, line := range strings.Split(skill, "\n") {
		if !strings.HasPrefix(line, "| ") {
			continue
		}
		cells := strings.Split(strings.Trim(line, "| "), " | ")
		if len(cells) == 6 {
			rows[strings.Trim(cells[0], "` ")] = line
		}
	}
	for _, o := range append([]string{"owner"}, outcomeLabels...) {
		if rows[o] == "" {
			t.Errorf("the outcome table has no row for %q", o)
		}
	}
	if r := rows["reframed"]; !strings.Contains(r, "Yes") {
		t.Errorf("the reframed row must author: %s", r)
	}
	if r := rows["owner"]; !strings.Contains(r, "No.") || !strings.Contains(r, "Open") {
		t.Errorf("the owner row must author nothing and stay open: %s", r)
	}
	for _, o := range []string{"needs information"} {
		if !strings.Contains(rows[o], "| Open |") {
			t.Errorf("%q must stay open", o)
		}
	}
	owner := strings.Index(skill, "7a. Owner first")
	decline := strings.Index(skill, "7b.")
	if owner < 0 || decline < 0 || owner > decline {
		t.Error("the owner route must be checked before any decline")
	}
	if !strings.Contains(skill, "stop and wait for the maintainer's answer") {
		t.Error("the skill must wait for the maintainer before authoring or closing")
	}
	if !strings.Contains(skill, "continue at step 9 exactly as an accepted need does") {
		t.Error("a reframed need must continue to authoring")
	}
	if !strings.Contains(skill, "the outcome is `already covered` and the answer is the closing comment") {
		t.Error("an answered question must map to already covered")
	}
}

// areaFieldProblems judges one form's text on the area field: asked, a dropdown,
// offering exactly the named areas, and optional.
func areaFieldProblems(raw string, areas []string) []string {
	var form struct {
		Body []struct {
			Type       string `yaml:"type"`
			ID         string `yaml:"id"`
			Attributes struct {
				Options []string `yaml:"options"`
			} `yaml:"attributes"`
			Validations struct {
				Required bool `yaml:"required"`
			} `yaml:"validations"`
		} `yaml:"body"`
	}
	if err := yaml.Unmarshal([]byte(raw), &form); err != nil {
		return []string{"unreadable: " + err.Error()}
	}
	for _, b := range form.Body {
		if b.ID != "area" {
			continue
		}
		var p []string
		if b.Type != "dropdown" {
			p = append(p, fmt.Sprintf("area is a %q, want a dropdown", b.Type))
		}
		if !slices.Equal(b.Attributes.Options, areas) {
			p = append(p, fmt.Sprintf("area options %v", b.Attributes.Options))
		}
		if b.Validations.Required {
			p = append(p, "area is required, want optional")
		}
		return p
	}
	return []string{"does not ask the area"}
}

// REQ-USER-REPORT-001.C1: the area judgement refuses a form that drops the area, asks
// it as free text, or alters the offered areas.
func TestAreaFieldJudgementRefusesMutatedForms(t *testing.T) {
	areas := []string{"A one", "B two"}
	form := func(field string) string {
		return "body:\n  - type: textarea\n    id: goal\n" + field
	}
	drop := func(typ, opts, extra string) string {
		return form("  - type: " + typ + "\n    id: area\n    attributes:\n      options:\n" + opts + extra)
	}
	both := "        - A one\n        - B two\n"
	if p := areaFieldProblems(drop("dropdown", both, ""), areas); len(p) != 0 {
		t.Fatalf("canonical form refused: %v", p)
	}
	for name, raw := range map[string]string{
		"no area":        form(""),
		"area as input":  drop("input", both, ""),
		"area as text":   drop("textarea", both, ""),
		"option removed": drop("dropdown", "        - A one\n", ""),
		"option renamed": drop("dropdown", "        - A one\n        - B too\n", ""),
		"area required":  drop("dropdown", both, "    validations:\n      required: true\n"),
	} {
		if len(areaFieldProblems(raw, areas)) == 0 {
			t.Errorf("%s: accepted", name)
		}
	}
}
