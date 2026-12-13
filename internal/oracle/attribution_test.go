package oracle

import (
	"go/ast"
	"go/parser"
	"go/token"
	"slices"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/parity"
)

// Divergence keys of DEC-PREDECESSOR-DIVERGENCES that the attribution map
// cites.
const (
	highest       = "cut-counts-load-at-its-highest"
	persisted     = "persistence-over-measurements"
	afterResponse = "evidence-after-response-time"
	withinSpell   = "floor-hold-import-within-spell"
	usualExcess   = "cut-counts-usual-excess"
	runBreaks     = "surplus-run-breaks-at-change"
	paired        = "site-reading-waits-for-load-reading"
	cycling       = "cycling-from-cuts-alone"
)

// attribution assigns each way a tick of a recorded day can differ to the
// divergence of DEC-PREDECESSOR-DIVERGENCES it rests on. Every divergence it
// cites must be listed, as for exclusions. Each entry names one mechanism;
// the hold reasons are the predecessor's own Hold values, taken from its
// code, so none can name a hold the predecessor does not give
// (DEC-REBUILD-WITH-PREDECESSOR-PARITY); spans is whether the predecessor's
// run of surplus evidence starts before its own latest change, and Measured
// is the three-state parity.MeasuredRun, parity.RunAny where the mechanism
// does not depend on it, declared in the entry itself. No entry whose hold
// means the predecessor did not rise names a state. The replay judges every
// differing tick against these entries, and an entry that matched no
// differing tick over a full replay fails it.
var attribution = map[parity.Difference]string{
	// The core counts the load at the most it can have drawn when the site
	// measurement was taken, so a measurement taken while the predecessor's
	// last cut took effect is not cut again for import that cut already
	// meets, and the load counts at the higher of its readings around the
	// measurement. The predecessor paired it with the load's latest, already
	// reduced, reading and cut below the export margin, to its floor where
	// that is below it.
	{Binding: core.BindingImportCut, Direction: parity.Above, Hold: string(HoldCut), Measured: parity.RunAny}:        highest,
	{Binding: core.BindingUnconfirmed, Direction: parity.Above, Hold: string(HoldCut), Measured: parity.RunAny}:      highest,
	{Binding: core.BindingUnconfirmed, Direction: parity.Above, Hold: string(HoldFloorDip), Measured: parity.RunAny}: highest,

	// A load reading taken before the response time of the predecessor's
	// last cut had passed counts, for a later site measurement, at the
	// commands then in force at the decision's voltage; the reading was taken
	// at a higher voltage, so the core cuts a step deeper, to the export
	// margin, where the predecessor counted the reading and left import just
	// above it. Re-anchored to the predecessor's command, the core cuts again
	// on the same site measurement while the predecessor waits to confirm.
	{Binding: core.BindingImportCut, Direction: parity.Below, Hold: string(HoldCut), Measured: parity.RunAny}:     usualExcess,
	{Binding: core.BindingImportCut, Direction: parity.Below, Hold: string(HoldConfirm), Measured: parity.RunAny}: usualExcess,

	// The predecessor's own cycling-load rule held it below the level before
	// a drop the core recognised no cycle in, or below the core's own hold
	// through a cycle; and where the core recognised a cycle from its cuts,
	// it held through it while the predecessor rose.
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Above, Hold: string(HoldCycle), Measured: parity.RunAny}:            cycling,
	{Binding: core.BindingHysteresis, Direction: parity.Above, Hold: string(HoldCycle), Measured: parity.RunAny}:                    cycling,
	{Binding: core.BindingLatest, Direction: parity.Above, Hold: string(HoldCycle), Measured: parity.RunAny}:                        cycling,
	{Binding: core.BindingCycling, Direction: parity.Above, Hold: string(HoldCycle), Measured: parity.RunAny}:                       cycling,
	{Binding: core.BindingCycling, Direction: parity.Below, Hold: string(HoldEvidence), Measured: parity.RunAny}:                    cycling,
	{Binding: core.BindingCycling, Direction: parity.Below, Hold: string(HoldEvidence), SpansChange: true, Measured: parity.RunAny}: cycling,
	{Binding: core.BindingCycling, Direction: parity.Below, Hold: string(HoldHyst), Measured: parity.RunAny}:                        cycling,
	{Binding: core.BindingCycling, Direction: parity.Below, Hold: string(HoldHyst), SpansChange: true, Measured: parity.RunAny}:     cycling,
	{Binding: core.BindingCycling, Direction: parity.Below, Hold: string(HoldGap), Measured: parity.RunAny}:                         cycling,
	{Binding: core.BindingCycling, Direction: parity.Below, Hold: string(HoldGap), SpansChange: true, Measured: parity.RunAny}:      cycling,

	// After a change, the core counts the site measurements taken once the
	// load's response time has passed; the predecessor set them aside until a
	// load reading after its settle allowance had arrived, holding for
	// confirmation or for evidence it had not yet counted, so the core rose
	// sooner (where it also held below a cycle it recognised, by that hold).
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Above, Hold: string(HoldEvidence), Measured: parity.RunAny}:                   afterResponse,
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Above, Hold: string(HoldConfirm), SpansChange: true, Measured: parity.RunAny}: afterResponse,
	{Binding: core.BindingHysteresis, Direction: parity.Above, Hold: string(HoldEvidence), Measured: parity.RunAny}:                           afterResponse,
	{Binding: core.BindingHysteresis, Direction: parity.Above, Hold: string(HoldConfirm), SpansChange: true, Measured: parity.RunAny}:         afterResponse,
	{Binding: core.BindingLatest, Direction: parity.Above, Hold: string(HoldEvidence), Measured: parity.RunAny}:                               afterResponse,
	{Binding: core.BindingLatest, Direction: parity.Above, Hold: string(HoldEvidence), SpansChange: true, Measured: parity.RunAny}:            afterResponse,
	{Binding: core.BindingCycling, Direction: parity.Above, Hold: string(HoldEvidence), Measured: parity.RunAny}:                              afterResponse,

	// The predecessor rose on a run of surplus evidence that starts before
	// its own latest change, bridging the site measurements it set aside
	// while that change took effect; the core's run ends at a measurement
	// taken mid-change, so it rose later, on surplus measured since.
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldEvidence), SpansChange: true, Measured: parity.RunMetNeed}: runBreaks,
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldGap), SpansChange: true, Measured: parity.RunMetNeed}:      runBreaks,
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldHyst), SpansChange: true, Measured: parity.RunMetNeed}:     runBreaks,

	// A start rests on surplus persisted from the first to the latest site
	// measurement showing it; the predecessor counted from the decision that
	// first saw it to the current one, so it started a measurement interval
	// earlier, or, held by its start delay, later.
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldStart), Measured: parity.RunAny}: persisted,
	{Binding: core.BindingHysteresis, Direction: parity.Above, Hold: string(HoldStartDelay), Measured: parity.RunAny}:    persisted,
	// Where its measured run was short of its need, it rose only by counting
	// time on to the decision, so the core's run of measured surplus rose later.
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldEvidence), Measured: parity.RunFellShort}: persisted,
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldGap), Measured: parity.RunFellShort}:      persisted,
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldHyst), Measured: parity.RunFellShort}:     persisted,

	// The floor hold counts the import of its spell only; the predecessor
	// also counted the decision interval before it and stopped a decision
	// earlier.
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Above, Hold: string(HoldBelowFloor), Measured: parity.RunAny}: withinSpell,

	// A site measurement is used for a start or rise only once the load has
	// been measured after it, the load counted at the lower of its
	// measurements either side, where the predecessor paired the latest of
	// each: the core waits for the load's reading, or rises a step less at the
	// edge of the hysteresis.
	{Binding: core.BindingAwaitingLoadReading, Direction: parity.Below, Hold: string(HoldStart), Measured: parity.RunAny}:       paired,
	{Binding: core.BindingHysteresis, Direction: parity.Below, Hold: string(HoldGap), Measured: parity.RunAny}:                  paired,
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldEvidence), Measured: parity.RunMetNeed}: paired,
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldGap), Measured: parity.RunMetNeed}:      paired,
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldHyst), Measured: parity.RunMetNeed}:     paired,
}

// recordedDays is the harness the recorded-day replay uses: its registry holds
// the replay alone, judged tick by tick through the attribution map, and the
// core is re-anchored at every tick to the command the load follows (see
// parity.Harness.Follow).
var recordedDays = &parity.Harness{
	Registry:    map[string]parity.Entry{parity.RecordedDayTest: {Status: parity.Attributed}},
	Listed:      parity.ListedDivergences,
	Attribution: attribution,
	Follow:      true,
}

// PER-MAINTAINER-001.C2, DEC-PREDECESSOR-DIVERGENCES: every entry of the
// attribution map the recorded-day replay judges by cites a divergence
// DEC-PREDECESSOR-DIVERGENCES lists, keyed by a binding constraint the core
// names, a direction and a hold reason of the predecessor's, so the map is
// checked without recorded days (SOL-CORE-RECORDED-DAY-PARITY.C1).
func TestAttributionCitesListedDivergences(t *testing.T) {
	listed, err := parity.ListedDivergences()
	if err != nil {
		t.Fatal(err)
	}
	if len(attribution) == 0 || recordedDays.Attribution == nil {
		t.Fatal("the recorded-day replay judges by no attribution map")
	}
	for d, key := range attribution {
		if !listed[key] {
			t.Errorf("%+v cites divergence %q, which DEC-PREDECESSOR-DIVERGENCES does not list", d, key)
		}
		if !slices.Contains(core.Bindings(), d.Binding) || (d.Direction != parity.Above && d.Direction != parity.Below) || d.Hold == "" {
			t.Errorf("%+v is not a binding constraint, a direction and a hold reason", d)
		}
	}
}

// PER-MAINTAINER-001.C2, DEC-REBUILD-WITH-PREDECESSOR-PARITY: the attribution
// map's hold reasons are taken from the predecessor's own Hold values, not
// typed as strings: every entry's Hold is the conversion of a Hold constant
// the predecessor's code declares (SOL-MAINT-PARITY-REGISTRY-ONE-RULE.C4).
func TestAttributionHoldsAreThePredecessorsOwn(t *testing.T) {
	fset := token.NewFileSet()
	holds := map[string]bool{} // the Hold constants the predecessor declares
	pred, err := parser.ParseFile(fset, "attrib.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range pred.Decls {
		if g, ok := d.(*ast.GenDecl); ok && g.Tok == token.CONST {
			for _, sp := range g.Specs {
				for _, n := range sp.(*ast.ValueSpec).Names {
					if strings.HasPrefix(n.Name, "Hold") {
						holds[n.Name] = true
					}
				}
			}
		}
	}
	if len(holds) == 0 {
		t.Fatal("attrib.go declares no Hold constants")
	}
	f, err := parser.ParseFile(fset, "attribution_test.go", nil, 0)
	if err != nil {
		t.Fatal(err)
	}
	entries := 0
	ast.Inspect(f, func(n ast.Node) bool {
		v, ok := n.(*ast.ValueSpec)
		if !ok || len(v.Names) != 1 || v.Names[0].Name != "attribution" {
			return true
		}
		for _, elt := range v.Values[0].(*ast.CompositeLit).Elts {
			kv := elt.(*ast.KeyValueExpr)
			entries++
			hold := "no Hold"
			for _, f := range kv.Key.(*ast.CompositeLit).Elts {
				if f := f.(*ast.KeyValueExpr); f.Key.(*ast.Ident).Name == "Hold" {
					hold = "a Hold that is not a predecessor Hold constant"
					if c, ok := f.Value.(*ast.CallExpr); ok && len(c.Args) == 1 {
						if fn, ok := c.Fun.(*ast.Ident); ok && fn.Name == "string" {
							if a, ok := c.Args[0].(*ast.Ident); ok && holds[a.Name] {
								hold = ""
							}
						}
					}
				}
			}
			if hold != "" {
				t.Errorf("attribution entry at %s has %s", fset.Position(kv.Pos()), hold)
			}
		}
		return false
	})
	if entries != len(attribution) || entries == 0 {
		t.Fatalf("read %d attribution entries from attribution_test.go, the map holds %d", entries, len(attribution))
	}
}

// PER-MAINTAINER-001.C2: the map declares the measured-run part in each
// entry, so which entries ignore it is pinned here: the persistence entries
// on an evidence, gap or hysteresis hold require a short run, the pairing
// and run-break entries a run that met its need, and every other entry, those
// whose hold means the predecessor did not rise among them, declares it a
// don't-care (SOL-CORE-RECORDED-DAY-PARITY.C1).
func TestAttributionDeclaresMeasuredRun(t *testing.T) {
	rises := map[string]bool{string(HoldEvidence): true, string(HoldGap): true, string(HoldHyst): true}
	for d, key := range attribution {
		want := parity.RunAny
		switch {
		case key == persisted && rises[d.Hold] && d.Binding == core.BindingNoSustainedSurplus:
			want = parity.RunFellShort
		case (key == paired && d.Binding == core.BindingNoSustainedSurplus) || key == runBreaks:
			want = parity.RunMetNeed
		}
		if d.Measured != want {
			t.Errorf("%+v (%s): measured-run part %d, want %d", d, key, d.Measured, want)
		}
		if d.Measured != parity.RunAny && !rises[d.Hold] {
			t.Errorf("%+v: hold %q does not mean the predecessor rose, yet the entry claims a measured-run state", d, d.Hold)
		}
	}
}
