package simsite

import (
	"testing"
	"time"
)

// PER-MAINTAINER-001.C2: Next reads the earliest due instant and changes nothing.
func TestVirtualNextIsTheEarliestDueInstantAndChangesNothing(t *testing.T) {
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	c := NewVirtual(start)
	if _, ok := c.Next(); ok {
		t.Fatal("a clock with no timer reported one due")
	}
	var ran []int
	c.AfterFunc(5*time.Second, func() { ran = append(ran, 5) })
	c.AfterFunc(2*time.Second, func() { ran = append(ran, 2) })
	for i := 0; i < 2; i++ {
		if at, ok := c.Next(); !ok || !at.Equal(start.Add(2*time.Second)) {
			t.Fatalf("next = %v, %v", at, ok)
		}
	}
	if len(ran) != 0 || !c.Now().Equal(start) {
		t.Fatalf("Next ran a timer or moved the clock: %v, %v", ran, c.Now())
	}
	c.Advance(2 * time.Second)
	if at, _ := c.Next(); !at.Equal(start.Add(5 * time.Second)) {
		t.Fatalf("after the first ran, next = %v", at)
	}
	if len(ran) != 1 || ran[0] != 2 {
		t.Fatalf("order changed: %v", ran)
	}
}
