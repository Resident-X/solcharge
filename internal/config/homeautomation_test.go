package config

import (
	"testing"
	"time"
)

// DEC-SYSTEM-OWNS-HOME-AUTOMATION-INTEGRATION, DEC-INSTALLATION-CONFIG-STRICT-YAML:
// the names the system publishes to home automation under are installation
// settings with documented defaults, read strictly: a name that cannot be used
// in a topic is refused naming where it is.
func TestHomeAutomationNamesAreSettingsWithDefaults(t *testing.T) {
	d := accepted(t, validFile).HomeAutomation()
	if d != (HomeAutomation{BaseTopic: "solcharge", DiscoveryPrefix: "homeassistant", NodeID: "solcharge"}) {
		t.Errorf("the defaults read as %+v", d)
	}
	in := accepted(t, validFile+"home_automation:\n  base_topic: site/energy\n  discovery_prefix: ha\n  node_id: trial-1\n")
	if got := in.HomeAutomation(); got != (HomeAutomation{BaseTopic: "site/energy", DiscoveryPrefix: "ha", NodeID: "trial-1"}) {
		t.Errorf("the settings read as %+v", got)
	}
	for _, c := range []struct{ key, bad string }{
		{"base_topic", "a/#"}, {"base_topic", "a+b"}, {"base_topic", "/a"}, {"base_topic", "a/"}, {"base_topic", "a//b"}, {"base_topic", "a b"},
		{"discovery_prefix", "x/+"}, {"node_id", "a/b"}, {"node_id", "a b"},
	} {
		refused(t, validFile+"home_automation:\n  "+c.key+": \""+c.bad+"\"\n", [2]string{"home_automation." + c.key, "cannot name a topic"})
	}
	refused(t, validFile+"home_automation:\n  base: x\n", [2]string{"home_automation.base", "unknown item"})
}

// REQ-HA-UNAVAILABLE-001.C1: how long the broker waits to hear from the system
// before it marks it unavailable is a tuning value with a default, never a
// fixed one.
func TestBrokerKeepAliveIsTuning(t *testing.T) {
	if got := accepted(t, validFile).Tuning().BrokerKeepAlive; got != 30*time.Second {
		t.Errorf("the default broker keepalive is %s", got)
	}
	if got := accepted(t, validFile+"  broker_keepalive: 10s\n").Tuning().BrokerKeepAlive; got != 10*time.Second {
		t.Errorf("the configured broker keepalive reads as %s", got)
	}
	refused(t, validFile+"  broker_keepalive: 0s\n", [2]string{"tuning.broker_keepalive", ""})
}

// SOL-MAINT-RECORDER-KEEPS-RACING-READINGS.C2: the recorder's reorder window
// is a tuning value defaulting to 100 ms, zero allowed, a negative or
// malformed one refused and named.
func TestRecordingReorderWindowIsTuning(t *testing.T) {
	if got := accepted(t, validFile).Tuning().RecordingReorderWindow; got != 100*time.Millisecond {
		t.Errorf("the default reorder window is %s", got)
	}
	if got := accepted(t, validFile+"  recording_reorder_window: 250ms\n").Tuning().RecordingReorderWindow; got != 250*time.Millisecond {
		t.Errorf("the configured reorder window reads as %s", got)
	}
	if got := accepted(t, validFile+"  recording_reorder_window: 0s\n").Tuning().RecordingReorderWindow; got != 0 {
		t.Errorf("a zero reorder window reads as %s", got)
	}
	refused(t, validFile+"  recording_reorder_window: -1ms\n", [2]string{"tuning.recording_reorder_window", ""})
	refused(t, validFile+"  recording_reorder_window: soon\n", [2]string{"tuning.recording_reorder_window", ""})
}
