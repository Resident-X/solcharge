package ocpp_test

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// failSafeID is the id of the charging profile the driver installs as the
// charger's fail-safe.
const failSafeID = 1

// clearsFrom are the clears sent to the charge point from call k on.
func clearsFrom(t *testing.T, cp *simcp.ChargePoint, k int) []ocppj.ClearChargingProfileReq {
	t.Helper()
	var out []ocppj.ClearChargingProfileReq
	for _, c := range cp.Calls()[k:] {
		if c.Action != ocppj.ClearChargingProfile {
			continue
		}
		var req ocppj.ClearChargingProfileReq
		if err := json.Unmarshal(c.Payload, &req); err != nil {
			t.Fatal(err)
		}
		out = append(out, req)
	}
	return out
}

// removesFailSafe reports whether a clear could remove the fail-safe, the
// default profile at stack level 0 on connector 0, as OCPP 1.6 matches a
// clear: by id where it names one, else by every other field it names.
func removesFailSafe(req ocppj.ClearChargingProfileReq) bool {
	if req.ID != nil {
		return *req.ID == failSafeID
	}
	return (req.ChargingProfilePurpose == "" || req.ChargingProfilePurpose == ocppj.TxDefaultProfile) &&
		(req.ConnectorID == nil || *req.ConnectorID == 0) && (req.StackLevel == nil || *req.StackLevel == 0)
}

// noClearRemovesFailSafe fails any clear from call k on that could remove the
// fail-safe.
func noClearRemovesFailSafe(t *testing.T, cp *simcp.ChargePoint, k int) {
	t.Helper()
	for _, req := range clearsFrom(t, cp, k) {
		if removesFailSafe(req) {
			t.Errorf("the driver sent a clear that removes its own fail-safe: %+v", req)
		}
	}
}

// neverAboveFloor fails any limit the charge point had in force, sampled
// after every frame it received and every call it handled from sample k on,
// above the floor.
func neverAboveFloor(t *testing.T, cp *simcp.ChargePoint, k int, when string) {
	t.Helper()
	seen := cp.LimitsSeen()[k:]
	if len(seen) == 0 {
		t.Fatalf("%s: no limit sampled", when)
	}
	for i, a := range seen {
		if a > floorA {
			t.Fatalf("%s: the charger's limit was %v A after frame %d of %v, above its %v A floor", when, a, i, seen, floorA)
		}
	}
}

// every is a reaction that treats each call matching as react, and answers
// every other; hits counts the calls it matched.
func every(match func(simcp.Call) bool, react simcp.Reaction, hits *atomic.Int32) func(simcp.Call) simcp.Reaction {
	return func(c simcp.Call) simcp.Reaction {
		if match(c) {
			hits.Add(1)
			return react
		}
		return simcp.Answer
	}
}

// isInstall matches the install of the fail-safe.
func isInstall(c simcp.Call) bool {
	return c.Action == ocppj.SetChargingProfile && strings.Contains(string(c.Payload), `"chargingProfileId":1,`)
}

// clearOf matches a clear at stack level k on every connector.
func clearOf(k int) func(simcp.Call) bool {
	return func(c simcp.Call) bool {
		if c.Action != ocppj.ClearChargingProfile {
			return false
		}
		var req ocppj.ClearChargingProfileReq
		return json.Unmarshal(c.Payload, &req) == nil && req.ConnectorID == nil && req.StackLevel != nil && *req.StackLevel == k
	}
}

// clearOn matches a clear on connector n.
func clearOn(n int) func(simcp.Call) bool {
	return func(c simcp.Call) bool {
		if c.Action != ocppj.ClearChargingProfile {
			return false
		}
		var req ocppj.ClearChargingProfileReq
		return json.Unmarshal(c.Payload, &req) == nil && req.ConnectorID != nil && *req.ConnectorID == n
	}
}

// REQ-LINK-ESTABLISHMENT-001.C2, .C4, DEC-CHARGER-ADMISSION-AND-PAUSE,
// DEC-DEVICES-OWN-THEIR-FAIL-SAFE: on establishment the charger is never left
// without a floor-level limit. Its fail-safe is installed first and other
// profiles cleared only after, by scope, so with the fail-safe kept from the
// last link, a link dropped right after the install, a clear refused or timed
// out, or the install refused or timed out never leave the simulated
// charger's limit above its floor between any two frames; the fail-safe is
// confirmed only when the install was accepted and every clear answered, and
// nothing the driver sends removes the fail-safe.
func TestEstablishmentNeverLeavesChargerWithoutFloorLimit(t *testing.T) {
	cases := []struct {
		name  string
		match func(simcp.Call) bool
		react simcp.Reaction
	}{
		{"link dropped after the install", isInstall, simcp.AnswerThenDrop},
		{"link dropped after a clear", clearOf(1), simcp.AnswerThenDrop},
		{"a clear refused", clearOf(1), simcp.Refuse},
		{"a clear timed out", clearOf(1), simcp.Ignore},
		{"the install refused", isInstall, simcp.Refuse},
		{"the install timed out", isInstall, simcp.Ignore},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.connect(r.cp)
			r.advance(10*time.Second, 5*time.Second)
			if !r.d.Report().FailSafeConfirmed() || r.cp.LimitA() > floorA {
				t.Fatalf("the first link: %+v, limit %v A", r.d.Report(), r.cp.LimitA())
			}
			r.cp.DropLink()
			eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
			k, kc := len(r.cp.LimitsSeen()), len(r.cp.Calls())
			var hits atomic.Int32
			r.cp.React(every(tc.match, tc.react, &hits))
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := r.cp.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			eventually(t, "the hostile call arrives", func() bool { return hits.Load() > 0 })
			switch tc.react {
			case simcp.AnswerThenDrop:
				eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
				r.resync()
			case simcp.Ignore:
				// The call times out, the establishment goes on, and its
				// retry is left unanswered too.
				r.clk.Advance(r.inst.Tuning().CallTimeout)
				eventually(t, "the retry arrives", func() bool { return hits.Load() > 1 })
			default:
				r.settle()
			}
			if rep := r.d.Report(); rep.FailSafeConfirmed() {
				t.Errorf("after %s: %+v, want the fail-safe unconfirmed", tc.name, rep)
			}
			if !slices.Contains(r.cp.Profiles(), failSafeID) {
				t.Errorf("after %s the charger holds profiles %v, want its fail-safe kept", tc.name, r.cp.Profiles())
			}
			if tc.react == simcp.Refuse {
				if p := r.pass(amps(16), core.BindingLatest); p.Command().W > floorA*volts {
					t.Errorf("after %s: passed %+v (%s), want no more than the floor", tc.name, p.Command(), p.Reason())
				}
				for _, a := range limits(t, r.cp, kc) {
					if a > floorA {
						t.Errorf("after %s the driver sent a %v A limit", tc.name, a)
					}
				}
			}
			neverAboveFloor(t, r.cp, k, tc.name)

			// Once the charger answers, the fail-safe is confirmed, on a
			// retry or on the next link, still never above the floor.
			r.cp.React(nil)
			switch tc.react {
			case simcp.AnswerThenDrop:
				r.connect(r.cp)
			case simcp.Ignore:
				r.clk.Advance(r.inst.Tuning().CallTimeout)
				r.settle()
			}
			r.advance(r.inst.Tuning().CallTimeout+5*time.Second, 2500*time.Millisecond)
			if rep := r.d.Report(); !rep.FailSafeConfirmed() {
				t.Errorf("once the charger answers every call: %+v, want the fail-safe confirmed", rep)
			}
			neverAboveFloor(t, r.cp, k, tc.name+", then answered")
			noClearRemovesFailSafe(t, r.cp, kc)
		})
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C2, .C4: every
// default profile another party left is cleared, by scope, before the
// fail-safe counts as confirmed: a vendor's at stack level 0 on connector 1,
// and at stack level 3 on connector 0 and on connector 1, each of which would
// override the fail-safe, and one on a second connector. Each level above the
// fail-safe's is cleared on every connector, and level 0 on each connector
// but connector 0, so no clear can remove the fail-safe; while one clear is
// unanswered the fail-safe stays unconfirmed. On a reconnect the same holds
// with the fail-safe kept from before.
func TestEstablishmentClearsEveryOtherDefaultProfile(t *testing.T) {
	r := newRig(t)
	const top = 4
	r.use(r.newCP("wallbox", "", func(o *simcp.Options) { o.Connectors, o.MaxStackLevel = 2, top }))
	vendor := func(id, stack int) ocppj.ChargingProfile {
		return ocppj.ChargingProfile{ChargingProfileID: id, StackLevel: stack, ChargingProfilePurpose: ocppj.TxDefaultProfile,
			ChargingProfileKind: ocppj.Relative, ChargingSchedule: ocppj.ChargingSchedule{ChargingRateUnit: "A",
				ChargingSchedulePeriod: []ocppj.ChargingSchedulePeriod{{StartPeriod: 0, Limit: 32}}}}
	}
	for i := range 2 {
		r.cp.Install(1, vendor(55, 0))
		r.cp.Install(0, vendor(77, 3))
		r.cp.Install(1, vendor(91, 3))
		r.cp.Install(2, vendor(66, 0))
		if r.cp.LimitA() != 32 {
			t.Fatalf("the vendor's profiles give %v A, want 32", r.cp.LimitA())
		}
		k := len(r.cp.Calls())
		var hits atomic.Int32
		if i == 0 {
			// The last clear, of level 0 on connector 2, refused.
			r.cp.React(every(clearOn(2), simcp.Refuse, &hits))
		}
		r.connect(r.cp)
		if i == 0 {
			if hits.Load() == 0 {
				t.Fatalf("the last clear never arrived: %v", actions(r.cp, k))
			}
			if rep := r.d.Report(); rep.FailSafeConfirmed() || !slices.Contains(r.cp.Profiles(), 66) {
				t.Fatalf("with a clear refused: %+v, profiles %v; want the fail-safe unconfirmed", rep, r.cp.Profiles())
			}
			r.cp.React(nil)
			r.advance(r.inst.Tuning().CallTimeout+5*time.Second, 2500*time.Millisecond)
		}
		if got := r.cp.Profiles(); !slices.Equal(got, []int{failSafeID}) {
			t.Errorf("profiles after establishment: %v, want only the fail-safe (%d)", got, failSafeID)
		}
		if rep := r.d.Report(); !rep.FailSafeConfirmed() {
			t.Errorf("with every clear answered: %+v, want the fail-safe confirmed", rep)
		}
		if r.cp.LimitA() > floorA {
			t.Errorf("after establishment the charger's limit is %v A, above its floor", r.cp.LimitA())
		}
		if got := actions(r.cp, k); !failSafeFirst(got) {
			t.Errorf("the calls: %v, want the fail-safe installed before any clear", got)
		}
		noClearRemovesFailSafe(t, r.cp, k)
		var levels, connectors []int
		for _, req := range clearsFrom(t, r.cp, k) {
			switch {
			case req.ChargingProfilePurpose == ocppj.TxProfile:
			case req.ChargingProfilePurpose != ocppj.TxDefaultProfile || req.StackLevel == nil || req.ID != nil:
				t.Errorf("a clear of default profiles names %+v, want a purpose and a stack level", req)
			case req.ConnectorID == nil:
				levels = append(levels, *req.StackLevel)
			case *req.StackLevel == 0:
				connectors = append(connectors, *req.ConnectorID)
			default:
				t.Errorf("a clear names %+v, want a level above 0 on every connector or level 0 on one", req)
			}
		}
		for l := 1; l <= top; l++ {
			if !slices.Contains(levels, l) {
				t.Errorf("stack level %d was never cleared on every connector: %v", l, levels)
			}
		}
		if !slices.Contains(connectors, 1) || !slices.Contains(connectors, 2) {
			t.Errorf("level 0 was cleared on connectors %v, want 1 and 2", connectors)
		}
		r.cp.DropLink()
		eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C1: a charger
// that does not report ChargeProfileMaxStackLevel lacks the smart-charging
// capability: it is reported, and never commanded.
func TestNoMaxStackLevelIsMissingCapability(t *testing.T) {
	r := newRig(t)
	r.use(r.newCP("wallbox", "", func(o *simcp.Options) { o.MaxStackLevel = -1 }))
	r.connect(r.cp)
	r.advance(10*time.Second, 5*time.Second)
	rep := r.d.Report()
	if !has(rep, load.MissingCapability) || rep.FailSafeConfirmed() {
		t.Fatalf("without %s: %+v", ocppj.ChargeProfileMaxStackLevel, rep)
	}
	for _, c := range rep.Conditions {
		if c.Kind == load.MissingCapability && !strings.Contains(c.Cause, ocppj.ChargeProfileMaxStackLevel) {
			t.Errorf("the cause %q does not name the key", c.Cause)
		}
	}
	if err := r.d.Send(r.pass(amps(16), core.BindingLatest)); err == nil {
		t.Error("a command to a charger lacking a capability was accepted for sending")
	}
	r.advance(10*time.Second, 5*time.Second)
	if got := limits(t, r.cp, 0); len(got) != 0 {
		t.Errorf("a charger lacking smart charging was sent limits %v", got)
	}
	for _, a := range actions(r.cp, 0) {
		if a == ocppj.RemoteStartTransaction || a == ocppj.RemoteStopTransaction {
			t.Errorf("a charger lacking smart charging was sent %s", a)
		}
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE: a charger reporting a stack-level ceiling or
// a connector count outside the sane range lacks the smart-charging capability:
// it is reported with the key named, never commanded, and no clear is looped
// over the absurd value.
func TestOutOfRangeReportsAreMissingCapability(t *testing.T) {
	for _, tc := range []struct {
		name, key string
		opt       func(o *simcp.Options)
	}{
		{"ceiling 0", ocppj.ChargeProfileMaxStackLevel, func(o *simcp.Options) { o.ReportedStackLevel = "0" }},
		{"ceiling 10^9", ocppj.ChargeProfileMaxStackLevel, func(o *simcp.Options) { o.ReportedStackLevel = "1000000000" }},
		{"connectors 10^9", ocppj.NumberOfConnectors, func(o *simcp.Options) { o.ReportedConnectors = "1000000000" }},
		{"connectors 0", ocppj.NumberOfConnectors, func(o *simcp.Options) { o.ReportedConnectors = "0" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t)
			r.use(r.newCP("wallbox", "", tc.opt))
			r.connect(r.cp)
			r.advance(10*time.Second, 5*time.Second)
			rep := r.d.Report()
			if !has(rep, load.MissingCapability) || rep.FailSafeConfirmed() {
				t.Fatalf("%s: %+v", tc.name, rep)
			}
			named := false
			for _, c := range rep.Conditions {
				if c.Kind == load.MissingCapability && strings.Contains(c.Cause, tc.key) {
					named = true
				}
			}
			if !named {
				t.Errorf("no missing-capability cause names %s: %+v", tc.key, rep.Conditions)
			}
			if err := r.d.Send(r.pass(amps(16), core.BindingLatest)); err == nil {
				t.Error("a command to a charger lacking a capability was accepted for sending")
			}
			r.advance(10*time.Second, 5*time.Second)
			if got := limits(t, r.cp, 0); len(got) != 0 {
				t.Errorf("sent limits %v", got)
			}
			if n := len(clearsFrom(t, r.cp, 0)); n > 100 {
				t.Errorf("%d clears sent, want no loop over the reported value", n)
			}
			if n := len(r.cp.Calls()); n > 200 {
				t.Errorf("%d frames sent", n)
			}
		})
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE: a start of a transaction is withheld with
// the command it would carry: after a pause stopped the transaction, a resume
// above the floor judged while the fail-safe was confirmed, delivered once it
// no longer is on the same link, starts no transaction and is reported not
// delivered.
func TestStartWithheldWithItsCommand(t *testing.T) {
	r := newRig(t)
	r.running(16)
	r.cp.RefuseProfiles(true)
	r.pass(amps(0), core.BindingNoSustainedSurplus)
	r.advance(10*time.Second, 5*time.Second)
	if r.cp.Transaction() != 0 {
		t.Fatal("the pause's fallback did not stop the transaction")
	}
	r.cp.RefuseProfiles(false)
	r.d.SetObservedStepA(0)                         // the rejected pause was a disagreement
	r.pass(amps(0), core.BindingNoSustainedSurplus) // the gate sees it stopped
	r.site.Measure()
	snap := r.paths.Control.Snapshot()
	if rep, _ := snap.Report("charger"); !rep.FailSafeConfirmed() {
		t.Fatalf("the snapshot does not see the fail-safe confirmed: %+v", rep)
	}
	r.cp.SetClockSkew(-3 * time.Minute)
	r.cp.SetFault(true) // statuses stamped by the skewed clock
	r.cp.SetFault(false)
	r.settle()
	if r.d.Report().FailSafeConfirmed() {
		t.Fatal("the fail-safe is still confirmed after a timestamp out of the tolerated skew")
	}
	k := len(r.cp.Calls())
	ps := r.paths.Control.Pass([]load.Issued{{Load: "charger", Command: amps(10), Binding: core.BindingLatest}},
		snap, load.Passes{"charger": true})
	r.settle()
	if ps[0].Command().W != 10*volts {
		t.Fatalf("the gate passed %+v (%s), want 10 A on the snapshot's confirmed fail-safe", ps[0].Command(), ps[0].Reason())
	}
	if got := actions(r.cp, k); slices.Contains(got, ocppj.RemoteStartTransaction) || len(limits(t, r.cp, k)) != 0 {
		t.Errorf("on an unconfirmed fail-safe the driver sent %v, want nothing", got)
	}
	if rep := r.d.Report(); !rep.Refused {
		t.Errorf("a command not sent: %+v, want it reported not delivered", rep)
	}
	// REQ-OBSERVED-ONLY-TIGHTENS-001.C1: nor is it taken for the charger
	// disagreeing.
	if a := r.d.ObservedStepA(); a != 0 {
		t.Errorf("a withheld command was observed: step %g A", a)
	}
}
