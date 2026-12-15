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

// LinkSent is the frames written on the driver's current link since it was
// made current, and whether a command is still with the link's worker, from
// the moment it was handed over until its apply has returned. up is false
// while there is no current link. A test that moves a virtual clock compares
// it with the frames the charge point has received on the same link
// (PER-MAINTAINER-001.C2).
func (d *Driver) LinkSent() (sent int, pending, up bool) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.cur == nil {
		return 0, false, false
	}
	return d.cur.frames, d.cur.kicked.Load() > 0, true
}
