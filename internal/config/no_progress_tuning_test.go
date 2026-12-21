package config

import (
	"testing"
	"time"
)

// REQ-NO-PROGRESS-001.C1: the no-progress time is read from the configuration
// as it is stated: a stated positive time is used, an absent one takes the
// default of two hours, the smallest positive time is accepted, and zero or a
// negative time is refused, in the neighbour's wording for a time that must be
// above zero (the self-stop period).
func TestTheNoProgressTimeIsReadFromTheConfigurationOrRefused(t *testing.T) {
	message := func(key, value string) string {
		t.Helper()
		_, rep := parse(t, validFile+"  "+key+": "+value+"\n")
		for _, p := range rep {
			if p.Path == "tuning."+key {
				return p.Message
			}
		}
		t.Fatalf("%s: %s is not refused; the report:\n%s", key, value, rep.Error())
		return ""
	}
	for _, v := range []string{"0s", "-1h", "-1ns", "30"} {
		if got, want := message("no_progress_time", v), message("self_stop_period", v); got != want {
			t.Errorf("no_progress_time %s: refused as %q, want the neighbour's wording %q", v, got, want)
		}
	}
	if got := accepted(t, validFile).Tuning().NoProgressTime; got != 2*time.Hour {
		t.Errorf("unset: got %v, want the default of 2h", got)
	}
	if got := accepted(t, validFile+"  no_progress_time: 45m\n").Tuning().NoProgressTime; got != 45*time.Minute {
		t.Errorf("stated: got %v, want 45m", got)
	}
	if got := accepted(t, validFile+"  no_progress_time: 1ns\n").Tuning().NoProgressTime; got != time.Nanosecond {
		t.Errorf("the smallest positive time: got %v, want 1ns", got)
	}
}
