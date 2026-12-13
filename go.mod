module github.com/Resident-X/solcharge

go 1.26.1

require (
	// github.com/coder/websocket speaks WebSocket, which a charger's OCPP-J
	// connection runs over: the Go standard library has no WebSocket
	// implementation (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS,
	// DEC-CHARGER-DRIVER-OCPP-16-CENTRAL-SYSTEM). It is pure Go with no
	// dependencies of its own.
	github.com/coder/websocket v1.8.15
	// go.yaml.in/yaml/v3 reads the installation configuration: the Go standard
	// library has no YAML reader (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS,
	// DEC-INSTALLATION-CONFIG-STRICT-YAML).
	go.yaml.in/yaml/v3 v3.0.4
)
