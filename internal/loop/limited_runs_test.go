package loop_test

import (
	"strings"
	"testing"
	"time"
)

// REQ-LIMITED-FORCED-RUN-001.C1, REQ-LIMITED-FORCED-RUN-002.C1: two forced
// runs starting in the same decision each see the other's room as free, so the
// gate refuses the second raise on that decision; from the next the second is
// held to what the first leaves, runs there and says so, and the first is not
// lowered for it.
func TestTwoForcedRunsStartingTogetherSettleAtWhatFits(t *testing.T) {
	forced := ""
	for _, n := range []string{"car", "van"} {
		forced += "    - name: run " + n + "\n      load: " + n + "\n      days: [mon]\n      from: \"11:01\"\n      until: \"17:00\"\n      power_w: 4600\n"
	}
	p := newPairOn(t, strings.Replace(fixture, "hard_limit_a: 40", "hard_limit_a: 30", 1)+van, daytime("car solar", "car"),
		"  forced_runs:\n"+forced, "    - {load: car, demand: run car}\n    - {load: van, demand: run van}\n    - {load: car, demand: car solar}\n")
	p.run(5 * time.Minute)
	car, other := p.car.Report().Draw.Value, p.van.Report().Draw.Value
	if !atLevel(car, 4600) || !atLevel(other, 2300) {
		t.Errorf("the runs draw %.0f W and %.0f W under a 30 A limit, want 4600 W and 2300 W", car, other)
	}
	last := p.obs[len(p.obs)-1]
	const want = "The forced run is limited to 2.3 kW by the site's hard limit. Car's forced run is using it. It can draw more when that run ends."
	for _, v := range last.Loads {
		switch {
		case v.Name == "van" && v.Reason != want:
			t.Errorf("the second run reads %q, want %q", v.Reason, want)
		case v.Name == "car" && strings.Contains(v.Reason, "forced run is"):
			t.Errorf("the first run reads %q, want no limit named", v.Reason)
		}
	}
}
