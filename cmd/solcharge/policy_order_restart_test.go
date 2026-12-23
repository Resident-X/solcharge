package main

import (
	"encoding/json"
	"errors"
	"io"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/state"
)

// JRN-SET-POLICY-001.C8, DEC-DEMAND-PRIORITY-ORDERED-LIST-WITH-SHARE-GROUPS:
// a share group the owner saved with its members in an order is published in
// that order after a restart. The owner's change is checked by the installation
// configuration's checker and kept in the state file as the intake keeps it
// (the document of the policy checked); the program then starts afresh from the
// state file, as it does at its start, and the policy it publishes lists the
// members as saved, whether saved one way or the other.
func TestAShareGroupSavedInAnOrderIsPublishedInThatOrderAfterARestart(t *testing.T) {
	r := twoLoads(t, nil, nil)
	b, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.path, append(b, filePolicy...), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, err := config.ReadFileEnv(r.path, device.Compiled(), getenv)
	if err != nil {
		t.Fatal(err)
	}
	order := func(p config.Policy) []string {
		var out []string
		for _, it := range p.Document()["priority"].([]any) {
			m := it.(map[string]any)
			if g, ok := m["group"]; ok {
				for _, x := range g.([]any) {
					out = append(out, x.(map[string]any)["demand"].(string))
				}
				continue
			}
			out = append(out, m["demand"].(string))
		}
		return out
	}
	const charge, hot = `{"load":"charger","demand":"charge"}`, `{"load":"heater","demand":"hot"}`
	for _, tc := range []struct {
		name, list string
		want       []string
	}{
		{"saved hot then charge", hot + "," + charge, []string{"hot", "charge"}},
		{"saved charge then hot", charge + "," + hot, []string{"charge", "hot"}},
	} {
		p, probs := inst.CheckPolicy([]byte(policyJSON(`{"group":[`+tc.list+`]}`, "")))
		if len(probs) > 0 {
			t.Fatalf("%s: %v", tc.name, probs)
		}
		doc, _ := json.Marshal(p.Document()) // what the intake hands the loop to keep
		f, err := state.Read(r.dir)          // empty, with the reason, where none is kept yet
		if err != nil && !errors.Is(err, state.ErrMissing) {
			t.Fatal(err)
		}
		if f, err = f.With(loop.PolicySection, json.RawMessage(doc)); err != nil {
			t.Fatal(err)
		}
		if err := state.Write(r.dir, f); err != nil {
			t.Fatal(err)
		}
		// the restart: the policy at the start is read afresh from the state file
		kept, source, unfit := startPolicy(inst, io.Discard)
		if unfit != "" || source != ha.SourceOwner {
			t.Fatalf("%s: the kept policy was not used: source %q, %s", tc.name, source, unfit)
		}
		if got := order(kept); !slices.Equal(got, tc.want) {
			t.Errorf("%s: after a restart the policy lists %v, want %v", tc.name, got, tc.want)
		}
	}
}

// OBL-USABILITY-001.C1: a kept policy that cannot be read is said in the
// owner's words, with the cause in the log only.
func TestAKeptPolicyThatCannotBeReadIsSaidInTheOwnersWords(t *testing.T) {
	r := twoLoadsAt(t, time.Time{}, nil, nil)
	b, err := os.ReadFile(r.path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(r.path, []byte(string(b)+filePolicy), 0o600); err != nil {
		t.Fatal(err)
	}
	inst, err := config.ReadFileEnv(r.path, device.Compiled(), getenv)
	if err != nil {
		t.Fatal(err)
	}
	f, err := state.Empty().With(loop.PolicySection, "not a policy")
	if err != nil {
		t.Fatal(err)
	}
	if err := state.Write(r.dir, f); err != nil {
		t.Fatal(err)
	}
	var log strings.Builder
	_, source, unfit := startPolicy(inst, &log)
	const want = "The standing policy you last saved cannot be read. The installation configuration's standing policy is in force. Send a policy change to replace it."
	if unfit != want || source != ha.SourceFile {
		t.Errorf("source %q, the owner is told %q, want %q", source, unfit, want)
	}
	if !strings.Contains(log.String(), "cannot unmarshal string") {
		t.Errorf("the log does not give the cause: %s", log.String())
	}
}
