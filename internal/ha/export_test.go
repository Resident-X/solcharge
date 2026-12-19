package ha

// DropPanels makes the publisher one that takes no commands, as a program
// whose request and policy intake were switched off, and has the view
// shown again.
func (p *Publisher) DropPanels() {
	p.mu.Lock()
	p.o.Requests, p.o.Policy = nil, nil
	p.mu.Unlock()
	p.signal()
}
