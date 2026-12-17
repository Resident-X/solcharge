package config

import (
	"strings"
	"testing"
)

// DEC-DEVICE-PROFILES-FOR-BROKER-DEVICES, DEC-INSTALLATION-CONFIG-STRICT-YAML:
// the satisfied role is optional, parsed like the other state roles, with
// either or both of its two meanings mapped; a profile without it stays valid
// and gives the load none, and a meaning outside its two, or no meaning at all,
// is refused naming the item.
func TestTheSatisfiedRoleIsOptionalAndMapsItsTwoMeanings(t *testing.T) {
	const role = "  satisfied:\n    topic: need\n    field: n\n    states: {\"1\": satisfied, \"0\": in-need}\n"
	l, err := identityLoad(t, "", "")
	if err != nil {
		t.Fatal(err)
	}
	if r := l.Roles["satisfied"]; r.Topic != "home/heater/need" || r.Field != "n" || r.States["1"] != "satisfied" || r.States["0"] != "in-need" {
		t.Errorf("the satisfied role is %+v, want topic home/heater/need, field n, 1 satisfied and 0 in-need", r)
	}
	if l, err = identityLoad(t, role, ""); err != nil {
		t.Fatalf("a profile without a satisfied role is refused: %v", err)
	}
	if _, ok := l.Roles["satisfied"]; ok {
		t.Error("a profile without a satisfied role gives the load one")
	}
	for _, c := range []struct{ name, to string }{
		{"only satisfied mapped", "  satisfied:\n    topic: need\n    states: {\"1\": satisfied}\n"},
		{"only in-need mapped", "  satisfied:\n    topic: need\n    states: {\"0\": in-need}\n"},
	} {
		if _, err := identityLoad(t, role, c.to); err != nil {
			t.Errorf("%s is refused: %v", c.name, err)
		}
	}
	for _, c := range []struct{ name, to, want string }{
		{"a meaning of the run state", "  satisfied:\n    topic: need\n    states: {\"1\": running}\n", "roles.satisfied.states.1"},
		{"no states", "  satisfied:\n    topic: need\n", "roles.satisfied.states"},
		{"no topic", "  satisfied:\n    states: {\"1\": satisfied}\n", "roles.satisfied.topic"},
		{"an unknown item", "  satisfied:\n    topic: need\n    unit: W\n    states: {\"1\": satisfied}\n", "roles.satisfied.unit"},
	} {
		_, err := identityLoad(t, role, c.to)
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%s: got %v, want a refusal naming %s", c.name, err, c.want)
		}
	}
}
