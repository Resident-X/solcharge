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

// centralSystem is a central system that accepts a charge point and starts every
// transaction it asks for.
func centralSystem(t *testing.T, now func() time.Time) string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{ocppj.Subprotocol}})
		if err != nil {
			return
		}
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
				payload = ocppj.BootNotificationConf{Status: "Accepted", CurrentTime: now().UTC().Format(time.RFC3339)}
			case ocppj.StartTransaction:
				payload = ocppj.StartTransactionConf{IDTagInfo: ocppj.IDTagInfo{Status: "Accepted"}, TransactionID: 1}
			}
			b, _ := ocppj.EncodeResult(m.ID, payload)
			_ = ws.Write(r.Context(), websocket.MessageText, b)
		}
	}))
	t.Cleanup(srv.Close)
	return "ws" + strings.TrimPrefix(srv.URL, "http")
}

// REQ-LIVE-SIMULATION-001.C8: a simulated vehicle's state of charge rises with
// the energy delivered, the current it accepts falls from the configured
// fraction of full to near zero at full, and it draws nothing when full, in
// virtual time from partly charged to full.
func TestVehicleFillsTapersAndStops(t *testing.T) {
	clk := simsite.NewVirtual(time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC))
	cp := simcp.New(simcp.Options{URL: centralSystem(t, clk.Now), ID: "cp", Clock: clk, MaxA: 16, MinA: 6, VoltageV: 230,
		Vehicle: simcp.Vehicle{BatteryWh: 10000, TaperFrom: 0.5, StartSoC: 0.4}})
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
	const fullW = 16 * 230
	if got := cp.DrawW(clk.Now()); got != fullW {
		t.Fatalf("below the taper the vehicle draws %v W, want the charger's %v W", got, float64(fullW))
	}
	soc0, _ := cp.SoC()
	var prevSoC, prevW = soc0, float64(fullW)
	tapered, steps := false, 0
	for ; steps < 20000 && cp.DrawW(clk.Now()) > 0; steps++ {
		clk.Advance(10 * time.Second)
		soc, _ := cp.SoC()
		w := cp.DrawW(clk.Now())
		if soc < prevSoC {
			t.Fatalf("the state of charge fell from %v to %v while charging", prevSoC, soc)
		}
		if soc > 50 && soc < 100 && w >= fullW {
			t.Fatalf("at %v %% (past the taper start) the vehicle still draws %v W", soc, w)
		}
		if w > prevW+1e-9 {
			t.Fatalf("the draw rose from %v to %v W while tapering", prevW, w)
		}
		if w < fullW {
			tapered = true
		}
		prevSoC, prevW = soc, w
	}
	if !tapered {
		t.Error("the draw never tapered")
	}
	soc, _ := cp.SoC()
	if soc != 100 || cp.DrawW(clk.Now()) != 0 {
		t.Fatalf("after %d steps: %v %% charged drawing %v W, want full and drawing nothing", steps, soc, cp.DrawW(clk.Now()))
	}
	// 60 % of 10 kWh was taken, to within the energy of one tick.
	if got := cp.EnergyWh(); got < 5900 || got > 6100 {
		t.Errorf("delivered %v Wh filling 60 %% of 10 kWh, want about 6000", got)
	}
	clk.Advance(10 * time.Minute)
	if cp.EnergyWh() > 6100 || cp.DrawW(clk.Now()) != 0 {
		t.Error("a full vehicle took more energy")
	}
	// A household lowering the state of charge has it charge again.
	cp.SetSoC(30)
	if got, _ := cp.SoC(); got != 30 {
		t.Errorf("state of charge set to 30 reads %v", got)
	}
	for end := time.Now().Add(2 * time.Second); cp.DrawW(clk.Now()) == 0 && time.Now().Before(end); time.Sleep(time.Millisecond) {
	}
	if cp.DrawW(clk.Now()) != fullW {
		t.Errorf("after setting 30 %% the vehicle draws %v W, want %v", cp.DrawW(clk.Now()), float64(fullW))
	}
	cp.SetSoC(250)
	if got, _ := cp.SoC(); got != 100 {
		t.Errorf("a state of charge of 250 reads %v, want it kept to 100", got)
	}
}

// REQ-LIVE-SIMULATION-001.C8: the vehicle takes the charger's full current up to
// and at the configured taper start, less just above it, and nothing when full.
func TestVehicleTaperBeginsExactlyAtTheConfiguredFraction(t *testing.T) {
	clk := simsite.NewVirtual(time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC))
	cp := simcp.New(simcp.Options{URL: centralSystem(t, clk.Now), ID: "cp", Clock: clk, MaxA: 16, MinA: 6, VoltageV: 230,
		Vehicle: simcp.Vehicle{BatteryWh: 10000, TaperFrom: 0.5, StartSoC: 0.4}})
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
	const fullW = 16 * 230
	for _, c := range []struct {
		pct  float64
		want string // "full", "less" or "none"
	}{
		{49, "full"}, {49.999, "full"}, {50, "full"}, {50.001, "less"}, {51, "less"}, {100, "none"},
	} {
		cp.SetSoC(c.pct)
		var got float64
		for end := time.Now().Add(2 * time.Second); ; time.Sleep(time.Millisecond) {
			got = cp.DrawW(clk.Now())
			if c.want == "none" || got > 0 || time.Now().After(end) {
				break
			}
		}
		switch c.want {
		case "full":
			if got != fullW {
				t.Errorf("at %v %% the vehicle draws %v W, want the full %v W", c.pct, got, float64(fullW))
			}
		case "less":
			if got <= 0 || got >= fullW {
				t.Errorf("at %v %% the vehicle draws %v W, want less than %v W but more than nothing", c.pct, got, float64(fullW))
			}
		case "none":
			if got != 0 {
				t.Errorf("at %v %% the vehicle draws %v W, want nothing", c.pct, got)
			}
		}
	}
}

// REQ-LIVE-SIMULATION-001.C8: with no charge model the vehicle takes what the
// limit allows and reports no state of charge.
func TestNoVehicleModelTakesTheLimit(t *testing.T) {
	cp := simcp.New(simcp.Options{ID: "cp", Clock: simsite.NewVirtual(time.Now())})
	if _, ok := cp.SoC(); ok {
		t.Error("a charge point with no vehicle model reports a state of charge")
	}
}

// chargingVehicle connects a charge point with the given vehicle and waits for
// it to start drawing.
func chargingVehicle(t *testing.T, v simcp.Vehicle) (*simcp.ChargePoint, *simsite.Virtual) {
	t.Helper()
	clk := simsite.NewVirtual(time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC))
	cp := simcp.New(simcp.Options{URL: centralSystem(t, clk.Now), ID: "cp", Clock: clk, MaxA: 16, MinA: 6, VoltageV: 230, Vehicle: v})
	t.Cleanup(cp.Close)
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
	return cp, clk
}

// REQ-LIVE-SIMULATION-001.C8: the energy to fill scales with the configured
// battery size, and the taper starts at the configured fraction, not a fixed one.
func TestVehicleHonoursItsConfiguredSizeAndTaperStart(t *testing.T) {
	cp, clk := chargingVehicle(t, simcp.Vehicle{BatteryWh: 20000, TaperFrom: 0.8, StartSoC: 0.7})
	const fullW = 16 * 230
	for _, pct := range []float64{70, 75, 79.999, 80} {
		cp.SetSoC(pct)
		if got := cp.DrawW(clk.Now()); got != fullW {
			t.Errorf("at %v %% (not past the 80 %% taper start) the vehicle draws %v W, want %v", pct, got, float64(fullW))
		}
	}
	cp.SetSoC(80.001)
	if got := cp.DrawW(clk.Now()); got <= 0 || got >= fullW {
		t.Errorf("just past the 80 %% taper start the vehicle draws %v W, want less than %v", got, float64(fullW))
	}
	cp.SetSoC(70)
	before := cp.EnergyWh()
	for steps := 0; steps < 20000 && cp.DrawW(clk.Now()) > 0; steps++ {
		clk.Advance(10 * time.Second)
	}
	if soc, _ := cp.SoC(); soc != 100 {
		t.Fatalf("the vehicle stopped at %v %%, want full", soc)
	}
	// 30 % of 20 kWh was taken, to within the energy of one tick.
	if got := cp.EnergyWh() - before; got < 5900 || got > 6100 {
		t.Errorf("delivered %v Wh filling 30 %% of 20 kWh, want about 6000", got)
	}
}

// REQ-LIVE-SIMULATION-001.C8: between the taper start and full the accepted
// current falls progressively, never in one step, and stays above nothing
// until full.
func TestVehicleTapersProgressively(t *testing.T) {
	cp, clk := chargingVehicle(t, simcp.Vehicle{BatteryWh: 20000, TaperFrom: 0.8, StartSoC: 0.7})
	const fullW = 16 * 230
	prev := float64(fullW)
	for _, pct := range []float64{80.5, 85, 90, 95, 98, 99, 99.9} {
		cp.SetSoC(pct)
		w := cp.DrawW(clk.Now())
		if w <= 0 {
			t.Errorf("at %v %% (not yet full) the vehicle draws %v W, want more than nothing", pct, w)
		}
		if w >= prev {
			t.Errorf("at %v %% the vehicle draws %v W, want less than %v W at the lower state of charge", pct, w, prev)
		}
		if prev-w >= fullW {
			t.Errorf("at %v %% the draw fell by %v W in one step, want less than the full %v W", pct, prev-w, float64(fullW))
		}
		prev = w
	}
	cp.SetSoC(100)
	if got := cp.DrawW(clk.Now()); got != 0 {
		t.Errorf("full vehicle draws %v W, want nothing", got)
	}
}
