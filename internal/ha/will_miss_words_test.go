package ha_test

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/demand"
	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
)

// REQ-HA-LOAD-PROGRESS-001.C2: while a deadline demand's finish is not yet
// known the load's expectation says so and no expected completion is shown;
// met and missed read as before.
func TestAnUnknownFinishIsPublishedAsSuchWithNoExpectedCompletion(t *testing.T) {
	r := newRig(t)
	v := progressView(r)
	v.Progress.NotYetKnown, v.Progress.Expected = true, time.Time{}
	r.observe(-3000, 4500, v)
	r.w.expect(t, carTopic+"expectation", "finish not yet known")
	r.w.expect(t, carTopic+"expectation/availability", "online")
	r.w.expect(t, carTopic+"expected_completion/availability", "offline")
	// Near-miss: met and missed keep their words and their time.
	v = progressView(r)
	r.observe(-3000, 4500, v)
	r.w.expect(t, carTopic+"expectation", "expected by its deadline")
	r.w.expect(t, carTopic+"expected_completion/availability", "online")
	v.Progress.WillMiss = true
	r.observe(-3000, 4500, v)
	r.w.expect(t, carTopic+"expectation", "will miss its deadline")
}

// REQ-HA-LOAD-PROGRESS-001.C2, JRN-SET-POLICY-001.C6: today's plan says the
// finish of a demand not yet known is not yet known, calls it neither met nor
// missed, and its summary counts it neither off track nor on track; met and
// missed demands count as before.
func TestTodaysPlanCountsAnUnknownFinishNeitherOffTrackNorOnTrack(t *testing.T) {
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	dl := demand.Entry{Name: "by evening", HasDeadline: true, TargetWh: 8000}
	unknown := loop.TodayDemand{Entry: dl, Applies: true, State: loop.TodayActive, HasVerdict: true, NotYetKnown: true, Deadline: now.Add(7 * time.Hour), RunFrom: now}
	met := loop.TodayDemand{Entry: dl, Applies: true, State: loop.TodayActive, HasVerdict: true, Met: true, Deadline: now.Add(7 * time.Hour), RunFrom: now, Expected: now.Add(5 * time.Hour)}
	miss := loop.TodayDemand{Entry: dl, Applies: true, State: loop.TodayActive, HasVerdict: true, Deadline: now.Add(7 * time.Hour), RunFrom: now, Expected: now.Add(9 * time.Hour)}

	words, verdict := ha.TodayWords(unknown, now)
	if verdict != "finish not yet known" || strings.Contains(words, "Will miss") || strings.Contains(words, "In time for") || !strings.HasPrefix(words, "Not yet known if it will be done by") {
		t.Errorf("an unknown finish reads %q with verdict %q", words, verdict)
	}
	for _, c := range []struct {
		name  string
		today []loop.TodayDemand
		want  string
	}{
		{"unknown alone", []loop.TodayDemand{unknown}, "finish of 1 not yet known"},
		{"unknown and met", []loop.TodayDemand{unknown, met}, "none of 1 expected to miss, finish of 1 not yet known"},
		{"unknown and missed", []loop.TodayDemand{unknown, miss}, "1 of 1 expected to miss, finish of 1 not yet known"},
		{"met alone", []loop.TodayDemand{met}, "none of 1 expected to miss"},
		{"missed alone", []loop.TodayDemand{miss}, "1 of 1 expected to miss"},
		{"none", nil, "This is what the standing policy would do today."},
	} {
		if got, _ := ha.PolicyPreview(c.today, now); !strings.Contains(got, c.want) {
			t.Errorf("%s: the summary reads %q, want it to say %q", c.name, got, c.want)
		}
	}
	if _, v := ha.TodayWords(met, now); v != "met" {
		t.Errorf("a met demand has verdict %q", v)
	}
	if _, v := ha.TodayWords(miss, now); v != "expected to miss" {
		t.Errorf("a missed demand has verdict %q", v)
	}
}

// REQ-HA-LOAD-PROGRESS-001.C2: a preview of a target whose finish is not yet
// known says so, gives no met flag and no expected time, never "will miss".
func TestAPreviewOfAnUnknownFinishSaysItIsNotYetKnown(t *testing.T) {
	now := time.Date(2026, 12, 19, 11, 0, 0, 0, time.UTC)
	p := loop.RequestPreview{Now: now, Kind: request.Goal, TargetWh: 8000, Deadline: now.Add(7 * time.Hour), NotYetKnown: true, NeedsGrid: true}
	words, detail := ha.PreviewWords(p)
	if strings.Contains(words, "Will miss") || strings.Contains(words, "Will meet") || !strings.HasPrefix(words, "Not yet known if it will be done by") {
		t.Errorf("the preview reads %q", words)
	}
	b, _ := json.Marshal(detail)
	got := string(b)
	if !strings.Contains(got, `"outcome":"finish not yet known"`) || strings.Contains(got, `"met"`) || strings.Contains(got, `"expected_at"`) {
		t.Errorf("the preview's detail is %s, want the outcome and no met flag or expected time", got)
	}
}
