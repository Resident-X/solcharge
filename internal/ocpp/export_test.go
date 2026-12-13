package ocpp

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
