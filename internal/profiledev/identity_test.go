package profiledev_test

import (
	"testing"
	"time"
)

// SOL-ONBOARD-PROFILE-ADAPTER.C5, REQ-COMMISSIONING-VALIDITY-001.C2,
// REQ-LINK-ESTABLISHMENT-001.C4: an identity of either kind, the identity
// role's value or the fallback of the profile's name with the base topic, is
// reported only once a message that is not a replay has arrived since the
// current establishment began; one held from before it, or replayed, is never
// carried across it. The rest of the device is read, so the identity alone is
// what is withheld.
func TestAnIdentityIsNeverCarriedAcrossAnEstablishment(t *testing.T) {
	identities := func(r *rig) (role, fb string) { return r.report("wa").Identity, r.report("sw").Identity }

	t.Run("held from before the establishment, then nothing heard", func(t *testing.T) {
		r := newRig(t)
		r.healthy()
		if role, fb := identities(r); role != "SN-a" || fb == "" {
			t.Fatalf("before: role identity %q, fallback %q; want SN-a and a fallback", role, fb)
		}
		r.a.Connected()
		r.a.Quiesce()
		r.advance(time.Second)
		if role, fb := identities(r); role != "" || fb != "" {
			t.Errorf("after an establishment with nothing heard: role identity %q, fallback %q; want neither", role, fb)
		}
	})
	t.Run("only replayed after the establishment, other roles fresh", func(t *testing.T) {
		r := newRig(t)
		r.healthy()
		r.a.Connected()
		r.a.Quiesce()
		r.advance(time.Second)
		r.readable("dev/a/")
		r.msg("dev/a/armed", "1")
		r.replay("dev/a/serial", "SN-old")
		if got := r.report("wa").Identity; got != "" {
			t.Errorf("a replayed identity was reported: %q", got)
		}
		// near miss: the same value, not a replay, is reported
		r.msg("dev/a/serial", "SN-new")
		if got := r.report("wa").Identity; got != "SN-new" {
			t.Errorf("a fresh identity after the establishment: got %q, want SN-new", got)
		}
		// a replay after it does not replace it
		r.replay("dev/a/serial", "SN-old")
		if got := r.report("wa").Identity; got != "SN-new" {
			t.Errorf("a replay changed the identity to %q", got)
		}
	})
	t.Run("the fallback is withheld until a message that is not a replay", func(t *testing.T) {
		r := newRig(t)
		r.a.Connected()
		r.a.Quiesce()
		r.replay("dev/s/power", "0")
		if got := r.report("sw").Identity; got != "" {
			t.Errorf("fallback reported on a replay alone: %q", got)
		}
		r.msg("dev/s/power", "0")
		if got := r.report("sw").Identity; got == "" {
			t.Error("fallback not reported after a message that is not a replay")
		}
	})
	t.Run("boundary: an identity at the establishment's instant against one before it", func(t *testing.T) {
		at := newRig(t)
		at.healthy()
		at.a.Connected()
		at.msg("dev/a/serial", "SN-at") // the same virtual instant as the establishment
		if got := at.report("wa").Identity; got != "SN-at" {
			t.Errorf("an identity arriving at the establishment's instant: got %q, want SN-at", got)
		}
		before := newRig(t)
		before.healthy()
		before.msg("dev/a/serial", "SN-before") // the instant before it, same clock
		before.a.Connected()
		if got := before.report("wa").Identity; got != "" {
			t.Errorf("an identity from before the establishment was carried: %q", got)
		}
	})
}
