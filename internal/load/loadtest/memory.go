// Package loadtest holds in-memory loads for tests above the load interface:
// each is a driver that keeps the commands the gate passed it and reports
// what a test sets, and can follow each passed command at once as a simulated
// device of the simulated site.
package loadtest

import (
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/load"
)

// Memory is one in-memory load.
type Memory struct {
	load.Binding
	mu     sync.Mutex
	report load.Report
	now    func() time.Time
	sent   []load.Passed
	fail   error
	silent bool
}

// New is an in-memory load reporting r.
func New(r load.Report) *Memory { return &Memory{report: r} }

// Following is an in-memory load that follows each passed command at once
// and reports, as of the clock's now, its draw at that command, running when
// it draws, available, linked since link, with its fail-safe confirmed armed
// on that link.
func Following(now func() time.Time, link time.Time) *Memory {
	return &Memory{now: now, report: load.Report{Available: true, Link: link, FailSafeArmed: link,
		RunState: protect.Stopped, Device: "in-memory"}}
}

// Send keeps a command its own interface's gate passed on the link it
// reports, and refuses any other ([load.Binding.AcceptsOn]).
func (m *Memory) Send(p load.Passed) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if err := m.AcceptsOn(p, m.report.Link); err != nil {
		return err
	}
	if m.fail != nil {
		return m.fail
	}
	m.sent = append(m.sent, p)
	if m.now != nil {
		switch c := p.Command(); c.Kind {
		case load.Level, load.OnOff:
			m.report.Draw.Value = c.W
			m.report.RunState = protect.Stopped
			if c.W > 0 {
				m.report.RunState = protect.Running
			}
		}
	}
	return nil
}

// Report is the load's report; a following load reports as of now.
func (m *Memory) Report() load.Report {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.now != nil && !m.silent {
		t := m.now()
		m.report.Draw.Received, m.report.LastReport = t, t
	}
	return m.report
}

// Set changes the load's report.
func (m *Memory) Set(f func(*load.Report)) {
	m.mu.Lock()
	defer m.mu.Unlock()
	f(&m.report)
}

// Silence stops a following load reporting afresh: its report stays as it
// last was, so its readings go stale and it is lost in time.
func (m *Memory) Silence() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.silent = true
}

// Resume has a silenced following load report afresh again.
func (m *Memory) Resume() {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.silent = false
}

// Fail makes each later send fail with err; nil sends again.
func (m *Memory) Fail(err error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.fail = err
}

// Sent is every command passed to the load, in order.
func (m *Memory) Sent() []load.Passed {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]load.Passed(nil), m.sent...)
}

// SentCount is how many commands have been passed to the load.
func (m *Memory) SentCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return len(m.sent)
}

// SentSince is the commands passed to the load after the first n, in order,
// so a caller following the load copies only what is new.
func (m *Memory) SentSince(n int) []load.Passed {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]load.Passed(nil), m.sent[min(n, len(m.sent)):]...)
}

// DrawW is what the load draws, as a simulated device of the simulated site:
// its reported draw.
func (m *Memory) DrawW(time.Time) float64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.report.Draw.Value
}
