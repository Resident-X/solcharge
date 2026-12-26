package commission

import (
	"fmt"
	"strings"
	"time"
)

// Report is the human report of one load's check: what each step commanded
// and the load's response, the fail-safe, the energy, the part of the range
// not reached, and every finding, with the verdict first.
// (REQ-COMMISSIONING-CHECK-001.C5).
func Report(load string, r Record, configPath string) string {
	var b strings.Builder
	verdict := "PASSED"
	if !r.Passed {
		verdict = "FAILED"
	}
	fmt.Fprintf(&b, "load %s: commissioning check %s\n", load, verdict)
	if r.Identity != "" {
		fmt.Fprintf(&b, "  device: %s (%s)\n", r.Identity, r.DeviceType)
	}
	for i, s := range r.Steps {
		held := ""
		if s.HeldBackBy != "" {
			held = fmt.Sprintf(", held back from %.0f W by %s", s.RequestedW, s.HeldBackBy)
		}
		site := ""
		if s.SiteCompared {
			site = fmt.Sprintf("; its draw changed %+.0f W, the site's grid %+.0f W (%s)",
				s.LoadChangeW, s.SiteChangeW, yes(s.SiteAgrees, "agree", "do not agree"))
		}
		fmt.Fprintf(&b, "  step %d: commanded %.0f W%s; drew %.0f W (expected %.0f W, %s)%s\n",
			i+1, s.CommandedW, held, s.MeasuredW, s.ExpectedW, yes(s.Followed, "followed", "did not follow"), site)
	}
	if r.FailSafe.Observed {
		fmt.Fprintf(&b, "  fail-safe: engaged %s after refreshing stopped, the load falling to %.0f W\n",
			time.Duration(r.FailSafe.After), r.FailSafe.DrawW)
	} else {
		fmt.Fprintf(&b, "  fail-safe: not observed to engage\n")
	}
	if r.Energy.Compared {
		fmt.Fprintf(&b, "  energy: reported %.1f Wh, measured draw integrates to %.1f Wh (%s)\n",
			r.Energy.ReportedWh, r.Energy.IntegratedWh, yes(r.Energy.Agrees, "agree", "do not agree"))
	} else {
		fmt.Fprintf(&b, "  energy: not compared\n")
	}
	if u := r.Unreached; u != nil {
		fmt.Fprintf(&b, "  range not reached: %.0f W to %.0f W, held back by %s; it is not yet commissioned\n", u.FromW, u.ToW, u.Limit)
	}
	for _, f := range r.Findings {
		fmt.Fprintf(&b, "  finding [%s]: %s\n", f.Kind, f.Message)
	}
	if p := r.Proposal; p != nil {
		fmt.Fprintf(&b, "  proposal %s for load %s, bound to the configuration as it stands:\n", p.ID, p.Load)
		for _, c := range p.Changes {
			fmt.Fprintf(&b, "    %s: %s -> %s (%s; %s)\n", c.Path, c.Current, c.Proposed, c.Class, c.Measurement)
		}
		fmt.Fprintf(&b, "  to adopt it run: %s\n", AdoptCommand(configPath, p.ID))
	}
	for _, f := range r.Faults {
		fmt.Fprintf(&b, "  fault [%s]: %s\n", f.Kind, f.Statement)
	}
	return b.String()
}

// ForSimulation is the record as a simulation run states it: every finding,
// with no proposed configuration change and nothing saying that a device, its
// wiring or the configuration must be changed, since there is no real device to
// change (DEC-SIMULATE-COMMISSIONS-EACH-SIMULATED-DEVICE).
func (r Record) ForSimulation() Record {
	r.Proposal, r.Faults = nil, nil
	r.Findings = append([]Finding{}, r.Findings...)
	for i, f := range r.Findings {
		r.Findings[i].Message, r.Findings[i].advice = strings.TrimSuffix(f.Message, f.advice), ""
	}
	return r
}

func yes(ok bool, y, n string) string {
	if ok {
		return y
	}
	return n
}

// FailureWith is [Record.Failure] with the proposal the record carries named,
// by its identity and the command that adopts it on the configuration file at
// path.
func (r Record) FailureWith(path string) string {
	f := r.Failure()
	if f == "" || r.Proposal == nil {
		return f
	}
	return f + "; " + r.Proposal.Notice(path)
}

// Failure is, for a check that did not pass, what it found in plain words: the
// load's report carries it until the next check ends; empty for a pass.
func (r Record) Failure() string {
	if r.Passed {
		return ""
	}
	var parts []string
	for _, f := range r.Findings {
		parts = append(parts, f.Kind+": "+f.Message)
	}
	if len(parts) == 0 {
		return "the check did not pass"
	}
	return strings.Join(parts, "; ")
}
