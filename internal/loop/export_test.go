package loop

import "github.com/Resident-X/solcharge/internal/core/request"

// RequestsOf is the one-off requests in force on the load, as the loop holds
// them: their times still carry what the clock gave.
func (l *Loop) RequestsOf(name string) []request.Request {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.reqs[name].Requests()
}
