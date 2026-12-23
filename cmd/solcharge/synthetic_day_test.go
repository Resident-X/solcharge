package main

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/broker"
	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/core/protect"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/ha"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/realdays"
	"github.com/Resident-X/solcharge/internal/simsite"
)

// The synthetic day: the artefact's own simulated day, recorded as the
// readings it took in, the commands it sent and its energy totals, kept as a
// golden file beside the release tests. The predecessor comparison replays
// that file in the oracle's tests (internal/oracle), so the release tests never
// reach the predecessor (DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS,
// DEC-ACCOUNTING-REPLAY-ADMITTED-BY-ORACLE-GUARD).

var updateSyntheticDay = flag.Bool("update-synthetic-day", false, "rewrite the synthetic day's golden recording from the day this build plays")

// syntheticDayFile is the golden recording of the short day, and the full day
// one beside it.
const (
	syntheticDayFile     = "testdata/synthetic/day.jsonl"
	syntheticFullDayFile = "testdata/synthetic/full_day.jsonl"
)

// syntheticShortDay is the short day the recording is made from: the
// accounting short day.
func syntheticShortDay() relDay { return accountingShortDay() }

var (
	syntheticDayOnce sync.Once
	syntheticDayPlay *playedDay
)

// sharedSyntheticDay is the short day played exactly once for the tests that
// judge its recording.
func sharedSyntheticDay(t *testing.T) *playedDay {
	t.Helper()
	// Each play is its own subtest: the rig puts back the process's drivers
	// when its test ends, so a later play wraps the real driver, not the last
	// play's.
	syntheticDayOnce.Do(func() {
		t.Run("play", func(t *testing.T) {
			// The home-automation view is captured on the broker link the
			// artefact publishes it over.
			was := connect
			t.Cleanup(func() { connect = was })
			connect = func(o broker.Options, handle func(broker.Message)) (closer, error) {
				l, err := was(o, handle)
				if err != nil {
					return l, err
				}
				clk, _ := runClock()
				return &viewTap{closer: l, out: &syntheticView, clk: clk}, nil
			}
			syntheticDayPlay = playReleaseDay(t, syntheticShortDay())
		})
	})
	if syntheticDayPlay == nil {
		t.Fatal("the synthetic day was not played")
	}
	p, r := *syntheticDayPlay, *syntheticDayPlay.r
	r.t = t
	p.r = &r
	return &p
}

func recordedAt(t time.Time) *time.Time {
	if t.IsZero() {
		return nil
	}
	return &t
}

// recordDay is the played day as a recording: each decision with the readings
// it rested on and the command sent, a restart marker on the first decision of
// the second run, and the energy totals at the end of each run.
func recordDay(p *playedDay) realdays.SyntheticDay {
	tu, st := p.inst.Tuning(), p.inst.Site()
	d := realdays.SyntheticDay{Tuning: realdays.DayTuning{
		GridFreshness: st.Grid.Freshness, DrawFreshness: p.inst.Load(0).Draw.Freshness,
		SmoothWindow: tu.SmoothWindow, MaxGap: tu.MaxGap, ExportMarginW: tu.ExportMarginW, HysteresisA: tu.HysteresisA,
		StartTime: tu.StartTime, EvidencePerA: tu.EvidencePerA, EvidenceMin: tu.EvidenceMin, EvidenceFull: tu.EvidenceFull,
		FloorHoldImportWh: tu.FloorHoldImportWh, FloorHoldTime: tu.FloorHoldTime, MinOffHold: tu.MinOffHold,
		DecisionBound: tu.DecisionBound, FloorW: relFloorW, MaxW: relMaxW, VoltageV: 230,
	}}
	totals := func(l core.Ledger) *realdays.DayTotals {
		t := l.Loads[accountingLoadName].Total
		s := p.start.Loads[accountingLoadName].Total
		return &realdays.DayTotals{SolarWh: t.SolarWh - s.SolarWh,
			ImportWh: t.IntendedWh + t.UnintendedWh - s.IntendedWh - s.UnintendedWh, EnergyWh: t.Sum() - s.Sum()}
	}
	for i, tap := range []*relTap{p.tap1, p.tap2} {
		got := p.r.replay(p.inst, tap.events(), p.sec)
		for j, g := range got {
			running := map[protect.Found]string{protect.Unknown: "unknown", protect.Running: "running", protect.Stopped: "stopped"}[g.rep.RunState]
			c := g.sent.Command()
			tick := realdays.DayTick{At: g.at, GridW: g.grid.Value, GridReceived: recordedAt(g.grid.Received),
				DrawW: g.rep.Draw.Value, DrawReceived: recordedAt(g.rep.Draw.Received), Available: g.rep.Available, Running: running,
				Link: recordedAt(g.rep.Link), FailSafe: g.rep.FailSafeConfirmed(), Restart: i == 1 && j == 0,
				CommandW: c.W, Keep: c.Kind == load.Keep, None: c.Kind == load.None,
				Binding: string(g.sent.Binding()), Reason: string(g.sent.Reason())}
			if j == len(got)-1 {
				tick.Totals = totals([]core.Ledger{p.mid, p.end}[i])
			}
			d.Ticks = append(d.Ticks, tick)
		}
	}
	return d
}

// checkGolden judges a played day against its golden recording, or rewrites
// the recording under -update-synthetic-day. A difference names the first
// differing tick.
func checkGolden(t *testing.T, file string, played realdays.SyntheticDay) {
	t.Helper()
	if *updateSyntheticDay {
		var b bytes.Buffer
		if err := realdays.WriteSyntheticDay(&b, played); err != nil {
			t.Fatal(err)
		}
		if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, b.Bytes(), 0o644); err != nil {
			t.Fatal(err)
		}
		return
	}
	f, err := os.Open(file)
	if err != nil {
		t.Fatalf("the golden recording cannot be read (write it with -update-synthetic-day): %v", err)
	}
	defer func() { _ = f.Close() }()
	want, err := realdays.ReadSyntheticDay(f)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	if diff := realdays.FirstDifference(want, played); diff != "" {
		t.Errorf("the day this build plays differs from %s at %s (rewrite it with -update-synthetic-day if the change is meant)", file, diff)
	}
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS:
// the short day, in the fast suite, is recorded from the day this build
// plays and equals the golden recording tick for tick; a second play of the
// same build gives the identical recording (positive); the recording holds
// the restart and the energy totals the comparison needs, and nothing but
// readings, times and totals.
func TestSyntheticDayIsRecordedReproducibly(t *testing.T) {
	first := recordDay(sharedSyntheticDay(t))
	var restarts, totals int
	for _, k := range first.Ticks {
		if k.Restart {
			restarts++
		}
		if k.Totals != nil {
			totals++
		}
	}
	if restarts != 1 || totals != 2 || first.Ticks[len(first.Ticks)-1].Totals == nil {
		t.Errorf("the recording holds %d restart markers and %d totals, want one and two (the last tick's among them)", restarts, totals)
	}
	var b bytes.Buffer
	if err := realdays.WriteSyntheticDay(&b, first); err != nil {
		t.Fatal(err)
	}
	for _, real := range []string{"broker.example", "wallbox", "password", "@"} {
		if strings.Contains(b.String(), real) {
			t.Errorf("the recording holds %q", real)
		}
	}
	if *updateSyntheticDay {
		checkGolden(t, syntheticDayFile, first)
		return
	}
	checkGolden(t, syntheticDayFile, first)
	var second realdays.SyntheticDay
	t.Run("second play", func(t *testing.T) { second = recordDay(playReleaseDay(t, syntheticShortDay())) })
	if diff := realdays.FirstDifference(first, second); diff != "" {
		t.Errorf("two plays of the same build give different recordings, first at %s", diff)
	}
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS:
// a build whose day differs from the golden recording by one command, one step
// of the load's resolution, fails and names the first differing tick (near-miss).
func TestSyntheticDayOneCommandOffFailsNamingTheTick(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	played := recordDay(sharedSyntheticDay(t))
	moved := played
	moved.Ticks = append([]realdays.DayTick(nil), played.Ticks...)
	n := -1
	for i, k := range moved.Ticks {
		if k.CommandW > relFloorW && !k.Keep && !k.None {
			n = i
			break
		}
	}
	if n < 0 {
		t.Fatal("the day sent no command above the floor")
	}
	moved.Ticks[n].CommandW -= 0.5 * 230
	diff := realdays.FirstDifference(played, moved)
	if !strings.HasPrefix(diff, "tick "+strconv.Itoa(n+1)+" at "+played.Ticks[n].At.UTC().Format(time.RFC3339Nano)) {
		t.Errorf("a command one step off was named %q, want tick %d", diff, n+1)
	}
}

// PER-MAINTAINER-001.C2, DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY: the full day, slow, is
// recorded from the day this build plays and equals its golden recording.
func TestSyntheticFullDayIsRecordedReproducibly(t *testing.T) {
	if inOwnProcess(t) {
		return
	}
	if testing.Short() {
		t.Skip("slow: a full scripted day in virtual time over real links; runs in the daily full run and on demand")
	}
	p := playReleaseDay(t, fullDay())
	checkGolden(t, syntheticFullDayFile, recordDay(p))
	// The recording is the day played, so the played day is what the
	// predecessor's accounting is compared with; rewriting the golden file
	// cannot hide a disagreement.
	checkAgreesWithPredecessor(t, p, accountedDay(t, p))
}

// DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS, DEC-ACCOUNTING-REPLAY-ADMITTED-BY-ORACLE-GUARD: the
// short day's energy totals, the day the recording is made from, agree with the
// predecessor's accounting of the same readings within the one tolerance.
func TestSyntheticDayTotalsAgreeWithThePredecessor(t *testing.T) {
	p := sharedSyntheticDay(t)
	checkAgreesWithPredecessor(t, p, accountedDay(t, p))
}

// viewTap records each message the artefact publishes to the home-automation
// system over its broker link, stamped with the virtual time it was published
// at. The rig holds the clock until the publisher's round is done, so the stamp
// is the decision's tick (PER-MAINTAINER-001.C2).
type viewTap struct {
	closer
	out *viewLog
	clk clock.Clock
}

// Subscribed is the wrapped link's own word on whether it is connected and
// subscribed, so the rig still counts the link while it is lost
// (PER-MAINTAINER-001.C2).
func (w *viewTap) Subscribed() bool {
	return w.closer.(interface{ Subscribed() bool }).Subscribed()
}

type viewMsg struct {
	at             time.Time
	topic, payload string
}

type viewLog struct {
	mu   sync.Mutex
	msgs []viewMsg
}

func (v *viewLog) all() []viewMsg {
	v.mu.Lock()
	defer v.mu.Unlock()
	return append([]viewMsg(nil), v.msgs...)
}

func (w *viewTap) Publish(topic string, payload []byte, retain bool, wait time.Duration) error {
	err := w.closer.Publish(topic, payload, retain, wait)
	if err == nil {
		w.out.mu.Lock()
		w.out.msgs = append(w.out.msgs, viewMsg{w.clk.Now(), topic, string(payload)})
		w.out.mu.Unlock()
	}
	return err
}

// syntheticView is the view the short day's play published.
var syntheticView viewLog

// viewOf is what the view shows of the charger over the played day, in
// order: the topic leaf, payload and tick of each message about the load.
func viewOf(t *testing.T, load string) []viewMsg {
	t.Helper()
	var out []viewMsg
	for _, m := range syntheticView.all() {
		if leaf, ok := strings.CutPrefix(m.topic, config.DefaultBaseTopic+"/load/"+load+"/"); ok {
			out = append(out, viewMsg{m.at, leaf, m.payload})
		}
	}
	if len(out) == 0 {
		t.Fatal("the day's play published no view of the load")
	}
	return out
}

// configuredDrawFreshness is the load's draw freshness limit as the
// installation configuration the day was played with gives it, not the limit
// the recording carries.
func configuredDrawFreshness(p *playedDay) time.Duration {
	return p.inst.Load(0).Draw.Freshness
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS,
// DEF-STALE-MEASUREMENT: at each tick the day recorded, the view the artefact
// published (the last message on each topic at that tick) agrees with the
// reading the tick rested on: the draw is online and published while its age
// is inside the freshness limit and withdrawn at the limit and beyond, and the
// load shows offline while its link is down. The day's ticks are sorted by the
// side of the limit they fall on, and each kind the day holds is asserted.
func TestSyntheticDayViewAgreesWithTheRecordedReadings(t *testing.T) {
	p := sharedSyntheticDay(t)
	played := recordDay(p)
	limit, step := configuredDrawFreshness(p), p.inst.Tuning().DecisionBound
	if played.Tuning.DrawFreshness != limit {
		t.Fatalf("the recording's draw freshness limit is %s, the configuration the day was played with gives %s", played.Tuning.DrawFreshness, limit)
	}
	view := viewOf(t, ha.Slug(p.inst.Load(0).Name))
	last := func(leaf string, at time.Time) (viewMsg, bool) {
		var got viewMsg
		ok := false
		for _, m := range view {
			if m.topic == leaf && !m.at.After(at) {
				got, ok = m, true
			}
		}
		return got, ok
	}
	kinds := map[string]int{}
	for _, k := range played.Ticks {
		fresh, okF := last("draw_w/freshness", k.At)
		avail, okA := last("availability", k.At)
		if !okF || !okA {
			continue // before the first publication
		}
		when := k.At.Format(time.RFC3339Nano)
		inside := k.DrawReceived != nil && k.At.Sub(*k.DrawReceived) < limit
		if want := map[bool]string{true: ha.Online, false: ha.Offline}[inside]; fresh.payload != want {
			t.Errorf("at %s the draw is fresh %v and the view shows freshness %q", when, inside, fresh.payload)
		}
		draw, hasDraw := last("draw_w", k.At)
		switch {
		case inside && (!hasDraw || draw.payload != strconv.FormatFloat(k.DrawW, 'f', 1, 64)):
			t.Errorf("at %s the draw is %.1f W and fresh, and the view's draw is %q", when, k.DrawW, draw.payload)
		case !inside && hasDraw && draw.at.Equal(k.At):
			t.Errorf("at %s the draw is past its limit and the view published a draw of %s W at that tick", when, draw.payload)
		}
		// The load shows online while its link is up and it has not been judged
		// lost: the recording holds the link's last report and the decision's
		// reason.
		up := k.Link != nil && k.Reason != string(load.ReasonLost)
		if want := map[bool]string{true: ha.Online, false: ha.Offline}[up]; avail.payload != want {
			t.Errorf("at %s the load's link is up %v and the view shows it %q", when, up, avail.payload)
		}
		switch {
		case k.DrawReceived == nil:
			kinds["no draw yet"]++
		default:
			age := k.At.Sub(*k.DrawReceived)
			switch {
			case age == limit:
				kinds["exactly at the limit"]++
			case age == limit-step:
				kinds["one tick inside the limit"]++
			case age == limit+step:
				kinds["one tick past the limit"]++
			case inside:
				kinds["inside the limit"]++
			default:
				kinds["past the limit"]++
			}
		}
		if k.Link == nil {
			kinds["link down"]++
		} else if !up {
			kinds["load lost"]++
		}
	}
	t.Logf("ticks checked on the captured view, by kind: %v", kinds)
	for _, kind := range []string{"inside the limit", "past the limit", "link down"} {
		if kinds[kind] == 0 {
			t.Errorf("the day has no tick with %s, so the view is not judged there", kind)
		}
	}
}

// capture is a broker link that records what the publisher says.
type capture struct {
	mu   sync.Mutex
	msgs map[string]string
	n    map[string]int
	// done is closed when the publisher has said it is online: its round is over.
	done chan struct{}
	once sync.Once
}

func (c *capture) Publish(topic string, payload []byte, _ bool, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs[topic] = string(payload)
	c.n[topic]++
	if topic == config.DefaultBaseTopic+"/status" && string(payload) == ha.Online {
		c.once.Do(func() { close(c.done) })
	}
	return nil
}

// viewAt is the view the publisher gives of one load, whose draw was received
// at received and whose link is up or down, when the day's decision at 'at'
// is observed: the draw's freshness and availability words, and whether the
// draw itself was published.
func viewAt(t *testing.T, name string, bounds site.Bounds, received, at time.Time, draw float64, linked bool) (drawFresh, avail string, published bool) {
	t.Helper()
	c := &capture{msgs: map[string]string{}, n: map[string]int{}, done: make(chan struct{})}
	p := ha.New(ha.Options{Clock: simsite.NewVirtual(at), Names: config.HomeAutomation{BaseTopic: config.DefaultBaseTopic,
		DiscoveryPrefix: config.DefaultDiscoveryPrefix, NodeID: config.DefaultNodeID}, Interval: time.Hour, Wait: time.Second})
	defer p.Close()
	slug := ha.Slug(name)
	in := site.Inputs{Grid: site.Reading{Value: 0, Received: at}}
	p.Attach(c)
	p.Observe(loop.Observation{At: at, Cfg: site.Config{Grid: site.Bounds{MaxAge: time.Hour, Min: -1e6, Max: 1e6}}, Real: in, Control: in,
		Loads: []loop.LoadView{{Name: name, Draw: site.Reading{Value: draw, Received: received}, Bounds: bounds, Linked: linked}}})
	select {
	case <-c.done: // the round's last message: nothing is waited on by time
	case <-time.After(30 * time.Second): // a guard against a hung test, not a wait
		t.Fatal("the publisher never finished its round")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	base := config.DefaultBaseTopic + "/load/" + slug + "/"
	return c.msgs[base+"draw_w/freshness"], c.msgs[base+"availability"], c.n[base+"draw_w"] > 0
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS,
// DEF-STALE-MEASUREMENT: the publisher's view of one draw at the limit of its
// freshness, which the played day is checked against tick by tick in
// TestSyntheticDayViewAgreesWithTheRecordedReadings and may not reach: a draw
// just inside the limit is published (boundary), exactly at it withdrawn
// (boundary), one tick past it withdrawn (near-miss) and a link-down tick shows
// the load offline. The played day has no tick exactly at the limit, one tick
// inside it or one tick past it (its stale ticks are further past), so those
// cases are held here, driven through the publisher; the day's own kinds are
// judged per tick by that test.
func TestSyntheticDayViewFollowsTheFreshnessLimitAtEachTick(t *testing.T) {
	p := sharedSyntheticDay(t)
	played := recordDay(p)
	name := p.inst.Load(0).Name
	limit := configuredDrawFreshness(p)
	if played.Tuning.DrawFreshness != limit {
		t.Fatalf("the recording's draw freshness limit is %s, the configuration the day was played with gives %s", played.Tuning.DrawFreshness, limit)
	}
	bounds := site.Bounds{MaxAge: limit, Min: -40, Max: 9000}
	step := p.inst.Tuning().DecisionBound

	var rec time.Time
	var w float64
	for _, k := range played.Ticks {
		if k.DrawReceived != nil && k.Available {
			rec, w = *k.DrawReceived, k.DrawW
			break
		}
	}
	for _, c := range []struct {
		name  string
		age   time.Duration
		fresh bool
	}{
		{"just inside the limit", limit - time.Nanosecond, true},
		{"exactly at the limit", limit, false},
		{"one tick past the limit", limit + step, false},
	} {
		drawFresh, _, published := viewAt(t, name, bounds, rec, rec.Add(c.age), w, true)
		if (drawFresh == ha.Online) != c.fresh || published != c.fresh {
			t.Errorf("%s: the view shows freshness %q and draw published %v, want fresh %v", c.name, drawFresh, published, c.fresh)
		}
	}
	if _, avail, _ := viewAt(t, name, bounds, rec, rec, w, false); avail != ha.Offline {
		t.Errorf("a link-down tick shows the load %q, want offline", avail)
	}
}
