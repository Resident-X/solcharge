package config

import "testing"

// WithLoadAs is a copy of the installation with load i described once more
// under name, accepted as the installation is. It is for tests of how the load
// interface shares the site between loads, which a configuration this version
// accepts, describing one load, cannot give. It changes no value a guard
// judges, only repeats a load the validate command accepted, and outside a
// test binary it panics, so no running system can build one
// (DEC-ONE-COMMAND-GATE-AT-THE-LOAD-INTERFACE).
func (in *Installation) WithLoadAs(i int, name string) *Installation {
	if !testing.Testing() {
		panic("config: WithLoadAs is for tests only")
	}
	c := in.Clone()
	l := c.loads[i].clone()
	l.Name = name
	c.loads = append(c.loads, l)
	return c
}
