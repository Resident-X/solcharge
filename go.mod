module github.com/Resident-X/solcharge

go 1.26.1

// go.yaml.in/yaml/v3 reads the installation configuration: the Go standard
// library has no YAML reader (DEC-DEPENDENCIES-ONLY-WHERE-STDLIB-LACKS,
// DEC-INSTALLATION-CONFIG-STRICT-YAML).
require go.yaml.in/yaml/v3 v3.0.4
