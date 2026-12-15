package continuous

import "testing"

// DEC-CORE-PER-KIND-CONTROLLER: Limits holds every limit up to the sentinel,
// so a limit added before it is listed without being named twice, and the
// list is the contiguous set the table's binding check ranges over.
func TestLimitsAreEveryLimitUpToTheSentinel(t *testing.T) {
	limits := Limits()
	if len(limits) != int(limitEnd)-1 {
		t.Fatalf("Limits() holds %d limits, the sentinel says %d", len(limits), int(limitEnd)-1)
	}
	for i, l := range limits {
		if int(l) != i+1 {
			t.Errorf("limit %d is at place %d", l, i+1)
		}
	}
}
