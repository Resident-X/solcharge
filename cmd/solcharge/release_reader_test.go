package main

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker/brokertest"
)

// standIn stands for the program's broker link: it records each marker it is
// asked to carry and then, where a case holds the program's last message, ends
// the hold, so a read that returns before asking for the marker cannot have it.
type standIn struct {
	closer
	mu    sync.Mutex
	marks []string
	hold  *brokertest.Hold
}

func (s *standIn) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	if topic == markerTopic {
		s.mu.Lock()
		s.marks = append(s.marks, fmt.Sprintf("%s retain=%v", payload, retain))
		if s.hold != nil {
			s.hold.Release()
		}
		s.mu.Unlock()
	}
	return s.closer.Publish(topic, payload, retain, wait)
}

func (s *standIn) sent() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.marks)
}

// holding is what the reader holds on the topic now, with no wait.
func holding(l *latest, topic string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.m[topic]
}

const (
	readerToday = "solcharge/reader/today_wh"
	readerTotal = "solcharge/reader/total_wh"
)

// readerRig is the release rig with no program running, a link standing for the
// program's and one reader.
func readerRig(t *testing.T) (*relRig, *relLink, *standIn, *latest) {
	t.Helper()
	r, l, real := forcedRig(t)
	s := &standIn{closer: real}
	l.closer = s
	r.links.all = append(r.links.all, l)
	return r, l, s, watchTopicsAs(t, r, "reader-under-test", "solcharge/reader/+")
}

func programPublishes(t *testing.T, l *relLink, topic, payload string) {
	t.Helper()
	if err := l.Publish(topic, []byte(payload), false, 5*time.Second); err != nil {
		t.Fatal(err)
	}
}

// PER-MAINTAINER-001.C2: with the program's last message acknowledged and held
// before fan-out, a marker from another client arrives ahead of it, so only a
// marker on the program's own link orders a read behind it: the read returns
// after the release, showing the message.
func TestAReadWaitsForTheProgramsHeldMessage(t *testing.T) {
	r, l, s, v := readerRig(t)
	var observed []string
	r.observe = func(topic string, _ []byte, _ bool) { observed = append(observed, topic) }
	s.hold = r.b.HoldAfterAck(t, "forced-publisher", readerToday)
	programPublishes(t, l, readerToday, "874.6")

	r.b.Publish(t, markerTopic, []byte("another client's"), false)
	waitFor(t, "the other client's marker", func() bool { return v.marked("another client's") })
	if got := holding(v, readerToday); got != "" {
		t.Fatalf("the reader already holds %q, so the message is not held behind the other client's marker", got)
	}

	if got := v.get(readerToday); got != "874.6" {
		t.Errorf("the read shows %q, want the held message 874.6", got)
	}
	v.get(readerToday)
	sent := s.sent()
	if len(sent) != 2 || sent[0] == sent[1] || !strings.HasSuffix(sent[0], " retain=false") {
		t.Errorf("two reads sent the markers %q, want one each, new each time and not retained", sent)
	}
	if strings.HasPrefix(markerTopic, "solcharge/") || strings.HasPrefix(markerTopic, "homeassistant/") {
		t.Errorf("the marker goes to %s, a topic of the program's or of home automation", markerTopic)
	}
	if got := r.links.published(); len(got) != 1 || got[0].topic != readerToday {
		t.Errorf("the record of what the program published is %v, want its one message and no marker", got)
	}
	if len(r.links.out) != 1 || !slices.Equal(observed, []string{readerToday}) {
		t.Errorf("the markers entered the rig's records: %v, observed %v", r.links.out, observed)
	}
}

// PER-MAINTAINER-001.C2: two values published one after the other, the second
// held, are read as one round's, by one wait and then both taken together.
func TestTwoTopicsAreReadAfterOneWait(t *testing.T) {
	r, l, s, v := readerRig(t)
	s.hold = r.b.HoldAfterAck(t, "forced-publisher", readerTotal)
	programPublishes(t, l, readerToday, "874.6")
	programPublishes(t, l, readerTotal, "874.6")
	if today, total := v.pair(readerToday, readerTotal); today != "874.6" || total != "874.6" {
		t.Errorf("the pair read %q and %q, want 874.6 and 874.6", today, total)
	}
	if sent := s.sent(); len(sent) != 1 {
		t.Errorf("the pair was read after %d markers, want 1: %q", len(sent), sent)
	}
}

// PER-MAINTAINER-001.C2: the marker goes on the newest link the program has not
// closed, and a read waits while the program has none.
func TestAReadSendsItsMarkerOnTheNewestOpenLink(t *testing.T) {
	r, l, s, v := readerRig(t)
	older, closed := &standIn{closer: s.closer}, &standIn{closer: s.closer}
	gone := &relLink{r: r, closer: closed}
	gone.closed.Store(true)
	r.links.all = []*relLink{{r: r, closer: older}, l, gone}
	v.get(readerToday)
	if len(s.sent()) != 1 || len(older.sent()) != 0 || len(closed.sent()) != 0 {
		t.Errorf("markers on the older, newest open and closed links: %q, %q, %q, want one on the newest open", older.sent(), s.sent(), closed.sent())
	}

	r.links.all = []*relLink{gone}
	r.links.none = make(chan struct{}, 1)
	read := make(chan error, 1)
	go func() {
		_, err := v.read(5*time.Second, readerToday)
		read <- err
	}()
	select {
	case <-r.links.none:
	case err := <-read:
		t.Fatalf("the read ended with no link open: %v", err)
	}
	r.links.mu.Lock()
	r.links.all = append(r.links.all, l)
	r.links.mu.Unlock()
	if err := <-read; err != nil {
		t.Errorf("the read did not go on once a link was open: %v", err)
	}
}

// PER-MAINTAINER-001.C2: a reader that joins while the program is publishing
// is made holding everything retained, and a value published while the broker
// is still sending it the retained ones is not replaced by the older copy.
func TestALateReaderHoldsWhatWasRetainedAndNothingOlder(t *testing.T) {
	r, l, _ := forcedRig(t)
	r.links.all = append(r.links.all, l)
	const prefix = "solcharge/reader/"
	topics := []string{prefix + "a", prefix + "b", prefix + "c", prefix + "d", prefix + "e"}
	retain := func(topic, payload string) {
		if err := l.Publish(topic, []byte(payload), true, 5*time.Second); err != nil {
			t.Error(err)
		}
	}
	for _, topic := range topics {
		retain(topic, "old")
	}
	// With one retained message queued for the reader, at least one of a and b
	// is still to be queued behind its new value. The broker fans a message out
	// before it takes the publisher's next, so the third publish returns with
	// the first two queued; the pause lets a reader that does not wait be read.
	r.b.OnceRetainedSent(t, "late-reader", func() {
		retain(topics[0], "new")
		retain(topics[1], "new")
		retain(topics[1], "new")
		time.Sleep(200 * time.Millisecond)
	})

	v := watchTopicsAs(t, r, "late-reader", prefix+"+")
	for i, want := range []string{"new", "new", "old", "old", "old"} {
		if got := holding(v, topics[i]); got != want {
			t.Errorf("the new reader holds %q on %s, want %q", got, topics[i], want)
		}
	}
}

// failureSeen takes the place of a test so a case can see a read fail it.
type failureSeen struct {
	testing.TB
	said string
}

func (f *failureSeen) Helper() {}

func (f *failureSeen) Fatal(args ...any) {
	f.said = fmt.Sprint(args...)
	runtime.Goexit()
}

// PER-MAINTAINER-001.C2, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: a reader that
// never catches up is reported, naming the reader and why, and fails the test:
// with the program's message never released, with no link open, and with the
// reader itself receiving nothing while the broker takes the marker.
func TestAReaderThatNeverCatchesUpSaysWhichAndWhy(t *testing.T) {
	const bound = 100 * time.Millisecond
	says := func(t *testing.T, err error, why string) {
		t.Helper()
		if err == nil {
			t.Fatalf("the read returned, want it to report that %s", why)
		}
		for _, want := range []string{`"reader-under-test"`, "did not receive the marker", why} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("the read reports %q, want it to say %q", err, want)
			}
		}
	}
	t.Run("delivery held", func(t *testing.T) {
		r, l, _, v := readerRig(t)
		hold := r.b.HoldAfterAck(t, "forced-publisher", readerToday)
		programPublishes(t, l, readerToday, "874.6")
		_, err := v.read(bound, readerToday)
		hold.Release()
		says(t, err, "the marker was not acknowledged")
	})
	t.Run("no link open", func(t *testing.T) {
		r, _, _, v := readerRig(t)
		r.links.all = nil
		_, err := v.read(bound, readerToday)
		says(t, err, "the program has no broker link open")
	})
	t.Run("nothing arrives", func(t *testing.T) {
		_, _, _, v := readerRig(t)
		v.c.Disconnect(0)
		// The broker must take the marker inside the bound, so this one is long
		// enough for that on a loaded machine.
		const bound = 2 * time.Second
		_, err := v.read(bound, readerToday)
		says(t, err, "it did not arrive")

		failed := &failureSeen{TB: t}
		v.t, v.bound = failed, bound
		returned := false
		done := make(chan struct{})
		go func() {
			defer close(done)
			v.get(readerToday)
			returned = true
		}()
		<-done
		if returned || !strings.Contains(failed.said, `"reader-under-test"`) {
			t.Errorf("the read returned: %v, failing the test with %q", returned, failed.said)
		}
	})
}
