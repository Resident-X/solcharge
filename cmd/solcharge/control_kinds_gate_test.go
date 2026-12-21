package main

import (
	"context"
	"slices"
	"sort"
	"strings"
	"testing"

	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ctlchan"
	"github.com/Resident-X/solcharge/internal/device"
)

// A controlCase is one request of a kind: what it answers and the words a
// refusal must carry. The control channel refuses at the first cause it meets,
// so each case names one.
type controlCase struct {
	name string
	ask  func(t *testing.T) ctlchan.Message
	want string
}

// controlRows are the rows of the control-channel gate, by kind. Each lists by
// hand the refusal causes the code can produce; whether a row's list is
// complete is judged at attestation. Out of scope, and so given no row: a
// request of a kind the channel does not serve, which the channel itself
// refuses, and a caller without the installer's access, which is never
// answered by a handler (DEC-COMMISSIONING-RUNS-INSIDE-THE-RUNNING-SYSTEM).
var controlRows = map[string]struct {
	valid  controlCase
	refuse []controlCase
}{
	commissionKind: {
		valid: controlCase{name: "a check of the load", ask: func(t *testing.T) ctlchan.Message {
			commissionRig(t, passed(true))
			path, _ := stateSite(t)
			r := commissionRunning(t, path)
			if r.code != exitOK || !strings.Contains(r.out, "commissioning check PASSED") {
				t.Fatalf("exit %d: %s%s", r.code, r.out, r.errOut)
			}
			return ctlchan.Message{Type: ctlchan.Done, Passed: true}
		}},
		refuse: []controlCase{{name: "a load the installation does not have", want: "there is no load kettle to commission",
			ask: func(t *testing.T) ctlchan.Message {
				passwordSet(t)
				path, _ := stateSite(t)
				inst, err := config.ReadFileEnv(path, device.Compiled(), getenv)
				if err != nil {
					t.Fatal(err)
				}
				c := &commissioner{inst: inst}
				return c.commission(context.Background(), ctlchan.Request{Kind: commissionKind, Load: "kettle"}, func(ctlchan.Message) {})
			}}},
	},
	adoptKind: {
		valid: controlCase{name: "a pending proposal", ask: func(t *testing.T) ctlchan.Message {
			path, dir := adoptSite(t)
			r := newAdoptRig(t, path, dir, slowResponse("20s"), false)
			return r.adopt(r.prop.ID)
		}},
		refuse: []controlCase{
			{name: "no proposal named", want: "name the proposal to adopt", ask: func(t *testing.T) ctlchan.Message {
				path, dir := adoptSite(t)
				return newAdoptRig(t, path, dir, slowResponse("20s"), false).adopt("")
			}},
			{name: "a proposal that is not pending", want: "is no longer pending", ask: func(t *testing.T) ctlchan.Message {
				path, dir := adoptSite(t)
				return newAdoptRig(t, path, dir, slowResponse("20s"), false).adopt("p-unknown")
			}},
		},
	},
}

// OBL-USABILITY-001.C4: every kind of request the installer's control channel
// serves, read from the table the program serves it by, has a row in the gate's
// table, and the gate has no row for a kind the channel does not serve, so a
// kind added without its row fails here. A kind with no row is named.
func TestEveryControlChannelKindHasARow(t *testing.T) {
	var kinds []string
	for k := range controlHandlers(nil, nil) {
		kinds = append(kinds, k)
	}
	sort.Strings(kinds)
	var missing []string
	for _, k := range append(slices.Clone(kinds), "other") {
		if _, ok := controlRows[k]; !ok {
			missing = append(missing, k)
		}
	}
	if !slices.Equal(missing, []string{"other"}) {
		t.Errorf("the kinds with no row are %q, want only the invented one", missing)
	}
	for k := range controlRows {
		if !slices.Contains(kinds, k) {
			t.Errorf("the gate has a row for %q, which the channel does not serve", k)
		}
	}
	if len(kinds) != 2 {
		t.Errorf("the channel serves %q", kinds)
	}
}

// OBL-USABILITY-001.C4: each control-channel kind sent valid ends as carried
// out, and each refusal cause its row lists ends as a refusal saying so.
func TestEveryControlChannelKindIsAnsweredWithItsAcceptanceOrEachRefusalReason(t *testing.T) {
	for kind, row := range controlRows {
		t.Run(kind+" "+row.valid.name, func(t *testing.T) {
			if end := row.valid.ask(t); end.Type != ctlchan.Done || !end.Passed {
				t.Errorf("a valid %s ended %+v, want done and passed", kind, end)
			}
		})
		if len(row.refuse) == 0 {
			t.Errorf("%s lists no refusal reason", kind)
		}
		for _, c := range row.refuse {
			t.Run(kind+" "+c.name, func(t *testing.T) {
				end := c.ask(t)
				if end.Type != ctlchan.Refused || !strings.Contains(end.Text, c.want) {
					t.Errorf("%s ended %+v, want a refusal saying %q", kind, end, c.want)
				}
			})
		}
	}
}
