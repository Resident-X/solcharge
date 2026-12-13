package config

import (
	"os"
	"path/filepath"
	"testing"
)

// DEC-SITE-MEASUREMENTS-FROM-THE-BROKER, DEC-INSTALLATION-CONFIG-STRICT-YAML: the
// broker connection is part of the installation configuration and read as
// strictly as the rest: its address is required and must be a broker
// address naming only host and port; a password is never taken from the file.
func TestBrokerReadStrictly(t *testing.T) {
	in := accepted(t, edit(t, "  url: tcp://broker.invalid:1883\n",
		"  url: ssl://mqtt.example:8883\n  username: solcharge\n  password_file: /run/secret\n"))
	if b := in.Broker(); b != (Broker{URL: "ssl://mqtt.example:8883", Username: "solcharge", PasswordFile: "/run/secret"}) {
		t.Errorf("the broker read as %+v", b)
	}
	refused(t, edit(t, "broker:\n  url: tcp://broker.invalid:1883\n", ""), [2]string{"broker.url", "missing"})
	for _, bad := range []string{"http://h:1883", "broker:1883", "tcp://h", "tcp://user:pw@h:1883", "tcp://h:1883/x", "tcp://:1883"} {
		refused(t, edit(t, "tcp://broker.invalid:1883", bad), [2]string{"broker.url", bad})
	}
	refused(t, edit(t, "  url: tcp://broker.invalid:1883\n", "  url: tcp://broker.invalid:1883\n  password: secret\n"),
		[2]string{"broker.password", "unknown item"})
	refused(t, edit(t, "  url: tcp://broker.invalid:1883\n", "  url: tcp://broker.invalid:1883\n  username: \"\"\n"),
		[2]string{"broker.username", "non-empty"})
}

// DEC-SITE-MEASUREMENTS-FROM-THE-BROKER: the broker password is read from the
// environment when it is set there, else from the password file, never from
// the configuration file; an unreadable password file is reported.
func TestBrokerPasswordFromFileOrEnvironment(t *testing.T) {
	file := filepath.Join(t.TempDir(), "pw")
	if err := os.WriteFile(file, []byte("from-file\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	none := func(string) (string, bool) { return "", false }
	env := func(k string) (string, bool) { return "from-env", k == PasswordEnv }
	for _, c := range []struct {
		b      Broker
		getenv func(string) (string, bool)
		want   string
	}{
		{Broker{PasswordFile: file}, none, "from-file"},
		{Broker{PasswordFile: file}, env, "from-env"},
		{Broker{}, env, "from-env"},
		{Broker{}, none, ""},
	} {
		if got, err := c.b.Password(c.getenv); err != nil || got != c.want {
			t.Errorf("%+v: password %q (%v), want %q", c.b, got, err, c.want)
		}
	}
	if _, err := (Broker{PasswordFile: file + ".absent"}).Password(none); err == nil {
		t.Error("an unreadable password file was not reported")
	}
}

// REQ-SITE-MEASUREMENTS-001.C2: the configuration accepts an optional
// solar generation binding, read as strictly as the grid's; a site without one
// is accepted with none.
func TestOptionalSolarBinding(t *testing.T) {
	if s := accepted(t, validFile).Site().Solar; s.Topic != "" {
		t.Errorf("a site with no solar binding has one: %+v", s)
	}
	solar := "  solar:\n    topic: inverter\n    field: p\n    unit: kW\n    sign: inverted\n    freshness: 2m\n    plausible: {min_w: -100, max_w: 15000}\n"
	in := accepted(t, edit(t, "  zone: Europe/London\n", "  zone: Europe/London\n"+solar))
	if s := in.Site().Solar; s.Topic != "inverter" || s.Field != "p" || s.Unit != "kW" || !s.Inverted || s.MaxW != 15000 {
		t.Errorf("the solar binding read as %+v", s)
	}
	refused(t, edit(t, "  zone: Europe/London\n", "  zone: Europe/London\n  solar:\n    unit: W\n"),
		[2]string{"site.solar.topic", "missing"}, [2]string{"site.solar.freshness", "missing"}, [2]string{"site.solar.plausible.min_w", "missing"})
}

// DEC-SITE-SIGNAL-NET-OF-CONTROLLED-LOADS: a
// broker draw binding on a load whose device reports its own draw is refused,
// so no binding is silently ignored.
func TestDrawTopicRefusedWhereDeviceReportsDraw(t *testing.T) {
	for _, item := range []string{"topic: car/power", "unit: W", "field: p", "scale: 2", "sign: inverted"} {
		key := item[:len(item)-len(item[indexColon(item):])]
		refused(t, edit(t, "      freshness: 25s\n", "      "+item+"\n      freshness: 25s\n"),
			[2]string{"loads[0].draw." + key, "reports its own draw"})
	}
}

func indexColon(s string) int {
	for i, r := range s {
		if r == ':' {
			return i
		}
	}
	return len(s)
}

// REQ-SITE-MEASUREMENTS-001.C1: a topic with an MQTT wildcard is refused in
// every binding, since a message is matched to its measurement by exact topic.
func TestBindingTopicWildcardRefused(t *testing.T) {
	for _, topic := range []string{"meter/+", "meter/#", "#"} {
		refused(t, edit(t, "    topic: meter/grid\n", "    topic: \""+topic+"\"\n"),
			[2]string{"site.grid.topic", "wildcard"})
	}
	solar := "  solar:\n    topic: inverter/+\n    unit: W\n    freshness: 2m\n    plausible: {min_w: -100, max_w: 15000}\n"
	refused(t, edit(t, "  zone: Europe/London\n", "  zone: Europe/London\n"+solar),
		[2]string{"site.solar.topic", "wildcard"})
}
