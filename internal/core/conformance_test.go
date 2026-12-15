package core

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// DEC-CORE-PER-KIND-CONTROLLER, OBL-SAFETY-001.C1, OBL-SAFETY-001.C12,
// OBL-SAFETY-001.C13, REQ-CAP-REDUCTION-001.C1: the rules that guard stale
// data, peak import and the import limit hold from the data for every kind
// controllerFor supports, through the decision boundary, so a kind added to
// [supportedKinds] inherits them with no rule of its own.
func TestSharedRulesHoldForEveryKind(t *testing.T) {
	for kind, cfg := range supportedKinds() {
		cfg.ImportLimitW = 5000
		cfg.Load.Protections = protect.Declared{}
		k := cfg.controllerFor(cfg.Control)
		const runW = 3000
		running := func() State { return State{Command: k.levels().Command(runW), SentAt: t0} }
		// run is the load running, ticked each 5 s for d, with mod on each
		// tick's inputs; it returns the last decision.
		run := func(d time.Duration, mod func(*Inputs, time.Time)) Decision {
			st := running()
			var dec Decision
			for at := time.Duration(0); at <= d; at += 5 * time.Second {
				n := t0.Add(at)
				in := freshAt(n, 0, runW)
				in.RunState = protect.Running
				mod(&in, n)
				dec, st = cfg.decideWith(nil, in, st, n, nil)
			}
			return dec
		}
		t.Run("stale site data never raises a load, from off or running", func(t *testing.T) {
			quiet := func(in *Inputs, _ time.Time) {
				in.Site.Grid.Received, in.Site.PV.Received = t0, t0
				in.AllowanceW = 0
			}
			d := run(3*time.Minute, quiet)
			if d.Command.W() > runW {
				t.Errorf("kind %d: stale data raised the command to %v", kind, d.Command)
			}
			// From off, a start on stale data stays off.
			in := freshAt(t0.Add(time.Minute), -3000, 0)
			in.Site.Grid.Received, in.Site.PV.Received = t0, t0
			if d, _ := cfg.decideWith(nil, in, State{}, t0.Add(time.Minute), nil); d.Command.W() != 0 {
				t.Errorf("kind %d: a start on stale data decided %v", kind, d.Command)
			}
		})
		t.Run("the load with no allowance is stopped after the stale grace", func(t *testing.T) {
			d := run(cfg.StaleGrace+2*time.Minute, func(in *Inputs, _ time.Time) {
				in.Site.Grid.Received, in.Site.PV.Received = t0, t0
				in.AllowanceW = 0
			})
			if d.Command.W() != 0 || d.Binding != BindingStale {
				t.Errorf("kind %d: past the grace decided %v by %q, want off, stale", kind, d.Command, d.Binding)
			}
		})
		t.Run("the peak-import cap lowers a load drawing over it", func(t *testing.T) {
			d := run(2*time.Minute, func(in *Inputs, n time.Time) {
				in.Site.Grid = site.Reading{Value: 8000, Received: n}
				in.PeakCapW = 4000
				in.AllowanceW = runW
			})
			if !(d.Command.W() < runW) || d.Binding != BindingImportCap {
				t.Errorf("kind %d: over the peak cap decided %v by %q, want lowered, import cap", kind, d.Command, d.Binding)
			}
		})
		t.Run("the import limit lowers a load over it", func(t *testing.T) {
			d := run(2*time.Minute, func(in *Inputs, n time.Time) {
				in.Site.Grid = site.Reading{Value: 9000, Received: n}
				in.AllowanceW = runW
			})
			if !(d.Command.W() < runW) || d.Binding != BindingImportCap {
				t.Errorf("kind %d: over the import limit decided %v by %q, want lowered, import cap", kind, d.Command, d.Binding)
			}
		})
		t.Run("a fault stops the load", func(t *testing.T) {
			d := run(5*time.Second, func(in *Inputs, _ time.Time) { in.Fault = true })
			if d.Command.W() != 0 || d.Binding != BindingFault {
				t.Errorf("kind %d: a fault decided %v by %q", kind, d.Command, d.Binding)
			}
		})
		t.Run("requests set the command", func(t *testing.T) {
			d := run(5*time.Second, func(in *Inputs, _ time.Time) { in.Request = Request{Kind: RequestStop} })
			if d.Command.W() != 0 || d.Binding != BindingRequest {
				t.Errorf("kind %d: a stop request decided %v by %q", kind, d.Command, d.Binding)
			}
			d = run(5*time.Second, func(in *Inputs, _ time.Time) { in.Request = Request{Kind: RequestForced, W: 2200} })
			// A forced run goes to its set power, rounded to a level the kind
			// can give: an on/off load's one level is its on draw.
			wantW := 2200.0
			if kind == KindOnOff {
				wantW = cfg.Load.OnW
			}
			if d.Command.W() != wantW || d.Binding != BindingRequest {
				t.Errorf("kind %d: a forced run decided %v by %q, want %v W", kind, d.Command, d.Binding, wantW)
			}
		})
	}
}
