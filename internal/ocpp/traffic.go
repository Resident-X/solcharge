package ocpp

// Traffic is the driver's frames received and sent on its current link, the
// calls under way and whether a command waits to be sent, for tests that
// wait for the link to settle.
func (d *Driver) Traffic() (in, out, busy int, queued bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cur != nil {
		queued = len(d.cur.kicks) > 0
	}
	return d.in, d.out, d.busy, queued
}
