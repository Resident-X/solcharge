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

// PER-MAINTAINER-001.C2: a charge point whose central system gives the time in
// whole seconds, cut down, and answers a moment after it was made, is not taken
// to run a second behind: a profile that starts at the whole second the central
// system sent it in is in force when it arrives. A second behind would keep it
// out of force and leave the charger at the profile beneath it, which the walk
// read as the load drawing its floor. Near-miss: one that starts two seconds on is not
// yet in force.
func TestTruncatedBootTimeIsNotASecondOfSkew(t *testing.T) {
	for _, c := range []struct {
		name     string
		lateness time.Duration // how long after the central system's second the boot was read
		ahead    time.Duration // how far past the whole second of its sending the command starts
		wantW    float64
	}{
		{"read 20 ms into the next second", 1020 * time.Millisecond, 0, 0},
		{"read within the same second", 300 * time.Millisecond, 0, 0},
		{"a command starting two seconds on is not yet in force", 1020 * time.Millisecond, 2 * time.Second, 6 * 230},
	} {
		t.Run(c.name, func(t *testing.T) {
			base := time.Date(2026, 6, 1, 10, 0, 6, 0, time.UTC)
			clk := simsite.NewVirtual(base.Add(c.lateness - time.Second))
			// The central system's time is the second it made the answer in, cut down.
			url, send := bootedSystem(t, func() string {
				return base.Add(-time.Second).UTC().Format(time.RFC3339)
			})
			cp := simcp.New(simcp.Options{URL: url, ID: "cp", Clock: clk, MaxA: 16, MinA: 6, VoltageV: 230})
			defer cp.Close()
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			if err := cp.Connect(ctx); err != nil {
				t.Fatal(err)
			}
			cp.Plug(true)
			for end := time.Now().Add(5 * time.Second); cp.DrawW(clk.Now()) == 0; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the vehicle never started charging")
				}
			}
			clk.Advance(0)
			// The fail-safe beneath, and a command at the whole second of the
			// central system's time that is now: 0 A, lapsing to 6 A in 16 s.
			now := clk.Now().UTC().Truncate(time.Second).Add(c.ahead)
			prof := func(id, level int, start time.Time, first float64) ocppj.SetChargingProfileReq {
				return ocppj.SetChargingProfileReq{ConnectorID: 0, CsChargingProfiles: ocppj.ChargingProfile{
					ChargingProfileID: id, StackLevel: level, ChargingProfilePurpose: ocppj.TxDefaultProfile,
					ChargingProfileKind: ocppj.Absolute, ChargingSchedule: ocppj.ChargingSchedule{
						StartSchedule: ocppj.Time(start), ChargingRateUnit: "A",
						ChargingSchedulePeriod: []ocppj.ChargingSchedulePeriod{{StartPeriod: 0, Limit: first}, {StartPeriod: 16, Limit: 6}}}}}
			}
			send("p1", ocppj.SetChargingProfile, prof(1, 0, now.Add(-time.Hour), 6))
			send("p2", ocppj.SetChargingProfile, prof(2, 1, now, 0))
			for end := time.Now().Add(5 * time.Second); len(cp.Profiles()) < 2; time.Sleep(time.Millisecond) {
				if time.Now().After(end) {
					t.Fatal("the profiles were not installed")
				}
			}
			if got := cp.DrawW(clk.Now()); got != c.wantW {
				t.Fatalf("a command at the whole second of its sending draws %v W, want %v W", got, c.wantW)
			}
		})
	}
}
