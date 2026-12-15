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
func syntheticShortDay() relDay {
	d := accountingShortDay()
	d.exact = true
	return d
}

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
				return &viewTap{closer: l, out: &syntheticView}, nil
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
	if testing.Short() {
		t.Skip("slow: a full scripted day in virtual time over real links; runs in the daily full run and on demand")
	}
	checkGolden(t, syntheticFullDayFile, recordDay(playReleaseDay(t, exactly(fullDay()))))
}

// viewTap records each message the artefact publishes to the home-automation
// system over its broker link.
type viewTap struct {
	closer
	out *viewLog
}

type viewMsg struct{ topic, payload string }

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
		w.out.msgs = append(w.out.msgs, viewMsg{topic, string(payload)})
		w.out.mu.Unlock()
	}
	return err
}

// syntheticView is the view the short day's play published.
var syntheticView viewLog

// viewOf is what the view shows of the charger over the played day, in
// order: the topic leaf and payload of each message about its draw and
// availability.
func viewOf(t *testing.T, load string) []viewMsg {
	t.Helper()
	var out []viewMsg
	for _, m := range syntheticView.all() {
		if leaf, ok := strings.CutPrefix(m.topic, config.DefaultBaseTopic+"/load/"+load+"/"); ok {
			out = append(out, viewMsg{leaf, m.payload})
		}
	}
	if len(out) == 0 {
		t.Fatal("the day's play published no view of the load")
	}
	return out
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS: the
// home-automation view the artefact published over the played day agrees with
// the day's recorded readings: every draw it published is a draw the day
// recorded, a draw is published only while its freshness reads online (positive),
// and each stretch the load's link was down shows the load offline.
func TestSyntheticDayViewAgreesWithTheRecordedReadings(t *testing.T) {
	played := recordDay(sharedSyntheticDay(t))
	recorded := map[string]bool{}
	downs := 0
	wasDown := false
	for _, k := range played.Ticks {
		recorded[strconv.FormatFloat(k.DrawW, 'f', 1, 64)] = true
		if down := !k.Available; down && !wasDown {
			downs++
		} else {
			_ = down
		}
		wasDown = !k.Available
	}
	if downs == 0 {
		t.Fatal("the recorded day has no tick with the load's link down")
	}
	name := sharedSyntheticDay(t).inst.Load(0).Name
	view := viewOf(t, ha.Slug(name))
	fresh, offline, sawOffline, sawWithdrawn := "", 0, false, false
	for _, m := range view {
		switch m.topic {
		case "draw_w/freshness":
			fresh = m.payload
			sawWithdrawn = sawWithdrawn || m.payload == ha.Offline
		case "availability":
			if m.payload == ha.Offline {
				offline++
				sawOffline = true
			}
		case "draw_w":
			if !recorded[m.payload] {
				t.Errorf("the view published a draw of %s W that no recorded tick shows", m.payload)
			}
			if fresh != ha.Online {
				t.Errorf("the view published a draw of %s W while its freshness read %q", m.payload, fresh)
			}
		}
	}
	if !sawOffline || offline < downs {
		t.Errorf("the view showed the load offline %d times, the recorded day has %d stretches with its link down", offline, downs)
	}
	if !sawWithdrawn {
		t.Error("the view never withdrew the draw, though the recorded day's draw went stale")
	}
}

// capture is a broker link that records what the publisher says.
type capture struct {
	mu   sync.Mutex
	msgs map[string]string
	n    map[string]int
}

func (c *capture) Publish(topic string, payload []byte, _ bool, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.msgs[topic] = string(payload)
	c.n[topic]++
	return nil
}

// viewAt is the view the publisher gives of one load, whose draw was received
// at received and whose link is up or down, when the day's decision at 'at'
// is observed: the draw's freshness and availability words, and whether the
// draw itself was published.
func viewAt(t *testing.T, name string, bounds site.Bounds, received, at time.Time, draw float64, linked bool) (drawFresh, avail string, published bool) {
	t.Helper()
	c := &capture{msgs: map[string]string{}, n: map[string]int{}}
	p := ha.New(ha.Options{Clock: simsite.NewVirtual(at), Names: config.HomeAutomation{BaseTopic: config.DefaultBaseTopic,
		DiscoveryPrefix: config.DefaultDiscoveryPrefix, NodeID: config.DefaultNodeID}, Interval: time.Hour, Wait: time.Second})
	defer p.Close()
	slug := ha.Slug(name)
	in := site.Inputs{Grid: site.Reading{Value: 0, Received: at}}
	p.Attach(c)
	p.Observe(loop.Observation{At: at, Cfg: site.Config{Grid: site.Bounds{MaxAge: time.Hour, Min: -1e6, Max: 1e6}}, Real: in, Control: in,
		Loads: []loop.LoadView{{Name: name, Draw: site.Reading{Value: draw, Received: received}, Bounds: bounds, Linked: linked}}})
	status := config.DefaultBaseTopic + "/status"
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		c.mu.Lock()
		done := c.msgs[status] == ha.Online
		c.mu.Unlock()
		if done {
			break
		}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.msgs[status] != ha.Online {
		t.Fatal("the publisher never finished its round")
	}
	base := config.DefaultBaseTopic + "/load/" + slug + "/"
	return c.msgs[base+"draw_w/freshness"], c.msgs[base+"availability"], c.n[base+"draw_w"] > 0
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS,
// DEF-STALE-MEASUREMENT: at each tick the recorded day shows, the view agrees
// with the reading the tick rested on: the draw is published when its age is
// inside the freshness limit and withdrawn at the limit and beyond, and the
// load shows offline while its link is down. A draw exactly at the limit is
// withdrawn (boundary), one just inside it is published (boundary), one tick
// past it is not published as fresh and a link-down tick shows offline
// (near-miss).
func TestSyntheticDayViewFollowsTheFreshnessLimitAtEachTick(t *testing.T) {
	p := sharedSyntheticDay(t)
	played := recordDay(p)
	name := p.inst.Load(0).Name
	limit := played.Tuning.DrawFreshness
	bounds := site.Bounds{MaxAge: limit, Min: -40, Max: 9000}
	step := p.inst.Tuning().DecisionBound

	checked, downs, withdrawn := 0, 0, 0
	for _, k := range played.Ticks {
		// A tick with no draw yet has none to publish.
		var rec time.Time
		if k.DrawReceived != nil {
			rec = *k.DrawReceived
		}
		linked := k.Available
		drawFresh, avail, published := viewAt(t, name, bounds, rec, k.At, k.DrawW, linked)
		inside := k.DrawReceived != nil && k.At.Sub(rec) < limit
		if want := map[bool]string{true: ha.Online, false: ha.Offline}[inside]; drawFresh != want || published != inside {
			t.Errorf("at %s the draw (received %s) is %s old against a limit of %s: the view shows freshness %q, draw published %v", k.At.Format(time.RFC3339Nano), rec, k.At.Sub(rec), limit, drawFresh, published)
		}
		if want := map[bool]string{true: ha.Online, false: ha.Offline}[linked]; avail != want {
			t.Errorf("at %s the load's link is up %v and the view shows it %q", k.At.Format(time.RFC3339Nano), linked, avail)
		}
		checked++
		if !linked {
			downs++
		}
		if !inside {
			withdrawn++
		}
	}
	if checked == 0 || downs == 0 || withdrawn == 0 {
		t.Fatalf("the day gave %d ticks with a draw, %d with the link down, %d with the draw past its limit", checked, downs, withdrawn)
	}

	var rec, at time.Time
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
		at = rec.Add(c.age)
		drawFresh, _, published := viewAt(t, name, bounds, rec, at, w, true)
		if (drawFresh == ha.Online) != c.fresh || published != c.fresh {
			t.Errorf("%s: the view shows freshness %q and draw published %v, want fresh %v", c.name, drawFresh, published, c.fresh)
		}
	}
	if _, avail, _ := viewAt(t, name, bounds, rec, rec, w, false); avail != ha.Offline {
		t.Errorf("a link-down tick shows the load %q, want offline", avail)
	}
}

// exactly is the day played exactly.
func exactly(d relDay) relDay { d.exact = true; return d }
