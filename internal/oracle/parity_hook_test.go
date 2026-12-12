package oracle

import (
	"math"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/parity"
)

// parityStep is the predecessor's decision step routed through the parity
// harness: every decision-step call in the predecessor's tests comes here.
// It returns exactly what Step returns, and gives the harness the inputs Step
// was fed and the command it gave. stream names the sequence of ticks the call
// belongs to: the simulated site, or the state a test threads by hand. A
// stream that names its own harness (the recorded-day replay's) is observed
// by it; every other by parity.Default.
func parityStep(t testing.TB, stream any, p Params, s Settings, in Inputs, st State, now time.Time) (Result, State) {
	t.Helper()
	h := parity.Default
	if o, ok := stream.(ownHarness); ok {
		h = o.harness()
	}
	prevA := 0.0
	if st.Charging {
		prevA = st.LimitA
	}
	r, next := Step(p, s, in, st, now)
	calibA := 0.0
	if in.CalibrateA > 0 { // as the predecessor clamps it
		calibA = math.Max(MinSafeCurrent, math.Min(in.CalibrateA, p.HardMaxCurrent))
	}
	meterInterval := p.MeterInterval
	if in.Charger.MeterInterval > 0 { // the interval the charger accepted, as Step uses it
		meterInterval = in.Charger.MeterInterval
	}
	h.Observe(t, stream, parity.Tick{
		Now:            now,
		GridW:          in.Solar.GridW,
		GridAt:         in.Solar.GridAt,
		PVW:            in.Solar.PVW,
		PVAt:           in.Solar.PVAt,
		VoltageV:       in.Solar.VoltageV,
		Connected:      in.Charger.Connected,
		Plugged:        in.Charger.Plugged(),
		Connection:     in.Charger.Connection,
		PrevConnection: st.Connection,
		ChargerW:       in.Charger.PowerW,
		MeterAt:        in.Charger.MeterAt,
		StaleAfter:     p.StaleAfter,
		MeterInterval:  meterInterval,
		FloorA:         r.MinCurrent,
		MaxA:           r.EffectiveMax,
		StepA:          p.StepA,
		ExportMarginW:  p.ExportMarginW,
		SmoothWindow:   p.SmoothWindow,
		StartDelay:     p.StartDelay,
		HysteresisA:    p.hyst(),
		EvidenceSPerA:  p.EvidenceSPerA,
		EvidenceMin:    p.EvidenceMin,
		ProvenWindow:   p.ProvenWindow,
		AdjustInterval: p.AdjustInterval,
		RampUpA:        p.RampUpA,
		ApplyAllowance: p.allowance(),
		Mode:           string(r.EffectiveMode),
		StopDelay:      p.StopDelay,
		StopImportWh:   p.StopImportWh,
		StaleGrace:     p.StaleGrace,
		ImportCeilingW: p.ImportCeilingW,
		LoadAware:      p.LoadAware,
		Charging:       st.Charging,
		Status:         string(in.Charger.Status),
		CalibrationA:   calibA,
		PauseMethod:    string(p.PauseMethod),
		MinOff:         p.MinOff,
		PrevA:          prevA,
		PrevChange:     st.LastChange,
		Oracle:         parity.OracleCommand{Kind: r.Action.Kind.String(), Amps: r.Action.Amps},
		Hold:           string(r.Hold),
	})
	return r, next
}

// ownHarness is a stream observed by a harness of its own.
type ownHarness interface{ harness() *parity.Harness }
