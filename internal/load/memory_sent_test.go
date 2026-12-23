package load_test

import (
	"reflect"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/load/loadtest"
)

// DEC-ONE-SIMULATED-SITE: a test following an in-memory load reads how many
// commands it has been passed and only those passed since, in order: none at
// that count or past it, all of them from none, and a copy that changing does
// not change the load's own.
func TestTheInMemoryLoadGivesOnlyTheCommandsPassedSince(t *testing.T) {
	m := loadtest.New(report(0, t0))
	f := gate(t, installation(t, "ocpp-charger", "40", "5000"), m)
	if _, err := f.Commissioning.Claim("car"); err != nil {
		t.Fatal(err)
	}
	if n, got := m.SentCount(), m.SentSince(0); n != 0 || len(got) != 0 {
		t.Fatalf("before any command: %d counted, %d given", n, len(got))
	}
	var want []load.Passed
	for i, w := range []float64{floorW, 0, floorW} {
		at := t0.Add(time.Duration(2*i) * time.Second)
		m.Set(func(r *load.Report) { *r = report(0, at) })
		want = append(want, passOne(t, f, m, commissioning, level(w), grid(-4000, at), nil, at))
	}
	if n := m.SentCount(); n != 3 {
		t.Fatalf("%d commands counted, want 3", n)
	}
	for _, c := range []struct{ n, from int }{{0, 0}, {1, 1}, {2, 2}, {3, 3}, {4, 3}} {
		if got := m.SentSince(c.n); len(got) != 3-c.from || len(got) > 0 && !reflect.DeepEqual(got, want[c.from:]) {
			t.Errorf("after the first %d: %+v, want %+v", c.n, got, want[c.from:])
		}
	}
	m.SentSince(0)[0] = load.Passed{}
	if !reflect.DeepEqual(m.Sent(), want) {
		t.Error("changing what was given changed the load's own commands")
	}
}
