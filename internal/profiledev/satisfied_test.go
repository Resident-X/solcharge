package profiledev_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/load"
)

// REQ-SELF-STOPPED-LOAD-001.C1, DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES: a
// device that reports it has all it needs is reported to the core as
// satisfied while it says so, and not once it says it is in need again; a
// value the profile gives no meaning, or one that is not a report at all, is
// not a satisfied report; a device whose profile has no such role is never
// satisfied.
func TestASatisfiedReportIsReadAsSatisfiedOnlyWhileTheDeviceSaysSo(t *testing.T) {
	r := ready(t)
	if r.report("sw").Satisfied {
		t.Fatal("a device that has reported nothing about it is taken as satisfied")
	}
	r.msg("dev/s/need", "1")
	if !r.report("sw").Satisfied {
		t.Error("a device reporting that it has all it needs is not satisfied")
	}
	r.msg("dev/s/need", "0")
	if r.report("sw").Satisfied {
		t.Error("a device reporting that it is in need is still satisfied")
	}
	r.msg("dev/s/need", "1")
	r.msg("dev/s/need", "2")
	rep := r.report("sw")
	if rep.Satisfied {
		t.Error("a value the profile gives no meaning is taken as satisfied")
	}
	if !named(rep, load.MissingValue, "sw", "satisfied", "dev/s/need") {
		t.Errorf("a satisfied value that cannot be interpreted is not reported, naming the load, role and topic: %+v", rep.Conditions)
	}
	// A profile with no satisfied role is never satisfied and never faulted for it.
	r.msg("dev/a/need", "1")
	if rep := r.report("wa"); rep.Satisfied || len(rep.Conditions) != 0 {
		t.Errorf("a device whose profile has no satisfied role is satisfied or reported: %+v", rep)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, REQ-DEVICE-PROFILE-001.C5: a satisfied report
// that cannot be read is reported and does not hold the load at its floor,
// while a state control relies on does.
func TestAnUnreadableSatisfiedReportDoesNotHoldTheLoad(t *testing.T) {
	r := ready(t)
	r.msg("dev/s/need", "0")
	want := r.pass("sw", load.Command{Kind: load.OnOff, W: 2000}).Command().W
	if want != 2000 {
		t.Fatalf("with the satisfied report readable the load is passed %v W, not on: the test cannot tell a hold", want)
	}
	r.msg("dev/s/need", "?")
	if got := r.pass("sw", load.Command{Kind: load.OnOff, W: 2000}).Command().W; got != want {
		t.Errorf("with the satisfied report unreadable the load is passed %v W, want %v W", got, want)
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1: a satisfied report that is replayed, or held
// from before a new establishment of the link, is not taken as satisfied.
func TestAReplayedOrPreEstablishmentSatisfiedReportIsNotTaken(t *testing.T) {
	r := ready(t)
	r.replay("dev/s/need", "1")
	if r.report("sw").Satisfied {
		t.Error("a retained or redelivered satisfied report is taken as satisfied")
	}
	r.msg("dev/s/need", "1")
	if !r.report("sw").Satisfied {
		t.Fatal("a fresh satisfied report is not taken as satisfied")
	}
	r.a.Connected()
	r.a.Quiesce()
	if r.report("sw").Satisfied {
		t.Error("a satisfied report held from before the link was established afresh is taken as satisfied")
	}
	r.replay("dev/s/need", "1")
	if r.report("sw").Satisfied {
		t.Error("a satisfied report replayed on the new establishment is taken as satisfied")
	}
}

// REQ-SELF-STOPPED-LOAD-001.C1, REQ-LINK-ESTABLISHMENT-001.C3: a satisfied
// report held while the device went silent past the configured loss bound is
// not carried to the link it reports on again: a message that is not a
// satisfied report makes a new establishment, and the load is not satisfied
// until the device says so afresh. A device silent for just under the bound
// keeps what it reported.
func TestASatisfiedReportIsNotCarriedAcrossASilenceLongerThanTheLossBound(t *testing.T) {
	loss := ready(t).inst.Tuning().LossBound
	for _, tc := range []struct {
		name string
		gap  time.Duration
		want bool
	}{
		{"just under the loss bound", loss - time.Second, true},
		{"at the loss bound", loss, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := ready(t)
			r.msg("dev/s/need", "1")
			r.advance(tc.gap)
			r.msg("dev/s/power", "0")
			if got := r.report("sw").Satisfied; got != tc.want {
				t.Errorf("after %s of silence the load's satisfied is %v, want %v", tc.gap, got, tc.want)
			}
		})
	}
}
