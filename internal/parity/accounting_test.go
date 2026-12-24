package parity

import (
	"strings"
	"testing"
	"time"
)

// energyTick is a tick on which the charger draws 3 kW against 3 kW of export,
// all of it solar, with the predecessor's cumulative energy after it.
func energyTick(i int, wh float64) Tick {
	k := tick(i, pause, 3000)
	k.Energy = &Energy{EnergyWh: wh, SolarWh: wh, ImportWh: 0, MaxInterval: time.Minute}
	return k
}

func runAccounting(entry Entry, whAt func(i int) float64) *fakeTest {
	h := &Harness{Registry: map[string]Entry{"TestSeeded": entry}, Listed: listed}
	ft := &fakeTest{name: "TestSeeded"}
	for i := 0; i < 6; i++ {
		h.Observe(ft, "site", energyTick(i, whAt(i)))
	}
	ft.end()
	return ft
}

// the predecessor's cumulative energy for 3 kW every 5 s
func agreeing(i int) float64 { return 3000 * 5.0 / 3600 * float64(i) }

var accountsEntry = Entry{Status: Excluded, Keys: []string{"grid-budget-dropped"}, Accounts: true}

// accountsExcluded rests its accounting differences on a listed divergence.
var accountsExcluded = Entry{Status: Compared, Accounts: true, AccountKeys: []string{"grid-budget-dropped"}}

func accountingFailures(ft *fakeTest) []string {
	var out []string
	for _, e := range ft.errs {
		if strings.Contains(e, "accounting differs") {
			out = append(out, e)
		}
	}
	return out
}

// REQ-INTENDED-IMPORT-001, DEC-REBUILD-WITH-PREDECESSOR-PARITY: the core's
// accounting is run on the same ticks, and where the predecessor's energy,
// solar and import totals equal it the test passes.
func TestHarnessAccountingPassesAgreeingTotals(t *testing.T) {
	ft := runAccounting(accountsEntry, agreeing)
	if f := accountingFailures(ft); len(f) != 0 {
		t.Fatalf("agreeing totals fail: %v", f)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a total that differs fails a test whose
// entry compares its accounting, whatever the entry's status for commands, and
// the report names the total, both values and the divergence it rests on.
func TestHarnessAccountingFailsADifferingTotal(t *testing.T) {
	ft := runAccounting(accountsEntry, func(i int) float64 { return agreeing(i) * 1.5 })
	f := accountingFailures(ft)
	if len(f) != 1 {
		t.Fatalf("want one accounting failure, got errs %v", ft.errs)
	}
	for _, want := range []string{"TestSeeded", "stream 1", "total energy: predecessor", "total solar: predecessor"} {
		if !strings.Contains(f[0], want) {
			t.Errorf("report lacks %q: %s", want, f[0])
		}
	}
	if strings.Contains(f[0], "total import") {
		t.Errorf("import agrees but is reported: %s", f[0])
	}
	// The import total alone differing.
	h := &Harness{Registry: map[string]Entry{"TestSeeded": accountsEntry}, Listed: listed}
	ft2 := &fakeTest{name: "TestSeeded"}
	for i := 0; i < 4; i++ {
		k := energyTick(i, agreeing(i))
		k.Energy.ImportWh = 5 * float64(i)
		h.Observe(ft2, "site", k)
	}
	ft2.end()
	if f := accountingFailures(ft2); len(f) != 1 || !strings.Contains(f[0], "total import") || strings.Contains(f[0], "total energy") {
		t.Errorf("an import difference is not reported alone: %v", ft2.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a test whose entry does not compare its
// accounting is not judged on it, and the accounting of a test that does is
// refused where the entry rests on no listed divergence.
func TestHarnessAccountingOnlyWhereTheEntryCompares(t *testing.T) {
	ft := runAccounting(Entry{Status: Excluded, Keys: []string{"grid-budget-dropped"}}, func(i int) float64 { return agreeing(i) * 3 })
	if len(ft.errs) != 0 {
		t.Errorf("an entry that does not compare accounting fails on it: %v", ft.errs)
	}
	ft = runAccounting(Entry{Status: Compared, Accounts: true, AccountKeys: []string{"not-listed"}}, func(i int) float64 { return agreeing(i) * 2 })
	if len(ft.errs) < 1 || !strings.Contains(ft.errs[0], `"not-listed", which DEC-PREDECESSOR-DIVERGENCES does not list`) {
		t.Errorf("an unlisted key is not refused: %v", ft.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY:
// An excluded test's accounting difference is reported without failing it when
// the key it rests on is listed.
func TestHarnessAccountingExcludedOnAListedKeyReportsOnly(t *testing.T) {
	ft := runAccounting(accountsExcluded, func(i int) float64 { return agreeing(i) * 2 })
	if f := accountingFailures(ft); len(f) != 0 {
		t.Errorf("an exclusion on a listed key fails on its difference: %v", f)
	}
	var logged bool
	for _, l := range ft.logs {
		logged = logged || strings.Contains(l, "accounting differs") && strings.Contains(l, "grid-budget-dropped")
	}
	if !logged {
		t.Errorf("the difference is not reported: %v", ft.logs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a test that reaches the accounting
// hooks with no entry, or an entry that does not compare it, is refused.
func TestHarnessRefusesAccountingOutsideItsEntry(t *testing.T) {
	for name, reg := range map[string]map[string]Entry{
		"no entry":                 {},
		"an entry that is no test": {"TestSeeded": {Status: NotCommand}},
	} {
		h := &Harness{Registry: reg, Listed: listed}
		ft := &fakeTest{name: "TestSeeded"}
		h.ObserveShare(ft, Share{EVW: 2300, GridW: -500, GridFresh: true, SolarW: 2300})
		ft.end()
		if len(ft.errs) == 0 || !strings.Contains(ft.errs[len(ft.errs)-1], "TestSeeded") {
			t.Errorf("%s: the accounting call is not refused: %v", name, ft.errs)
		}
	}
}

// the predecessor's solar share, DESIGN §5.5
func shareOf(evW, gridW float64, fresh bool) float64 {
	if !fresh || evW <= 0 {
		return 0
	}
	g := gridW
	if g < 0 {
		g = 0
	}
	s := evW - g
	if s < 0 {
		s = 0
	}
	if s > evW {
		s = evW
	}
	return s
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY: the solar share the core's accounting
// gives equals the predecessor's for export, partial import, import beyond the
// draw and unknown grid; a different share fails.
func TestHarnessSolarShare(t *testing.T) {
	cases := []Share{{2300, -500, true, 0}, {2300, 300, true, 0}, {2300, 3000, true, 0}, {2300, -500, false, 0}, {0, -500, true, 0}}
	h := &Harness{Registry: map[string]Entry{"TestSeeded": {Status: Compared, Accounts: true}}, Listed: listed}
	ft := &fakeTest{name: "TestSeeded"}
	for _, c := range cases {
		c.SolarW = shareOf(c.EVW, c.GridW, c.GridFresh)
		h.ObserveShare(ft, c)
	}
	ft.end()
	if len(ft.errs) != 0 {
		t.Fatalf("agreeing shares fail: %v", ft.errs)
	}
	h = &Harness{Registry: map[string]Entry{"TestSeeded": {Status: Compared, Accounts: true}}, Listed: listed}
	ft = &fakeTest{name: "TestSeeded"}
	h.ObserveShare(ft, Share{EVW: 2300, GridW: 300, GridFresh: true, SolarW: 2300}) // the predecessor claims all solar
	ft.end()
	if f := accountingFailures(ft); len(f) != 1 || !strings.Contains(f[0], "solar share predecessor 2300.000 W, core 2000.000 W") {
		t.Errorf("a different share is not reported: %v", ft.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY, DEF-SESSION: the core's session, fed
// the predecessor's calls, holds the same energy, solar, import and cost; a
// charger not connected, or with its status unknown, keeps its session open.
func TestHarnessSessionTotals(t *testing.T) {
	call := func(i int, connected, known, plugged bool, evW float64, wh, solarWh, cost float64) SessionTick {
		return SessionTick{Now: t0.Add(time.Duration(i) * time.Hour / 720), Connected: connected, Known: known, Plugged: plugged,
			EVW: evW, GridW: 300, GridFresh: true, TariffImport: 0.25, TariffFeedIn: 0.005, MaxInterval: time.Minute,
			Active: plugged, EnergyWh: wh, SolarWh: solarWh, Cost: cost}
	}
	h := &Harness{Registry: map[string]Entry{"TestSeeded": {Status: Compared, Accounts: true}}, Listed: listed}
	ft := &fakeTest{name: "TestSeeded"}
	// one hour at 2.3 kW with 300 W of import, in 720 ticks of 5 s
	h.ObserveSession(ft, "s", call(0, true, true, true, 2300, 0, 0, 0))
	for i := 1; i <= 720; i++ {
		h.ObserveSession(ft, "s", call(i, true, true, true, 2300, 2300*float64(i)/720, 2000*float64(i)/720, 0.3*0.25*float64(i)/720+2.0*0.005*float64(i)/720))
	}
	// an unknown status and an offline charger keep the session; no energy is added
	last := call(721, true, false, false, 0, 2300, 2000, 0.3*0.25+2.0*0.005)
	h.ObserveSession(ft, "s", last)
	h.ObserveSession(ft, "s", call(722, false, true, false, 0, 2300, 2000, 0.3*0.25+2.0*0.005))
	ft.end()
	if len(ft.errs) != 0 {
		t.Fatalf("agreeing sessions fail: %v", ft.errs)
	}

	h = &Harness{Registry: map[string]Entry{"TestSeeded": {Status: Compared, Accounts: true}}, Listed: listed}
	ft = &fakeTest{name: "TestSeeded"}
	h.ObserveSession(ft, "s", call(0, true, true, true, 2300, 0, 0, 0))
	h.ObserveSession(ft, "s", call(1, true, true, true, 2300, 0.9, 0.5, 9)) // wrong cost and energy
	ft.end()
	f := accountingFailures(ft)
	if len(f) != 1 || !strings.Contains(f[0], "session energy") || !strings.Contains(f[0], "session cost") {
		t.Errorf("a differing session is not reported: %v", ft.errs)
	}
}

// DEC-REBUILD-WITH-PREDECESSOR-PARITY, REQ-SESSION-RECORD-001.C1:
// a test whose entry is marked as comparing accounting but which opens no
// accounting stream, by no energy on its ticks or by running under Follow, is
// reported, not skipped.
func TestHarnessAccountsEntryWithNoStreamIsReported(t *testing.T) {
	for _, follow := range []bool{false, true} {
		h := &Harness{Registry: map[string]Entry{"TestSeeded": accountsEntry}, Listed: listed, Follow: follow}
		ft := &fakeTest{name: "TestSeeded"}
		for i := 0; i < 3; i++ {
			k := energyTick(i, agreeing(i))
			if !follow {
				k.Energy = nil
			}
			h.Observe(ft, "site", k)
		}
		ft.end()
		found := false
		for _, e := range ft.errs {
			found = found || strings.Contains(e, "opened no accounting stream")
		}
		if !found {
			t.Errorf("follow=%t: an Accounts entry with no stream is not reported: %v", follow, ft.errs)
		}
	}
}
