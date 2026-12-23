package main

import (
	"fmt"
	"os"
	"os/exec"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/realdays"
	"github.com/Resident-X/solcharge/internal/state"
)

// relPlays is the configured number of plays of the short day, each in its own
// process, that must agree (PER-MAINTAINER-001.C2).
const relPlays = 6

const relPlayEnv = "SOLCHARGE_REL_PLAY_OUT"

// relDigest is every reading, command and energy total one play recorded.
func relDigest(p *playedDay) string {
	var b strings.Builder
	for _, s := range p.samples {
		fmt.Fprintf(&b, "S %s %v %v %v %v %s %v\n", s.at.Format(time.RFC3339Nano), s.drawW, s.gridW, s.surplusW, s.limitA, s.status, s.energyWh)
	}
	for i, tap := range []*relTap{p.tap1, p.tap2} {
		for _, e := range tap.events() {
			switch e.kind {
			case "msg":
				fmt.Fprintf(&b, "E%d %s msg %s %s\n", i, e.at.Format(time.RFC3339Nano), e.msg.Topic, e.msg.Payload)
			case "send":
				fmt.Fprintf(&b, "E%d %s send %+v %+v %q %v\n", i, e.at.Format(time.RFC3339Nano), e.p.Command(), e.p.Issued(), e.p.Reason(), e.err)
			default:
				fmt.Fprintf(&b, "E%d %s report %+v\n", i, e.at.Format(time.RFC3339Nano), e.rep)
			}
		}
	}
	for _, m := range p.r.links.published() {
		fmt.Fprintf(&b, "P %s %v %s\n", m.topic, m.retain, m.payload)
	}
	for _, l := range []core.Ledger{p.mid, p.end} {
		fmt.Fprintf(&b, "L %+v\n", l)
	}
	return b.String()
}

// PER-MAINTAINER-001.C2: relPlayChild is one play of the short day, run only as
// the child process of the test that compares plays; it writes its record to
// the file the parent names.
func TestReleasePlayChild(t *testing.T) {
	out := os.Getenv(relPlayEnv)
	if out == "" {
		t.Skip("runs only as a child of the plays comparison")
	}
	if err := os.WriteFile(out, []byte(relDigest(playReleaseDay(t, shortDay()))), 0o600); err != nil {
		t.Fatal(err)
	}
}

// PER-MAINTAINER-001.C2: relPlayChildSynthetic is one play of the synthetic short
// day, run only as the child of the test that compares plays; it writes its
// record, and the recording made from it, to the file the parent names.
func TestReleasePlayChildSynthetic(t *testing.T) {
	out := os.Getenv(relPlayEnv)
	if out == "" {
		t.Skip("runs only as a child of the plays comparison")
	}
	p := playReleaseDay(t, syntheticShortDay())
	var b strings.Builder
	if err := realdays.WriteSyntheticDay(&b, recordDay(p)); err != nil {
		t.Fatal(err)
	}
	// OBL-LOCAL-CORE-001.C1: readable by other users, because a container
	// runtime running as root owns the record the off-site comparison reads.
	if err := os.WriteFile(out, []byte(relDigest(p)+b.String()), 0o644); err != nil {
		t.Fatal(err)
	}
}

// firstDifference names where two records first differ.
func firstDifference(a, b string) string {
	la, lb := strings.Split(a, "\n"), strings.Split(b, "\n")
	for i := 0; i < len(la) && i < len(lb); i++ {
		if la[i] != lb[i] {
			return fmt.Sprintf("line %d: %q against %q", i+1, la[i], lb[i])
		}
	}
	return fmt.Sprintf("lengths %d and %d", len(la), len(lb))
}

// relPlayDigests plays the short day n times, each in its own process of this
// test binary, and returns each play's record.
func relPlayDigests(t *testing.T, child string, n int) []string {
	t.Helper()
	var out []string
	for i := 0; i < n; i++ {
		f := t.TempDir() + "/day.txt"
		cmd := exec.Command(os.Args[0], "-test.run=^"+child+"$", "-test.count=1")
		cmd.Env = append(os.Environ(), relPlayEnv+"="+f)
		if b, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("play %d failed: %v\n%s", i+1, err, b)
		}
		b, err := os.ReadFile(f)
		if err != nil || len(b) == 0 {
			t.Fatalf("play %d recorded nothing: %v", i+1, err)
		}
		out = append(out, string(b))
	}
	return out
}

// PER-MAINTAINER-001.C2: plays of the same build of the short day, each in its own process,
// record identical readings, commands and energy totals through the release rig.
func TestReleasePlaysOfTheShortDayRecordIdenticalDays(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	comparePlays(t, "TestReleasePlayChild")
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS: plays of the synthetic short day, each
// in its own process, record identical days and identical recordings.
func TestReleasePlaysOfTheSyntheticDayRecordIdenticalDays(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	comparePlays(t, "TestReleasePlayChildSynthetic")
}

func comparePlays(t *testing.T, child string) {
	t.Helper()
	if os.Getenv(relPlayEnv) != "" {
		t.Skip("a child play")
	}
	plays := relPlays
	if testing.Short() {
		plays = 3
	}
	if n, ok := os.LookupEnv("SOLCHARGE_REL_PLAYS"); ok {
		if _, err := fmt.Sscan(n, &plays); err != nil {
			t.Fatalf("SOLCHARGE_REL_PLAYS %q is not a number: %v", n, err)
		}
	}
	d := relPlayDigests(t, child, plays)
	if len(d[0]) < 1000 {
		t.Fatalf("the day recorded too little to compare: %q", d[0])
	}
	same := 0
	for i, x := range d {
		if x == d[0] {
			same++
		} else {
			t.Errorf("play %d differs from play 1 at %s", i+1, firstDifference(d[0], x))
		}
	}
	t.Logf("%d of %d plays agree", same, plays)
}

// PER-MAINTAINER-001.C2: a frame held in transit on the link keeps the clock
// where it is, until it has been received and handled.
func TestReleaseRigHoldsTheClockWhileAFrameIsInTransit(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, shortDay().start)
	r.pubOn = true
	r.solar = func(time.Time) float64 { return 9000 }
	r.step = time.Second
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("commissioning: exit %d\n%s", code, out)
	}
	r.step = 2 * time.Second
	var held, after time.Time
	var quietHeld, quietAfter, landed bool
	code, log, _ := r.control(func() {
		r.advance(40 * time.Second)
		r.cp.HoldFrames(true)
		done := make(chan struct{})
		go func() { r.advance(120 * time.Second); close(done) }()
		deadline := time.Now().Add(20 * time.Second)
		for r.quiet() && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		held = r.vclk.Now()
		quietHeld = r.quiet()
		landed = r.framesLanded()
		time.Sleep(150 * time.Millisecond)
		after = r.vclk.Now()
		quietAfter = r.quiet()
		r.cp.HoldFrames(false)
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the rig never moved on after the frame was released")
		}
	})
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	if quietHeld || quietAfter {
		t.Errorf("a frame in transit was judged quiet (%v, %v)", quietHeld, quietAfter)
	}
	if landed {
		t.Error("the frames the driver wrote were judged received while one was held in transit")
	}
	if !held.Equal(after) {
		t.Errorf("the clock moved from %s to %s while a frame was held in transit", held, after)
	}
}

// PER-MAINTAINER-001.C2: with no frame in transit the rig is quiet at once and
// the clock advances without waiting.
func TestReleaseRigAdvancesAtOnceWithNoFrameInTransit(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, shortDay().start)
	if !r.quiet() {
		t.Fatal("a rig with nothing sent was not quiet")
	}
	r.step = time.Second
	start := r.vclk.Now()
	began := time.Now()
	r.advance(10 * time.Second)
	if got := r.vclk.Now().Sub(start); got != 10*time.Second {
		t.Errorf("the clock moved %s, want 10s", got)
	}
	if took := time.Since(began); took > 2*time.Second {
		t.Errorf("an idle rig took %s to advance", took)
	}
}

// PER-MAINTAINER-001.C2: a broker link the artefact made counts as in transit
// until a connection of it is established and handed off, and the rig's
// report names that count; a link the artefact closed is not waited for.
func TestReleaseRigCountsABrokerLinkUntilItIsConnected(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, shortDay().start)
	if got := r.unquiet(); len(got) != 0 {
		t.Fatalf("a rig with nothing made is not quiet: %v", got)
	}
	l := &relLink{}
	r.links.all = append(r.links.all, l)
	if got := r.unquiet(); len(got) != 1 || !strings.Contains(got[0], "broker link") {
		t.Errorf("a broker link not yet connected is named %v, want the broker link alone", got)
	}
	l.up.Store(true)
	if got := r.unquiet(); len(got) != 0 {
		t.Errorf("a connected broker link is still counted: %v", got)
	}
	never := &relLink{}
	never.closed.Store(true)
	r.links.all = append(r.links.all, never)
	if got := r.unquiet(); len(got) != 0 {
		t.Errorf("a broker link the artefact closed before it connected is still counted: %v", got)
	}
	// A link lost after it was handed off counts again until a connection of
	// it is established and handed off afresh.
	var subscribed atomic.Bool
	l.subscribed = subscribed.Load
	if got := r.unquiet(); len(got) != 1 || !strings.Contains(got[0], "broker link") {
		t.Errorf("a broker link that was lost is named %v, want the broker link alone", got)
	}
	subscribed.Store(true)
	l.handing.Add(1)
	if got := r.unquiet(); len(got) != 1 || !strings.Contains(got[0], "broker link") {
		t.Errorf("a broker link being handed off its new connection is named %v, want the broker link alone", got)
	}
	l.handing.Add(-1)
	if got := r.unquiet(); len(got) != 0 {
		t.Errorf("a broker link connected again is still counted: %v", got)
	}
}

// PER-MAINTAINER-001.C2: a link the charge point has dropped counts as in
// transit while the driver's side of it is still up, and the rig's report
// names that count; once the driver's side ends too, it is quiet.
func TestReleaseRigCountsALinkUntilItHasEndedAtTheDriver(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, shortDay().start)
	if r.cp.Connected() {
		t.Fatal("the charge point's side of the link is up before the rig dialled")
	}
	d := &endingDriver{}
	d.up.Store(true)
	r.drv = &tapped{in: d, tap: func() *relTap { return r.tap }}
	if got := r.unquiet(); len(got) != 1 || !strings.Contains(got[0], "not yet ended at the driver") {
		t.Errorf("a link down at the charge point and up at the driver is named %v, want the ending link alone", got)
	}
	d.up.Store(false)
	if got := r.unquiet(); len(got) != 0 {
		t.Errorf("a link ended at both sides is still counted: %v", got)
	}
}

// endingDriver is a driver whose side of its link is up or down as set, with
// nothing sent or under way on it.
type endingDriver struct {
	load.Binding
	up atomic.Bool
}

func (d *endingDriver) Send(load.Passed) error { return nil }
func (d *endingDriver) Report() load.Report    { return load.Report{} }
func (d *endingDriver) LinkSent() (sent int, pending, up bool) {
	return 0, false, d.up.Load()
}
func (d *endingDriver) Traffic() (in, out, busy int, queued bool) { return 0, 0, 0, false }

// PER-MAINTAINER-001.C2: content the artefact's control loop handed to the
// state file counts as in transit while its write is still under way, and the
// rig's report names that count; once the write is done the rig settles.
func TestReleaseRigCountsAStateWriteUntilItIsWritten(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, shortDay().start)
	entered, release := make(chan struct{}), make(chan struct{})
	var first sync.Once
	was := stateWrite
	t.Cleanup(func() { stateWrite = was })
	stateWrite = func(dir string, f state.File) error {
		first.Do(func() {
			close(entered)
			<-release
		})
		return state.Write(dir, f)
	}
	var held, after []string
	var heldSeen bool
	code, log, _ := r.control(func() {
		defer func() {
			select {
			case <-release:
			default:
				close(release)
			}
		}()
		// The deadline only reports a failure: the look is taken once the
		// write is under way, whenever that is.
		select {
		case <-entered:
		case <-time.After(20 * time.Second):
			t.Error("the control loop never wrote the state file")
			return
		}
		heldSeen = true
		held = r.unquiet()
		close(release)
		r.settle()
		after = r.unquiet()
	})
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	if !heldSeen {
		return
	}
	if !slices.ContainsFunc(held, func(s string) bool { return strings.Contains(s, "state file has a write pending") }) {
		t.Errorf("a state write under way is not named: %v", held)
	}
	if len(after) != 0 {
		t.Errorf("the rig is not quiet once the state write is done: %v", after)
	}
}

// PER-MAINTAINER-001.C2: a link dropped with a frame held in transit leaves
// nothing that can still land, so the rig counts as quiet and the clock is
// not held for ever.
func TestReleaseRigIsQuietOnceTheLinkDropsWithAFrameHeld(t *testing.T) {
	r := newRelRig(t, shortDay().tuning, shortDay().start)
	r.pubOn = true
	r.solar = func(time.Time) float64 { return 9000 }
	r.step = time.Second
	if code, out := r.commission(); code != exitOK {
		t.Fatalf("commissioning: exit %d\n%s", code, out)
	}
	r.step = 2 * time.Second
	var heldNotQuiet, droppedQuiet bool
	var notQuiet, heldWhy []string
	namesHeldFrame := func(why []string) bool {
		return slices.ContainsFunc(why, func(s string) bool {
			return strings.Contains(s, "has not landed at the charge point") || strings.Contains(s, "awaits the answer to")
		})
	}
	code, log, _ := r.control(func() {
		r.advance(40 * time.Second)
		r.cp.HoldFrames(true)
		// The charge point stays down once its link drops: a redial would
		// open a new link whose frames are held too, so the rig would be quiet
		// only for the moment between the drop and the redial. Set before the
		// advance starts, so its goroutine reads it without a race.
		r.dial = false
		done := make(chan struct{})
		go func() { r.advance(120 * time.Second); close(done) }()
		for end := time.Now().Add(20 * time.Second); time.Now().Before(end); {
			heldWhy = r.unquiet()
			if namesHeldFrame(heldWhy) {
				break
			}
			time.Sleep(time.Millisecond)
		}
		heldNotQuiet = len(heldWhy) > 0
		r.cp.DropLink()
		for end := time.Now().Add(10 * time.Second); !droppedQuiet && time.Now().Before(end); {
			notQuiet = r.unquiet()
			droppedQuiet = len(notQuiet) == 0
			// Yield between looks: a spin starves the goroutines whose
			// progress makes the rig quiet on a runner with few cores.
			runtime.Gosched()
		}
		r.cp.HoldFrames(false)
		select {
		case <-done:
		case <-time.After(20 * time.Second):
			t.Error("the rig never moved on after the link dropped")
		}
	})
	if code != exitOK {
		t.Fatalf("the control mode exited %d:\n%s", code, log)
	}
	if !heldNotQuiet {
		t.Error("the rig was quiet with a frame held in transit")
	}
	// Not quiet for any reason would pass on a state write or a broker link
	// still connecting: the held frame itself must be what is counted.
	if !namesHeldFrame(heldWhy) {
		t.Errorf("the held frame is not what keeps the rig busy: %v", heldWhy)
	}
	if !droppedQuiet {
		t.Errorf("the rig stayed not quiet after the link dropped with a frame held: %s", strings.Join(notQuiet, "; "))
	}
}
