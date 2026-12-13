package device

import (
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
)

// Charger is the declaration of an electric-vehicle charger driven over OCPP
// by the compiled charger driver. It is commanded in current, between the
// lowest current a vehicle accepts and the most a charger of its class
// delivers, in steps of half an amp. It declares no device protections. Its
// fail-safe, which its driver installs, falls back to the floor once the
// system has not refreshed its control for five minutes. It runs single phase
// (a three-phase variant is later work), at a nominal 230 V, and a reported
// voltage outside 180–270 V is not believed.
var Charger = Declaration{
	Type:         "ocpp-charger",
	Source:       CompiledDriver,
	Protocol:     OCPP16,
	Shape:        Continuous,
	Unit:         Amps,
	Min:          6,
	Max:          32,
	Resolution:   0.5,
	ResponseTime: 10 * time.Second,
	Protections:  &protect.Declared{},
	FailSafe:     &FailSafe{After: 5 * time.Minute, MaxLevel: 6},
	States: []Report{
		{Name: "run state", Reported: true},
		{Name: "availability", Reported: true},
		{Name: "fault", Reported: true},
		{Name: "fail-safe armed", Reported: true},
	},
	Measurements: []Report{
		{Name: MeasureDraw, Reported: true},
		{Name: MeasureVoltage, Reported: true},
		{Name: MeasureEnergy, Reported: true},
	},
	Variants: []Variant{{Name: "single-phase", NominalV: 230, MinV: 180, MaxV: 270}},
}
