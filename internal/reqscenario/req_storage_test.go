package reqscenario_test

import (
	"slices"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// OBL-SAFETY-001.C11 (storage half): deciding never waits on storage. Two
// runs fed identical readings give identical decision times, bindings and
// commands, one over an instant state writer (the healthy reference run, the
// near-miss) and one over a blocked, a slow or a failing one (the positives);
// the blocked writer is shown to have been called, and is
// released before the loop stops.
func TestDecidingNeverWaitsOnStorage(t *testing.T) {
	// The readings: surplus that starts the load and raises it, then falls
	// away and stops it, long enough for the state to be written several times.
	play := func(r *rs.Rig) {
		r.SetSurplus(3000)
		r.Run(10 * time.Minute)
		r.SetSurplus(6000)
		r.Run(10 * time.Minute)
		r.SetSurplus(0)
		r.Run(10 * time.Minute)
	}
	base := rs.New(t, rs.Setup{})
	play(base)
	if len(base.Changes()) < 2 {
		t.Fatalf("the reference run commanded %v: the readings do not exercise the decision", base.Changes())
	}
	for _, c := range []struct {
		name string
		set  rs.Setup
	}{
		{"positive: blocked storage", rs.Setup{Storage: rs.StorageBlocked}},
		{"positive: slow storage, each write minutes of virtual time", rs.Setup{Storage: rs.StorageSlow, StorageDelay: 7 * time.Minute}},
		{"positive: storage that fails", rs.Setup{Storage: rs.StorageFailing}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, c.set)
			play(r)
			if r.StorageWrites() == 0 {
				t.Fatal("the storage was never written to, so nothing was proved")
			}
			if got, want := times(r.Decisions()), times(base.Decisions()); !slices.EqualFunc(got, want, time.Time.Equal) {
				t.Errorf("decision times differ over this storage:\n got %v\nwant %v", got, want)
			}
			if got, want := bindings(r.Decisions()), bindings(base.Decisions()); !slices.Equal(got, want) {
				t.Errorf("bindings differ over this storage:\n got %v\nwant %v", got, want)
			}
			if got, want := r.Delivered(), base.Delivered(); !slices.Equal(got, want) {
				t.Errorf("commands differ over this storage:\n got %v\nwant %v", got, want)
			}
			// Released before the loop stops (the rig's cleanup does so too).
			r.ReleaseStorage()
		})
	}
}

func times(ds []rs.Decided) []time.Time {
	var out []time.Time
	for _, d := range ds {
		out = append(out, d.At)
	}
	return out
}

func bindings(ds []rs.Decided) []string {
	var out []string
	for _, d := range ds {
		out = append(out, d.Binding)
	}
	return out
}
