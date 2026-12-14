package parity

import (
	"fmt"
	"math"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// The predecessor's energy accounting is compared beside its commands: the
// oracle's hooks give the harness what the predecessor's accounting was fed
// and what it gave, and the harness runs the same through the core's
// accounting phase ([core.Account]) for one continuous load. A test whose
// registry entry is marked [Entry.Accounts] is judged on the totals alone:
// the energy the load drew, the part of it drawn from solar and the load-caused
// import, intended and unintended together. The predecessor's lag and floor
// classes have no counterpart in the core's accounting, so the split between
// them is never compared (DEC-LOSSES-BY-BINDING-CONSTRAINT).

// Energy is the predecessor's cumulative energy accounting after one
// decision, for its one load, in watt-hours: all the energy the load drew, the
// part drawn from solar and the load-caused import. MaxInterval is the longest
// interval its accounting integrates.
type Energy struct {
	EnergyWh, SolarWh, ImportWh float64
	MaxInterval                 time.Duration
}

// Share is one call of the predecessor's solar-share function: the load's
// draw and the grid power, whether the grid reading is fresh, and the part of
// the draw it said solar covered, in watts.
type Share struct {
	EVW, GridW float64
	GridFresh  bool
	SolarW     float64
}

// SessionTick is one call of the predecessor's session update and the
// session as it gave it. Plugged is whether a vehicle is plugged in (the load
// is available), Connected whether the charger is, and Known whether its
// status is known: a charger that is not connected or whose status is unknown
// keeps its session open. Gone is the caller's report that the vehicle has
// been gone long enough to end it. EnergyWh, SolarWh and Cost are those of
// the session after the call, or of the record it ended.
type SessionTick struct {
	Now                        time.Time
	Connected, Known, Plugged  bool
	EVW, GridW                 float64
	GridFresh                  bool
	TariffImport, TariffFeedIn float64 // per kWh
	MaxInterval                time.Duration
	Active                     bool
	EnergyWh, SolarWh, Cost    float64
}

// accountingTolWh is how far, in watt-hours, two totals may differ and still
// be the same: arithmetic only.
const accountingTolWh = 0.01

// accountingLoad is the name the one load is accounted under.
const accountingLoad = "load"

// acctStream is one sequence of accounting calls, with the core's ledger
// beside what the predecessor gave.
type acctStream struct {
	n      int
	ledger core.Ledger
	last   accounted
	calls  int
	// shares are the solar-share calls, judged one by one.
	shares []Share
	// session is true for a stream of session updates.
	session bool
	tariff  [2]float64
}

// accounted is the predecessor's totals at the latest call.
type accounted struct {
	energyWh, solarWh, importWh, cost float64
	costed                            bool
}

type acctTest struct {
	order []*acctStream
	byKey map[any]*acctStream
}

// accounted reports whether the test's registry entry has its accounting
// compared.
func (h *Harness) accounted(tb testing.TB) bool {
	_, e, ok := h.entryOf(tb)
	return ok && e.Accounts
}

// entryOf is the registry entry of the test, or of its parent where only the
// parent has one.
func (h *Harness) entryOf(tb testing.TB) (string, Entry, bool) {
	name := tb.Name()
	entry, ok := h.Registry[name]
	if !ok {
		name, _, _ = strings.Cut(name, "/")
		entry, ok = h.Registry[name]
	}
	return name, entry, ok
}

func (h *Harness) acctStreamOf(tb testing.TB, key any, session bool) *acctStream {
	at := h.acctTestOf(tb)
	h.mu.Lock()
	defer h.mu.Unlock()
	s := at.byKey[key]
	if s == nil {
		s = &acctStream{n: len(at.order) + 1, session: session}
		at.byKey[key] = s
		at.order = append(at.order, s)
	}
	return s
}

// acctTestOf is the test's accounting record, made, with its verdict at the
// test's end, the first time it is needed.
func (h *Harness) acctTestOf(tb testing.TB) *acctTest {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.acct == nil {
		h.acct = map[testing.TB]*acctTest{}
	}
	at := h.acct[tb]
	if at == nil {
		at = &acctTest{byKey: map[any]*acctStream{}}
		h.acct[tb] = at
		tb.Cleanup(func() { h.finishAccounting(tb) })
	}
	return at
}

// account runs the core's accounting phase for the tick the stream just
// decided, beside the predecessor's totals.
func (h *Harness) account(tb testing.TB, key any, k Tick, cfg core.Config, in core.Inputs, d core.Decision, next core.State) {
	tb.Helper()
	s := h.acctStreamOf(tb, key, false)
	s.last = accounted{energyWh: k.Energy.EnergyWh, solarWh: k.Energy.SolarWh, importWh: k.Energy.ImportWh}
	ll := core.LedgerLoad{Name: accountingLoad, Cfg: cfg, In: in, Next: next, Decision: d}
	s.ledger = core.Account(s.ledger, cfg.Site, in.Site, []core.LedgerLoad{ll}, k.Energy.MaxInterval, time.UTC, k.Now)
	s.calls++
}

// ObserveShare records one call of the predecessor's solar-share function
// with the default harness.
func ObserveShare(tb testing.TB, sh Share) {
	tb.Helper()
	Default.ObserveShare(tb, sh)
}

// ObserveShare records one call of the predecessor's solar-share function:
// the core accounts the same draw over one hour against the same grid
// reading, and its solar share is judged against the predecessor's.
func (h *Harness) ObserveShare(tb testing.TB, sh Share) {
	tb.Helper()
	s := h.acctStreamOf(tb, "solar-share", false)
	h.mu.Lock()
	s.shares = append(s.shares, sh)
	h.mu.Unlock()
}

// coreShareW is the solar power the core's accounting gives a draw of evW
// against the grid power gridW, over one hour.
func coreShareW(sh Share) float64 {
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	cfg := accountingConfig()
	l := core.Ledger{}
	for _, now := range []time.Time{t0, t0.Add(time.Hour)} {
		si := site.Inputs{}
		if sh.GridFresh {
			si.Grid = site.Reading{Value: sh.GridW, Received: now}
		}
		in := core.Inputs{Site: si, Available: true, LastReport: now, LoadDraw: site.Reading{Value: sh.EVW, Received: now}, FailSafeConfirmed: true}
		ll := core.LedgerLoad{Name: accountingLoad, Cfg: cfg, In: in, Next: core.State{DrawW: sh.EVW, DrawSeen: true}}
		l = core.Account(l, cfg.Site, si, []core.LedgerLoad{ll}, 2*time.Hour, time.UTC, now)
	}
	return l.Loads[accountingLoad].Total.SolarWh
}

// accountingConfig is the core configuration for the accounting of one load:
// wide plausible ranges and freshness bounds that hold for a tick's own
// readings, and the loss bound of the shim, so a load that is not connected is
// lost at once.
func accountingConfig() core.Config {
	return core.Config{
		Site:      site.Config{Grid: site.Bounds{MaxAge: time.Minute, Min: -1e9, Max: 1e9}},
		Load:      core.Load{Draw: site.Bounds{MaxAge: time.Minute, Min: -1e9, Max: 1e9}},
		LossBound: lossBound,
	}
}

// ObserveSession records one call of the predecessor's session update with
// the default harness.
func ObserveSession(tb testing.TB, stream any, k SessionTick) {
	tb.Helper()
	Default.ObserveSession(tb, stream, k)
}

// ObserveSession records one call of the predecessor's session update on the
// named stream, and feeds the core's accounting the same: a load that is not
// connected, or whose status is unknown, is lost and keeps its session, and
// the load is available while a vehicle is plugged in.
func (h *Harness) ObserveSession(tb testing.TB, key any, k SessionTick) {
	tb.Helper()
	s := h.acctStreamOf(tb, key, true)
	cfg := accountingConfig()
	cfg.Site.ImportValue, cfg.Site.ExportValue = k.TariffImport, k.TariffFeedIn
	si := site.Inputs{}
	if k.GridFresh {
		si.Grid = site.Reading{Value: k.GridW, Received: k.Now}
	}
	in := core.Inputs{Site: si, Available: k.Plugged, FailSafeConfirmed: true}
	if k.Connected && k.Known {
		in.LastReport = k.Now
		in.LoadDraw = site.Reading{Value: k.EVW, Received: k.Now}
	}
	next := core.State{}
	if k.Connected {
		next.DrawW, next.DrawSeen = k.EVW, true
	}
	ll := core.LedgerLoad{Name: accountingLoad, Cfg: cfg, In: in, Next: next}
	s.ledger = core.Account(s.ledger, cfg.Site, si, []core.LedgerLoad{ll}, k.MaxInterval, time.UTC, k.Now)
	s.last = accounted{energyWh: k.EnergyWh, solarWh: k.SolarWh, importWh: k.EnergyWh - k.SolarWh, cost: k.Cost, costed: true}
	s.calls++
}

// session is the core's session as the predecessor's last call left it: the
// one in progress, or the one that ended last.
func (s *acctStream) coreSession() (core.Session, bool) {
	if o, ok := s.ledger.Open[accountingLoad]; ok {
		return o, true
	}
	if n := len(s.ledger.Sessions); n > 0 {
		return s.ledger.Sessions[n-1], true
	}
	return core.Session{}, false
}

func differs(a, b float64) bool { return math.Abs(a-b) > accountingTolWh }

// findings are the differences between the predecessor's accounting and the
// core's on one stream.
func (s *acctStream) findings() []string {
	var out []string
	switch {
	case len(s.shares) > 0:
		for i, sh := range s.shares {
			if got := coreShareW(sh); differs(got, sh.SolarW) {
				out = append(out, fmt.Sprintf("call %d (draw %g W, grid %g W, fresh %t): solar share predecessor %.3f W, core %.3f W", i+1, sh.EVW, sh.GridW, sh.GridFresh, sh.SolarW, got))
			}
		}
	case s.session:
		sess, ok := s.coreSession()
		if !ok {
			return []string{fmt.Sprintf("the predecessor has a session (%.3f Wh), the core has none", s.last.energyWh)}
		}
		imp := sess.Energy.IntendedWh + sess.Energy.UnintendedWh
		out = s.compare(out, "session", sess.EnergyWh(), sess.Energy.SolarWh, imp)
		if s.last.costed && differs(sess.Cost.Sum()*1000, s.last.cost*1000) {
			out = append(out, fmt.Sprintf("session cost predecessor %.6f, core %.6f", s.last.cost, sess.Cost.Sum()))
		}
	default:
		t := s.ledger.Loads[accountingLoad].Total
		out = s.compare(out, "total", t.Sum(), t.SolarWh, t.IntendedWh+t.UnintendedWh)
	}
	return out
}

func (s *acctStream) compare(out []string, what string, energy, solar, imp float64) []string {
	for _, c := range []struct {
		name      string
		want, got float64
	}{{"energy", s.last.energyWh, energy}, {"solar", s.last.solarWh, solar}, {"import", s.last.importWh, imp}} {
		if differs(c.want, c.got) {
			out = append(out, fmt.Sprintf("%s %s: predecessor %.3f Wh, core %.3f Wh", what, c.name, c.want, c.got))
		}
	}
	return out
}

// finishAccounting gives the verdict on the accounting of a test whose entry
// is marked as comparing it: its differences fail the test, whatever the
// entry's status for the commands, except where the entry names the listed
// divergences they rest on ([Entry.AccountKeys]).
func (h *Harness) finishAccounting(tb testing.TB) {
	tb.Helper()
	h.mu.Lock()
	at := h.acct[tb]
	delete(h.acct, tb)
	h.mu.Unlock()
	name, entry, ok := h.entryOf(tb)
	if ok && entry.Accounts && len(at.order) == 0 {
		// DEC-REBUILD-WITH-PREDECESSOR-PARITY: a test marked as comparing its
		// accounting that opened no accounting stream compared nothing.
		tb.Error(fmt.Sprintf("parity: oracle test %s is marked as comparing its energy accounting but opened no accounting stream (no energy on its ticks, or run following the predecessor)", name))
		return
	}
	refusal, divergence := "", "none; this difference rests on no listed divergence"
	fails := true
	switch {
	case !ok:
		refusal = fmt.Sprintf("parity: oracle test %s reaches the energy accounting but has no parity registry entry", name)
	case !entry.Accounts:
		refusal = fmt.Sprintf("parity: oracle test %s reaches the energy accounting, but its registry entry does not compare it", name)
	case len(entry.AccountKeys) > 0:
		// The totals differ on listed divergences: reported, not failed.
		refusal, divergence = h.listed(name, Entry{Status: Excluded, Keys: entry.AccountKeys})
		fails = refusal != ""
	}
	for _, s := range at.order {
		fs := s.findings()
		if len(fs) == 0 {
			continue
		}
		rep := fmt.Sprintf("parity: accounting differs in %s, stream %d: %s; %s", name, s.n, strings.Join(fs, "; "), divergence)
		if fails {
			tb.Error(rep)
		} else {
			tb.Log(rep)
		}
	}
	if refusal != "" {
		tb.Error(refusal)
	}
}
