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
// confirmed, nor turns it into a lower one: a command the gate passed while
// the fail-safe was confirmed, delivered after it stopped being confirmed on
// the same link (the charger's clock found out of the tolerated skew), is not
// sent at all and is reported not delivered.
func TestDriverRefusesAboveFloorOnUnconfirmedFailSafe(t *testing.T) {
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
	if got := limits(t, r.cp, k); len(got) != 0 {
		t.Errorf("on an unconfirmed fail-safe the driver sent %v, want nothing", got)
	}
	if rep := r.d.Report(); !rep.Refused {
		t.Errorf("a command not sent: %+v, want it reported not delivered", rep)
	}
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
// establishment one request clears every default charging profile on every
// connector, whoever set it, and the system's own fail-safe is installed after
// it: a profile a vendor's cloud left on connector 1 at a higher stack level,
// which would override every limit set for the whole charger, is cleared with
// those on connector 0, and after establishment nothing but the fail-safe
// governs, on a reconnect as on the first link.
func TestEstablishmentClearsEveryOtherDefaultProfile(t *testing.T) {
	r := newRig(t)
	vendor := func(id, stack int) ocppj.ChargingProfile {
		return ocppj.ChargingProfile{ChargingProfileID: id, StackLevel: stack, ChargingProfilePurpose: ocppj.TxDefaultProfile,
			ChargingProfileKind: ocppj.Relative, ChargingSchedule: ocppj.ChargingSchedule{ChargingRateUnit: "A",
				ChargingSchedulePeriod: []ocppj.ChargingSchedulePeriod{{StartPeriod: 0, Limit: 32}}}}
	}
	for range 2 { // and again on a reconnect, with the fail-safe kept from before
		r.cp.Install(1, vendor(91, 3))
		r.cp.Install(0, vendor(77, 5))
		r.cp.Install(0, vendor(55, 0))
		if r.cp.LimitA() != 32 {
			t.Fatalf("the vendor's profiles give %v A, want 32", r.cp.LimitA())
		}
		k := len(r.cp.Calls())
		r.connect(r.cp)
		if got := r.cp.Profiles(); !slices.Equal(got, []int{1}) {
			t.Errorf("profiles after establishment: %v, want only the fail-safe (1)", got)
		}
		if r.cp.LimitA() > floorA {
			t.Errorf("after establishment the charger's limit is %v A, above its floor", r.cp.LimitA())
		}
		var clears []ocppj.ClearChargingProfileReq
		for _, c := range r.cp.Calls()[k:] {
			if c.Action != ocppj.ClearChargingProfile {
				continue
			}
			var req ocppj.ClearChargingProfileReq
			if err := json.Unmarshal(c.Payload, &req); err != nil {
				t.Fatal(err)
			}
			clears = append(clears, req)
		}
		defaults := 0
		for _, req := range clears {
			if req.ChargingProfilePurpose == ocppj.TxDefaultProfile {
				defaults++
				if req.ConnectorID != nil || req.StackLevel != nil || req.ID != nil {
					t.Errorf("the clear of default profiles names %+v, want no connector, stack level or id", req)
				}
			}
		}
		if defaults != 1 {
			t.Errorf("clears of default profiles: %d, want one", defaults)
		}
		r.cp.DropLink()
		eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	}
}
