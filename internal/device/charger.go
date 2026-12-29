package device

import (
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
)

// Charger is the declaration of an electric-vehicle charger driven over OCPP
// by the compiled charger driver. It holds only what every charger of the type
// shares (DEC-DEVICE-TYPE-FIXES-ONLY-WHAT-EVERY-DEVICE-SHARES,
// REQ-DEVICE-DECLARATION-001.C3); a site states the characteristics of the
// charger it has (its response time, resolution and floor) in its
// installation configuration, and its hard limit bounds what its circuit
// allows. The ground of each value:
//   - Min, the floor: 6 A, the lowest current the signalling standard
//     (IEC 61851-1 pilot signalling) defines a vehicle may be offered.
//   - Max: 80 A, the highest current that signalling can express, so no charger
//     of the type is refused for its size; the load's required hard limit bounds
//     it to its circuit.
//   - Resolution, ResponseTime: defaults, not properties every charger shares
//     (half an amp and ten seconds, the values the system was first built
//     against); the installation restates them for the charger it has, and
//     commissioning confirms them.
//   - FailSafe: the driver installs a default charging limit at the floor on
//     every connection (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM), which lapses
//     in five minutes.
//   - Variants: a single phase at 230 V nominal, plausible 180-270 V, by the
//     driver, which has no multi-phase variant yet. It states one phase, which
//     every charging limit sent says: OCPP 1.6 assumes three where none is
//     given, and a single-phase charger may mishandle a limit taken as
//     three-phase (DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM).
//
// It declares no device protections. Its commands are in current.
var Charger = Declaration{
	Type:         "ocpp-charger",
	Source:       CompiledDriver,
	Protocol:     OCPP16,
	Shape:        Continuous,
	Unit:         Amps,
	Min:          6,
	Max:          80,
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
	Variants: []Variant{{Name: "single-phase", NominalV: 230, MinV: 180, MaxV: 270, Phases: 1}},
}
