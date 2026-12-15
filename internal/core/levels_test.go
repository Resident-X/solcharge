package core_test

import (
	"math"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/core"
)

// DEC-CORE-PER-KIND-CONTROLLER: a hostile caller holding only the exported
// API cannot get a command an on/off load cannot be given past the one check:
// a level, a negative or non-numeric level, or one above the limit is off.
func TestExportedConstructorsCannotBuildACommandAnOnOffLoadCanBeGiven(t *testing.T) {
	l := core.Levels{Kind: core.KindOnOff, OnW: 2300}
	off := l.OnOff(false)
	for name, c := range map[string]core.Command{
		"a level":           core.Level(2300),
		"a negative level":  core.Level(-5),
		"a NaN level":       core.Level(math.NaN()),
		"an infinite level": core.Level(math.Inf(1)),
	} {
		if got := l.Settle(c, math.Inf(1)); got != off {
			t.Errorf("%s settled to %+v, want off", name, got)
		}
	}
	if got := l.Settle(l.OnOff(true), 2000); got != off {
		t.Errorf("on at its draw under a limit of 2000 W settled to %+v, want off", got)
	}
	if got := (core.Levels{Kind: core.KindOnOff, OnW: math.NaN()}).OnOff(true); got != off && got.W() != 0 {
		t.Errorf("an on/off command at an on draw of NaN is %+v, want off", got)
	}
	if got := l.Settle(core.Hold(2300), 2000); !got.Keep() || got.W() != 0 {
		t.Errorf("a hold under the limit settled to %+v, want a hold at off, never a stop", got)
	}
}

// DEC-CORE-PER-KIND-CONTROLLER: a controller's command and hold are called in
// one place only, the shared helpers that apply the one check, so none reaches
// the decision unchecked.
func TestControllerCommandsAreBuiltOnlyThroughTheCheck(t *testing.T) {
	call := regexp.MustCompile(`\b(t\.k|k)\.(command|hold)\(`)
	files, _ := filepath.Glob("*.go")
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if call.MatchString(line) && !strings.Contains(line, "func issue") && !strings.Contains(line, "func commandAt") &&
				!strings.Contains(line, "func holdAt") {
				t.Errorf("%s:%d calls a controller's command or hold outside the one check: %s", f, i+1, strings.TrimSpace(line))
			}
		}
	}
}
