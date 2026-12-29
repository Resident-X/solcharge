package core_test

import (
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/safetycheck"
)

func init() {
	core.CheckedDecide = func(t testing.TB, cfg core.Config, in core.Inputs, prev core.State, now time.Time) core.Decision {
		c := safetycheck.New(t)
		if prev.Command.W() > 0 {
			c.StartFrom(prev.Command, prev.SentAt)
		}
		d, _ := c.Decide(cfg, in, prev, now)
		return d
	}
}
