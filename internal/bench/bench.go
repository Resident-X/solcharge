// Package bench scores generated days from the energy ledger, compares a
// candidate with a baseline, reports noise as no change and checks that the
// ranking holds across a range of import-to-export ratios
// (REQ-BENCH-COMPARE-001, JRN-TUNE-CONTROL-001.C6). Comparison takes rows
// keyed by a day identifier, not by the generator's scenario type, so recorded
// days can use it too. This file is pure: no I/O, no clock.
package bench

import (
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
)

// Score names, in the order a report lists them (JRN-TUNE-CONTROL-001.C2).
const (
	Unintended = "unintended-import-wh"
	Intended   = "intended-import-wh"
	Solar      = "solar-used-wh"
	Missed     = "missed-surplus-wh"
	NetCost    = "net-cost"
)

// Names are the scores of a row, in report order.
func Names() []string { return []string{Unintended, Intended, Solar, Missed, NetCost} }

// BindingClasses are the scores that are also broken down by binding
// constraint (JRN-TUNE-CONTROL-001.C3).
func BindingClasses() []string { return []string{Unintended, Missed} }

// BindingName is the score of a class's energy under one binding constraint:
// the class's score name, a slash, then the binding's own name.
func BindingName(class string, b core.Binding) string { return class + "/" + string(b) }

// BindingNames are the per-binding scores of a class, one for every binding of
// the documented set (REQ-LOSS-BY-CONSTRAINT-001.C1), in the set's order.
func BindingNames(class string) []string {
	var out []string
	for _, b := range core.Bindings() {
		out = append(out, BindingName(class, b))
	}
	return out
}

// ParentClass is the class a per-binding score name belongs to, and whether
// the name is a per-binding score of the current or any other binding.
func ParentClass(name string) (string, bool) {
	for _, c := range BindingClasses() {
		if strings.HasPrefix(name, c+"/") && len(name) > len(c)+1 {
			return c, true
		}
	}
	return "", false
}

// Verdicts are the fixed set of words a row's verdict is one of.
const (
	Change       = "change"
	NoChange     = "no change"
	RankingFlips = "ranking differs"
)

// Row is one day's scores. Digest identifies the conditions the day was
// generated from, so a stored row that no longer matches is stale.
type Row struct {
	ID     string
	Digest string
	// Cond are the conditions the scores were taken under; a row taken under
	// other conditions than the one it is compared with is stale.
	Cond Conditions
	// Scores are the day's scores by name: unintended, intended, solar and
	// missed energy in watt-hours and the net cost at the reference values.
	Scores map[string]float64
}

// Conditions are what a day's scores depend on besides the generator: the
// window run (seconds from the day's start) and the reference import and
// export values the net cost was priced at.
type Conditions struct {
	FromS, ToS, ImportValue, ExportValue float64
}

// Config is the benchmark's configuration: the reference import and export
// values per kilowatt-hour, the tolerance per score, and the ratio range.
type Config struct {
	ImportValue, ExportValue float64
	// Tolerance is the most a per-scenario difference may be and still be no
	// change, per score name: the allowed difference for a day that shares
	// ReferenceSolarWh of solar. The total's is this scaled by the solar the
	// baseline used on the days the candidate changes that score, relative to
	// ReferenceSolarWh and never below one day's (DEC-BENCH-TOTAL-NOISE-FOLLOWS-SHARED-SOLAR,
	// REQ-BENCH-COMPARE-001.C2), so a set's verdict is the share of solar it
	// loses, whatever its size.
	Tolerance map[string]float64
	// ReferenceSolarWh is the solar one reference day shares, in watt-hours:
	// the scale the total's allowance is measured against.
	ReferenceSolarWh float64
	// RatioMin, RatioMax and RatioStep give the import-to-export ratios the
	// ranking is repeated over, both ends included.
	RatioMin, RatioMax, RatioStep float64
	// ShareTolerance is the most a share group's measured split of spare
	// surplus may differ from its configured weights, as a share of the spare
	// (REQ-SCENARIO-GENERATOR-001.C2): 0.1 is ten points.
	ShareTolerance float64
	// PrioritySustained is how long a lower-ranked load may keep a higher-ranked
	// demand unserved before the priority verdict counts it a violation
	// (OBL-OBJECTIVE-001.C5). It must exceed twice the sum of the configured
	// waits the core imposes on a start, which the multi-load verdict checks.
	PrioritySustained time.Duration
}

// DefaultConfig is the benchmark's built-in configuration: the reference
// values are the simulated site's, the tolerances the predecessor's noise
// (about 0.2 kWh of energy). The reference solar is 20 kWh a day: the
// owner's rule is that a loss of about 8% of solar must read as a change, which
// needs a reference of at least about 18 kWh, and 20 kWh is within a sunny
// household day's range. With it the tolerances read as 1% of solar for the
// energy scores and 5% of solar's export value for net cost. A one-day set with
// more solar than this gets a total looser than its own day's row.
func DefaultConfig() Config {
	return Config{ImportValue: 0.30, ExportValue: 0.05,
		Tolerance:        map[string]float64{Unintended: 200, Intended: 200, Solar: 200, Missed: 200, NetCost: 0.05},
		ReferenceSolarWh: 20000,
		RatioMin:         2, RatioMax: 12, RatioStep: 2,
		ShareTolerance: 0.1, PrioritySustained: 15 * time.Minute}
}

// Validate names every problem with the configuration.
func (c Config) Validate() error {
	var p []string
	if !(c.ImportValue > 0) || !(c.ExportValue > 0) {
		p = append(p, "the reference import and export values must be above zero")
	}
	for _, n := range Names() {
		if t, ok := c.Tolerance[n]; !ok || !(t >= 0) {
			p = append(p, fmt.Sprintf("tolerance for %s must be set and not below zero", n))
		}
	}
	for n := range c.Tolerance {
		if !contains(Names(), n) {
			p = append(p, fmt.Sprintf("tolerance names no score %q", n))
		}
	}
	if !(c.ReferenceSolarWh > 0) {
		p = append(p, "the reference solar per day must be above zero")
	}
	if !(c.RatioMin > 0) || c.RatioMax < c.RatioMin || !(c.RatioStep > 0) {
		p = append(p, "the ratio range needs 0 < min <= max and a step above zero")
	}
	if !(c.ShareTolerance > 0) || c.ShareTolerance >= 1 {
		p = append(p, "the share tolerance must be above zero and below one")
	}
	if !(c.PrioritySustained > 0) {
		p = append(p, "the priority sustained period must be above zero")
	}
	if len(p) > 0 {
		return fmt.Errorf("benchmark configuration: %s", strings.Join(p, "; "))
	}
	return nil
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

// Ratios are the import-to-export ratios of the configured range.
func (c Config) Ratios() []float64 {
	n := int(math.Floor((c.RatioMax-c.RatioMin)/c.RatioStep + 1e-9))
	out := make([]float64, 0, n+1)
	for i := 0; i <= n; i++ {
		out = append(out, c.RatioMin+float64(i)*c.RatioStep)
	}
	return out
}

// netCost is unintended import valued at the import value less the solar the
// loads used valued at the export value (OBL-OBJECTIVE-001.C1).
func netCost(unintendedWh, solarWh, importValue, exportValue float64) float64 {
	return unintendedWh/1000*importValue - solarWh/1000*exportValue
}

// FromLedger is the row of a day's ledger: the site's totals over the
// controlled loads, with the net cost at the configuration's reference values.
func FromLedger(id, digest string, l core.Ledger, c Config) Row {
	t := l.Site.Total
	r := Row{ID: id, Digest: digest, Cond: Conditions{ImportValue: c.ImportValue, ExportValue: c.ExportValue}, Scores: map[string]float64{
		Unintended: t.UnintendedWh, Intended: t.IntendedWh, Solar: t.SolarWh,
		Missed:  l.Site.TotalLosses.MissedWh,
		NetCost: netCost(t.UnintendedWh, t.SolarWh, c.ImportValue, c.ExportValue)}}
	// every binding of the documented set is scored, zero when it holds
	// nothing (REQ-LOSS-BY-CONSTRAINT-001.C1)
	for _, b := range core.Bindings() {
		r.Scores[BindingName(Unintended, b)] = l.Site.TotalLosses.UnintendedByBinding[b]
		r.Scores[BindingName(Missed, b)] = l.Site.TotalLosses.MissedByBinding[b]
	}
	return r
}

// scoreNames are every score a compared row carries: the classes, then each
// class's per-binding scores, for totalling.
func scoreNames() []string {
	out := Names()
	for _, c := range BindingClasses() {
		out = append(out, BindingNames(c)...)
	}
	return out
}

// outcome is the three-way ranking of a candidate against a baseline on a
// cost: lower by more than the tolerance is better, higher by more is worse.
func outcome(diff, tol float64) string {
	switch {
	case math.Abs(diff) <= tol:
		return "tie"
	case diff < 0:
		return "better"
	}
	return "worse"
}

// ReportRow is one line of a report: a day (or the total) and a score.
type ReportRow struct {
	ID, Score                 string
	Baseline, Candidate, Diff float64
	Verdict                   string
	// Outcome is a net-cost row's ranking at the reference values: better,
	// worse or tie within tolerance; empty on any other score.
	Outcome string
	// Flipped are the ratios at which the net-cost ranking differs from the
	// reference's; only a net-cost row has any.
	Flipped []Flip
}

// Flip is a ratio whose ranking differs from the reference's.
type Flip struct {
	Ratio          float64
	Outcome, AtRef string
}

// Stale is a baseline row that could not be compared.
type Stale struct{ ID, Reason string }

// Report is a comparison: rows per scenario, then the total's, and the
// baseline rows that could not be compared.
type Report struct {
	Rows  []ReportRow
	Stale []Stale
	// TotalID is the identifier the total's rows carry.
	TotalID string
}

// Compare reports the candidate against the baseline for every score of every
// day, per day and in total, and the ranking across the configured ratios.
// Days are paired by identifier. Every baseline, whether stored or run in
// process, is judged by the one [staleness] check: a day whose digest or
// conditions differ, that is missing from either side, or that is listed twice
// is stale and never compared
// (DEC-BENCHMARK-SEEDED-SCENARIOS-AND-STORED-BASELINES).
func Compare(baseline, candidate []Row, c Config) Report {
	return CompareTotal(baseline, candidate, c, "total")
}

// CompareTotal is [Compare] with the total's rows under the given identifier,
// so two sets of days (generated and recorded) are compared apart and their
// totals never mix.
func CompareTotal(baseline, candidate []Row, c Config, totalID string) Report {
	rep := Report{TotalID: totalID}
	base, dupB := index(baseline)
	cands, dupC := index(candidate)
	for _, id := range dupB {
		rep.Stale = append(rep.Stale, Stale{id, "the baseline lists this scenario more than once"})
	}
	for _, id := range dupC {
		rep.Stale = append(rep.Stale, Stale{id, "the candidate lists this scenario more than once"})
	}
	var pairs [][2]Row
	for _, cand := range candidate {
		b, ok := base[cand.ID]
		switch {
		case contains(dupB, cand.ID) || contains(dupC, cand.ID):
			// already reported as a duplicate
			continue
		case !ok:
			rep.Stale = append(rep.Stale, Stale{cand.ID, "the baseline holds no such scenario"})
		default:
			if why := staleness(b, cand, c); why != "" {
				rep.Stale = append(rep.Stale, Stale{cand.ID, why})
			} else {
				pairs = append(pairs, [2]Row{b, cand})
			}
		}
	}
	for _, b := range baseline {
		if _, ok := cands[b.ID]; !ok && !contains(dupB, b.ID) {
			rep.Stale = append(rep.Stale, Stale{b.ID, "the candidate holds no such scenario"})
		}
	}
	ratios, ref := c.Ratios(), c.ImportValue/c.ExportValue
	var total [2]Row
	total[0].Scores, total[1].Scores = map[string]float64{}, map[string]float64{}
	for _, p := range pairs {
		for _, name := range scoreNames() {
			total[0].Scores[name] += p[0].Scores[name]
			total[1].Scores[name] += p[1].Scores[name]
		}
		if hasScore(p[0], DeadlinesMet) && hasScore(p[1], DeadlinesMet) {
			total[0].Scores[DeadlinesMet] += p[0].Scores[DeadlinesMet]
			total[1].Scores[DeadlinesMet] += p[1].Scores[DeadlinesMet]
		}
		rep.Rows = append(rep.Rows, rows(p[0], p[1], p[0].ID, daySpan, c, ratios, ref)...)
	}
	if len(pairs) > 0 {
		rep.Rows = append(rep.Rows, rows(total[0], total[1], totalID, sharedSolar(pairs, c), c, ratios, ref)...)
	}
	return rep
}

func hasScore(r Row, name string) bool { _, ok := r.Scores[name]; return ok }

// index keys rows by identifier and names, once each in first-seen order, the
// identifiers listed more than once.
func index(rs []Row) (map[string]Row, []string) {
	m := map[string]Row{}
	var dup []string
	for _, r := range rs {
		if _, ok := m[r.ID]; ok {
			if !contains(dup, r.ID) {
				dup = append(dup, r.ID)
			}
		}
		m[r.ID] = r
	}
	return m, dup
}

// staleness is why a baseline row cannot be compared with the candidate's
// under the configuration, or empty when it can: the one check every baseline
// passes through, whatever its source.
func staleness(b, cand Row, c Config) string {
	switch {
	case !hasBindingScores(b):
		return "the baseline lacks the per-binding scores: regenerate it"
	case !hasBindingScores(cand):
		return "the candidate lacks the per-binding scores: regenerate it"
	case b.Digest != cand.Digest:
		return "the baseline was taken from different conditions (digest differs): regenerate it"
	case b.Cond.FromS != cand.Cond.FromS || b.Cond.ToS != cand.Cond.ToS:
		return "the baseline was taken over a different window: regenerate it"
	case b.Cond.ImportValue != cand.Cond.ImportValue || b.Cond.ExportValue != cand.Cond.ExportValue:
		return "the baseline was priced at different import or export values: regenerate it"
	case b.Cond.ImportValue != c.ImportValue || b.Cond.ExportValue != c.ExportValue:
		return "the scores were priced at import or export values other than the configured ones: regenerate them"
	}
	return ""
}

// hasBindingScores is whether a row carries exactly the per-binding scores of
// the current documented set: a row from before a binding was added or removed
// lacks them, and is stale rather than malformed.
func hasBindingScores(r Row) bool {
	want := 0
	for _, c := range BindingClasses() {
		for _, n := range BindingNames(c) {
			if _, ok := r.Scores[n]; !ok {
				return false
			}
			want++
		}
	}
	have := 0
	for n := range r.Scores {
		if _, ok := ParentClass(n); ok {
			have++
		}
	}
	return have == want
}

// span is what a row's tolerance is scaled by: per score, and per ratio for
// net cost.
type span struct {
	score func(name string) float64
	ratio func(ratio float64) float64
}

// daySpan is one day's span: a scale of one for every row.
var daySpan = span{
	score: func(string) float64 { return 1 },
	ratio: func(float64) float64 { return 1 },
}

// sharedSolar is a set's span for its total: for each row, zero when no day
// changes that row's score at all (a difference of exactly zero is a day the
// candidate cannot change), otherwise the baseline's solar used summed over the
// days it changes, relative to the configured reference solar, and never less
// than one day, so the total is judged by the share of solar it loses, whatever
// the set's size (DEC-BENCH-TOTAL-NOISE-FOLLOWS-SHARED-SOLAR,
// REQ-BENCH-COMPARE-001.C2, JRN-TUNE-CONTROL-001.C4).
func sharedSolar(pairs [][2]Row, c Config) span {
	over := func(changed func(p [2]Row) bool) float64 {
		wh, any := 0.0, false
		for _, p := range pairs {
			if changed(p) {
				any = true
				wh += p[0].Scores[Solar]
			}
		}
		if !any {
			return 0
		}
		return math.Max(1, wh/c.ReferenceSolarWh)
	}
	return span{
		score: func(name string) float64 {
			return over(func(p [2]Row) bool { return p[1].Scores[name]-p[0].Scores[name] != 0 })
		},
		ratio: func(ratio float64) float64 {
			ev := func(x Row) float64 {
				return netCost(x.Scores[Unintended], x.Scores[Solar], ratio*c.ExportValue, c.ExportValue)
			}
			return over(func(p [2]Row) bool { return ev(p[1])-ev(p[0]) != 0 })
		},
	}
}

// rows are one day's (or the total's) rows, tolerance scaled by sp.
func rows(b, k Row, id string, sp span, c Config, ratios []float64, ref float64) []ReportRow {
	var out []ReportRow
	// plain is a score's row: its verdict is change or no change, judged at
	// the tolerance of the class the score belongs to.
	plain := func(name, class string) ReportRow {
		d := k.Scores[name] - b.Scores[name]
		r := ReportRow{ID: id, Score: name, Baseline: b.Scores[name], Candidate: k.Scores[name], Diff: d, Verdict: Change}
		if math.Abs(d) <= c.Tolerance[class]*sp.score(name) {
			r.Verdict = NoChange
		}
		return r
	}
	for _, name := range Names() {
		r := plain(name, name)
		if name == NetCost {
			at := func(ratio float64) string {
				tol := c.Tolerance[name] * sp.ratio(ratio)
				ev := func(x Row) float64 {
					return netCost(x.Scores[Unintended], x.Scores[Solar], ratio*c.ExportValue, c.ExportValue)
				}
				return outcome(ev(k)-ev(b), tol)
			}
			want := at(ref)
			r.Outcome = want
			for _, ratio := range ratios {
				if got := at(ratio); got != want {
					r.Flipped = append(r.Flipped, Flip{ratio, got, want})
				}
			}
			if len(r.Flipped) > 0 {
				r.Verdict = RankingFlips
			}
		}
		out = append(out, r)
		// the deadlines-met score is carried only by days with deadline demands
		if name == NetCost && hasScore(b, DeadlinesMet) && hasScore(k, DeadlinesMet) {
			out = append(out, plain(DeadlinesMet, DeadlinesMet))
		}
		// each binding's change follows the class it belongs to
		if contains(BindingClasses(), name) {
			for _, bn := range BindingNames(name) {
				out = append(out, plain(bn, name))
			}
		}
	}
	return out
}

// Text is the report as a plain tab-separated table: a header, one row per
// scenario and score (the total's under the identifier total), then one line
// per stale baseline row and one per flipped ratio.
func (r Report) Text() string {
	var b strings.Builder
	b.WriteString("scenario\tscore\tbaseline\tcandidate\tdifference\tverdict\n")
	for _, x := range r.Rows {
		fmt.Fprintf(&b, "%s\t%s\t%s\t%s\t%s\t%s\n", x.ID, x.Score, num(x.Baseline), num(x.Candidate), num(x.Diff), x.Verdict)
	}
	for _, s := range r.Stale {
		fmt.Fprintf(&b, "stale baseline\t%s\t%s\n", s.ID, s.Reason)
	}
	for _, x := range r.Rows {
		for _, f := range x.Flipped {
			fmt.Fprintf(&b, "ranking differs at ratio\t%s\t%s\t%s\t(reference ranking: %s)\n", x.ID, num(f.Ratio), f.Outcome, f.AtRef)
		}
	}
	return b.String()
}

// ReferenceText is the line stating the import and export value every cost in
// the report uses (JRN-TUNE-CONTROL-001.C2).
func ReferenceText(c Config) string {
	return fmt.Sprintf("reference\timport_value\t%s\texport_value\t%s\n", num(c.ImportValue), num(c.ExportValue))
}

func num(v float64) string {
	if v == 0 {
		v = 0 // no negative zero
	}
	return strconv.FormatFloat(v, 'f', 3, 64)
}

// Agreement is whether recorded days rank a change the way generated days do
// (JRN-TUNE-CONTROL-001.C4): the net-cost outcome of the recorded total
// against the generated total's.
type Agreement struct {
	// Judged is false when either report holds no total, so there is no
	// ranking to compare.
	Judged bool
	// Agree is whether the two totals' outcomes are equal.
	Agree bool
	// Generated and Recorded are the totals' net-cost outcomes (better, worse
	// or tie).
	Generated, Recorded string
	// Differing are the recorded days whose own outcome differs from the
	// generated total's, in report order.
	Differing []DayOutcome
}

// DayOutcome is one recorded day's net-cost outcome.
type DayOutcome struct{ ID, Outcome string }

// Judge compares the generated report's total net-cost outcome with the
// recorded report's and lists the recorded days that rank otherwise. It is
// pure.
func Judge(generated, recorded Report) Agreement {
	var a Agreement
	find := func(r Report, id string) (string, bool) {
		for _, x := range r.Rows {
			if x.ID == id && x.Score == NetCost {
				return x.Outcome, true
			}
		}
		return "", false
	}
	g, okG := find(generated, generated.TotalID)
	rc, okR := find(recorded, recorded.TotalID)
	if !okG || !okR {
		return a
	}
	a.Judged, a.Generated, a.Recorded, a.Agree = true, g, rc, g == rc
	for _, x := range recorded.Rows {
		if x.Score == NetCost && x.ID != recorded.TotalID && x.Outcome != g {
			a.Differing = append(a.Differing, DayOutcome{x.ID, x.Outcome})
		}
	}
	return a
}

// Text is the agreement as tab-separated lines: agree, or ranking differs
// naming both outcomes, then one line per recorded day that ranks otherwise
// than the generated total.
func (a Agreement) Text() string {
	var b strings.Builder
	switch {
	case !a.Judged:
		b.WriteString("real and generated days\tnot judged\ta total is missing\n")
	case a.Agree:
		fmt.Fprintf(&b, "real and generated days\tagree\tnet cost: %s\n", a.Generated)
	default:
		fmt.Fprintf(&b, "real and generated days\t%s\tgenerated: %s\trecorded: %s\n", RankingFlips, a.Generated, a.Recorded)
	}
	for _, d := range a.Differing {
		fmt.Fprintf(&b, "recorded day differs\t%s\t%s\t(generated total: %s)\n", d.ID, d.Outcome, a.Generated)
	}
	return b.String()
}
