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

// HoldWrite holds the current link's write lock, as a frame part way through
// its write holds it, until the returned func is called.
func (d *Driver) HoldWrite() func() {
	d.mu.Lock()
	l := d.cur
	d.mu.Unlock()
	l.wmu.Lock()
	return l.wmu.Unlock
}

// Replacing reports whether a new link is replacing the current one.
func (d *Driver) Replacing() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.cur != nil && d.cur.replaced
}

// BeforeAttach makes f run between each connection's admission and its
// attach.
func (c *Central) BeforeAttach(f func()) { c.beforeAttach = f }
