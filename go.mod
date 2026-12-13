module github.com/Resident-X/solcharge

go 1.26.1

// go.yaml.in/yaml/v3 reads the installation configuration: the Go standard
// library has no YAML reader (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS,
// DEC-INSTALLATION-CONFIG-STRICT-YAML).
require go.yaml.in/yaml/v3 v3.0.4

// github.com/eclipse/paho.mqtt.golang reads the site's measurements from its
// message broker: the Go standard library has no MQTT client
// (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS,
// DEC-SITE-MEASUREMENTS-FROM-THE-BROKER). Only internal/broker imports it.
require github.com/eclipse/paho.mqtt.golang v1.5.2

// github.com/mochi-mqtt/server/v2 is an MQTT broker run inside tests, so the
// broker link is tested against a real broker: the Go standard library has no
// MQTT broker. Only tests import it (through internal/broker/brokertest), so it
// never reaches the artefact (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS).
require github.com/mochi-mqtt/server/v2 v2.7.9

require (
	github.com/gorilla/websocket v1.5.3 // indirect
	github.com/rs/xid v1.4.0 // indirect
	golang.org/x/net v0.55.0 // indirect
	golang.org/x/sync v0.19.0 // indirect
	gopkg.in/yaml.v3 v3.0.1 // indirect
)
