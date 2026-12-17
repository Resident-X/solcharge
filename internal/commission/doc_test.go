package commission_test

import (
	"os"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/state"
)

// paths are the json paths of a type, a slice's elements as name[] and a
// map's values as <load>.
func paths(t reflect.Type, prefix string, out *[]string) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Map {
		switch t.Kind() {
		case reflect.Slice:
			prefix += "[]"
		case reflect.Map:
			prefix += ".<load>"
		}
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct || t.PkgPath() == "time" {
		return
	}
	for i := 0; i < t.NumField(); i++ {
		tag, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if tag == "" || tag == "-" {
			continue
		}
		p := prefix + "." + tag
		*out = append(*out, p)
		paths(t.Field(i).Type, p, out)
	}
}

// REQ-COMMISSIONING-CHECK-001.C5: the state file's documentation lists every
// field the code writes, and only those.
func TestStateDocumentationMatchesTheCode(t *testing.T) {
	var code []string
	paths(reflect.TypeOf(state.File{}), "", &code)
	paths(reflect.TypeOf(commission.Section{}), "sections.commissioning", &code)
	for i := range code {
		code[i] = strings.TrimPrefix(code[i], ".")
		code[i] = strings.Replace(code[i], "sections.commissioning.loads", "sections.commissioning.loads", 1)
	}
	code = append(code, "sections.commissioning")
	b, err := os.ReadFile("../../docs/STATE.md")
	if err != nil {
		t.Fatal(err)
	}
	var doc []string
	for _, m := range regexp.MustCompile("(?m)^\\| `([^`]+)` \\|").FindAllStringSubmatch(string(b), -1) {
		doc = append(doc, strings.Replace(m[1], "loads.<load>", "loads.<load>", 1))
	}
	// the code's map path is "loads.<load>" after "loads"; normalise both.
	norm := func(ps []string) []string {
		var o []string
		for _, p := range ps {
			o = append(o, strings.TrimPrefix(p, "."))
		}
		slices.Sort(o)
		return slices.Compact(o)
	}
	code, doc = norm(code), norm(doc)
	if len(code) < 40 {
		t.Fatalf("only %d fields found in the code", len(code))
	}
	for _, p := range code {
		if !slices.Contains(doc, p) {
			t.Errorf("the documentation does not describe the field %s", p)
		}
	}
	for _, p := range doc {
		if !slices.Contains(code, p) {
			t.Errorf("the documentation describes %s, which the code does not write", p)
		}
	}
	for _, k := range []string{commission.KindNotReady, commission.KindInterrupted, commission.KindSlowResponse, commission.KindCoarseResolution,
		commission.KindNoReading, commission.KindSiteDisagrees, commission.KindEnergyDisagrees, commission.KindFailSafe, commission.KindNoStep,
		commission.KindNotStopped, commission.KindRunState, commission.KindProgress, commission.KindProgressStuck} {
		if !strings.Contains(string(b), "`"+k+"`") {
			t.Errorf("the documentation does not list the finding kind %s", k)
		}
	}
}
