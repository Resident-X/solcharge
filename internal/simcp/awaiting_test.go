package simcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// A call the charge point sent without a reply handler is awaiting until the
// central system answers it, and a dropped link clears the count
// (REQ-DEVICE-SIMULATOR-001.C1).
func TestAwaitingCountsEveryCallUntilAnswered(t *testing.T) {
	var mu sync.Mutex
	var ids []string
	var conn *websocket.Conn
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{ocppj.Subprotocol}})
		if err != nil {
			return
		}
		mu.Lock()
		conn = ws
		mu.Unlock()
		for {
			_, data, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			if m, err := ocppj.Parse(data); err == nil && m.Type == ocppj.Call {
				mu.Lock()
				ids = append(ids, m.ID)
				mu.Unlock()
			}
		}
	}))
	defer srv.Close()
	cp := simcp.New(simcp.Options{URL: "ws" + strings.TrimPrefix(srv.URL, "http"), ID: "cp", Clock: clock.Real{},
		Vendor: "Acme", Model: "W", Serial: "1", Unbooted: true})
	defer cp.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cp.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	cp.Plug(true) // sends a StatusNotification with no reply handler
	until := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
			if ok() {
				return
			}
		}
		t.Fatalf("never: %s (awaiting %d)", what, cp.Awaiting())
	}
	received := func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), ids...)
	}
	until("the server sees the call", func() bool { return len(received()) > 0 })
	var got []string
	until("every call sent is awaiting", func() bool {
		got = received()
		sent, _ := cp.Frames()
		return sent == len(got) && cp.Awaiting() == len(got)
	})
	mu.Lock()
	ws := conn
	mu.Unlock()
	for _, id := range got {
		b, _ := ocppj.EncodeResult(id, nil)
		if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
	}
	until("answered calls stop awaiting", func() bool { return cp.Awaiting() == 0 })
	cp.Plug(false)
	until("a new call awaits", func() bool { return cp.Awaiting() > 0 })
	cp.DropLink()
	if n := cp.Awaiting(); n != 0 {
		t.Fatalf("a dropped link leaves %d awaiting", n)
	}
}
