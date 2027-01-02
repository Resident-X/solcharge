package continuous_test

import (
	"testing"
	"time"

	. "github.com/Resident-X/solcharge/internal/core/continuous"
	"github.com/Resident-X/solcharge/internal/core/coretest"
	"github.com/Resident-X/solcharge/internal/core/site"
)

// holdRig drives the floor hold tick by tick through the site layer's run and
// window, as the core does: each tick's grid and load readings advance the
// run and the window, then the floor hold decides on them.
type holdRig struct {
	t     *testing.T
	cfg   Config
	drawB site.Bounds
	s     State
	run   site.Run
	w     site.Window
	shed  Share // the other loads' part in each reading
	// clone marks a rig cloned by settles, which does not check itself.
	clone bool
}

func newHoldRig(t *testing.T) *holdRig {
	cfg := Config{Site: site.Config{Grid: site.Bounds{MaxAge: time.Minute, Min: -30000, Max: 30000}, MaxGap: 12 * time.Second,
		Smooth: 30 * time.Second}, FloorW: 1400, MaxW: 7400, StepW: 100, ResponseTime: 10 * time.Second, ExportMarginW: 100,
		ToleranceW: 300, FloorHoldImportWh: 1000, FloorHoldTime: 10 * time.Minute}
	return &holdRig{t: t, cfg: cfg, drawB: coretest.Cfg.Load.Draw}
}

func (h *holdRig) at(sec int) time.Time { return coretest.T0.Add(time.Duration(sec) * time.Second) }

func (h *holdRig) rd(w float64, sec int) site.Reading {
	return site.Reading{Value: w, Received: h.at(sec)}
}

// hold is one tick at sec, with the latest grid and load readings, the
// load's command and its guaranteed draw; it returns the floor hold's
// command and whether the hold is in force.
func (h *holdRig) hold(sec int, grid, draw site.Reading, cmdW, allowanceW float64) (float64, bool) {
	h.t.Helper()
	now := h.at(sec)
	sin := site.Inputs{Grid: grid}
	h.run = site.NextRun(h.cfg.Site, h.run, sin, now)
	h.w = site.NextWindow(h.cfg.Site, h.w, h.run, sin, draw, h.drawB,
		func(x time.Time) site.Commands { return h.s.Commanded(h.cfg, x) }, h.cfg.Keep(), now)
	in := Inputs{Grid: grid, GridFresh: true, Draw: draw, DrawFresh: h.drawB.Fresh(draw, now), AllowanceW: allowanceW,
		Window: h.w, Shed: h.shed}
	got, on, s := h.cfg.FloorHold(in, cmdW, h.s, now)
	h.s = s
	if !h.clone {
		h.settles(sec, grid, draw, cmdW, allowanceW)
	}
	return got, on
}

// settles asserts that the spell's state after the tick at sec is settled on
// the evidence it rests on: a clone of the rig, ticked at sec+1 with the same
// readings, so with nothing new measured, neither ends nor starts a spell.
// hold calls it after every tick.
// REQ-FLOOR-HOLD-BOUND-001.C3
func (h *holdRig) settles(sec int, grid, draw site.Reading, cmdW, allowanceW float64) {
	h.t.Helper()
	c := *h
	c.clone = true
	c.w.Samples = append([]site.Sample(nil), h.w.Samples...)
	c.w.Awaiting = append([]site.Awaiting(nil), h.w.Awaiting...)
	c.s.Commands = append([]Commanded(nil), h.s.Commands...)
	c.hold(sec+1, grid, draw, cmdW, allowanceW)
	if c.s.SpellSince != h.s.SpellSince {
		h.t.Fatalf("at +%d s, with nothing new measured: spell from %v, after +%d s from %v; want it settled",
			sec+1, c.s.SpellSince, sec, h.s.SpellSince)
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3: a running load with no measurement
// of its own draw before a site measurement is never held at its floor on
// the lowest plausible count alone. A load commanded at 2000 W on 2200 W of
// surplus has its first site measurement, at +0 s, with no load reading
// before it: its meter reports 1 s after each site measurement, and each
// decision comes with that reading. The low end counts the load at -50 W, the
// bottom of its plausible range, 150 W of surplus; the high end at its 2000 W
// reading after, 2200 W. Surplus sustains the floor at the high end on every
// tick, so no spell begins, where a judgement on the low end held the load at
// its floor from the first decision.
// REQ-FLOOR-HOLD-BOUND-001.C3, OBL-OBJECTIVE-001.C3
func TestFloorHoldCountsAnUnmeasuredLoadAtItsHighest(t *testing.T) {
	h := newHoldRig(t)
	h.s = State{}.Changed(h.cfg, h.at(-300), 0, 2000)
	for sec := 0; sec <= 30; sec += 5 {
		got, on := h.hold(sec+1, h.rd(2000-2200, sec), h.rd(2000, sec+1), 2000, 0)
		if sec == 0 {
			if x, _ := h.w.At(h.at(0)); x.Draw.LowW != -50 || x.Draw.HighW != 2000 {
				t.Fatalf("setup: the +0 s site measurement counts the load from %v W to %v W, want -50 W to 2000 W",
					x.Draw.LowW, x.Draw.HighW)
			}
		}
		if on || got != 2000 || !h.s.SpellSince.IsZero() {
			t.Fatalf("at +%d s, 2200 W of surplus under a load at 2000 W: %v W, hold %v, spell from %v; want no hold",
				sec, got, on, h.s.SpellSince)
		}
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3: site measurements from before a
// gap that broke the run never start or extend a spell, and a tick whose
// current run holds no site measurement makes no judgement. The site meter
// reports at +0 s and +5 s with 500 W of surplus under a load at its 1400 W
// floor, then falls silent: from +20 s the 15 s gap has ended the run. When
// it reports again, at +25 s, surplus is 2200 W.
//   - start: at +0 s and +5 s a guaranteed draw of the floor holds the load
//     there, so no spell applies; it ends before +20 s. Neither the empty run
//     at +20 s nor the +25 s measurement, the only one of the new run, starts
//     a spell, where the recent mean over the whole window, 500 W at +20 s and
//     1066 W at +25 s, would have.
//   - extend: with no guaranteed draw a spell begins at +0 s; it carries on
//     through the empty run at +20 s, and ends at +25 s on the new run's
//     2200 W, where the mean across the gap would have kept it going.
//   - time runs on: with a 20 s time bound, the spell that began at +0 s
//     stops the load at +20 s, on the empty run's tick: no judgement then
//     neither ends nor restarts it.
//
// REQ-FLOOR-HOLD-BOUND-001.C3, REQ-SUSTAINED-SURPLUS-001.C2
func TestFloorHoldJudgesOnlyTheCurrentRun(t *testing.T) {
	type want struct {
		w  float64
		on bool
	}
	for _, c := range []struct {
		name      string
		holdTime  time.Duration
		allowance func(sec int) float64
		want      map[int]want // by tick; ticks past the last are not run
	}{
		{"start", 0, func(sec int) float64 {
			if sec < 20 {
				return 1400
			}
			return 0
		}, map[int]want{0: {1400, false}, 5: {1400, false}, 10: {1400, false}, 15: {1400, false}, 20: {1400, false}, 25: {1400, false}}},
		{"extend", 0, func(int) float64 { return 0 },
			map[int]want{0: {1400, true}, 5: {1400, true}, 10: {1400, true}, 15: {1400, true}, 20: {1400, true}, 25: {1400, false}}},
		{"time runs on", 20 * time.Second, func(int) float64 { return 0 },
			map[int]want{0: {1400, true}, 5: {1400, true}, 10: {1400, true}, 15: {1400, true}, 20: {0, true}}},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHoldRig(t)
			if c.holdTime > 0 {
				h.cfg.FloorHoldTime = c.holdTime
			}
			h.s = State{}.Changed(h.cfg, h.at(-300), 0, h.cfg.FloorW)
			grid := h.rd(1400-500, 0)
			for sec := 0; sec <= 25; sec += 5 {
				wt, ok := c.want[sec]
				if !ok {
					break
				}
				switch sec {
				case 5:
					grid = h.rd(1400-500, 5)
				case 25:
					grid = h.rd(1400-2200, 25)
				}
				got, on := h.hold(sec, grid, h.rd(1400, sec), h.cfg.FloorW, c.allowance(sec))
				if sec == 20 && h.run.Active() {
					t.Fatalf("setup: the run survives the 15 s gap at +20 s")
				}
				if got != wt.w || on != wt.on {
					t.Fatalf("at +%d s: %v W, hold %v; want %v W, hold %v", sec, got, on, wt.w, wt.on)
				}
				if c.name == "extend" && sec <= 20 && h.s.SpellSince != h.at(0) {
					t.Fatalf("at +%d s: spell from %s, want from +0 s", sec, h.s.SpellSince.Sub(coretest.T0))
				}
			}
		})
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3: site measurements still waiting for
// the load's next measurement count in the judgement, at their range as it
// stands at the decision. The site meter reports every 20 s, longer than the
// 12 s gap a run survives, and the load's meter 1 s before each site
// measurement, so every site measurement waits for the load's next reading
// until its run has ended, and the run never holds a paired one. With 500 W
// of surplus under a load at 2000 W, the spell still begins at the first
// site measurement, counting the load at its 2000 W reading before it, and
// the load is stopped at the 1 min time bound, where a judgement on paired
// site measurements alone would leave it at its floor, importing, with no
// spell to bound it.
// REQ-FLOOR-HOLD-BOUND-001.C3, REQ-FLOOR-HOLD-BOUND-001.C1
func TestFloorHoldJudgesSiteMeasurementsAwaitingTheLoad(t *testing.T) {
	h := newHoldRig(t)
	h.cfg.FloorHoldTime = time.Minute
	h.s = State{}.Changed(h.cfg, h.at(-300), 0, 2000)
	var grid, draw site.Reading
	for sec := 0; sec <= 60; sec += 5 {
		if sec%20 == 0 {
			grid, draw = h.rd(2000-500, sec), h.rd(2000, sec-1)
		}
		got, on := h.hold(sec, grid, draw, 2000, 0)
		if n := len(h.w.Evidence().Samples); n != 0 {
			t.Fatalf("setup: at +%d s the run holds %d paired site measurements, want none", sec, n)
		}
		wantW := 1400.0
		if sec == 60 {
			wantW = 0
		}
		if !on || got != wantW || h.s.SpellSince != h.at(0) {
			t.Fatalf("at +%d s, 500 W of surplus under a load at 2000 W: %v W, hold %v, spell from %v; want %v W held from +0 s",
				sec, got, on, h.s.SpellSince, wantW)
		}
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3: site measurements taken while a
// change was taking effect count in the judgement, at the commands in force.
// A load at its 1400 W floor is raised to 2000 W at -2 s; the +0 s site
// measurement, inside the 10 s response time, shows 2200 W of import with the
// load still read at 1400 W just before and after it. The commands in force
// count it at 2000 W, 2000 W less 2200 W of import: no surplus at all. A spell
// begins on it, as one would on the low end, so the mid-change measurement is
// neither left out (no judgement, no spell) nor counted by its readings
// alone. A second load, with surplus of 1600 W at its 2000 W command but
// 1000 W at its 1400 W readings, is not held: the commands in force carry
// it, where its readings alone would hold it at its floor.
// REQ-FLOOR-HOLD-BOUND-001.C3, OBL-OBJECTIVE-001.C3
func TestFloorHoldCountsAMidChangeMeasurementAtTheCommandsInForce(t *testing.T) {
	for _, c := range []struct {
		name  string
		gridW float64
		on    bool
	}{
		{"import", 2200, true},
		{"surplus at the commands in force", 400, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			h := newHoldRig(t)
			h.s = State{}.Changed(h.cfg, h.at(-300), 0, h.cfg.FloorW)
			h.s = h.s.Changed(h.cfg, h.at(-2), h.cfg.FloorW, 2000)
			// The load's reading at -1 s, seen with a site measurement 40 s
			// old, which a run started at +0 s leaves out. Its 2000 W of
			// export clearly covers the floor, so no spell is in force before
			// the +0 s measurement is judged.
			h.hold(-1, h.rd(-2000, -40), h.rd(1400, -1), 2000, 0)
			if !h.s.SpellSince.IsZero() {
				t.Fatalf("setup: a spell from %s before the +0 s site measurement", h.s.SpellSince.Sub(coretest.T0))
			}
			got, on := h.hold(1, h.rd(c.gridW, 0), h.rd(1400, 1), 2000, 0)
			if e := h.w.Evidence().Provisional(); len(e.Samples) != 1 {
				t.Fatalf("setup: the run holds %d site measurements, want the +0 s one alone", len(e.Samples))
			}
			x, ok := h.w.At(h.at(0))
			if !ok || !x.MidChange || x.Draw.HighW != 2000 || x.Draw.LowW != 1400 {
				t.Fatalf("setup: the +0 s site measurement %+v (found %v), want mid-change, from 1400 W to 2000 W", x, ok)
			}
			if on != c.on {
				t.Fatalf("on %v W of grid draw mid-change: %v W, hold %v; want hold %v", c.gridW, got, on, c.on)
			}
			if c.on && h.s.SpellSince != h.at(1) {
				t.Fatalf("on %v W of grid draw mid-change: spell from %s, want begun on it, at +1 s", c.gridW, h.s.SpellSince.Sub(coretest.T0))
			}
		})
	}
}

// spellAt asserts the spell's start after a tick at sec, zero for none.
func (h *holdRig) spellAt(sec int, want time.Time) {
	h.t.Helper()
	if h.s.SpellSince != want {
		h.t.Fatalf("at +%d s: spell from %v, want from %v", sec, h.s.SpellSince, want)
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3: the hold's own cut never ends its
// spell. A load commanded and drawing 2000 W, with the site importing 1000 W
// at +0 s, begins a spell at +1 s, and the hold cuts it to its 1400 W floor
// then. The +5 s site measurement, inside the cut's 10 s response time, shows
// 0 W with the load read at 1400 W either side: at the high end, the 2000 W
// command the hold has just removed, it shows 2000 W of surplus; at the low
// end, the load's 1400 W readings, 1300 W after the export margin, short of
// the floor. The spell runs on from +1 s, where an end on the high end would
// restart its time and import at zero after the response time.
// REQ-FLOOR-HOLD-BOUND-001.C1, REQ-FLOOR-HOLD-BOUND-001.C2
func TestFloorHoldsOwnCutNeverEndsItsSpell(t *testing.T) {
	h := newHoldRig(t)
	h.s = State{}.Changed(h.cfg, h.at(-300), 0, 2000)
	got, on := h.hold(1, h.rd(1000, 0), h.rd(2000, 1), 2000, 0)
	if !on || got != 1400 {
		t.Fatalf("setup: at +1 s, 1000 W of import under a load at 2000 W: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(1, h.at(1))
	h.s = h.s.Changed(h.cfg, h.at(1), 2000, 1400)
	h.hold(4, h.rd(1000, 0), h.rd(1400, 4), 1400, 0)
	for sec := 6; sec <= 26; sec += 5 {
		got, on := h.hold(sec, h.rd(0, sec-1), h.rd(1400, sec), 1400, 0)
		if sec == 6 {
			if x, _ := h.w.At(h.at(5)); !x.MidChange || x.Draw.LowW != 1400 || x.Draw.HighW != 2000 {
				t.Fatalf("setup: the +5 s site measurement %+v, want mid-change, from 1400 W to 2000 W", x)
			}
		}
		if !on || got != 1400 {
			t.Fatalf("at +%d s, 1300 W of surplus under the floor: %v W, hold %v; want 1400 W held", sec, got, on)
		}
		h.spellAt(sec, h.at(1))
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3: a reading from before a reduction
// never ends a spell, outside the change as well as inside it. A load
// commanded and drawing 2000 W, with the site importing 1000 W, begins a spell
// at +0 s, and the hold cuts it to its 1400 W floor then. Its usual excess is
// unknown, so its 2000 W reading is not capped at the cut. The +12 s site
// measurement, past the 10 s response time, shows 0 W and waits for the
// load's next reading, its last the +0 s 2000 W one: counted at that reading
// it shows 2000 W of surplus, and a mean over it, 1500 W less the margin,
// would end the spell. It waits, so it does not count toward an end; at
// +13 s the load reads 1400 W after it, pairing it at 1400 W, and the mean,
// 1200 W, still falls short.
// REQ-FLOOR-HOLD-BOUND-001.C1, REQ-FLOOR-HOLD-BOUND-001.C2
func TestFloorHoldReadingBeforeItsCutNeverEndsItsSpell(t *testing.T) {
	h := newHoldRig(t)
	h.s = State{}.Changed(h.cfg, h.at(-300), 0, 2000)
	h.hold(0, h.rd(1000, 0), h.rd(2000, 0), 2000, 0)
	h.spellAt(0, h.at(0))
	h.s = h.s.Changed(h.cfg, h.at(0), 2000, 1400)
	got, on := h.hold(12, h.rd(0, 12), h.rd(2000, 0), 1400, 0)
	if len(h.w.Awaiting) != 1 {
		t.Fatalf("setup: at +12 s %d site measurements await the load, want the +12 s one", len(h.w.Awaiting))
	}
	if a := h.w.Awaiting[0]; a.MidChange || a.Draw.LowW != 2000 || a.Draw.HighW != 2000 {
		t.Fatalf("setup: the +12 s site measurement %+v, want settled, from 2000 W to 2000 W", a.Sample)
	}
	if !on || got != 1400 {
		t.Fatalf("at +12 s: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(12, h.at(0))
	got, on = h.hold(13, h.rd(0, 12), h.rd(1400, 13), 1400, 0)
	if x, _ := h.w.At(h.at(12)); len(h.w.Awaiting) != 0 || x.Draw.LowW != 1400 {
		t.Fatalf("setup: at +13 s the +12 s site measurement %+v, want paired at 1400 W", x)
	}
	if !on || got != 1400 {
		t.Fatalf("at +13 s: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(13, h.at(0))
}

// REQ-FLOOR-HOLD-BOUND-001.C3: with no site measurement of the
// current run paired with the load's measurement after it, a spell does not
// end. A spell begins at +0 s on 1000 W of import under a load at 2000 W, and
// the hold cuts it to its 1400 W floor then. The site meter falls silent for
// 15 s, longer than the 12 s gap a run survives; its +15 s measurement, the
// only one of the new run, shows 0 W and waits for the load's next reading,
// its last the +0 s 2000 W one from before the cut. Counted there it shows
// 2000 W of surplus, but it waits, and nothing in the run is paired, so the
// spell runs on; at +16 s the load reads 1400 W after it, and 1300 W of
// surplus falls short of the floor.
// REQ-FLOOR-HOLD-BOUND-001.C1, REQ-FLOOR-HOLD-BOUND-001.C2, REQ-SUSTAINED-SURPLUS-001.C2
func TestFloorHoldNeverEndsWithNothingPaired(t *testing.T) {
	h := newHoldRig(t)
	h.s = State{}.Changed(h.cfg, h.at(-300), 0, 2000)
	h.hold(0, h.rd(1000, 0), h.rd(2000, 0), 2000, 0)
	h.spellAt(0, h.at(0))
	h.s = h.s.Changed(h.cfg, h.at(0), 2000, 1400)
	got, on := h.hold(15, h.rd(0, 15), h.rd(2000, 0), 1400, 0)
	if e := h.w.Evidence(); len(e.Samples) != 0 || len(e.Awaiting) != 1 || e.Awaiting[0].W != 2000 {
		t.Fatalf("setup: at +15 s the run holds %d paired and %d awaiting site measurements, want the +15 s one awaiting at 2000 W",
			len(e.Samples), len(e.Awaiting))
	}
	if !on || got != 1400 {
		t.Fatalf("at +15 s: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(15, h.at(0))
	got, on = h.hold(16, h.rd(0, 15), h.rd(1400, 16), 1400, 0)
	if !on || got != 1400 {
		t.Fatalf("at +16 s: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(16, h.at(0))
}

// REQ-FLOOR-HOLD-BOUND-001.C3: a site measurement still waiting
// for the load blocks a spell's end, and ends it only once paired. A load at
// its 1400 W floor, with 1000 W of import at +0 s, begins a spell. The +5 s
// site measurement, 3000 W of export, pairs at +9 s; the +10 s one, 500 W of
// import, then waits, its load reading the +9 s 1400 W one before it. The
// paired mean, 2400 W, sustains the floor, but the waiting one, 900 W, falls
// short: the spell runs on. At +12 s the load reads 1400 W after it, and the
// mean over all three, 1900 W, ends the spell.
// REQ-FLOOR-HOLD-BOUND-001.C3
func TestFloorHoldEndBlockedByAWaitingMeasurement(t *testing.T) {
	h := newHoldRig(t)
	h.s = State{}.Changed(h.cfg, h.at(-300), 0, h.cfg.FloorW)
	h.hold(0, h.rd(1000, 0), h.rd(1400, 0), 1400, 0)
	h.spellAt(0, h.at(0))
	h.hold(5, h.rd(-3000, 5), h.rd(1400, 4), 1400, 0)
	h.spellAt(5, h.at(0))
	got, on := h.hold(11, h.rd(500, 10), h.rd(1400, 9), 1400, 0)
	if e := h.w.Evidence(); len(e.Samples) != 2 || len(e.Awaiting) != 1 || e.Awaiting[0].W != 900 {
		t.Fatalf("setup: at +11 s the run holds %d paired and %d awaiting site measurements, want two paired and the +10 s one awaiting at 900 W",
			len(e.Samples), len(e.Awaiting))
	}
	if !on || got != 1400 {
		t.Fatalf("at +11 s: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(11, h.at(0))
	got, on = h.hold(12, h.rd(500, 10), h.rd(1400, 12), 1400, 0)
	if on || got != 1400 {
		t.Fatalf("at +12 s: %v W, hold %v; want 1400 W, no hold", got, on)
	}
	h.spellAt(12, time.Time{})
}

// REQ-FLOOR-HOLD-BOUND-001.C3: a spell that ends never starts
// again, nor one that starts ends, on a later tick with nothing new measured.
// A load commanded and drawing 2000 W, its usual excess known at 0 W, has
// 1000 W of import at +0 s: a spell begins, and the hold cuts the load to its
// 1400 W floor then. At +5 s, inside the cut's 10 s response time, the site
// reads 0 W with the load still at 2000 W: the paired mean, 1500 W, ends the
// spell, and +6 s, with the same readings, leaves it ended. The +12 s site
// measurement, 0 W, waits for the load's next reading, its last the +5 s
// 2000 W one from before the cut took effect: its range is crossed, the
// uncapped 2000 W reading at its low end and the cut's 1400 W at its high
// end. Counted at its high end, the mean over the span, 1466 W, falls short
// and a spell begins at +12 s; the end counts it at the lower of the two,
// 1400 W, which falls short too, so the spell runs on from +12 s through
// ticks that measure nothing new, where counting it at its 2000 W low end
// ended the spell at +13 s and restarted it at +14 s.
// REQ-FLOOR-HOLD-BOUND-001.C1, REQ-FLOOR-HOLD-BOUND-001.C2
func TestFloorHoldEndedSpellNeverRestartsOnNothingNew(t *testing.T) {
	h := newHoldRig(t)
	h.s = State{}.Changed(h.cfg, h.at(-300), 0, 2000)
	h.s = h.s.Observe(h.cfg, 2000, h.rd(2000, 0), true, true, h.at(0))
	if !h.s.ExcessKnown || h.s.ExcessW != 0 {
		t.Fatalf("setup: usual excess %v W, known %v; want 0 W known", h.s.ExcessW, h.s.ExcessKnown)
	}
	h.hold(0, h.rd(1000, 0), h.rd(2000, 0), 2000, 0)
	h.spellAt(0, h.at(0))
	h.s = h.s.Changed(h.cfg, h.at(0), 2000, 1400)
	if c := h.s.Commanded(h.cfg, h.at(12)); c.CapW != 1400 {
		t.Fatalf("setup: at +12 s the commands cap a reading before the cut at %v W, want 1400 W", c.CapW)
	}
	h.hold(5, h.rd(0, 5), h.rd(2000, 5), 1400, 0)
	h.spellAt(5, time.Time{})
	h.hold(6, h.rd(0, 5), h.rd(2000, 5), 1400, 0)
	h.spellAt(6, time.Time{})
	got, on := h.hold(12, h.rd(0, 12), h.rd(2000, 5), 1400, 0)
	if len(h.w.Awaiting) != 1 {
		t.Fatalf("setup: at +12 s %d site measurements await the load, want the +12 s one", len(h.w.Awaiting))
	}
	if a := h.w.Awaiting[0]; a.Draw.LowW != 2000 || a.Draw.HighW != 1400 {
		t.Fatalf("setup: the +12 s site measurement %+v, want crossed, low end 2000 W, high end 1400 W", a.Sample)
	}
	if !on || got != 1400 {
		t.Fatalf("at +12 s: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(12, h.at(12))
	for sec := 13; sec <= 20; sec++ {
		got, on := h.hold(sec, h.rd(0, 12), h.rd(2000, 5), 1400, 0)
		if !on || got != 1400 {
			t.Fatalf("at +%d s, nothing new measured: %v W, hold %v; want 1400 W held", sec, got, on)
		}
		h.spellAt(sec, h.at(12))
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3: a spell's start and end read the
// same site measurements, those of the run within the smoothing span of its
// newest, waiting ones included. A load at its 1400 W floor, settled, begins a
// spell at -10 s on 5000 W of import. Its meter reads at +4 s and next at
// +26 s. The site shows 3500 W of surplus at +0 s, 1400 W from +5 s to +25 s
// and 1500 W at +30 s and +35 s; the 1400 W ones wait and block an end until
// the +26 s reading, which the +36 s tick brings with the +35 s measurement,
// pairs them, leaving +30 s and +35 s waiting. The 30 s span back from +35 s
// holds the paired +5 s to +25 s ones, whose mean, 1400 W, falls short of the
// floor and the 100 W export margin: the spell runs on, at +36 s and at +37 s
// with nothing new. An end over a span anchored on the newest paired one,
// +25 s, took in the 3500 W at +0 s, ended the spell on a 1750 W mean, and the
// start's span, 1428 W, began it again a tick later.
// REQ-FLOOR-HOLD-BOUND-001.C1, REQ-FLOOR-HOLD-BOUND-001.C2, REQ-FLOOR-HOLD-BOUND-001.C3
func TestFloorHoldStartAndEndReadOneSpan(t *testing.T) {
	h := newHoldRig(t)
	h.s = State{}.Changed(h.cfg, h.at(-300), 0, h.cfg.FloorW)
	h.hold(-10, h.rd(5000, -10), h.rd(1400, -11), 1400, 0)
	h.spellAt(-10, h.at(-10))
	grid := func(surplusW float64, sec int) site.Reading { return h.rd(1400-surplusW, sec) }
	h.hold(0, grid(3500, 0), h.rd(1400, -11), 1400, 0)
	for sec := 5; sec <= 25; sec += 5 {
		h.hold(sec, grid(1400, sec), h.rd(1400, 4), 1400, 0)
		h.spellAt(sec, h.at(-10))
	}
	h.hold(31, grid(1500, 30), h.rd(1400, 4), 1400, 0)
	h.spellAt(31, h.at(-10))
	got, on := h.hold(36, grid(1500, 35), h.rd(1400, 26), 1400, 0)
	e := h.w.Evidence()
	if len(e.Awaiting) != 2 || !e.Awaiting[0].At.Equal(h.at(30)) || !e.Awaiting[1].At.Equal(h.at(35)) {
		t.Fatalf("setup: at +36 s %d site measurements await the load, want +30 s and +35 s", len(e.Awaiting))
	}
	if x, ok := h.w.At(h.at(25)); !ok || x.W != 1400 {
		t.Fatalf("setup: at +36 s the +25 s site measurement %+v, want paired at 1400 W", x)
	}
	if !on || got != 1400 {
		t.Fatalf("at +36 s: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(36, h.at(-10))
	got, on = h.hold(37, grid(1500, 35), h.rd(1400, 26), 1400, 0)
	if !on || got != 1400 {
		t.Fatalf("at +37 s, nothing new measured: %v W, hold %v; want 1400 W held", got, on)
	}
	h.spellAt(37, h.at(-10))
}

// REQ-FLOOR-HOLD-BOUND-001.C3: at no site measurement does the
// end count the load higher than the start does: the start counts it at the
// high end of its range, the end at the lower of its two ends, which a
// waiting site measurement's can cross.
func TestFloorFiguresEndNeverAboveStart(t *testing.T) {
	for _, c := range []struct {
		name               string
		x                  site.Sample
		wantStart, wantEnd float64
	}{
		{"paired", site.Sample{GridW: 0, Draw: site.Range{LowW: 1400, HighW: 1400}}, 1400, 1400},
		{"paired across a reduction", site.Sample{GridW: 500, Draw: site.Range{LowW: 1400, HighW: 2000}}, 1500, 900},
		{"waiting, ends crossed", site.Sample{GridW: 0, Draw: site.Range{LowW: 2000, HighW: 1400}}, 1400, 1400},
		{"mid-change", site.Sample{GridW: 0, MidChange: true, Draw: site.Range{LowW: 1400, HighW: 2000}}, 2000, 1400},
		{"unmeasured", site.Sample{GridW: -200, Draw: site.Range{LowW: -50, HighW: 2000}}, 2200, 150},
	} {
		t.Run(c.name, func(t *testing.T) {
			startW, endW := FloorFigures(c.x)
			if startW != c.wantStart || endW != c.wantEnd || endW > startW {
				t.Fatalf("floorFigures(%+v) = %v, %v; want %v, %v, the end never above the start",
					c.x, startW, endW, c.wantStart, c.wantEnd)
			}
		})
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C2: once a spell runs the time bound applies
// whatever other loads are counted to give: their spare, which covers all the
// import here, comes out of the energy tally only.
func TestAFloorHoldsTimeBoundWaitsOnNoOtherLoad(t *testing.T) {
	for _, x := range []struct {
		name  string
		spare float64
		sec   int
		stops bool
	}{
		{"positive: another's spare covers, at the time bound", 2000, 601, true},
		{"near-miss: within the bound", 2000, 590, false},
	} {
		t.Run(x.name, func(t *testing.T) {
			h := newHoldRig(t)
			h.shed = Share{Set: true, Others: []Peer{{LevelW: 3400, SpareW: x.spare, FloorW: 1400}}}
			var got float64
			for sec := 0; sec <= x.sec; sec++ {
				got, _ = h.hold(sec, h.rd(100, sec), h.rd(1400, sec), 1400, 0)
			}
			if (got == 0) != x.stops {
				t.Errorf("at +%d s the hold gives %v W, want stopped %v", x.sec, got, x.stops)
			}
		})
	}
}

// REQ-FLOOR-HOLD-BOUND-001.C3,
// DEC-ALLOCATE-FEASIBLE-SETS-ONE-CHANGE-AT-A-TIME: surplus counts what gives
// way before the load, so that covering the floor there is no spell, and one
// watt short there is; re-ticking changes neither (hold checks it every tick).
func TestPowerThatGivesWayFirstCountsTowardsTheFloor(t *testing.T) {
	for _, c := range []struct {
		name  string
		yield float64
		on    bool
	}{{"boundary: exactly covering", 200, false}, {"boundary: one watt short", 199, true}} {
		h := newHoldRig(t)
		// The load draws 1400 W with 100 W imported: 1300 W of surplus
		// against a 1400 W floor and a 100 W margin.
		h.shed = Share{Set: true, YieldW: c.yield}
		var got float64
		var on bool
		for sec := 0; sec <= 60; sec += 5 {
			got, on = h.hold(sec, h.rd(100, sec), h.rd(1400, sec), 2000, 0)
		}
		want := 2000.0
		if c.on {
			want = h.cfg.FloorW
		}
		if on != c.on || got != want {
			t.Errorf("%s: held %v at %v W, want held %v at %v W", c.name, on, got, c.on, want)
		}
	}
}
