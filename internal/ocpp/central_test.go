package ocpp_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// profileOf is the charging profile a SetChargingProfile call carries.
func profileOf(t *testing.T, c simcp.Call) ocppj.SetChargingProfileReq {
	t.Helper()
	var req ocppj.SetChargingProfileReq
	if err := json.Unmarshal(c.Payload, &req); err != nil {
		t.Fatal(err)
	}
	return req
}

func firstLimit(t *testing.T, c simcp.Call) float64 {
	t.Helper()
	return profileOf(t, c).CsChargingProfiles.ChargingSchedule.ChargingSchedulePeriod[0].Limit
}

// raw is a charger the test speaks for frame by frame.
type raw struct {
	t      *testing.T
	ws     *websocket.Conn
	frames chan ocppj.Message
	calls  []ocppj.Message // the central system's calls, as read
}

func dialRaw(t *testing.T, url, id string) *raw {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, url+"/"+id, &websocket.DialOptions{Subprotocols: []string{ocppj.Subprotocol}})
	if err != nil {
		t.Fatal(err)
	}
	r := &raw{t: t, ws: ws, frames: make(chan ocppj.Message, 64)}
	go func() {
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				close(r.frames)
				return
			}
			m, _ := ocppj.Parse(b)
			r.frames <- m
		}
	}()
	t.Cleanup(func() { _ = ws.CloseNow() })
	return r
}

func (r *raw) send(s string) {
	r.t.Helper()
	if err := r.ws.Write(context.Background(), websocket.MessageText, []byte(s)); err != nil {
		r.t.Fatal(err)
	}
}

// next is the next frame the central system sends, within a fifth of a second.
func (r *raw) next() (ocppj.Message, bool) {
	select {
	case m, ok := <-r.frames:
		return m, ok
	case <-time.After(200 * time.Millisecond):
		return ocppj.Message{}, false
	}
}

// answerTo is the next frame answering the call id, skipping calls.
func (r *raw) answerTo(id string) ocppj.Message {
	r.t.Helper()
	for {
		m, ok := r.next()
		if !ok {
			r.t.Fatalf("no answer to call %s", id)
		}
		if m.Type == ocppj.Call {
			r.calls = append(r.calls, m)
			continue
		}
		if m.ID == id {
			return m
		}
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM: the central system answers an
// action it does not know as not implemented and keeps the link, reads a
// payload with unknown fields and wrong types leniently, and never panics or
// drops the link on a malformed frame; it sends one call at a time, the next
// only once the charger answers or the configured call timeout passes.
func TestLenientCentralSystem(t *testing.T) {
	r := newRig(t)
	c := dialRaw(t, r.url, "wallbox")
	c.send(`[2,"b1","BootNotification",{"chargePointVendor":"Acme","chargePointModel":"X","chargePointSerialNumber":"S9","futureField":{"a":[1,2]},"firmwareVersion":7}]`)
	if m := c.answerTo("b1"); m.Type != ocppj.CallResult || !strings.Contains(string(m.Payload), `"Accepted"`) {
		t.Fatalf("boot with unknown fields: %+v", m)
	}
	c.send(`[2,"u1","FrobnicateWidget",{"x":1}]`)
	if m := c.answerTo("u1"); m.Type != ocppj.CallError || m.Code != ocppj.NotImplemented {
		t.Errorf("an unknown action: %+v, want NotImplemented", m)
	}
	for _, bad := range []string{`not json`, `{}`, `[]`, `[2]`, `[2,"x"]`, `[9,"z","Heartbeat",{}]`, `[2,"","Heartbeat",{}]`,
		`[2,"m1","MeterValues","not an object"]`, `[2,"m2","MeterValues",{"connectorId":"one","meterValue":[{"timestamp":5,"sampledValue":[{"value":"NaN","measurand":"Power.Active.Import"},{"value":1e999}]}]}]`,
		`[3,"nobody",{}]`, `[4,"nobody","X"]`, `[2,{"id":1},"Heartbeat",{}]`, `[2,"s1","StatusNotification",{"connectorId":[1],"status":7}]`} {
		c.send(bad)
	}
	if m := c.answerTo("m1"); m.Type != ocppj.CallError || m.Code != ocppj.FormationViolation {
		t.Errorf("a payload that is no object: %+v, want FormationViolation", m)
	}
	c.send(`[2,"h1","Heartbeat",{}]`)
	if m := c.answerTo("h1"); m.Type != ocppj.CallResult {
		t.Fatalf("the link did not survive the malformed frames: %+v", m)
	}
	rep := r.d.Report()
	if !strings.Contains(rep.Device, "Acme") || !strings.Contains(rep.Device, "S9") || !strings.Contains(rep.Device, "wallbox") {
		t.Errorf("the identity reported is %q, want the vendor, serial and charge point id the charger gave", rep.Device)
	}

	// One call at a time: the charger leaves the first call unanswered; the
	// next comes only once the call timeout has passed.
	for m, ok := c.next(); ok; m, ok = c.next() {
		if m.Type == ocppj.Call {
			c.calls = append(c.calls, m)
		}
	}
	if len(c.calls) != 1 || c.calls[0].Action != ocppj.SetChargingProfile {
		t.Fatalf("calls before any answer: %+v, want only the install of the fail-safe", c.calls)
	}
	r.clk.Advance(r.inst.Tuning().CallTimeout)
	if m, ok := c.next(); !ok || m.Type != ocppj.Call {
		t.Errorf("no call followed the timeout of the first: %+v", m)
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM: the driver reads the charger's
// state, own draw, voltage and energy, stamped on receipt by the system's
// clock, and commands it with a charging profile at the level the gate passed,
// in amps; the charger draws it.
func TestDriverReadsAndCommands(t *testing.T) {
	r := newRig(t)
	r.connect(r.cp)
	r.advance(10*time.Second, 5*time.Second)
	rep := r.d.Report()
	if !rep.Available || rep.RunState != protect.Running || !rep.FailSafeConfirmed() || rep.LastReport != r.clk.Now() {
		t.Fatalf("established: %+v", rep)
	}
	if rep.Draw.Value != floorA*volts || rep.Voltage.Value != volts || rep.Draw.Received.After(r.clk.Now()) ||
		rep.Energy.Received.IsZero() || len(rep.Conditions) != 0 {
		t.Errorf("readings at the fail-safe: %+v", rep)
	}
	k := len(r.cp.Calls())
	p := r.pass(amps(16), core.BindingLatest)
	if p.Command().W != 16*volts || p.Level() != 16 {
		t.Fatalf("passed %+v at level %v", p.Command(), p.Level())
	}
	if got := limits(t, r.cp, k); len(got) != 1 || got[0] != 16 {
		t.Errorf("the charger was sent limits %v, want one of 16 A", got)
	}
	if r.cp.LimitA() != 16 {
		t.Errorf("the charger's limit is %v A, want 16", r.cp.LimitA())
	}
	r.advance(10*time.Second, 5*time.Second)
	if rep := r.d.Report(); rep.Draw.Value != 16*volts || rep.Energy.Value <= 0 {
		t.Errorf("after the change: draw %v, energy %v", rep.Draw.Value, rep.Energy.Value)
	}
	// The same command again sends nothing more until it is due a refresh.
	k = len(r.cp.Calls())
	r.pass(amps(16), core.BindingLatest)
	if got := limits(t, r.cp, k); len(got) != 0 {
		t.Errorf("the same command was sent again at once: %v", got)
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM: a charger's link silent for the
// configured link timeout is dropped, so the charger connects again; one that
// keeps sending within it is kept.
func TestSilentLinkDroppedAfterLinkTimeout(t *testing.T) {
	r := newRig(t)
	c := dialRaw(t, r.url, "wallbox")
	c.send(`[2,"b1","BootNotification",{"chargePointVendor":"Acme","chargePointModel":"X"}]`)
	c.answerTo("b1")
	timeout := r.inst.Tuning().LinkTimeout
	r.clk.Advance(timeout - time.Second)
	c.send(`[2,"h1","Heartbeat",{}]`)
	c.answerTo("h1")
	r.clk.Advance(timeout - time.Second)
	if r.d.Report().Link.IsZero() {
		t.Fatal("a link heard from within the link timeout was dropped")
	}
	r.clk.Advance(2 * time.Second)
	eventually(t, "the silent link is dropped", func() bool { return r.d.Report().Link.IsZero() })
	if !strings.Contains(r.log.String(), "has been silent for "+timeout.String()) {
		t.Errorf("the log does not say the link was dropped for silence:\n%s", r.log.String())
	}
}

// DEC-CHARGER-ADMISSION-AND-PAUSE: a connection admitted just before the
// central system closes, and attached once its Close has run, is dropped,
// never left open and read.
func TestLinkAttachedDuringCloseDropped(t *testing.T) {
	r := newRig(t)
	r.c.BeforeAttach(r.c.Close)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = r.cp.Connect(ctx)
	eventually(t, "the charge point's link is dropped", func() bool { return !r.cp.Connected() })
	eventually(t, "the driver has no link", func() bool { return r.d.Report().Link.IsZero() })
	if got := r.cp.Calls(); len(got) != 0 {
		t.Errorf("a link attached after Close was commanded: %v", actions(r.cp, 0))
	}
}
