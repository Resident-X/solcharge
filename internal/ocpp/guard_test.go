package ocpp_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// relinks are the ways a charger's link is established anew between a
// snapshot and the send of a command judged on it, each leaving the new
// establishment's fail-safe refused.
var relinks = []struct {
	name string
	do   func(r *rig)
}{
	{"reconnect", func(r *rig) {
		r.cp.DropLink()
		eventually(r.t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
		r.cp.RefuseProfiles(true)
		r.connect(r.cp)
	}},
	{"reboot", func(r *rig) {
		r.cp.RefuseProfiles(true)
		r.cp.Reboot()
		r.settle()
	}},
}

// noneAboveFloor fails any limit above the floor sent to the charge point
// from call k on.
func noneAboveFloor(t *testing.T, r *rig, k int, when string) {
	t.Helper()
	for _, a := range limits(t, r.cp, k) {
		if a > floorA {
			t.Errorf("%s: a limit of %v A reached the charger, above its %v A floor: %v", when, a, floorA, limits(t, r.cp, k))
			return
		}
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C2: a command
// the gate passed on one link's confirmed fail-safe is never delivered on a
// link established after it, whether the charger reconnected or rebooted on
// the same connection: the driver refuses it as judged against an earlier
// link, so nothing above the floor reaches a charger whose new link refused
// the fail-safe, then or on any later kick.
func TestCommandJudgedOnEarlierLinkNeverSent(t *testing.T) {
	for _, c := range relinks {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.connect(r.cp)
			r.advance(10*time.Second, 5*time.Second)
			r.site.Measure()
			snap := r.paths.Control.Snapshot()
			if rep, _ := snap.Report("charger"); !rep.FailSafeConfirmed() {
				t.Fatalf("the snapshot does not see the fail-safe confirmed: %+v", rep)
			}
			k := len(r.cp.Calls())
			c.do(r)
			if rep := r.d.Report(); rep.FailSafeConfirmed() {
				t.Fatalf("the new establishment's fail-safe is confirmed though refused: %+v", rep)
			}
			ps := r.paths.Control.Pass([]load.Issued{{Load: "charger", Command: amps(16), Binding: core.BindingLatest}},
				snap, map[string]bool{"charger": true})
			r.settle()
			if ps[0].Reason() != load.ReasonNotDelivered || ps[0].Command().W > floorA*volts {
				t.Errorf("passed %+v (%s), want it not delivered", ps[0].Command(), ps[0].Reason())
			}
			if err := r.d.Send(ps[0]); !errors.Is(err, load.ErrStaleLink) {
				t.Errorf("the driver took a command judged on the earlier link: %v", err)
			}
			noneAboveFloor(t, r, k, "after the relink")
			r.advance(3*time.Minute, 5*time.Second)
			noneAboveFloor(t, r, k, "on later kicks")
		})
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C2: a command
// sent above the floor on one link is never re-sent on the link that
// replaces it: its refresh, due on a later kick, belongs to the earlier link.
func TestRelinkBetweenKicksResendsNothingAboveFloor(t *testing.T) {
	for _, c := range relinks {
		t.Run(c.name, func(t *testing.T) {
			r := newRig(t)
			r.running(16)
			k := len(r.cp.Calls())
			c.do(r)
			r.advance(3*time.Minute, 5*time.Second)
			noneAboveFloor(t, r, k, "after the relink")
		})
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C2: the driver
// itself never sends a level above the floor on a link whose fail-safe is not
// confirmed: a command the gate passed while the fail-safe was confirmed,
// delivered after it stopped being confirmed on the same link (the charger's
// clock found out of the tolerated skew), is sent at the floor.
func TestDriverClampsToFloorOnUnconfirmedFailSafe(t *testing.T) {
	r := newRig(t)
	r.connect(r.cp)
	r.advance(10*time.Second, 5*time.Second)
	r.site.Measure()
	snap := r.paths.Control.Snapshot()
	if rep, _ := snap.Report("charger"); !rep.FailSafeConfirmed() {
		t.Fatalf("the snapshot does not see the fail-safe confirmed: %+v", rep)
	}
	link := r.d.Report().Link
	r.cp.SetClockSkew(-3 * time.Minute)
	r.cp.Suspend(true) // a status stamped by the skewed clock
	r.settle()
	if rep := r.d.Report(); rep.FailSafeConfirmed() || !rep.Link.Equal(link) {
		t.Fatalf("after a timestamp out of the tolerated skew on the same link: %+v", rep)
	}
	k := len(r.cp.Calls())
	ps := r.paths.Control.Pass([]load.Issued{{Load: "charger", Command: amps(16), Binding: core.BindingLatest}},
		snap, map[string]bool{"charger": true})
	r.settle()
	if ps[0].Command().W != 16*volts {
		t.Fatalf("the gate passed %+v (%s), want 16 A on the snapshot's confirmed fail-safe", ps[0].Command(), ps[0].Reason())
	}
	got := limits(t, r.cp, k)
	if len(got) == 0 {
		t.Fatal("nothing was sent")
	}
	noneAboveFloor(t, r, k, "on an unconfirmed fail-safe")
}

// REQ-LINK-ESTABLISHMENT-001.C3: a new connection does not become current
// while a frame on the link it replaces is part way through its write; the
// replaced link takes no new frame from the moment it is being replaced, and
// none after.
func TestReplacedLinkWriteFinishesBeforeSwap(t *testing.T) {
	r := newRig(t)
	old := r.cp
	r.connect(old)
	oldLink := r.d.Report().Link
	next := r.newCP("wallbox", "")
	r.use(next)
	release := r.d.HoldWrite()
	done := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		done <- next.Connect(ctx)
	}()
	eventually(t, "the new connection starts replacing the old", r.d.Replacing)
	oldCalls := len(old.Calls())
	time.Sleep(20 * time.Millisecond) // the swap would have had time to happen
	if rep := r.d.Report(); !rep.Link.Equal(oldLink) {
		t.Fatalf("the new link became current at %s while a write on the old one was under way", rep.Link)
	}
	release()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	r.advance(10*time.Second, 5*time.Second)
	if !r.d.Report().Link.After(oldLink) {
		t.Fatal("the new link never became current")
	}
	if n := len(old.Calls()); n != oldCalls {
		t.Errorf("the replaced link received %v once it was being replaced", actions(old, oldCalls))
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE, REQ-LINK-ESTABLISHMENT-001.C4: on
// establishment every default charging profile on connector 0 other than the
// system's own fail-safe is cleared, whoever set it: one a vendor's cloud set
// at a higher stack level, which would override the fail-safe, is cleared,
// and one at the fail-safe's own stack level is replaced by it. The
// fail-safe is never cleared by the clearing.
func TestEstablishmentClearsEveryOtherDefaultProfile(t *testing.T) {
	r := newRig(t)
	vendor := func(id, stack int) ocppj.ChargingProfile {
		return ocppj.ChargingProfile{ChargingProfileID: id, StackLevel: stack, ChargingProfilePurpose: ocppj.TxDefaultProfile,
			ChargingProfileKind: ocppj.Relative, ChargingSchedule: ocppj.ChargingSchedule{ChargingRateUnit: "A",
				ChargingSchedulePeriod: []ocppj.ChargingSchedulePeriod{{StartPeriod: 0, Limit: 32}}}}
	}
	r.cp.Install(0, vendor(77, 5))
	r.cp.Install(0, vendor(55, 0))
	if r.cp.LimitA() != 32 {
		t.Fatalf("the vendor's profiles give %v A, want 32", r.cp.LimitA())
	}
	for range 2 { // and again on a reconnect, with the fail-safe kept from before
		k := len(r.cp.Calls())
		r.connect(r.cp)
		if got := r.cp.Profiles(); !slices.Equal(got, []int{1}) {
			t.Errorf("profiles after establishment: %v, want only the fail-safe (1)", got)
		}
		if r.cp.LimitA() > floorA {
			t.Errorf("after establishment the charger's limit is %v A, above its floor", r.cp.LimitA())
		}
		for _, c := range r.cp.Calls()[k:] {
			if c.Action != ocppj.ClearChargingProfile {
				continue
			}
			var req ocppj.ClearChargingProfileReq
			if err := json.Unmarshal(c.Payload, &req); err != nil {
				t.Fatal(err)
			}
			if req.ChargingProfilePurpose != ocppj.TxProfile && (req.StackLevel == nil || *req.StackLevel < 1 || req.ID != nil) {
				t.Errorf("a clear that could reach the fail-safe: %s", c.Payload)
			}
		}
		r.cp.DropLink()
		eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	}
}

// REQ-LINK-ESTABLISHMENT-001.C1, DEC-CHARGER-ADMISSION-AND-PAUSE: a charger
// that does not report the highest stack level it takes a profile at cannot
// have a default limit set above its fail-safe cleared, so it lacks a
// capability its declaration relies on: reported, and never commanded.
func TestNoMaxStackLevelIsMissingCapability(t *testing.T) {
	r := newRig(t)
	cp := simcp.New(simcp.Options{URL: r.url, ID: "wallbox", Clock: r.clk, MaxStackLevel: -1})
	cp.Plug(true)
	r.site.Register(cp)
	t.Cleanup(cp.Close)
	r.use(cp)
	r.connect(cp)
	r.advance(10*time.Second, 5*time.Second)
	if rep := r.d.Report(); !has(rep, load.MissingCapability) {
		t.Fatalf("a charger not giving its highest stack level: %+v, want a missing capability", rep)
	}
	k := len(cp.Calls())
	r.pass(amps(16), core.BindingLatest)
	if got := limits(t, cp, k); len(got) != 0 {
		t.Errorf("a charger lacking a capability was sent %v", got)
	}
}
