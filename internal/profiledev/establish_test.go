package profiledev_test

import (
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
)

// confirmTime is the configured time allowed to confirm a fail-safe.
const confirmTime = 90 * time.Second

// refreshes are the fail-safe refreshes published to the widget at base.
func (r *rig) refreshes(base string) []sent { return r.bus.on(base + "keepalive") }

// connected is a rig whose loads' links are established and have each had the
// fail-safe refresh sent, with no device report yet.
func connected(t *testing.T, edits ...edit) *rig {
	t.Helper()
	r := newRig(t, edits...)
	r.a.Connected()
	r.a.Quiesce()
	r.advance(time.Second)
	return r
}

// readable gives the load at base every report but the fail-safe's.
func (r *rig) readable(base string) {
	r.t.Helper()
	r.msg(base+"avail", "online")
	r.msg(base+"fault", "0")
	if base == "dev/s/" {
		r.msg(base+"state", "off")
		r.msg(base+"power", "0")
		return
	}
	r.msg(base+"state", `{"mode":"off"}`)
	r.msg(base+"power", `{"p":0}`)
}

// REQ-LINK-ESTABLISHMENT-001.C2: a load whose
// fail-safe is not confirmed armed for the current establishment is commanded at
// no more than its floor, off for an on/off load; it is confirmed by an armed
// report that is not a replay and arrives after the establishment began,
// following a fail-safe refresh sent at its start, published without the retain
// flag.
func TestUnconfirmedFailSafeHoldsTheFloorUntilAnArmedReportFollowsTheRefresh(t *testing.T) {
	r := connected(t)
	r.readable("dev/a/")
	r.readable("dev/s/")
	r.prime("wa")
	r.prime("sw")
	if got := r.refreshes("dev/a/"); len(got) != 1 || got[0].Payload != "refresh" || got[0].Retain {
		t.Errorf("the refresh sent at the establishment's start: %+v, want one, unretained", got)
	}
	r.bus.forget()
	// not confirmed: no more than the floor, off for the on/off load
	if p := r.pass("wa", load.Command{Kind: load.Level, W: 3000}); p.Command().W != 1000 {
		t.Errorf("an unconfirmed fail-safe passed %+v, want the floor, 1000 W", p.Command())
	}
	r.pass("sw", load.Command{Kind: load.OnOff, W: 2000})
	if got := r.bus.levels("dev/a/set"); !slices.Equal(got, []string{`{"level":1000}`}) {
		t.Errorf("sent %v to a load with its fail-safe unconfirmed, want only its floor", got)
	}
	for _, s := range r.bus.on("dev/s/set") {
		if s.Payload == "ON" {
			t.Error("an on/off load with its fail-safe unconfirmed was started")
		}
	}
	// an armed report that is a replay is not a confirmation
	r.replay("dev/a/armed", "1")
	if r.report("wa").FailSafeConfirmed() {
		t.Error("a retained armed report confirmed the fail-safe")
	}
	// an unmapped one is not either, and is reported at once
	r.msg("dev/a/armed", "armed?")
	rep := r.report("wa")
	if rep.FailSafeConfirmed() || !named(rep, load.FailSafeUnconfirmed, "wa", "fail_safe_armed", "dev/a/armed") {
		t.Errorf("an unreadable armed report: confirmed %v, conditions %+v", rep.FailSafeConfirmed(), rep.Conditions)
	}
	// an armed report after the refresh confirms it
	r.msg("dev/a/armed", "1")
	r.msg("dev/s/armed", "1")
	if !r.report("wa").FailSafeConfirmed() || len(r.report("wa").Conditions) != 0 {
		t.Fatalf("an armed report after the refresh did not confirm: %+v", r.report("wa"))
	}
	r.bus.forget()
	r.advance(5 * time.Second)
	r.pass("wa", load.Command{Kind: load.Level, W: 3000})
	if got := r.bus.levels("dev/a/set"); !slices.Equal(got, []string{`{"level":3000}`}) {
		t.Errorf("a confirmed fail-safe sent %v, want 3000 W", got)
	}
	r.pass("sw", load.Command{Kind: load.OnOff, W: 2000})
	if got := r.bus.levels("dev/s/set"); !slices.Equal(got, []string{"ON"}) {
		t.Errorf("a confirmed fail-safe sent %v to the on/off load, want ON", got)
	}
}

// REQ-LINK-ESTABLISHMENT-001.C2:
// An armed report that arrives before the refresh could be sent does not
// confirm; one that follows it does.
func TestAnArmedReportBeforeTheRefreshWasSentDoesNotConfirm(t *testing.T) {
	r := newRig(t)
	r.bus.setDown(true)
	r.a.Connected()
	r.a.Quiesce()
	r.readable("dev/a/")
	r.msg("dev/a/armed", "1")
	if r.report("wa").FailSafeConfirmed() {
		t.Fatal("an armed report confirmed a fail-safe whose refresh was never sent")
	}
	r.bus.setDown(false)
	r.a.Attach(r.bus)
	r.a.Quiesce()
	if got := r.refreshes("dev/a/"); len(got) != 1 {
		t.Fatalf("the refresh was sent %d times once the broker was there, want once", len(got))
	}
	if r.report("wa").FailSafeConfirmed() {
		t.Error("the earlier armed report confirmed after the refresh")
	}
	r.msg("dev/a/armed", "1")
	if !r.report("wa").FailSafeConfirmed() {
		t.Error("an armed report after the refresh did not confirm")
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3: the fail-safe not confirmed is reported once
// the configured time to confirm has passed, and not before; the refresh is
// repeated at half the device's lapse, stops while the commissioning handle
// stops it, and resumes.
func TestUnconfirmedFailSafeIsReportedAtTheConfiguredTimeAndTheRefreshRepeats(t *testing.T) {
	r := newRig(t)
	r.a.Connected()
	r.a.Quiesce()
	r.readable("dev/a/")
	r.clk.Advance(confirmTime - time.Nanosecond)
	if cause, ok := has(r.report("wa"), load.FailSafeUnconfirmed); ok {
		t.Errorf("reported just inside the configured time: %s", cause)
	}
	r.clk.Advance(time.Nanosecond)
	if _, ok := has(r.report("wa"), load.FailSafeUnconfirmed); !ok {
		t.Fatal("not reported once the configured time passed")
	}
	r.a.Quiesce()
	// widget lapse 60 s: refreshed at the start, then every 30 s
	if n := len(r.refreshes("dev/a/")); n != 4 {
		t.Errorf("%d refreshes in 90 s, want 4 (the start, and every half lapse)", n)
	}
	if err := r.paths.Commissioning.StopRefresh("wa", true); err != nil {
		t.Fatal(err)
	}
	r.clk.Advance(60 * time.Second)
	r.a.Quiesce()
	if n := len(r.refreshes("dev/a/")); n != 4 {
		t.Errorf("%d refreshes after the commissioning handle stopped them, want no more", n)
	}
	if err := r.paths.Control.StopRefresh("wa", true); err == nil {
		t.Error("the control path stopped a refresh")
	}
	if err := r.paths.Commissioning.StopRefresh("wa", false); err != nil {
		t.Fatal(err)
	}
	r.a.Quiesce()
	if n := len(r.refreshes("dev/a/")); n != 5 {
		t.Errorf("%d refreshes once resumed, want one at once", n)
	}
}

// REQ-LINK-ESTABLISHMENT-001.C2: a device whose profile cannot report its
// fail-safe state is held at its floor, and it says why.
func TestADeviceThatCannotReportItsFailSafeIsHeldAtItsFloor(t *testing.T) {
	r := newRig(t,
		edit{"widget.yaml", "    fail_safe_armed: true\n", "    fail_safe_armed: false\n"},
		edit{"widget.yaml", "  fail_safe_armed:\n    topic: armed\n    states: {\"1\": armed, \"0\": not-armed}\n", ""})
	r.a.Connected()
	r.a.Quiesce()
	r.readable("dev/a/")
	r.prime("wa")
	r.bus.forget()
	r.advance(5 * time.Second)
	r.msg("dev/a/armed", "1")
	if p := r.pass("wa", load.Command{Kind: load.Level, W: 3000}); p.Command().W != 1000 {
		t.Errorf("passed %+v, want the floor", p.Command())
	}
	r.advance(confirmTime)
	if cause, ok := has(r.report("wa"), load.FailSafeUnconfirmed); !ok || cause == "" {
		t.Error("the unconfirmed fail-safe is not reported")
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3: every
// interruption of the path is a new establishment: a connection of the broker
// link, the device's availability going unavailable and then available, the
// load lost and then reporting again, and a not-armed report. Each gives a
// strictly later link, drops the confirmation, refreshes the fail-safe again
// and holds the floor; none of the near misses does.
func TestEachInterruptionIsANewEstablishmentThatConfirmsAgain(t *testing.T) {
	lossBound := newRig(t).inst.Tuning().LossBound
	type step struct {
		name string
		do   func(r *rig)
		new  bool
	}
	steps := []step{
		{"a connection of the broker link", func(r *rig) { r.a.Connected() }, true},
		{"availability unavailable then available", func(r *rig) { r.msg("dev/a/avail", "offline"); r.msg("dev/a/avail", "online") }, true},
		{"a not-armed report", func(r *rig) { r.msg("dev/a/armed", "0") }, true},
		{"the load lost, then reporting again", func(r *rig) { r.clk.Advance(lossBound); r.msg("dev/a/power", `{"p":0}`) }, true},
		// near misses
		{"unavailable alone", func(r *rig) { r.msg("dev/a/avail", "offline") }, false},
		{"available again, never unavailable", func(r *rig) { r.msg("dev/a/avail", "online") }, false},
		{"unavailable then available, retained", func(r *rig) { r.replay("dev/a/avail", "offline"); r.replay("dev/a/avail", "online") }, false},
		{"unavailable twice", func(r *rig) { r.msg("dev/a/avail", "offline"); r.msg("dev/a/avail", "offline") }, false},
		{"an armed report again", func(r *rig) { r.msg("dev/a/armed", "1") }, false},
		{"a not-armed report that is retained", func(r *rig) { r.replay("dev/a/armed", "0") }, false},
		{"a gap just under the loss bound", func(r *rig) { r.clk.Advance(lossBound - time.Nanosecond); r.msg("dev/a/power", `{"p":0}`) }, false},
		{"another load's not-armed report", func(r *rig) { r.msg("dev/b/armed", "0") }, false},
	}
	for _, st := range steps {
		t.Run(st.name, func(t *testing.T) {
			r := ready(t)
			r.msg("dev/a/power", `{"p":0}`)
			before := r.report("wa")
			if !before.FailSafeConfirmed() {
				t.Fatal("the load is not confirmed to begin with")
			}
			refreshed := len(r.refreshes("dev/a/"))
			st.do(r)
			r.a.Quiesce()
			after := r.report("wa")
			again := len(r.refreshes("dev/a/")) > refreshed
			switch {
			case st.new && (!after.Link.After(before.Link) || after.FailSafeConfirmed() || !again):
				t.Errorf("%s: link %v -> %v, confirmed %v, refreshed again %v; want a later link, no confirmation and a new refresh",
					st.name, before.Link, after.Link, after.FailSafeConfirmed(), again)
			case !st.new && (!after.Link.Equal(before.Link) || !after.FailSafeConfirmed()):
				t.Errorf("%s: began a new establishment (link %v -> %v, confirmed %v)", st.name, before.Link, after.Link, after.FailSafeConfirmed())
			}
			if st.new {
				// the core sees a different link, so it takes it as a restart
				// and keeps no evidence from before it
				if !core.Relinked(before.Link, after.Link) {
					t.Error("the core does not take the new link as a restart")
				}
				// and no more than the floor, now that nothing is confirmed:
				// the state the load reports again, then a command
				r.readable("dev/a/")
				r.advance(time.Second)
				r.bus.forget()
				if p := r.pass("wa", load.Command{Kind: load.Level, W: 3000}); p.Command().W > 1000 {
					t.Errorf("passed %+v before the new establishment is confirmed", p.Command())
				}
				for _, s := range r.bus.on("dev/a/set") {
					if s.Payload != `{"level":1000}` {
						t.Errorf("sent %s before the new establishment is confirmed", s.Payload)
					}
				}
				r.msg("dev/a/armed", "1")
				if !r.report("wa").FailSafeConfirmed() {
					t.Error("an armed report after the new refresh does not confirm")
				}
			}
		})
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3:
// Two establishments in one virtual instant still have strictly later links,
// so a confirmation of one is never the other's.
func TestEstablishmentsAtOneInstantHaveStrictlyLaterLinks(t *testing.T) {
	r := newRig(t)
	var last time.Time
	for i := 0; i < 3; i++ {
		r.a.Connected()
		l := r.report("wa").Link
		if !l.After(last) {
			t.Errorf("establishment %d at one instant has link %v, not after %v", i, l, last)
		}
		last = l
	}
}

// REQ-LINK-ESTABLISHMENT-001.C4: a command judged against an establishment that
// has ended is never sent on the next, and the confirmation of the one before is
// not the next's.
func TestACommandJudgedBeforeAnInterruptionIsNotSentAfterIt(t *testing.T) {
	r := ready(t)
	snap := r.paths.Control.Snapshot()
	r.a.Connected()
	r.a.Quiesce()
	r.readable("dev/a/")
	r.msg("dev/a/armed", "1")
	p := r.passOn(snap, "wa", load.Command{Kind: load.Level, W: 2000})
	if len(r.bus.levels("dev/a/set")) != 0 || p.Reason() != load.ReasonNotDelivered {
		t.Errorf("a command judged on the earlier establishment: reason %q, sent %v", p.Reason(), r.bus.levels("dev/a/set"))
	}
}

// REQ-LINK-ESTABLISHMENT-001.C1: a load whose
// state or own draw cannot be read, on the current establishment, is reported
// and not commanded at all, and is commanded again once each has been read.
func TestAnUnreadableLoadIsReportedAndNotCommanded(t *testing.T) {
	r := newRig(t)
	// before the link is connected
	if cause, ok := has(r.report("wa"), load.Unreadable); !ok || cause == "" {
		t.Error("a load whose broker link was never connected is not reported unreadable")
	}
	r.pass("wa", load.Command{Kind: load.Level})
	if len(r.bus.on("dev/a/set")) != 0 {
		t.Error("a command was sent before the link was established")
	}
	r.a.Connected()
	r.a.Quiesce()
	r.advance(time.Second)
	// only some readings have arrived
	for _, step := range []struct{ topic, payload string }{
		{"dev/a/avail", "online"}, {"dev/a/fault", "0"}, {"dev/a/state", `{"mode":"off"}`}, {"dev/a/armed", "1"}} {
		r.msg(step.topic, step.payload)
		rep := r.report("wa")
		if !named(rep, load.Unreadable, "wa", "draw", "dev/a/power") {
			t.Fatalf("with no draw read the load is not reported unreadable: %+v", rep.Conditions)
		}
		r.pass("wa", load.Command{Kind: load.Level})
		if len(r.bus.on("dev/a/set")) != 0 {
			t.Fatalf("a load whose draw cannot be read was commanded: %v", r.bus.levels("dev/a/set"))
		}
	}
	r.msg("dev/a/power", `{"p":0}`)
	if rep := r.report("wa"); len(rep.Conditions) != 0 {
		t.Errorf("once each is read: %+v", rep.Conditions)
	}
	r.pass("wa", load.Command{Kind: load.Level})
	if len(r.bus.on("dev/a/set")) == 0 {
		t.Error("a readable load is not commanded")
	}
	// and a state that has not been read
	r2 := newRig(t)
	r2.a.Connected()
	r2.a.Quiesce()
	r2.msg("dev/a/power", `{"p":0}`)
	if !named(r2.report("wa"), load.Unreadable, "wa", "run_state", "dev/a/state") {
		t.Error("a load whose state is unread is not reported unreadable")
	}
	r2.pass("wa", load.Command{Kind: load.Level})
	if len(r2.bus.on("dev/a/set")) != 0 {
		t.Error("a load whose state cannot be read was commanded")
	}
}

// REQ-LINK-ESTABLISHMENT-001.C2, REQ-DEVICE-PROFILE-001.C5: the adapter judges
// what it sends again by its own state as the command goes out, so a command the
// gate passed on a snapshot taken before a value went missing, or before the
// fail-safe report could not be read, is not sent above the floor.
func TestACommandPassedBeforeAValueWentMissingIsNotSentAboveTheFloor(t *testing.T) {
	for _, c := range []struct{ name, topic, bad string }{
		{"a draw that cannot be read", "dev/a/power", `{"p":"abc"}`},
		{"a state that cannot be read", "dev/a/state", `{"mode":"?"}`},
		{"a fail-safe report that cannot be read", "dev/a/armed", "?"},
		{"a fail-safe reported not armed", "dev/a/armed", "0"},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := ready(t)
			snap := r.paths.Control.Snapshot()
			r.msg(c.topic, c.bad)
			p := r.passOn(snap, "wa", load.Command{Kind: load.Level, W: 3000})
			if got := r.bus.levels("dev/a/set"); len(got) != 0 {
				t.Errorf("sent %v on a snapshot that went stale (passed %+v, %s)", got, p.Command(), p.Reason())
			}
		})
	}
	t.Run("a value that arrives readable in time does not hold it", func(t *testing.T) {
		r := ready(t)
		snap := r.paths.Control.Snapshot()
		r.msg("dev/a/power", `{"p":"abc"}`)
		r.msg("dev/a/power", `{"p":0}`)
		r.passOn(snap, "wa", load.Command{Kind: load.Level, W: 3000})
		if got := r.bus.levels("dev/a/set"); len(got) != 1 || got[0] != `{"level":3000}` {
			t.Errorf("sent %v, want the command the gate passed", got)
		}
	})
	t.Run("the floor itself is still sent", func(t *testing.T) {
		r := ready(t)
		snap := r.paths.Control.Snapshot()
		r.msg("dev/a/power", `{"p":"abc"}`)
		r.passOn(snap, "wa", load.Command{Kind: load.Level, W: 1000})
		if got := r.bus.levels("dev/a/set"); len(got) != 1 || got[0] != `{"level":1000}` {
			t.Errorf("sent %v, want the floor, 1000 W", got)
		}
	})
	t.Run("an on/off load is not started on it either", func(t *testing.T) {
		r := ready(t)
		snap := r.paths.Control.Snapshot()
		r.msg("dev/s/armed", "?")
		r.passOn(snap, "sw", load.Command{Kind: load.OnOff, W: 2000})
		if got := r.bus.levels("dev/s/set"); len(got) != 0 {
			t.Errorf("sent %v to an on/off load whose fail-safe could not be read", got)
		}
	})
}

// OBL-SAFETY-001.C10, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES: a not-armed report
// begins a new establishment only once the fail-safe was confirmed armed on the
// current one. A device never confirmed that keeps reporting not armed starts
// nothing: the load stays held, the confirmation time keeps running from the
// establishment it belongs to, no further refresh is sent, and the unconfirmed
// condition is reported when that time has passed, not one second before.
func TestANotArmedReportBeforeAnyConfirmationStartsNoNewEstablishment(t *testing.T) {
	r := connected(t)
	r.readable("dev/a/")
	r.prime("wa")
	began := r.report("wa").Link
	refreshed := len(r.refreshes("dev/a/"))
	step := 10 * time.Second
	// the establishment is six seconds old (one in connected, five in prime);
	// not-armed reports come every 10 s
	elapsed := 6 * time.Second
	for elapsed+step < confirmTime {
		r.advance(step)
		elapsed += step
		r.msg("dev/a/armed", "0")
		rep := r.report("wa")
		if !rep.Link.Equal(began) {
			t.Fatalf("a not-armed report at %s began a new establishment (link %v -> %v)", elapsed, began, rep.Link)
		}
		if _, ok := has(rep, load.FailSafeUnconfirmed); ok {
			t.Fatalf("the unconfirmed fail-safe is reported at %s, before the confirmation time", elapsed)
		}
	}
	r.advance(confirmTime - elapsed - time.Second)
	r.msg("dev/a/armed", "0")
	if _, ok := has(r.report("wa"), load.FailSafeUnconfirmed); ok {
		t.Error("the unconfirmed fail-safe is reported one second before the confirmation time")
	}
	r.advance(time.Second)
	r.msg("dev/a/armed", "0")
	rep := r.report("wa")
	if cause, ok := has(rep, load.FailSafeUnconfirmed); !ok || cause == "" {
		t.Error("the unconfirmed fail-safe is not reported at the confirmation time while the device keeps reporting not armed")
	}
	if !rep.Link.Equal(began) {
		t.Errorf("the link moved (%v -> %v) with nothing confirmed", began, rep.Link)
	}
	if got := len(r.refreshes("dev/a/")); got > refreshed+int(confirmTime/(30*time.Second))+1 {
		t.Errorf("%d refreshes after %d, more than the repeat at half the fail-safe time allows", got, refreshed)
	}
	r.bus.forget()
	if p := r.pass("wa", load.Command{Kind: load.Level, W: 3000}); p.Command().W > 1000 {
		t.Errorf("passed %+v with the fail-safe never confirmed", p.Command())
	}
}
