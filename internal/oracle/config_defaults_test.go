package oracle

import (
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core/deadline"
	coresite "github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/parity"
)

// predecessorDefaultParams are the predecessor's engine parameters at its
// configuration defaults: its config.Default() as its EngineParams converts
// it (the predecessor's internal/config/config.go), with the adjust interval
// it resolves to while its evidence rule is on (its minimum change interval).
func predecessorDefaultParams() Params {
	return Params{
		HardMaxCurrent:     32,
		StepA:              0.5,
		PauseMethod:        PauseZeroLimit,
		StaleAfter:         60 * time.Second,
		MeterInterval:      10 * time.Second,
		ExportMarginW:      100,
		SmoothWindow:       30 * time.Second,
		AdjustInterval:     8 * time.Second,
		RampUpA:            2,
		StartDelay:         120 * time.Second,
		StopDelay:          600 * time.Second,
		StopImportWh:       20,
		MinOn:              300 * time.Second,
		MinOff:             300 * time.Second,
		StaleGrace:         120 * time.Second,
		MaxPausesPerHour:   4,
		MaxPausesPerDay:    20,
		ProvenWindow:       120 * time.Second,
		EvidenceSPerA:      2,
		EvidenceMin:        10 * time.Second,
		LoadAware:          true,
		LoadAwareCycleOnly: true,
		MinChangeInterval:  8 * time.Second,
		MaxProfilesPerHour: 240,
		UpHysteresisA:      0.4,
	}
}

// DEC-INSTALLATION-CONFIG-STRICT-YAML, DEC-REBUILD-WITH-PREDECESSOR-PARITY:
// the built-in tuning defaults are the predecessor's defaults, mapped as the
// parity harness maps them. A configuration that sets each safety-bounding
// value to the predecessor's equivalent and leaves every tuning value out
// gives the core the configuration the harness gives it at the predecessor's
// defaults, apart from the deadline tuning the predecessor lacks, the core's
// own loss bound (the harness's is a shim value shorter than one tick) and the
// declared fail-safe time (the harness gives none).
func TestTuningDefaultsMatchPredecessor(t *testing.T) {
	p := predecessorDefaultParams()
	now := time.Date(2026, 12, 13, 12, 0, 0, 0, time.UTC)
	k := parity.Tick{
		Now: now, VoltageV: DefaultVoltage,
		StaleAfter: p.StaleAfter, MeterInterval: p.MeterInterval,
		FloorA: MinSafeCurrent, MaxA: p.HardMaxCurrent, StepA: p.StepA,
		ExportMarginW: p.ExportMarginW, SmoothWindow: p.SmoothWindow, StartDelay: p.StartDelay,
		HysteresisA: p.hyst(), EvidenceSPerA: p.EvidenceSPerA, EvidenceMin: p.EvidenceMin, ProvenWindow: p.ProvenWindow,
		AdjustInterval: p.AdjustInterval, RampUpA: p.RampUpA, ApplyAllowance: p.allowance(),
		StopDelay: p.StopDelay, StopImportWh: p.StopImportWh, StaleGrace: p.StaleGrace,
		ImportCeilingW: p.ImportCeilingW, LoadAware: p.LoadAware, MinOff: p.MinOff,
		Fixed: predecessorFixed(p),
	}
	want, err := parity.CoreConfig(k)
	if err != nil {
		t.Fatal(err)
	}

	// The safety-bounding values, which have no default, set to the
	// predecessor's: its grid and charger freshness and plausibility bounds,
	// its import ceiling (none) and how long import stayed above it, and its
	// stale grace.
	file := strings.NewReplacer(
		"GRID_AGE", p.StaleAfter.String(),
		"GRID_MAX", ftoa(maxPlausibleGW),
		"DRAW_AGE", (time.Duration(predecessorMeterFreshIntervals) * p.MeterInterval).String(),
		"DRAW_MIN", ftoa(negTolerance),
		"DRAW_MAX", ftoa(maxPlausibleEVW),
		"CAP_TIME", CeilingHold.String(),
		"GRACE", p.StaleGrace.String(),
	).Replace(`broker:
  url: tcp://broker.invalid:1883
site:
  hard_limit_a: 63
  import_limit_w: 0
  import_limit_time: CAP_TIME
  fallback_grace: GRACE
  import_value: 0.30
  export_value: 0.05
  grid:
    topic: grid
    unit: W
    freshness: GRID_AGE
    plausible: {min_w: -GRID_MAX, max_w: GRID_MAX}
  zone: UTC
ocpp:
  listen: ":8887"
state_dir: /var/lib/solcharge
loads:
  - name: charger
    type: ocpp-charger
    variant: single-phase
    hard_limit_a: 32
    fail_safe_confirm_time: 1m
    charge_point_id: cp-1
    draw:
      freshness: DRAW_AGE
      plausible: {min_w: DRAW_MIN, max_w: DRAW_MAX}
`)
	in, rep := config.Parse([]byte(file), device.Compiled())
	if len(rep) > 0 {
		t.Fatalf("the configuration is refused:\n%s\n%s", rep.Error(), file)
	}
	got := in.CoreConfig(0, coresite.Reading{Value: DefaultVoltage, Received: now}, now)

	if got.LossBound != time.Minute {
		t.Errorf("loss bound %s, want the core's own 1m", got.LossBound)
	}
	if got.Load.FailSafeTime != device.Charger.FailSafe.After {
		t.Errorf("fail-safe time %s, want the charger's declared %s", got.Load.FailSafeTime, device.Charger.FailSafe.After)
	}
	// The tariff is the site's own figure, set in the file with no default:
	// it is no tuning value to compare.
	got.Site.ImportValue, got.Site.ExportValue = 0, 0
	// The zone is the site's own too (REQ-LOCAL-TIME-001): it only words the
	// times said to people, and the predecessor has no default for it.
	got.Zone, want.Zone = nil, nil
	// The deadline tuning (margin, runs, minimum run, tolerance, default rate,
	// records kept) is new in the rebuild: the predecessor plans no latest
	// start (REQ-LATEST-START-001), so it has no default to match, and the
	// harness gives the core none.
	got.Deadline, want.Deadline = deadline.Config{}, deadline.Config{}
	// The self-stop alert tuning (count, period, whether the load reports itself
	// satisfied) is new in the rebuild: the predecessor has no alert on a load
	// that keeps stopping, so it has no default to match and the harness
	// configures it off, as it does the deadline tuning (DEC-PREDECESSOR-DIVERGENCES:
	// behaviour with no predecessor counterpart changes no command it gives).
	got.SelfStopCount, got.SelfStopPeriod, got.ReportsSatisfied = 0, 0, false
	got.LossBound, want.LossBound = 0, 0
	got.Load.FailSafeTime, want.Load.FailSafeTime = 0, 0
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the built-in defaults give the core\n%+v\nthe predecessor's defaults, as the harness maps them, give\n%+v", got, want)
	}
}

func ftoa(x float64) string { return strconv.FormatFloat(x, 'f', -1, 64) }
