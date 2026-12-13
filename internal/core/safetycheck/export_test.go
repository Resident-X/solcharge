package safetycheck

import (
	"time"

	"github.com/Resident-X/solcharge/internal/core"
)

// Judge, JudgeSent and Last open the check's own record to its external
// tests, which share the core test fixtures and so cannot be part of the
// package.
func (c *Check) Judge(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command) {
	c.tb.Helper()
	c.judge(cfg, in, now, cmd)
}

func (c *Check) JudgeSent(cfg core.Config, in core.Inputs, now time.Time, cmd core.Command, resume bool) {
	c.tb.Helper()
	c.judgeSent(cfg, in, now, cmd, resume)
}

func (c *Check) Last() core.Command { return c.last }
