package config_test

import (
	"os"
	"strings"
	"testing"
)

// DEC-TIME-TO-TARGET-LEARNED-PER-LOAD: what the documents say of the learned
// rate and of when the grid starts is what the program does: a run offered
// less can lower the learned rate by displacing a faster one, and the start
// allows for the room under the site's limits, the recent mean house load,
// other loads' deadlines and what the load managed when it last finished late.
func TestTheDocumentsStateWhatTheLatestStartAllowsFor(t *testing.T) {
	read := func(path string) string {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return strings.Join(strings.Fields(string(b)), " ")
	}
	mqtt, state := read("../../docs/MQTT.md"), read("../../docs/STATE.md")
	if old := "can raise the rate and never lower it"; strings.Contains(mqtt, old) {
		t.Errorf("docs/MQTT.md again says a run offered less %q", old)
	}
	if want := "lower the learned rate by displacing a faster run from those kept"; !strings.Contains(mqtt, want) {
		t.Errorf("docs/MQTT.md does not state that such a run can %q", want)
	}
	// Both places that say when the grid starts state every allowance.
	for _, want := range []string{
		"the room the site's limits leave the load",
		"the recent mean house load",
		"other loads' deadlines",
		"what the load managed when it last finished late",
	} {
		if n := strings.Count(mqtt, want); n < 2 {
			t.Errorf("docs/MQTT.md states %q %d times, want it wherever it says when the grid starts", want, n)
		}
	}
	for _, want := range []string{"`sections.house-load`", "house_load_mean_time", "`held_share`", "`held_ceiling_w`", "`last_run`"} {
		if !strings.Contains(state, want) {
			t.Errorf("docs/STATE.md does not describe %s", want)
		}
	}
	// What the kept mean and the late-finish memory are, not their names alone.
	for _, want := range []string{
		"`held_share` and `held_ceiling_w` are what is remembered of a late finish: when a deadline passes with the target short and no stop in force",
		"A demand with no more than its `wh` still to deliver is planned on its `share` and `watts`, a larger one on `held_share` and `held_ceiling_w`.",
		"The latest start assumes no more than the room, the room times the share, and that power; none of them changes a rate.",
		"`sections.house-load` is the site's house load over the recent time",
		"The mean is what an import cap leaves a load for its latest start. After a restart the minutes no older than the recent time are kept.",
	} {
		if !strings.Contains(state, want) {
			t.Errorf("docs/STATE.md does not state %q", want)
		}
	}
}
