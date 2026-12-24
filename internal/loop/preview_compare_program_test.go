package loop_test

import (
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core/request"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
)

const (
	siteTopic  = "solcharge/site/"
	previewOf3 = `{"command":"target","kwh":3,"preview":true}`
	targetOf3  = `{"command":"target","kwh":3}`
)

// compared is what a preview must leave as it was: the published load and site
// topics. Command topics carry what the test itself sends, and every preview
// joins the site's latest answers by design (REQ-HA-REQUEST-ANSWER-001.C4).
func compared(view map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range view {
		if (strings.HasPrefix(k, "solcharge/load/") || strings.HasPrefix(k, siteTopic)) &&
			!strings.HasSuffix(k, "/command") && k != siteTopic+"answers" && k != siteTopic+"answers/attributes" {
			out[k] = v
		}
	}
	return out
}

// state is a snapshot of what a preview must leave as it was.
func (p *requestProgram) state() map[string]string {
	p.t.Helper()
	return compared(p.view())
}

// differences names each topic that differs between two snapshots, in order.
func differences(before, after map[string]string) []string {
	all := maps.Clone(before)
	maps.Copy(all, after)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(all)) {
		b, had := before[k]
		a, has := after[k]
		if had != has || a != b {
			out = append(out, k+" from "+strconv.Quote(b)+" to "+strconv.Quote(a))
		}
	}
	return out
}

// names reports whether a difference is of the topic.
func names(diff []string, topic string) bool {
	return slices.ContainsFunc(diff, func(d string) bool { return strings.HasPrefix(d, topic+" ") })
}

// heldOver runs a read with delivery to the reader held, releasing it only once
// the reader has the read's marker waiting behind what is held, and fails when
// the read did not wait for that.
func (p *requestProgram) heldOver(what string, read func()) {
	p.t.Helper()
	queued := p.got.hold()
	var returned, released atomic.Bool
	done, finished := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(finished)
		select {
		case <-queued:
			if !returned.Load() {
				released.Store(true)
				p.got.release()
			}
		case <-done:
		}
	}()
	defer func() {
		returned.Store(true)
		waited := released.Load()
		close(done)
		<-finished
		p.got.release()
		if !waited {
			p.t.Errorf("%s returned without waiting for delivery", what)
		}
	}()
	read()
}

// OBL-USABILITY-001.C3, PER-MAINTAINER-001.C2: with delivery to the reader held,
// a snapshot waits, and once released the preview reports no change; the answer
// to a command just sent is not held up; and every poll and read waits too,
// though the reader already holds the value it looks for.
func TestAReadWaitsForDeliveryThoughTheReaderAlreadyHoldsTheValue(t *testing.T) {
	p := startProgram(t, t0, mixedPolicy, true)
	p.open()
	p.settle("demand_source", loop.SourceStanding)
	before := p.state()
	queued := p.got.hold()
	if a := p.send(carTopic+"command", "held-1", previewOf3); a["accepted"] != true || a["preview"] != true {
		t.Fatalf("the preview was answered %v", a)
	}
	select {
	case <-queued:
		t.Error("the wait for the answer to a command just sent waited for delivery")
	default:
	}
	var after map[string]string
	p.heldOver("a snapshot", func() { after = p.state() })
	for _, d := range differences(before, after) {
		t.Errorf("a preview changed %s", d)
	}
	p.heldOver("a poll for a value", func() { p.settle("demand_source", loop.SourceStanding) })
	p.heldOver("a poll of the plan", func() { p.plan(func(planAttrs) bool { return true }) })
	p.heldOver("the look at a held request", func() { p.heldNow("forced_run") })
	p.heldOver("a read of one topic", func() { p.get(carTopic + "request_answer") })
}

// OBL-USABILITY-001.C3, PER-MAINTAINER-001.C2: a real change whose delivery is
// held across the second snapshot is still reported.
func TestARealChangeHeldAcrossTheSecondSnapshotIsReported(t *testing.T) {
	p := startProgram(t, t0, mixedPolicy, true)
	p.open()
	p.settle("demand_source", loop.SourceStanding)
	before := p.state()
	p.got.hold()
	if a := p.send(carTopic+"command", "held-2", targetOf3); a["accepted"] != true {
		t.Fatalf("the command was answered %v", a)
	}
	var after map[string]string
	p.heldOver("the second snapshot", func() { after = p.state() })
	if diff := differences(before, after); !names(diff, carTopic+"demand_source") {
		t.Errorf("a real change held across the second snapshot is reported as %v, want %sdemand_source named", diff, carTopic)
	}
}

// actingPreview is a faulty loop whose preview of a request also makes it.
type actingPreview struct{ lateRequests }

func (f actingPreview) PreviewRequest(n string, q request.Request) (loop.RequestPreview, error) {
	if err := f.Request(n, q); err != nil {
		return loop.RequestPreview{}, err
	}
	return f.lateRequests.PreviewRequest(n, q)
}

// OBL-USABILITY-001.C3: a preview that really changes published state through a
// decision fails the comparison, naming the topic.
func TestAPreviewThatActsFailsTheComparison(t *testing.T) {
	p := startProgramOn(t, t0, mixedPolicy, true, fixture,
		func(l lateRequests) ha.RequestLoop { return actingPreview{l} })
	p.open()
	p.settle("demand_source", loop.SourceStanding)
	before := p.state()
	if a := p.send(carTopic+"command", "act-1", previewOf3); a["preview"] != true {
		t.Fatalf("the preview was answered %v", a)
	}
	if diff := differences(before, p.state()); !names(diff, carTopic+"demand_source") {
		t.Errorf("a preview that made the request is reported as %v, want %sdemand_source named", diff, carTopic)
	}
}

// OBL-USABILITY-001.C3: a change the intake holds with no decision, a refused
// command becoming the load's latest answer, fails the comparison, naming the
// topic: the intake has the view published again after each answer.
func TestAChangeTheIntakeHoldsWithNoDecisionFailsTheComparison(t *testing.T) {
	p := startProgram(t, t0, mixedPolicy, true)
	p.open()
	before := p.state()
	decided := p.views.count()
	if a := p.send(carTopic+"command", "no-1", `{"command":"target","kwh":-1}`); a["accepted"] != false {
		t.Fatalf("the command was answered %v, want it refused", a)
	}
	if diff := differences(before, p.state()); !names(diff, carTopic+"request_answer") {
		t.Errorf("a refused command is reported as %v, want %srequest_answer named", diff, carTopic)
	}
	if n := p.views.count(); n != decided {
		t.Errorf("the refusal took %d decisions, want the change with none", n-decided)
	}
}

// OBL-USABILITY-001.C3: of the published load and site topics, the comparison
// leaves out only the site's latest answers and the command topics.
func TestThePreviewComparisonLeavesOutOnlyTheLatestAnswersAndCommands(t *testing.T) {
	p := startProgram(t, t0, mixedPolicy, true)
	p.open()
	p.send(carTopic+"command", "out-1", previewOf3)
	view := p.view()
	kept := compared(view)
	var out []string
	for _, k := range slices.Sorted(maps.Keys(view)) {
		if _, ok := kept[k]; !ok && (strings.HasPrefix(k, "solcharge/load/") || strings.HasPrefix(k, siteTopic)) {
			out = append(out, k)
		}
	}
	want := []string{carTopic + "command", siteTopic + "answers", siteTopic + "answers/attributes"}
	if !slices.Equal(out, want) {
		t.Errorf("the comparison leaves out %v, want %v", out, want)
	}
}

// OBL-USABILITY-001.C3: an alert the loop holds and one it has cleared are both
// in what the comparison reads, and the history of cleared ones is of the
// installation's configured length.
func TestTheComparisonReadsTheAlertsTheLoopHoldsAndHasCleared(t *testing.T) {
	for _, c := range []struct{ name, tuning, back, again string }{
		{"the default length", "", "2", "3"},
		{"a configured length of one", "tuning:\n  alert_history_len: 1\n", "1", "1"},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := startProgramOn(t, t0, "", true, fixture+c.tuning)
			p.open()
			shows := func(when, active, history string) {
				t.Helper()
				s := p.state()
				if s[siteTopic+"alerts"] != active || s[siteTopic+"alert_history"] != history {
					t.Fatalf("%s: %s active and %s cleared alerts are read, want %s and %s", when,
						s[siteTopic+"alerts"], s[siteTopic+"alert_history"], active, history)
				}
				for _, l := range []struct{ topic, count string }{{"alerts", active}, {"alert_history", history}} {
					if l.count != "0" && !strings.Contains(s[siteTopic+l.topic+"/attributes"], string(loop.AlertStaleSite)) {
						t.Errorf("%s: %s reads %s, want the stale-site alert", when, l.topic, s[siteTopic+l.topic+"/attributes"])
					}
				}
			}
			stale := func() {
				p.stopMeter()
				p.r.clock.Advance(2 * time.Minute) // past the grid reading's freshness
			}
			fresh := func() {
				p.stopMeter = p.r.meter(time.Second)
				p.r.clock.Advance(5 * time.Second)
			}
			// The readings are stale until the first arrives: one cleared alert.
			shows("at the start", "0", "1")
			stale()
			shows("with stale readings", "1", "1")
			fresh()
			shows("with readings back", "0", c.back)
			stale()
			fresh()
			shows("cleared again", "0", c.again)
		})
	}
}

// PER-MAINTAINER-001.C2: a reader that never catches up, and a view the program
// could not publish, each end a read with an error that says so.
func TestAReadThatCannotCatchUpSaysSo(t *testing.T) {
	t.Parallel()
	const short = 500 * time.Millisecond // delivery never comes, so it only reports
	t.Run("delivery never released", func(t *testing.T) {
		p := startProgram(t, t0, mixedPolicy, true)
		p.open()
		p.got.hold()
		defer p.got.release()
		if _, err := p.read(short); err == nil || !strings.Contains(err.Error(), "the reader has not received") {
			t.Errorf("a read with delivery held gave %v, want it to say the reader has not received", err)
		}
	})
	t.Run("the program cannot publish", func(t *testing.T) {
		p := startProgram(t, t0, mixedPolicy, true)
		p.open()
		p.link.Close()
		p.pub.Connected() // everything is published again, and fails
		if _, err := p.read(short); err == nil || !strings.Contains(err.Error(), "cannot publish") {
			t.Errorf("a read with the publisher failing gave %v, want it to say it cannot publish", err)
		}
	})
}
