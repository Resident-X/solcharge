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

// SOL-ONBOARD-PROFILE-ADAPTER.C5, REQ-COMMISSIONING-VALIDITY-001.C2: a fresh
// message on the identity topic that cannot be read as text leaves no identity
// held, so a unit swapped without a link break is not taken for the one before.
func TestAnUnreadableFreshIdentityClearsTheHeldOne(t *testing.T) {
	held := func(t *testing.T) *rig {
		r := newRig(t)
		r.healthy()
		if got := r.report("wa").Identity; got != "SN-a" {
			t.Fatalf("before: identity %q, want SN-a", got)
		}
		return r
	}
	t.Run("an empty fresh identity clears it", func(t *testing.T) {
		r := held(t)
		r.msg("dev/a/serial", "")
		if got := r.report("wa").Identity; got != "" {
			t.Errorf("identity after an empty message: %q, want none", got)
		}
	})
	t.Run("boundary: whitespace only is unreadable, as empty is", func(t *testing.T) {
		r := held(t)
		r.msg("dev/a/serial", " \t\n")
		if got := r.report("wa").Identity; got != "" {
			t.Errorf("identity after a whitespace-only message: %q, want none", got)
		}
	})
	t.Run("boundary: a readable value with surrounding whitespace is kept trimmed", func(t *testing.T) {
		r := held(t)
		r.msg("dev/a/serial", "  SN-b \n")
		if got := r.report("wa").Identity; got != "SN-b" {
			t.Errorf("identity after a padded readable message: %q, want SN-b", got)
		}
	})
	t.Run("near miss: a readable different value replaces it", func(t *testing.T) {
		r := held(t)
		r.msg("dev/a/serial", "SN-c")
		if got := r.report("wa").Identity; got != "SN-c" {
			t.Errorf("identity after a different readable message: %q, want SN-c", got)
		}
	})
	t.Run("near miss: a replayed unreadable message changes nothing", func(t *testing.T) {
		r := held(t)
		r.replay("dev/a/serial", "")
		if got := r.report("wa").Identity; got != "SN-a" {
			t.Errorf("identity after a replayed empty message: %q, want SN-a", got)
		}
	})
	t.Run("a readable identity after a cleared one is reported again", func(t *testing.T) {
		r := held(t)
		r.msg("dev/a/serial", "")
		r.msg("dev/a/serial", "SN-d")
		if got := r.report("wa").Identity; got != "SN-d" {
			t.Errorf("identity after recovery: %q, want SN-d", got)
		}
	})
}
