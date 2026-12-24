package main

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	mqtt "github.com/eclipse/paho.mqtt.golang"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/broker/brokertest"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/profiledev"
	"github.com/Resident-X/solcharge/internal/simprofile"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// lossBound is the configured tuning loss_bound of the walk's run: a load is lost
// when its last report is this old or older, inclusive.
const lossBound = time.Minute

const (
	walkLost   = "solcharge/load/onoff-device/availability"
	walkOther  = "solcharge/load/device/availability"
	walkStatus = "solcharge/status"
)

// unreachableWalk runs the simulate command on the shipped profile example with
// its two loads (the continuous "device" and the on/off "onoff-device"), over a
// real test broker, the site's meter reading every second so that a decision is
// taken at every virtual second. Once both loads have passed commissioning it
// calls walk, with the on/off load as the one to be made unreachable.
type unreachableWalk struct {
	t     testing.TB
	path  string
	vclk  *simsite.Virtual
	a     *profiledev.Adapter
	fleet *simprofile.Fleet
	// client and msgs are the walk's own connection to the broker and what it
	// has been sent and not yet taken in.
	client mqtt.Client
	msgs   <-chan [2]string
	// look gives what the reader has received, and only after it has caught up:
	// listen holds it inside, so no walk can read ahead of delivery
	// (PER-MAINTAINER-001.C2).
	look func(bound time.Duration) (walkHeard, error)
	// pub is the publisher the run made and link the broker link it made, for
	// reads to wait on; bound is how long a read waits before it reports that
	// the reader never caught up.
	pub   atomic.Pointer[ha.Publisher]
	link  atomic.Pointer[closer]
	bound time.Duration
}

func (w *unreachableWalk) advance(d time.Duration) {
	for done := time.Duration(0); done < d; done += time.Second {
		w.a.Quiesce()
		w.vclk.Advance(time.Second)
		w.a.Quiesce()
	}
}

// walkHeard is what a walk's reader has received: the latest payload on each
// topic, and every availability, state and alert-count payload of each load
// topic, in order.
type walkHeard struct {
	seen  map[string]string
	avail map[string][]string
}

// listen makes v the walk's reader.
func (w *unreachableWalk) listen(v *view) {
	h := walkHeard{seen: map[string]string{}, avail: map[string][]string{}}
	w.client, w.msgs = v.c, v.msgs
	w.look = func(bound time.Duration) (walkHeard, error) {
		err := w.catchUp(bound, func(topic, payload string) {
			h.seen[topic] = payload
			if strings.HasSuffix(topic, "/availability") || strings.HasSuffix(topic, "/state") || strings.HasSuffix(topic, "/alerts") {
				h.avail[topic] = append(h.avail[topic], payload)
			}
		})
		return h, err
	}
}

// settled is what the reader holds once it has received what the program had
// published. A reader that never does fails the walk at once.
func (w *unreachableWalk) settled() walkHeard {
	w.t.Helper()
	h, err := w.look(w.bound)
	if err != nil {
		w.t.Fatal(err)
	}
	return h
}

// read catches the reader up, or says why it could not within bound.
func (w *unreachableWalk) read(bound time.Duration) error {
	_, err := w.look(bound)
	return err
}

// catchUp waits until the program has no publishing round pending, then sends a
// marker on the program's own broker link, which the broker handles only after
// it has fanned out what that link published before it, and takes in messages
// until the marker arrives. A decision of the simulated run is taken within the
// advance of its clock, so its round is pending by the time that returns. It
// covers what the program has published, not a change still to be published
// (PER-MAINTAINER-001.C2).
func (w *unreachableWalk) catchUp(bound time.Duration, take func(topic, payload string)) error {
	end := time.Now().Add(bound)
	gaveUp := func(why string) error {
		return fmt.Errorf("the walk's reader has not caught up within %s, so it may not hold what the program published: %s", bound, why)
	}
	pub, link := w.pub.Load(), w.link.Load()
	if pub == nil || link == nil {
		return gaveUp("the program made no publisher or no broker link")
	}
	for pub.RoundPending() {
		if !time.Now().Before(end) {
			return gaveUp("a publishing round is still pending")
		}
		time.Sleep(time.Millisecond)
	}
	mark := fmt.Sprintf("walk-%d", markers.Add(1))
	for {
		err := (*link).Publish(markerTopic, []byte(mark), false, time.Until(end))
		if err == nil {
			break
		}
		if !time.Now().Before(end) {
			return gaveUp("the marker was not acknowledged: " + err.Error())
		}
		time.Sleep(time.Millisecond)
	}
	late := time.NewTimer(time.Until(end))
	defer late.Stop()
	for {
		select {
		case m := <-w.msgs:
			if m[0] == markerTopic {
				if m[1] == mark {
					return nil
				}
				continue
			}
			take(m[0], m[1])
		case <-late.C:
			return gaveUp("it did not receive the marker " + mark)
		}
	}
}

// get is the latest payload on a topic, and history every availability, state
// or alert-count payload on it, each once the reader has caught up.
func (w *unreachableWalk) get(topic string) string {
	w.t.Helper()
	return w.settled().seen[topic]
}

func (w *unreachableWalk) history(topic string) []string {
	w.t.Helper()
	return w.settled().avail[topic]
}

func (w *unreachableWalk) waitFor(what string, ok func() bool) {
	w.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	w.t.Errorf("never: %s", what)
}

// stepTo advances to d after the lost load's last report and judges nothing.
func (w *unreachableWalk) stepTo(last time.Time, d time.Duration) {
	w.advance(last.Add(d).Sub(w.vclk.Now()))
}

func runUnreachableWalk(t *testing.T, walk func(w *unreachableWalk), extraTuning ...string) {
	t.Helper()
	runUnreachableWalkWith(t, nil, walk, extraTuning...)
}

// runUnreachableWalkWith is runUnreachableWalk with the on/off load's profile
// first passed through editProfile, where one is given.
func runUnreachableWalkWith(t *testing.T, editProfile func(profile string) string, walk func(w *unreachableWalk), extraTuning ...string) {
	if testing.Short() {
		t.Skip("slow: the whole program over a real broker, in virtual time; runs in the daily full run and on demand")
	}
	b := brokertest.Start(t)
	path := profileTrial(t)
	body, _ := os.ReadFile(path)
	text := strings.Replace(string(body), "tcp://broker.example:1883", b.URL, 1)
	text += "\ntuning:\n  loss_bound: " + lossBound.String() + "\n" + strings.Join(extraTuning, "") + "\nsimulation:\n  meter_interval: 1s\n"
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	if editProfile != nil {
		pp := filepath.Join(filepath.Dir(path), "onoff.yaml")
		pb, err := os.ReadFile(pp)
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(pp, []byte(editProfile(string(pb))), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	passwordSet(t)
	w := &unreachableWalk{t: t, path: path, bound: relHandledReport,
		vclk: simsite.NewVirtual(time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC))}
	w.listen(watchBroker(t, b))
	wasClock, wasStop, wasProf := runClock, stopped, simulatedProfiles
	t.Cleanup(func() { runClock, stopped, simulatedProfiles = wasClock, wasStop, wasProf })
	runClock = func() (clock.Clock, func(time.Duration)) { return w.vclk, w.advance }
	wasMade, wasConnect := publisherMade, connect
	t.Cleanup(func() { publisherMade, connect = wasMade, wasConnect })
	publisherMade = func(p *ha.Publisher) { w.pub.Store(p) }
	connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
		c, err := wasConnect(o, handle)
		if err == nil {
			c = patientLink{c}
			w.link.Store(&c)
		}
		return c, err
	}
	simulatedProfiles = func(ad *profiledev.Adapter, f *simprofile.Fleet) { w.a, w.fleet = ad, f }
	ran := false
	stopped = func() { ran = true; walk(w) }
	var out bytes.Buffer
	errOut := &safeBuf{}
	if code := run([]string{"simulate", path}, &out, errOut); code != exitOK {
		t.Fatalf("exit %d: %s", code, errOut.String())
	}
	if !ran {
		t.Fatalf("the control loop never started:\n%s", errOut.String())
	}
	if t.Failed() {
		t.Logf("%s", errOut.String())
	}
}

// patientLink is the program's link with a publish given as long as a
// measurement to be acknowledged, as on the release rig: an acknowledgement a
// busy machine delivers late would end the publisher's round, and nothing
// starts another until the clock moves, so a read would return without what
// that round had still to send (PER-MAINTAINER-001.C2).
type patientLink struct{ closer }

func (p patientLink) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	return p.closer.Publish(topic, payload, retain, max(wait, relHandledReport))
}

// loseAfterReport has the on/off load report once more and then go quiet while its
// link stays up, and gives the time of that last report.
func (w *unreachableWalk) loseAfterReport() time.Time {
	lost := w.fleet.Device("onoff-device")
	lost.Report()
	w.a.Quiesce()
	last := w.vclk.Now()
	lost.Silence(true)
	return last
}

// followed fails the test unless the other load, the continuous one, is under
// control: it is drawing at its maximum and was given more commands over the
// span run.
func (w *unreachableWalk) followed(what string, span time.Duration) {
	w.t.Helper()
	other := w.fleet.Device("device")
	before := len(other.Commands())
	w.advance(span)
	if got := len(other.Commands()); got <= before {
		w.t.Errorf("%s: the other load was given no command over %s", what, span)
	}
	if got := other.DrawW(w.vclk.Now()); got != 3000 {
		w.t.Errorf("%s: the other load draws %.0f W, want 3000 W", what, got)
	}
}

// JRN-CONFIGURE-SITE-001.C3, REQ-HA-UNAVAILABLE-001.C2, REQ-LOST-LOAD-001.C1:
// the whole program with two loads: when one stops reporting while its link stays
// up it is shown unavailable alone in the home-automation view and given no
// further command, while the other load, the site and the status stay available
// and the other load keeps being commanded and follows a command that needs a
// change. Boundary: it is lost at the configured loss_bound after its last report
// and not at the decision before it, and the other load's control is the same on
// both sides.
func TestWalkOneUnreachableLoadIsReportedAndLeftWhileTheOtherIsControlled(t *testing.T) {
	runUnreachableWalk(t, func(w *unreachableWalk) {
		other, lost := w.fleet.Device("device"), w.fleet.Device("onoff-device")
		atStart := len(lost.Commands())
		w.advance(20 * time.Minute)
		w.waitFor("both loads are shown available while reporting", func() bool {
			return w.get(walkLost) == "online" && w.get(walkOther) == "online"
		})
		// the on/off load is under control while it reports, so that "given no further
		// command" after its loss is not true of a load that was never commanded
		if len(lost.Commands()) <= atStart {
			t.Fatalf("the on/off load was given no command before its loss: leaving it uncontrolled would prove nothing")
		}
		if other.DrawW(w.vclk.Now()) != 3000 {
			t.Fatalf("the other load draws %.0f W before the loss, want 3000 W", other.DrawW(w.vclk.Now()))
		}
		last := w.loseAfterReport()

		// one step under loss_bound: the load is not yet lost, and the other is controlled
		w.followed("before the bound", lossBound-11*time.Second)
		w.followed("the step before the bound", 10*time.Second)
		w.stepTo(last, lossBound-time.Second)
		if got := w.get(walkLost); got != "online" {
			t.Errorf("one second under loss_bound the unreachable load is shown %q, want online", got)
		}

		// at loss_bound: lost
		w.advance(time.Second)
		w.waitFor("the load is shown unavailable at loss_bound", func() bool { return w.get(walkLost) == "offline" })
		if got := w.get(walkOther); got != "online" {
			t.Errorf("the other load is shown %q when the first is lost, want online", got)
		}
		if got := w.get(walkStatus); got != "online" {
			t.Errorf("the system is shown %q when one load is lost, want online", got)
		}
		// counted at the moment the loss is reported, before any further step, so that
		// a command sent to the lost load straight after it is caught
		sent := len(lost.Commands())
		w.followed("after the bound", 10*time.Second)

		// left uncontrolled, and the other follows a command that needs a change.
		// The simulated site's house load and solar are constants of the run
		// (simHouseW, simSolarW) and the walk reaches only the adapter and the
		// simulated devices, so the surplus cannot be changed from here; the new
		// command the other load must follow is made needed by its own report of
		// unavailability and of return to service.
		w.advance(5 * time.Minute)
		if got := len(lost.Commands()); got != sent {
			t.Errorf("the lost load was given %d command(s) after its loss was reported", got-sent)
		}
		for _, p := range w.history(walkOther) {
			if p != "online" {
				t.Errorf("the other load was shown %q while the first was lost", p)
			}
		}
		other.SetUnavailable(true)
		other.Report()
		w.advance(2 * time.Minute)
		if got := other.DrawW(w.vclk.Now()); got != 0 {
			t.Errorf("the other load, reporting itself unavailable, draws %.0f W", got)
		}
		other.SetUnavailable(false)
		other.Report()
		given := len(other.Commands())
		w.advance(20 * time.Minute)
		if len(other.Commands()) <= given {
			t.Errorf("the other load, back in service, was given no command")
		}
		if got := other.DrawW(w.vclk.Now()); got != 3000 {
			t.Errorf("the other load, back in service, draws %.0f W, want 3000 W", got)
		}
		if got := len(lost.Commands()); got != sent {
			t.Errorf("the lost load was given %d command(s) while the other was controlled", got-sent)
		}
		if got := w.get(walkLost); got != "offline" {
			t.Errorf("the unreachable load is shown %q at the end, want offline", got)
		}
	})
}

// JRN-CONFIGURE-SITE-001.C3, REQ-HA-UNAVAILABLE-001.C2, REQ-LOST-LOAD-001.C1
// (near-miss): a load that reports again one second under loss_bound after its
// last report is never shown unavailable, and is not left uncontrolled.
func TestWalkALoadThatReturnsWithinTheBoundIsNotReportedLost(t *testing.T) {
	runUnreachableWalk(t, func(w *unreachableWalk) {
		lost := w.fleet.Device("onoff-device")
		w.advance(20 * time.Minute)
		w.waitFor("both loads are shown available while reporting", func() bool {
			return w.get(walkLost) == "online" && w.get(walkOther) == "online"
		})
		last := w.loseAfterReport()
		w.stepTo(last, lossBound-time.Second)
		lost.Silence(false)
		lost.Report()
		w.a.Quiesce()
		w.advance(2 * time.Second) // past loss_bound after the last report before it
		w.advance(2 * lossBound)
		for _, p := range w.history(walkLost) {
			if p != "online" {
				t.Errorf("the load that came back within loss_bound was shown %q", p)
			}
		}
		if got := w.get(walkLost); got != "online" {
			t.Errorf("the load that came back within loss_bound is shown %q, want online", got)
		}
		if w.get(walkStatus) != "online" || w.get(walkOther) != "online" {
			t.Errorf("the system or the other load was shown unavailable")
		}
		before := len(lost.Commands())
		w.advance(time.Minute)
		if len(lost.Commands()) <= before {
			t.Errorf("the load that came back within loss_bound is left uncontrolled")
		}
	})
}
