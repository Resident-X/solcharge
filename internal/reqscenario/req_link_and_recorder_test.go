package reqscenario_test

import (
	"slices"
	"testing"
	"time"

	rs "github.com/Resident-X/solcharge/internal/reqscenario"
)

// playView is the readings the link and recorder scenarios are fed: surplus
// that starts the load and raises it, then falls away and stops it, long
// enough for the view to be published and the readings recorded many times.
func playView(r *rs.Rig) {
	r.SetSurplus(3000)
	r.Run(10 * time.Minute)
	r.SetSurplus(6000)
	r.Run(10 * time.Minute)
	r.SetSurplus(0)
	r.Run(10 * time.Minute)
}

// sameDecisions fails the test where the run's decision times, bindings or
// commands differ from the reference run's.
func sameDecisions(t *testing.T, r, base *rs.Rig, over string) {
	t.Helper()
	if got, want := times(r.Decisions()), times(base.Decisions()); !slices.EqualFunc(got, want, time.Time.Equal) {
		t.Errorf("decision times differ over %s:\n got %v\nwant %v", over, got, want)
	}
	if got, want := bindings(r.Decisions()), bindings(base.Decisions()); !slices.Equal(got, want) {
		t.Errorf("bindings differ over %s:\n got %v\nwant %v", over, got, want)
	}
	if got, want := r.Delivered(), base.Delivered(); !slices.Equal(got, want) {
		t.Errorf("commands differ over %s:\n got %v\nwant %v", over, got, want)
	}
}

// eventually waits a bounded real time for a count the view's own goroutines
// raise, as they work apart from the decision.
func eventually(count func() int) int {
	deadline := time.Now().Add(5 * time.Second)
	for count() == 0 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	return count()
}

// OBL-SAFETY-001.C11 (home-automation link half): deciding never waits on the
// home-automation link. Two runs fed identical readings give identical
// decision times, bindings and commands, one publishing its view over a
// healthy link and one over a blocked, a slow or a failing one; the link is
// shown to have been tried, and is released before the publisher closes. The
// blocked, slow and failing links are the clause's positives; the healthy
// reference run is its near-miss, where the link behaves and nothing differs.
func TestDecidingNeverWaitsOnTheHomeAutomationLink(t *testing.T) {
	base := rs.New(t, rs.Setup{Link: rs.LinkHealthy})
	playView(base)
	if len(base.Changes()) < 2 {
		t.Fatalf("the reference run commanded %v: the readings do not exercise the decision", base.Changes())
	}
	if eventually(base.LinkPublishes) == 0 {
		t.Fatal("the reference run's view was never published, so the view is not on the decision hook")
	}
	for _, c := range []struct {
		name string
		set  rs.Setup
	}{
		{"positive: blocked link", rs.Setup{Link: rs.LinkBlocked}},
		{"positive: slow link, each publish minutes of virtual time", rs.Setup{Link: rs.LinkSlow, LinkDelay: 7 * time.Minute}},
		{"positive: link that fails", rs.Setup{Link: rs.LinkFailing}},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, c.set)
			playView(r)
			if eventually(r.LinkPublishes) == 0 {
				t.Fatal("the link was never tried, so nothing was proved")
			}
			sameDecisions(t, r, base, "this link")
		})
	}
}

// OBL-SAFETY-001.C11 (storage half, the site recorder's): deciding never waits
// on the recorder's storage. Two runs fed identical readings give identical
// decision times, bindings and commands, one recording to a healthy location
// and one to an unwritable, a blocked or a failing one; the recorder is shown
// to have been used by the lines it dropped or the writes it began, and a
// blocked write is released before the recorder closes. The blocked, unwritable
// and failing locations are the clause's positives; the healthy reference run,
// shown to have written lines, is its near-miss.
func TestDecidingNeverWaitsOnTheRecordingLocation(t *testing.T) {
	base := rs.New(t, rs.Setup{Recording: rs.RecordingHealthy})
	playView(base)
	if len(base.Changes()) < 2 {
		t.Fatalf("the reference run commanded %v: the readings do not exercise the decision", base.Changes())
	}
	if eventually(base.RecordedLines) == 0 {
		t.Fatal("the reference run's recorder wrote no line to the healthy location, so the recorder is not on the decision hook")
	}
	for _, c := range []struct {
		name string
		set  rs.Setup
		used func(*rs.Rig) int
	}{
		{"positive: blocked recording location", rs.Setup{Recording: rs.RecordingBlocked}, (*rs.Rig).RecordingWrites},
		{"positive: unwritable recording location", rs.Setup{Recording: rs.RecordingUnwritable}, (*rs.Rig).RecordingDropped},
		{"positive: recording location that fails every write", rs.Setup{Recording: rs.RecordingFailing}, (*rs.Rig).RecordingDropped},
	} {
		t.Run(c.name, func(t *testing.T) {
			r := rs.New(t, c.set)
			playView(r)
			if eventually(func() int { return c.used(r) }) == 0 {
				t.Fatal("the recorder never tried its location, so nothing was proved")
			}
			sameDecisions(t, r, base, "this recording location")
		})
	}
}
