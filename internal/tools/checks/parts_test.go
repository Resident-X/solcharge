package main

import (
	"bytes"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
)

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the full run's runs cover every package
// once, and the parts of the program package are exact complements built from
// one list: each test name, listed, added or renamed, is run by exactly one
// part. A module without that package runs as one.
func TestFullRunPartsRunEveryTestOnce(t *testing.T) {
	const a, split = mod + "/internal/a", mod + "/" + splitPackage
	all := fullTestArgs(20 * time.Minute)
	flags := all[:len(all)-1]

	runs := fullRuns(mod, []string{a, split, mod}, 20*time.Minute)
	var parts []testRun
	for _, r := range runs {
		if !slices.Equal(r.args[:len(flags)], flags) {
			t.Errorf("a run does not take the full run's flags and limit: %v", r.args)
		}
		if r.label == "" {
			if got := r.args[len(flags):]; !slices.Equal(got, []string{a, mod}) {
				t.Errorf("the run of the other packages runs %v", got)
			}
			continue
		}
		parts = append(parts, r)
	}
	if len(runs) != len(splitTests)+2 || len(parts) != len(splitTests)+1 {
		t.Fatalf("runs: %+v", runs)
	}
	names := []string{"TestOther", "TestAddedLater", "ExampleThing", "FuzzThing"}
	for _, s := range splitTests {
		// each listed test, and names that only nearly match it
		for _, test := range s.tests {
			names = append(names, test, test+"Renamed", "X"+test, test[:len(test)-1])
		}
	}
	for _, name := range names {
		var ran []string
		for _, p := range parts {
			rest := p.args[len(flags):]
			if len(rest) != 3 || rest[2] != split {
				t.Fatalf("part %s runs %v", p.label, rest)
			}
			matched := regexp.MustCompile(rest[1]).MatchString(name)
			if rest[0] == "-run" && matched || rest[0] == "-skip" && !matched {
				ran = append(ran, p.label)
			}
		}
		want := "[" + restPart + "]"
		for _, s := range splitTests {
			if slices.Contains(s.tests, name) {
				want = "[" + s.part + "]"
			}
		}
		if !slices.Equal(ran, []string{want}) {
			t.Errorf("%s runs in %v, want %s alone", name, ran, want)
		}
	}

	for _, near := range [][]string{{a, mod}, {a, split + "x", split + "/sub"}} {
		if got := fullRuns(mod, near, 20*time.Minute); len(got) != 1 || got[0].label != "" || !slices.Equal(got[0].args, all) {
			t.Errorf("a module without the split package (%v): %+v", near, got)
		}
	}
	if got := fullRuns(mod, []string{split}, 20*time.Minute); len(got) != len(splitTests)+1 {
		t.Errorf("a module of the split package alone: %+v", got)
	}
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: each test given a part of its own is one
// the program package has, so a rename does not quietly put it back with the
// rest.
func TestEachPartsTestExists(t *testing.T) {
	files, err := filepath.Glob("../../../" + splitPackage + "/*_test.go")
	if err != nil || len(files) == 0 {
		t.Fatalf("no test files: %v", err)
	}
	var src strings.Builder
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		src.Write(b)
	}
	for _, s := range splitTests {
		for _, test := range s.tests {
			if !strings.Contains(src.String(), "\nfunc "+test+"(t *testing.T)") {
				t.Errorf("part %s: %s has no test %s", s.part, splitPackage, test)
			}
		}
	}
}

// PER-MAINTAINER-001.C5: a failure of the same package outside any test, in
// two parts, is two failures, each with its own output, in the run's lines and
// the daily result, and each part's time names it.
func TestPackageFailuresOfTwoPartsAreBothKept(t *testing.T) {
	var res Results
	for _, label := range []string{"[one]", "[two]"} {
		o, err := parsePart(jsonl(ev("output", "", "broke "+label+"\n"), ev("fail", "", "")), mod, label)
		if err != nil {
			t.Fatal(err)
		}
		res.add(o)
	}
	want := []string{"internal/a[one] (package failed)", "internal/a[two] (package failed)"}
	if !slices.Equal(res.Failed, want) {
		t.Fatalf("failed %q, want %q", res.Failed, want)
	}
	if res.Output[want[0]] != "broke [one]\n" || res.Output[want[1]] != "broke [two]\n" {
		t.Errorf("outputs %q", res.Output)
	}
	log := strings.Join(FailureLines("linux/amd64", res.Failed), "\n")
	if got := FailuresInLog(log); !slices.Equal(got, []string{"linux/amd64 " + want[0], "linux/amd64 " + want[1]}) {
		t.Errorf("the daily result reads %q", got)
	}
	var w bytes.Buffer
	packageTimes(&w, res, time.Minute)
	for _, p := range []string{"time: package internal/a[one] took 2s", "time: package internal/a[two] took 2s"} {
		if !strings.Contains(w.String(), p) {
			t.Errorf("missing %q in\n%s", p, w.String())
		}
	}
}
