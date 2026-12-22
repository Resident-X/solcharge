package simcp_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simcp"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// intervalSystem is a central system that answers the charge point's calls and
// sends it a ChangeConfiguration of the meter sample interval when told.
func intervalSystem(t *testing.T, now func() time.Time) (url string, change func(secs string)) {
	url, send := bootedSystem(t, func() string { return now().UTC().Format(time.RFC3339) })
	return url, func(secs string) {
		send("cfg", ocppj.ChangeConfiguration, ocppj.ChangeConfigurationReq{Key: ocppj.MeterValueSampleInterval, Value: secs})
	}
}

// bootedSystem is a central system that answers a boot with the time bootTime
// gives, starts every transaction, and sends the charge point calls when told.
func bootedSystem(t *testing.T, bootTime func() string) (url string, send func(id, action string, payload any)) {
	t.Helper()
	got := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{ocppj.Subprotocol}})
		if err != nil {
			return
		}
		got <- ws
		for {
			_, data, err := ws.Read(r.Context())
			if err != nil {
				return
			}
			m, err := ocppj.Parse(data)
			if err != nil || m.Type != ocppj.Call {
				continue
			}
			var payload any
			switch m.Action {
			case ocppj.BootNotification:
				payload = ocppj.BootNotificationConf{Status: "Accepted", CurrentTime: bootTime()}
			case ocppj.StartTransaction:
				payload = ocppj.StartTransactionConf{IDTagInfo: ocppj.IDTagInfo{Status: "Accepted"}, TransactionID: 1}
			}
			b, _ := ocppj.EncodeResult(m.ID, payload)
			_ = ws.Write(r.Context(), websocket.MessageText, b)
		}
	}))
	t.Cleanup(srv.Close)
	var ws *websocket.Conn
	return "ws" + strings.TrimPrefix(srv.URL, "http"), func(id, action string, payload any) {
		if ws == nil {
			ws = <-got
		}
		b, _ := ocppj.EncodeCall(id, action, payload)
		_ = ws.Write(context.Background(), websocket.MessageText, b)
	}
}

// PER-MAINTAINER-001.C2: a charge point applies a new meter sample interval at
// once: its next meter values come the new interval after the change, not
// after the interval it was running on. Near-miss: one second short of the new
// interval sends none; boundary: at it, exactly one.
func TestANewSampleIntervalTakesEffectAtOnce(t *testing.T) {
	clk := simsite.NewVirtual(time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC))
	url, change := intervalSystem(t, clk.Now)
	cp := simcp.New(simcp.Options{URL: url, ID: "cp", Clock: clk})
	defer cp.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if err := cp.Connect(ctx); err != nil {
		t.Fatal(err)
	}
	waitFor := func(what string, ok func() bool) {
		t.Helper()
		for end := time.Now().Add(5 * time.Second); !ok(); time.Sleep(time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal(what)
			}
		}
	}
	waitFor("the first meter values were not sent", func() bool { return len(cp.Metered()) == 1 })
	clk.Advance(3 * time.Second) // part way into the default 10 s interval
	change("2")
	waitFor("the interval was not applied", func() bool {
		return len(cp.Calls()) > 0 && cp.Calls()[0].Action == ocppj.ChangeConfiguration
	})
	n := len(cp.Metered())
	clk.Advance(time.Second)
	time.Sleep(50 * time.Millisecond)
	if got := len(cp.Metered()); got != n {
		t.Fatalf("meter values came %d after one second of a 2 s interval", got-n)
	}
	clk.Advance(time.Second)
	waitFor("no meter values came 2 s after the change", func() bool { return len(cp.Metered()) == n+1 })
	clk.Advance(2 * time.Second)
	waitFor("the interval did not go on at 2 s", func() bool { return len(cp.Metered()) == n+2 })
}
