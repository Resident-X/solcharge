package main

import (
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/ctlchan"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// statusLink is a broker link that, as the system publishes its availability as
// online, sees synchronously whether the installer's control channel is served.
type statusLink struct {
	dir string
	mu  sync.Mutex
	// served is the control channel's answer at each publication of online.
	served []bool
}

func (*statusLink) Close() {}

func (l *statusLink) Publish(topic string, payload []byte, _ bool, _ time.Duration) error {
	if strings.HasSuffix(topic, "/status") && string(payload) == "online" {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		// An unknown kind is answered, refused or not, only by a served channel.
		_, err := ctlchan.Call(ctx, l.dir, ctlchan.Request{Kind: "probe"}, func(ctlchan.Message) {})
		l.mu.Lock()
		l.served = append(l.served, !errors.Is(err, ctlchan.ErrNotRunning))
		l.mu.Unlock()
	}
	return nil
}

// DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM, JRN-CONFIGURE-SITE-001.C7:
// whoever sees the system say it is online can commission at once: the system
// publishes its availability as online only after the installer's control
// channel is served, so the commission command is never answered that the system
// is not running on a site that says it is online.
func TestTheSystemSaysOnlineOnlyOnceItsControlChannelIsServed(t *testing.T) {
	passwordSet(t)
	stubDriver(t, func() load.Driver { return loadtest.New(load.Report{}) })
	path, dir := adoptSite(t)
	link := &statusLink{dir: dir}
	wasConnect := connect
	t.Cleanup(func() { connect = wasConnect })
	connect = func(broker.Options, func(broker.Message)) (closer, error) { return link, nil }
	wasStopped := stopped
	t.Cleanup(func() { stopped = wasStopped })
	stopped = func() {
		for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
			link.mu.Lock()
			n := len(link.served)
			link.mu.Unlock()
			if n > 0 {
				return
			}
		}
	}
	if rc := run([]string{"run", path}, io.Discard, &safeBuf{}); rc != exitOK {
		t.Fatalf("the system exited %d", rc)
	}
	link.mu.Lock()
	defer link.mu.Unlock()
	if len(link.served) == 0 {
		t.Fatal("the system never said it was online")
	}
	for i, ok := range link.served {
		if !ok {
			t.Errorf("online publication %d was made before the control channel was served", i)
		}
	}
}
