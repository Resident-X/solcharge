package profiledev_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/load"
)

// inAmps is the fixture whose widget is commanded in amps (whole amps), so a
// voltage changes the level a wanted power turns into; on a load commanded in
// watts it never does.
func inAmps(t *testing.T) *rig {
	t.Helper()
	r := newRig(t,
		edit{"widget.yaml", "  unit: W\n  min: 1000\n  max: 5000\n  resolution: 100\n", "  unit: A\n  min: 6\n  max: 25\n  resolution: 1\n"},
		edit{"widget.yaml", "    max_level: 1000\n", "    max_level: 6\n"})
	r.healthy()
	r.prime("wa")
	r.deliver("dev/a/", "0")
	return r
}

// levelFor is the level the load is passed for 3000 W wanted, with the
// voltage topic as it now stands.
func levelFor(r *rig) float64 {
	r.t.Helper()
	return r.pass("wa", load.Command{Kind: load.Level, W: 3000}).Level()
}

// REQ-DEVICE-PROFILE-001.C5: a load commanded in amps whose voltage is missing
// is controlled at the variant's nominal volts; a readable voltage of another
// value, each edge of the variant's range included, is used as reported; a
// voltage outside the range is missing and reported.
func TestAMissingVoltageControlsAnAmpsLoadAtNominal(t *testing.T) {
	// 3000 W at 230 V (nominal) is 13.04 A, 13 A in whole amps.
	const atNominal = 13
	for _, tc := range []struct {
		name, volts string
		want        float64
		missing     bool
		absent      bool // no voltage message is ever published
	}{
		// An absent voltage is by design not reported until it arrives; only the level is asserted.
		{name: "never arrives", want: atNominal, missing: false, absent: true},
		{"unreadable", "abc", atNominal, true, false},
		{"empty", "", atNominal, true, false},
		{"just above the range", "255.5", atNominal, true, false},
		{"just below the range", "199.5", atNominal, true, false},
		{"nominal", "230", atNominal, false, false},
		{"other readable value", "210", 14, false, false}, // 3000/210 = 14.29
		{"top edge", "255", 11, false, false},             // 3000/255 = 11.76
		{"bottom edge", "200", 15, false, false},          // 3000/200 = 15
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := inAmps(t)
			if !tc.absent {
				r.msg("dev/a/volts", tc.volts)
			}
			r.bus.forget()
			if got := levelFor(r); got != tc.want {
				t.Errorf("voltage %q: the load is commanded %v A, want %v A", tc.volts, got, tc.want)
			}
			if got := r.bus.levels("dev/a/set"); len(got) == 0 || got[len(got)-1] != fmt.Sprintf(`{"level":%v}`, tc.want) {
				t.Errorf("voltage %q: the device was sent %v, want %v A", tc.volts, got, tc.want)
			}
			if _, miss := has(r.report("wa"), load.MissingValue); miss != tc.missing {
				t.Errorf("voltage %q: reported missing is %v, want %v", tc.volts, miss, tc.missing)
			}
		})
	}
}

// REQ-DEVICE-PROFILE-001.C5: a voltage older than the freshness bound of the
// draw it arrives with (25 s) falls back to nominal; one a second younger is
// used as reported.
func TestAVoltageOlderThanTheDrawsFreshnessBoundFallsBackToNominal(t *testing.T) {
	for _, tc := range []struct {
		name string
		age  time.Duration
		want float64
	}{
		{"just inside the bound", 24 * time.Second, 15},
		{"at the bound", 25 * time.Second, 13},
		{"past the bound", 26 * time.Second, 13},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := inAmps(t)
			r.msg("dev/a/volts", "200")
			// Only the draw is resent as time passes, so the voltage ages.
			for i := time.Duration(0); i < tc.age; i += time.Second {
				r.advance(time.Second)
				r.msg("dev/a/power", `{"p":0}`)
			}
			if got := levelFor(r); got != tc.want {
				t.Errorf("a voltage %v old: the load is commanded %v A, want %v A", tc.age, got, tc.want)
			}
		})
	}
}
