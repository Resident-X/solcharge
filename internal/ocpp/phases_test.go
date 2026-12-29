package ocpp_test

import (
	"encoding/json"
	"slices"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/ocpp/ocppj"
	"github.com/Resident-X/solcharge/internal/simcp"
)

// sentPeriod is one period of a charging profile as the frame carried it, read
// by the standard's own keys and not the driver's message type.
type sentPeriod map[string]any

// sentProfile is one charging profile as one frame carried it.
type sentProfile struct {
	id      int
	periods []sentPeriod
}

// sentProfiles is every charging profile the charge point was sent from call k
// on, each read from its own frame, in the order sent.
func sentProfiles(t *testing.T, cp *simcp.ChargePoint, k int) []sentProfile {
	t.Helper()
	var out []sentProfile
	for _, c := range cp.Calls()[k:] {
		if c.Action != "SetChargingProfile" {
			continue
		}
		var req map[string]any
		if err := json.Unmarshal(c.Payload, &req); err != nil {
			t.Fatal(err)
		}
		p := req["csChargingProfiles"].(map[string]any)
		sent := sentProfile{id: int(p["chargingProfileId"].(float64))}
		for _, per := range p["chargingSchedule"].(map[string]any)["chargingSchedulePeriod"].([]any) {
			sent.periods = append(sent.periods, per.(map[string]any))
		}
		out = append(out, sent)
	}
	return out
}

// commandID is the id of the charging profile the driver sends a command as.
const commandID = 2

// eachStates fails for every period of p that does not state phases phases.
func eachStates(t *testing.T, when string, p sentProfile, phases int) {
	t.Helper()
	for i, per := range p.periods {
		if per["numberPhases"] != float64(phases) {
			t.Errorf("%s: profile %d, period %d is %v, want numberPhases %d", when, p.id, i, per, phases)
		}
	}
}

// statesPhases fails unless a profile with id was sent from call k on and every
// one so sent has periods periods, the first at limit, each stating phases
// phases.
func statesPhases(t *testing.T, when string, cp *simcp.ChargePoint, k, id, periods int, limit float64, phases int) {
	t.Helper()
	n := 0
	for _, p := range sentProfiles(t, cp, k) {
		if p.id != id {
			continue
		}
		n++
		if len(p.periods) != periods || p.periods[0]["limit"] != limit {
			t.Fatalf("%s: sent periods %v, want %d, the first at %v A", when, p.periods, periods, limit)
		}
		eachStates(t, when, p, phases)
	}
	if n == 0 {
		t.Fatalf("%s: no profile %d was sent", when, id)
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM, REQ-LINK-ESTABLISHMENT-001.C2:
// every period of every charging limit sent to the charger states one phase for
// the single-phase variant: the fail-safe on the first link and on a new one, a
// limit at the floor, one above it, a refresh of an unchanged limit, a zero-amp
// pause, and each command's lapse to the fail-safe, its second period.
func TestEveryChargingLimitStatesOnePhase(t *testing.T) {
	r := newRig(t)
	r.connect(r.cp)
	statesPhases(t, "the fail-safe on the first link", r.cp, 0, failSafeID, 1, floorA, 1)
	r.advance(10*time.Second, 5*time.Second)

	command := func(when string, a float64, b core.Binding) {
		t.Helper()
		k := len(r.cp.Calls())
		r.pass(amps(a), b)
		statesPhases(t, when, r.cp, k, commandID, 2, a, 1)
		r.advance(10*time.Second, 5*time.Second)
	}
	command("a limit at the floor", floorA, core.BindingLatest)
	command("a limit above the floor", 16, core.BindingLatest)
	r.advance(r.inst.Loads()[0].FailSafeAfter/2, 5*time.Second)
	command("a refresh of an unchanged limit", 16, core.BindingLatest)
	command("a zero-amp pause", 0, core.BindingNoSustainedSurplus)

	r.cp.DropLink()
	eventually(t, "the driver sees the link dropped", func() bool { return r.d.Report().Link.IsZero() })
	k := len(r.cp.Calls())
	r.connect(r.cp)
	statesPhases(t, "the fail-safe on a new link", r.cp, k, failSafeID, 1, floorA, 1)

	seen := map[int]bool{}
	for _, p := range sentProfiles(t, r.cp, 0) {
		seen[p.id] = true
		if len(p.periods) == 0 {
			t.Errorf("profile %d was sent with no period", p.id)
		}
		eachStates(t, "any frame sent", p, 1)
	}
	for _, id := range []int{failSafeID, commandID} {
		if !seen[id] {
			t.Errorf("no profile %d was sent", id)
		}
	}
}

// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM,
// DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES: the count sent is the one
// the load's variant declares, shown by a charger type declaring another.
func TestTheDeclaredPhaseCountIsSent(t *testing.T) {
	d := device.Charger
	d.Variants = slices.Clone(d.Variants)
	d.Variants[0].Phases = 2
	reg, err := device.NewRegistry(d)
	if err != nil {
		t.Fatal(err)
	}
	r := newRigOn(t, reg)
	r.connect(r.cp)
	statesPhases(t, "the fail-safe", r.cp, 0, failSafeID, 1, floorA, 2)
	r.advance(10*time.Second, 5*time.Second)
	k := len(r.cp.Calls())
	r.pass(amps(16), core.BindingLatest)
	statesPhases(t, "a command", r.cp, k, commandID, 2, 16, 2)
}

// maxA is the most the simulated charger and its vehicle draw.
const maxA = 32.0

// reinstall puts back on the charger the last fail-safe and the last command it
// was sent, with only the phase count changed to phases, zero for none.
func reinstall(t *testing.T, cp *simcp.ChargePoint, phases int) {
	t.Helper()
	last := map[int]ocppj.SetChargingProfileReq{}
	for _, c := range cp.Calls() {
		if c.Action == "SetChargingProfile" {
			req := profileOf(t, c)
			last[req.CsChargingProfiles.ChargingProfileID] = req
		}
	}
	for _, req := range last {
		pers := req.CsChargingProfiles.ChargingSchedule.ChargingSchedulePeriod
		for i := range pers {
			pers[i].NumberPhases = phases
		}
		cp.Install(req.ConnectorID, req.CsChargingProfiles)
	}
}

// showsDeviation fails unless the charger, which draws want amps under the
// limits the system sent, draws its own maximum under the same limits with the
// phase count removed and with three in its place.
func showsDeviation(t *testing.T, when string, cp *simcp.ChargePoint, want float64) {
	t.Helper()
	for _, c := range []struct {
		phases int
		a      float64
	}{{1, want}, {0, maxA}, {3, maxA}, {1, want}} {
		reinstall(t, cp, c.phases)
		if got := cp.DrawW(time.Time{}); got != c.a*volts {
			t.Errorf("%s, its limits stating %d phases: draws %v W, want %v A", when, c.phases, got, c.a)
		}
	}
}

// REQ-DEVICE-SIMULATOR-001.C2, REQ-LINK-ESTABLISHMENT-001.C2: a charger that
// charges unrestricted unless told one phase, driven by the system, draws no
// more than its floor from a session that starts once the fail-safe is
// installed, no more than each limit commanded afterwards, a pause included,
// and, once the refresh stops, the last limit until its lapse and no more than
// its floor from then on; the same limits without the count, or with three, do
// not hold it.
func TestAChargerNeedingOnePhaseStaysWithinWhatItIsSent(t *testing.T) {
	r := newRig(t)
	r.cp.SetUnrestrictedWithoutOnePhase(true)
	r.cp.Plug(false)
	r.connect(r.cp)
	seen, metered := len(r.cp.LimitsSeen()), len(r.cp.Metered())
	r.cp.Plug(true)
	r.settle()
	r.advance(30*time.Second, 5*time.Second)
	if r.cp.Transaction() == 0 || r.cp.DrawW(time.Time{}) != floorA*volts {
		t.Fatalf("a session on the fail-safe: transaction %d, draws %v W, want the %v A floor", r.cp.Transaction(), r.cp.DrawW(time.Time{}), floorA)
	}
	within := func(when string, a float64) {
		t.Helper()
		for _, got := range r.cp.LimitsSeen()[seen:] {
			if got > a {
				t.Errorf("%s: a limit of %v A was in force, above %v A", when, got, a)
			}
		}
		for _, m := range r.cp.Metered()[metered:] {
			if m.PowerW > a*volts {
				t.Errorf("%s: it metered %v W, above %v A", when, m.PowerW, a)
			}
		}
		seen, metered = len(r.cp.LimitsSeen()), len(r.cp.Metered())
	}
	within("before anything above the floor", floorA)
	showsDeviation(t, "under the fail-safe", r.cp, floorA)
	seen, metered = len(r.cp.LimitsSeen()), len(r.cp.Metered())

	held := floorA // the limit in force as the next command goes out
	for _, c := range []struct {
		a float64
		b core.Binding
	}{
		{16, core.BindingLatest},
		{10, core.BindingLatest},
		{0, core.BindingNoSustainedSurplus},
		{14, core.BindingLatest},
	} {
		p := r.pass(amps(c.a), c.b)
		if p.Command().W != c.a*volts {
			t.Fatalf("the gate passed %+v (%s), want %v A", p.Command(), p.Reason(), c.a)
		}
		r.advance(10*time.Second, 5*time.Second)
		if got := r.cp.DrawW(time.Time{}); got != c.a*volts {
			t.Errorf("commanded %v A it draws %v W", c.a, got)
		}
		within("commanded", max(held, c.a))
		r.pass(amps(c.a), c.b)
		r.advance(10*time.Second, 5*time.Second)
		within("holding the command", c.a)
		showsDeviation(t, "under a command", r.cp, c.a)
		seen, metered = len(r.cp.LimitsSeen()), len(r.cp.Metered())
		held = c.a
	}

	if err := r.paths.Commissioning.StopRefresh("charger", true); err != nil {
		t.Fatal(err)
	}
	k := len(r.cp.Calls())
	r.pass(amps(12), core.BindingLatest)
	if got := limits(t, r.cp, k); !slices.Equal(got, []float64{12}) {
		t.Fatalf("sent %v, want the one 12 A limit", got)
	}
	within("as the last command goes out", max(held, 12))
	// Its clock agrees: the limit lapses the fail-safe time less the tolerated
	// skew after it is sent, in the whole seconds a schedule counts.
	skew, failSafe := skewOf(r)
	lapse := (failSafe - skew).Truncate(time.Second)
	var el time.Duration
	at := func(d time.Duration) float64 {
		r.advance(d-el, time.Second)
		el = d
		return r.cp.DrawW(time.Time{})
	}
	if got := at(lapse - time.Second); got != 12*volts {
		t.Errorf("a second before its lapse it draws %v W, want the 12 A last sent", got)
	}
	within("until the lapse", 12)
	for _, d := range []time.Duration{lapse, failSafe, failSafe + 10*time.Minute} {
		if got := at(d); got != floorA*volts {
			t.Errorf("%v after its last limit, unrefreshed, it draws %v W, want the %v A floor", d, got, floorA)
		}
	}
	within("after the lapse", floorA)
	showsDeviation(t, "after the lapse", r.cp, floorA)
}

// REQ-DEVICE-SIMULATOR-001.C2: switched during a session, the deviation counts
// the energy drawn up to then as the charger behaved until then, and its
// connector's status follows what it draws from then on.
func TestOnePhaseDeviationSwitchedDuringASession(t *testing.T) {
	r := newRig(t)
	r.cp.SetUnrestrictedWithoutOnePhase(true)
	r.running(16)
	r.pass(amps(0), core.BindingNoSustainedSurplus)
	reinstall(t, r.cp, 0)
	before := r.cp.EnergyWh()
	r.clk.Advance(3 * time.Second)
	r.cp.SetUnrestrictedWithoutOnePhase(false)
	r.settle()
	if got, want := r.cp.EnergyWh()-before, maxA*volts*3/3600; got < want-1e-6 || got > want+1e-6 {
		t.Errorf("energy counted up to the switch: %v Wh, want %v", got, want)
	}
	if r.cp.Status() != "SuspendedEVSE" {
		t.Errorf("held by the zero limit its status is %q", r.cp.Status())
	}
	r.cp.SetUnrestrictedWithoutOnePhase(true)
	r.settle()
	if r.cp.Status() != "Charging" || r.cp.DrawW(time.Time{}) != maxA*volts {
		t.Errorf("switched on again: status %q, draws %v W", r.cp.Status(), r.cp.DrawW(time.Time{}))
	}
}
