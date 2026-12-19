// Package plain writes quantities as a person reads them in the program's
// answers, alerts, plans and reasons: the same unit the card shows, and each
// number exact, so a person reads back the figure they asked for
// (OBL-USABILITY-001.C1, OBL-USABILITY-001.C2).
package plain

import (
	"math"
	"strconv"
)

// Power is a power in kW from 1000 W up and in watts below it, as the card
// shows power, each written exactly: 1399 W reads "1.399 kW", never "1.4 kW",
// so a refusal never reads the same figure on both sides of its comparison
// (REQ-HA-REQUEST-ANSWER-001.C1).
func Power(w float64) string {
	if math.Abs(w) >= 1000 {
		return strconv.FormatFloat(w/1000, 'f', -1, 64) + " kW"
	}
	return strconv.FormatFloat(w, 'f', -1, 64) + " W"
}

// Energy is an amount of energy in kWh, written exactly.
func Energy(wh float64) string { return strconv.FormatFloat(wh/1000, 'f', -1, 64) + " kWh" }
