package profiledev_test

import (
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/load"
)

// SOL-ONBOARD-PROFILE-ADAPTER.C1, REQ-DEVICE-PROFILE-001.C1: a load described
// only by a profile no code names is read from the device's own topics and
// commanded as the profile says, for a continuous load and for an on/off load
// alike, through the load interface and the one gate, in virtual time.
func TestProfileOnlyLoadsAreReadAndCommandedThroughTheGate(t *testing.T) {
	r := newRig(t)
	r.healthy()

	// Read: every role the profile locates, through the one value binding.
	r.msg("dev/a/power", `{"p":1234.5}`)
	r.msg("dev/a/energy", "1.5")
	r.msg("dev/a/state", `{"mode":"on"}`)
	rep := r.report("wa")
	if rep.Draw.Value != 1234.5 || rep.Draw.Replayed || rep.Voltage.Value != 230 || rep.Energy.Value != 1500 {
		t.Errorf("draw %+v, voltage %+v, energy %+v: not read as the profile says", rep.Draw, rep.Voltage, rep.Energy)
	}
	if rep.RunState != protect.Running || !rep.Available || rep.Fault || !rep.FailSafeConfirmed() || len(rep.Conditions) != 0 {
		t.Errorf("report %+v: not a healthy running load", rep)
	}
	// A reading the broker marked retained is read as replayed, never as fresh.
	r.replay("dev/a/power", `{"p":900}`)
	if got := r.report("wa").Draw; !got.Replayed || got.Value != 900 {
		t.Errorf("a retained reading is read as %+v, want it replayed", got)
	}
	r.msg("dev/a/power", `{"p":0}`)
	r.msg("dev/a/state", `{"mode":"off"}`)

	// Commanded: a continuous load at a level, off at zero, each as the
	// profile sends it and never retained.
	r.prime("wa")
	r.bus.forget()
	r.advance(time.Second)
	if p := r.pass("wa", load.Command{Kind: load.Level, W: 3000}); p.Command().W != 3000 || p.Reason() != "" {
		t.Fatalf("the gate passed %+v (%s) for a confirmed, readable, covered load", p.Command(), p.Reason())
	}
	r.msg("dev/a/state", `{"mode":"on"}`)
	r.msg("dev/a/power", `{"p":3000}`)
	r.advance(15 * time.Second)
	r.deliver("dev/b/", "0")
	r.msg("dev/a/state", `{"mode":"on"}`)
	r.msg("dev/a/power", `{"p":3000}`)
	r.pass("wa", load.Command{Kind: load.Level, W: 2000})
	r.msg("dev/a/power", `{"p":2000}`)
	r.advance(15 * time.Second)
	r.msg("dev/a/power", `{"p":2000}`)
	r.pass("wa", load.Command{Kind: load.Level})
	if got, want := r.bus.levels("dev/a/set"), []string{`{"level":3000}`, `{"level":2000}`, `{"level":0}`}; !slices.Equal(got, want) {
		t.Errorf("published to the widget: %v, want %v", got, want)
	}
	for _, s := range r.bus.all() {
		if s.Retain {
			t.Errorf("%+v was published retained, so a device could act on it after a start", s)
		}
	}

	// An on/off load: on and off as the profile's payloads.
	r.prime("sw")
	r.bus.forget()
	if p := r.pass("sw", load.Command{Kind: load.OnOff, W: 2000}); p.Command().W != 2000 {
		t.Fatalf("the gate passed %+v (%s) for the on/off load", p.Command(), p.Reason())
	}
	r.msg("dev/s/state", "on")
	r.msg("dev/s/power", "2000")
	r.advance(20 * time.Second)
	r.msg("dev/s/power", "2000")
	r.msg("dev/s/state", "on")
	r.pass("sw", load.Command{Kind: load.OnOff})
	if got, want := r.bus.levels("dev/s/set"), []string{"ON", "OFF"}; !slices.Equal(got, want) {
		t.Errorf("published to the switch: %v, want %v", got, want)
	}
}

// REQ-DEVICE-PROFILE-001.C2: two loads of one device type are each read and
// commanded from their own topics only, from the one shared profile.
func TestTwoLoadsSharingOneProfileAreEachReadAndCommandedFromTheirOwnTopics(t *testing.T) {
	r := newRig(t)
	r.healthy()
	r.msg("dev/a/power", `{"p":111}`)
	r.msg("dev/b/power", `{"p":222}`)
	if a, b := r.report("wa").Draw.Value, r.report("wb").Draw.Value; a != 111 || b != 222 {
		t.Fatalf("wa reads %v W and wb %v W, want 111 and 222 from their own topics", a, b)
	}
	// A message on one load's topic leaves the other's reading as it was, and a
	// bad one on one makes only that one missing.
	r.msg("dev/b/power", `{"p":"bad"}`)
	if _, ok := has(r.report("wa"), load.Unreadable); ok || r.report("wa").Draw.Value != 111 {
		t.Errorf("a bad reading on wb's topic touched wa: %+v", r.report("wa"))
	}
	if _, ok := has(r.report("wb"), load.Unreadable); !ok {
		t.Error("wb is not reported unreadable for its own bad reading")
	}
	r.msg("dev/b/power", `{"p":0}`)
	r.msg("dev/a/power", `{"p":0}`)
	r.prime("wa")
	r.prime("wb")
	r.deliver("dev/a/", "0")
	r.deliver("dev/b/", "0")
	r.bus.forget()
	r.pass("wb", load.Command{Kind: load.Level, W: 2500})
	if got := r.bus.levels("dev/a/set"); len(got) != 0 {
		t.Errorf("a command to wb reached wa's topic: %v", got)
	}
	if got := r.bus.levels("dev/b/set"); !slices.Equal(got, []string{`{"level":2500}`}) {
		t.Errorf("wb's topic got %v", got)
	}
	for _, topic := range r.a.Topics() {
		if topic == "dev/a/set" || topic == "dev/b/set" || topic == "dev/a/keepalive" {
			t.Errorf("a topic the adapter publishes to is subscribed: %s", topic)
		}
	}
	for _, want := range []string{"dev/a/power", "dev/b/power", "dev/s/state"} {
		if !slices.Contains(r.a.Topics(), want) {
			t.Errorf("topic %s is not subscribed", want)
		}
	}
}

// DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE: the adapter delivers only what
// its own interface's gate passed for its own load, and never an older command
// after a newer one.
func TestAdapterAcceptsOnlyACommandItsGatePassed(t *testing.T) {
	r := newRig(t)
	r.healthy()
	r.prime("wa")
	r.bus.forget()
	da, db := r.a.Drivers()["wa"], r.a.Drivers()["wb"]
	if err := da.Send(load.Passed{}); !errors.Is(err, load.ErrNotPassed) {
		t.Errorf("a command no gate passed: %v, want ErrNotPassed", err)
	}
	first := r.pass("wa", load.Command{Kind: load.Level, W: 2000})
	second := r.pass("wa", load.Command{Kind: load.Level, W: 1000})
	if err := da.Send(first); !errors.Is(err, load.ErrSuperseded) {
		t.Errorf("an older command after a newer: %v, want ErrSuperseded", err)
	}
	if err := db.Send(second); !errors.Is(err, load.ErrNotPassed) {
		t.Errorf("a command passed for wa sent to wb's driver: %v, want ErrNotPassed", err)
	}
	for _, s := range r.bus.on("dev/b/set") {
		t.Errorf("wb was published %+v", s)
	}
}
