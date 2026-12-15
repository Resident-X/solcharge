package loop

import "github.com/Resident-X/solcharge/internal/core"

// Request is the loop's unexported request entry, for the tests only.
func (l *Loop) Request(name string, q core.Request) { l.request(name, q) }
