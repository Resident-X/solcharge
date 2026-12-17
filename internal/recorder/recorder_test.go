package recorder

import (
	"bytes"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/realdays"
)

var zone = time.FixedZone("test", 10*3600)

type fakeClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *fakeClock) Now() time.Time  { c.mu.Lock(); defer c.mu.Unlock(); return c.now }
func (c *fakeClock) set(t time.Time) { c.mu.Lock(); c.now = t; c.mu.Unlock() }
func (c *fakeClock) AfterFunc(time.Duration, func()) clock.Timer {
	panic("the recorder sets no timer")
}

type safeBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *safeBuf) Write(p []byte) (int, error) { s.mu.Lock(); defer s.mu.Unlock(); return s.b.Write(p) }
func (s *safeBuf) String() string              { s.mu.Lock(); defer s.mu.Unlock(); return s.b.String() }

func rd(v float64, at time.Time) site.Reading {
	return site.Reading{Value: v, Received: at, SourceTime: at.Add(-time.Second)}
}

func obs(grid site.Reading, loads ...loop.LoadView) loop.Observation {
	return loop.Observation{Real: site.Inputs{Grid: grid}, Loads: loads}
}

func draw(name string, r site.Reading) loop.LoadView { return loop.LoadView{Name: name, Draw: r} }

func local(day, h, m, s int) time.Time { return time.Date(2026, 3, day, h, m, s, 0, zone) }

func newRec(t *testing.T, dir string, retention int, now time.Time, simulated bool) (*Recorder, *fakeClock, *safeBuf) {
	t.Helper()
	clk := &fakeClock{now: now}
	log := &safeBuf{}
	return New(Options{Dir: dir, Retention: retention, Zone: zone, Clock: clk, RunID: "r1", Simulated: simulated, Log: log}), clk, log
}

func feeds(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	days, _ := filepath.Glob(filepath.Join(dir, "*", "feed*"))
	for _, p := range days {
		rel, _ := filepath.Rel(dir, p)
		out = append(out, rel)
	}
	return out
}

// REQ-LIVE-SIMULATION-001.C6, REQ-SITE-RECORDER-001.C1: a simulate run records
// each site reading as real and each load's draw as simulated, and a control
// run records the load's draw as real; the existing reader reads it back, and
// the uncontrolled power derived from it never nets the simulated draw. A
// reading seen again is not written twice, a replayed one never, and a missing
// value is null, not zero.
func TestRecorderKeepsRealMeasurementsApartFromSimulatedDraw(t *testing.T) {
	for _, simulated := range []bool{true, false} {
		dir := t.TempDir()
		r, _, _ := newRec(t, dir, 0, local(5, 12, 0, 0), simulated)
		t0 := local(5, 12, 0, 0)
		r.Observe(obs(rd(-3000, t0.Add(time.Second)), draw("ev", rd(2000, t0))))
		r.Observe(obs(rd(-3000, t0.Add(time.Second)), draw("ev", rd(2000, t0)))) // seen again
		replayed := rd(-1, t0.Add(2*time.Second))
		replayed.Replayed = true
		r.Observe(obs(replayed, draw("ev", rd(math.NaN(), t0.Add(2*time.Second)))))
		r.Observe(loop.Observation{Real: site.Inputs{Grid: rd(-2500, t0.Add(3*time.Second)), PV: rd(4100, t0.Add(3*time.Second))}})
		r.Close()

		days, err := realdays.Days(dir)
		if err != nil || len(days) != 1 {
			t.Fatalf("simulated=%v: days %v, err %v", simulated, days, err)
		}
		ms := days[0].Measurements()
		wantOrigin := realdays.OriginReal
		if simulated {
			wantOrigin = realdays.OriginSimulated
		}
		var grids, pvs, loads int
		for _, m := range ms {
			switch {
			case m.Role == realdays.RoleSite && m.Name == realdays.NameGrid:
				grids++
				if m.Origin != realdays.OriginReal {
					t.Errorf("a grid line is %s", m.Origin)
				}
			case m.Role == realdays.RoleSite && m.Name == realdays.NamePV:
				pvs++
			case m.Role == realdays.RoleLoad:
				loads++
				if m.Origin != wantOrigin {
					t.Errorf("simulated=%v: a load line is %s, want %s", simulated, m.Origin, wantOrigin)
				}
				if m.Name == "ev" && m.Received.Equal(t0.Add(2*time.Second)) && !math.IsNaN(m.Value) {
					t.Errorf("a missing draw was written as %v", m.Value)
				}
			}
		}
		if grids != 2 || pvs != 1 || loads != 2 {
			t.Errorf("simulated=%v: %d grid, %d pv, %d load lines, want 2, 1, 2 (replayed and repeated readings skipped): %+v", simulated, grids, pvs, loads, ms)
		}
		up := realdays.UncontrolledPower(ms)
		if simulated && (up[0].PowerW != -3000) {
			t.Errorf("a replay netted simulated draw: uncontrolled power %v, want the real grid -3000", up[0].PowerW)
		}
		if !simulated && up[0].PowerW != -5000 {
			t.Errorf("control run: uncontrolled power %v, want -3000 less the real draw 2000", up[0].PowerW)
		}
	}
}

// REQ-SITE-RECORDER-001.C1: lines are written in order of receipt, a reading
// stamped earlier than a line already queued is dropped and counted once in
// one notice, and no file is made before the first grid line.
func TestRecorderOrdersLinesAndDropsOneReceivedEarlier(t *testing.T) {
	dir := t.TempDir()
	r, _, log := newRec(t, dir, 0, local(5, 12, 0, 0), true)
	t0 := local(5, 12, 0, 0)
	r.Observe(obs(site.Reading{}, draw("ev", rd(1, t0)))) // no grid yet: held, no file
	r.Observe(obs(rd(10, t0.Add(3*time.Second)), draw("ev", rd(2, t0.Add(time.Second)))))
	r.Observe(obs(rd(11, t0.Add(4*time.Second)), draw("ev", rd(3, t0.Add(2*time.Second))))) // earlier than the grid line above
	r.Observe(obs(rd(12, t0.Add(5*time.Second)), draw("ev2", rd(4, t0.Add(time.Second)))))  // earlier, again
	r.Close()
	if r.Dropped() != 2 {
		t.Errorf("dropped %d, want 2", r.Dropped())
	}
	if n := strings.Count(log.String(), "dropped"); n != 1 {
		t.Errorf("%d dropped-lines notices, want 1:\n%s", n, log.String())
	}
	days, err := realdays.Days(dir) // the reader refuses a file out of order
	if err != nil {
		t.Fatalf("the recording is unreadable: %v", err)
	}
	if got := len(days[0].Measurements()); got != 5 {
		t.Errorf("%d lines, want 5", got)
	}

	empty := t.TempDir()
	e, _, _ := newRec(t, empty, 0, t0, true)
	e.Observe(obs(site.Reading{}, draw("ev", rd(1, t0))))
	e.Close()
	if f := feeds(t, empty); len(f) != 0 {
		t.Errorf("a run with no grid line left %v", f)
	}
}

// OBL-SAFETY-001.C11, REQ-SITE-RECORDER-001.C1: an unwritable location drops
// lines, says so once, and never stops or delays the caller.
func TestRecorderWithAnUnwritableLocationDropsAndSaysOnce(t *testing.T) {
	file := filepath.Join(t.TempDir(), "afile")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r, _, log := newRec(t, file, 0, local(5, 12, 0, 0), false)
	t0 := local(5, 12, 0, 0)
	done := make(chan struct{})
	go func() {
		for i := 0; i < 10; i++ {
			r.Observe(obs(rd(float64(i), t0.Add(time.Duration(i)*time.Second))))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Observe blocked on an unwritable location")
	}
	r.Close()
	if r.Dropped() == 0 || strings.Count(log.String(), "dropped") != 1 {
		t.Errorf("dropped %d, notices:\n%s", r.Dropped(), log.String())
	}
}

// REQ-SITE-RECORDER-001.C1: when the queue to the writer is full, lines are
// dropped and counted, and Observe returns at once.
func TestRecorderDropsWhenTheQueueIsFull(t *testing.T) {
	dir := t.TempDir()
	clk := &fakeClock{now: local(5, 12, 0, 0)}
	r := &Recorder{o: Options{Dir: dir, Zone: zone, Clock: clk, Log: &safeBuf{}}, ch: make(chan entry, 2), last: map[string]time.Time{}}
	t0 := local(5, 12, 0, 0)
	for i := 0; i < 5; i++ {
		r.Observe(obs(rd(1, t0.Add(time.Duration(i)*time.Second)))) // no writer is draining
	}
	if r.Dropped() != 3 {
		t.Errorf("dropped %d with a queue of 2 and 5 lines, want 3", r.Dropped())
	}
}

func writeDay(t *testing.T, dir, day, name string) string {
	t.Helper()
	d := filepath.Join(dir, day)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	line, err := realdays.EncodeLine(realdays.Measurement{Received: time.Date(2026, 1, 1, 0, 0, 1, 0, time.UTC), Role: realdays.RoleSite, Name: realdays.NameGrid, Origin: realdays.OriginReal, Value: 5})
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, name)
	if err := os.WriteFile(p, line, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// REQ-SITE-RECORDER-001.C1: with the injected clock at local noon on 5 March
// and a retention of 30 days, the day 31 days old is removed, the day exactly
// 30 days old is kept, finished days are compressed and still read back, the
// current day is never compressed or removed, and a plain file that already
// has its compressed copy is removed so no day is read twice.
func TestRecorderCompressesFinishedDaysAndPrunesPastRetention(t *testing.T) {
	dir := t.TempDir()
	old := writeDay(t, dir, "2026-02-02", "feed-a.jsonl")  // 31 days before 5 March
	edge := writeDay(t, dir, "2026-02-03", "feed-a.jsonl") // exactly 30 days
	recent := writeDay(t, dir, "2026-03-03", "feed-a.jsonl")
	dup := writeDay(t, dir, "2026-03-02", "feed-b.jsonl")
	if err := os.WriteFile(dup+".gz", []byte("copy"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(dir, "notes")
	if err := os.MkdirAll(other, 0o755); err != nil {
		t.Fatal(err)
	}
	r, _, _ := newRec(t, dir, 30, local(5, 12, 0, 0), true)
	r.Observe(obs(rd(1, local(5, 12, 0, 1))))
	r.Close()

	if exists(old) || exists(old+".gz") || exists(filepath.Dir(old)) {
		t.Error("the day just past the retention was kept")
	}
	if !exists(edge+".gz") || exists(edge) {
		t.Error("the day at the retention was not kept and compressed")
	}
	if !exists(recent+".gz") || exists(recent) {
		t.Error("a finished day was not compressed")
	}
	if exists(dup) || !exists(dup+".gz") {
		t.Error("a plain file beside its compressed copy was not removed")
	}
	if !exists(other) {
		t.Error("something outside the day folders was removed")
	}
	today := filepath.Join(dir, "2026-03-05", "feed-r1.jsonl")
	if !exists(today) || exists(today+".gz") {
		t.Error("the current day was compressed or missing")
	}
	// the compressed copy reads back through the existing reader
	f, err := os.Open(edge + ".gz")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	if ms, err := realdays.ReadRecording(f); err != nil || len(ms) != 1 || ms[0].Value != 5 {
		t.Errorf("compressed day reads back as %v, %v", ms, err)
	}
	for _, p := range feeds(t, dir) {
		if strings.Contains(filepath.Base(p), ".tmp") {
			t.Errorf("a temporary name is left: %s", p)
		}
	}
}

// REQ-SITE-RECORDER-001.C1: with no retention set every day is kept, however
// old.
func TestRecorderKeepsEveryDayWithoutARetention(t *testing.T) {
	dir := t.TempDir()
	ancient := writeDay(t, dir, "2001-01-01", "feed-a.jsonl")
	r, _, _ := newRec(t, dir, 0, local(5, 12, 0, 0), true)
	r.Close()
	if !exists(ancient + ".gz") {
		t.Error("an old day was removed with no retention set, or not compressed")
	}
}

// REQ-SITE-RECORDER-001.C1: a day is the local date in the site's zone: a
// reading at 23:30 UTC the day before is already the next local day; and when
// the local date changes, the day that ended is compressed while the new
// day's file is not.
func TestRecorderDaysAreLocalAndCompressedWhenTheDateChanges(t *testing.T) {
	dir := t.TempDir()
	r, clk, _ := newRec(t, dir, 0, local(5, 23, 0, 0), false)
	r.Observe(obs(rd(1, local(5, 23, 59, 59)))) // 13:59:59 UTC on the 5th: local 5 March
	waitFor(t, func() bool { return exists(filepath.Join(dir, "2026-03-05", "feed-r1.jsonl")) })
	clk.set(local(6, 0, 0, 5))
	r.Observe(obs(rd(2, local(6, 0, 0, 1))))
	r.Close()
	if !exists(filepath.Join(dir, "2026-03-05", "feed-r1.jsonl.gz")) || exists(filepath.Join(dir, "2026-03-05", "feed-r1.jsonl")) {
		t.Errorf("the ended day was not compressed: %v", feeds(t, dir))
	}
	if !exists(filepath.Join(dir, "2026-03-06", "feed-r1.jsonl")) {
		t.Errorf("the new local day has no plain file: %v", feeds(t, dir))
	}
	if _, err := realdays.Days(dir); err != nil {
		t.Errorf("the days do not read back: %v", err)
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end); time.Sleep(time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out")
}

// REQ-SITE-RECORDER-001.C1: lines held for a day that never saw a grid line are
// dropped and counted when the next day's reading arrives.
func TestRecorderCountsHeldLinesDiscardedAtADayChange(t *testing.T) {
	dir := t.TempDir()
	r, _, _ := newRec(t, dir, 0, local(5, 12, 0, 0), false)
	t0 := local(5, 12, 0, 0)
	r.Observe(loop.Observation{Real: site.Inputs{PV: rd(4000, t0.Add(time.Second))}, Loads: []loop.LoadView{draw("ev", rd(1000, t0.Add(time.Second)))}})
	r.Observe(obs(rd(-100, local(6, 12, 0, 0))))
	r.Close()
	if got := r.Dropped(); got != 2 {
		t.Errorf("dropped %d, want the 2 held lines", got)
	}
}

// holdLock takes the lock a live run would hold on a feed file.
func holdLock(t *testing.T, p string) {
	t.Helper()
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	if !tryLock(f) {
		t.Fatal("lock refused")
	}
	t.Cleanup(func() { _ = f.Close() })
}

// REQ-SITE-RECORDER-001.C2, DEC-RECORD-ONLY-SITE-MEASUREMENTS: a plain feed
// file another run holds locked is neither repaired nor compressed, however
// old; an unlocked one is repaired and compressed at once, however recently
// written.
func TestRecorderLeavesALockedPlainFeedFileAlone(t *testing.T) {
	dir := t.TempDir()
	now := local(5, 12, 0, 0)
	content := gridLine(t, local(3, 11, 59, 59), 1) + "{\"recei"
	live := craft(t, dir, "2026-03-03", "feed-live.jsonl", content, now.Add(-5*time.Hour))
	done := craft(t, dir, "2026-03-03", "feed-done.jsonl", gridLine(t, local(3, 11, 59, 59), 1), now)
	holdLock(t, live)
	r, _, _ := newRec(t, dir, 0, now, false)
	r.Close()
	if b, err := os.ReadFile(live); err != nil || string(b) != content || exists(live+".gz") {
		t.Errorf("a locked file was touched: %q, %v, gz=%v", b, err, exists(live+".gz"))
	}
	if exists(done) || !exists(done+".gz") {
		t.Error("an unlocked, recently written file was not compressed at once")
	}
}

// REQ-SITE-RECORDER-001.C2, DEC-RECORD-ONLY-SITE-MEASUREMENTS: a day with a
// locked feed file is not pruned past the retention; once unlocked it is.
func TestRecorderDoesNotPruneADayWithALockedFeedFile(t *testing.T) {
	dir := t.TempDir()
	live := writeDay(t, dir, "2026-02-02", "feed-live.jsonl")
	f, err := os.OpenFile(live, os.O_RDWR, 0)
	if err != nil || !tryLock(f) {
		t.Fatal("lock", err)
	}
	r, _, _ := newRec(t, dir, 30, local(5, 12, 0, 0), false)
	r.Close()
	if !exists(live) {
		t.Error("a day with a locked feed file was pruned")
	}
	_ = f.Close()
	r, _, _ = newRec(t, dir, 30, local(5, 12, 0, 0), false)
	r.Close()
	if exists(filepath.Dir(live)) {
		t.Error("an unlocked day past the retention was kept")
	}
}

// REQ-SITE-RECORDER-001.C2: a temporary compression file is left while the
// plain file it is made from is held by a run, and removed when that file is
// free or gone.
func TestRecorderRemovesOnlyAbandonedTemporaryCompressionFiles(t *testing.T) {
	dir := t.TempDir()
	day := filepath.Join(dir, "2026-03-03")
	now := local(5, 12, 0, 0)
	busy := craft(t, dir, "2026-03-03", "feed-busy.jsonl", gridLine(t, local(3, 8, 0, 1), 1), now)
	craft(t, dir, "2026-03-03", ".tmp-feed-busy.gz", "x", now)
	craft(t, dir, "2026-03-03", ".tmp-feed-gone.gz", "x", now)
	craft(t, dir, "2026-03-03", ".tmp-feed-free.gz", "x", now)
	craft(t, dir, "2026-03-03", "feed-free.jsonl", gridLine(t, local(3, 8, 0, 1), 1), now)
	holdLock(t, busy)
	r, _, _ := newRec(t, dir, 0, now, false)
	r.Close()
	if !exists(filepath.Join(day, ".tmp-feed-busy.gz")) {
		t.Error("the temporary file of a held plain file was removed")
	}
	if exists(filepath.Join(day, ".tmp-feed-gone.gz")) {
		t.Error("an abandoned temporary file was kept")
	}
	if got := measurements(t, dir); len(got) != 2 {
		t.Errorf("read back %d lines, want 2 (the busy file and the compressed free one)", len(got))
	}
}

// OBL-SAFETY-001.C11: a panic inside the writer never stops control: Observe
// keeps returning at once, recording stops, and the notice is given once.
func TestRecorderWriterPanicNeverStopsObserve(t *testing.T) {
	dir := t.TempDir()
	clk := &fakeClock{now: local(5, 12, 0, 0)}
	log := &safeBuf{}
	r := New(Options{Dir: dir, Zone: zone, Clock: clk, RunID: "r1", Log: log, panicOn: func(entry) { panic("boom") }})
	t0 := local(5, 12, 0, 0)
	done := make(chan struct{})
	go func() {
		for i := 1; i <= 50; i++ {
			r.Observe(obs(rd(float64(i), t0.Add(time.Duration(i)*time.Second))))
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Observe did not return")
	}
	r.Close()
	if got := r.Dropped(); got != 50 {
		t.Errorf("dropped %d, want all 50", got)
	}
	if n := strings.Count(log.String(), "recording:"); n != 1 {
		t.Errorf("notice given %d times, want once: %q", n, log.String())
	}
}

// REQ-SITE-RECORDER-001.C1: the day a run itself ended is compressed at once,
// though its file was written moments ago.
func TestRecorderCompressesItsOwnClosedDayImmediately(t *testing.T) {
	dir := t.TempDir()
	r, clk, _ := newRec(t, dir, 0, local(5, 23, 59, 0), false)
	r.Observe(obs(rd(1, local(5, 23, 59, 59))))
	own := filepath.Join(dir, "2026-03-05", "feed-r1.jsonl")
	waitFor(t, func() bool { return exists(own) })
	clk.set(local(6, 0, 0, 5))
	r.Observe(obs(rd(2, local(6, 0, 0, 1))))
	waitFor(t, func() bool {
		return exists(filepath.Join(dir, "2026-03-05", "feed-r1.jsonl.gz")) && !exists(filepath.Join(dir, "2026-03-05", "feed-r1.jsonl"))
	})
	r.Close()
}

func measurements(t *testing.T, dir string) []realdays.Measurement {
	t.Helper()
	days, err := realdays.Days(dir)
	if err != nil || len(days) == 0 {
		t.Fatalf("Days: %v, %d days", err, len(days))
	}
	var out []realdays.Measurement
	for _, d := range days {
		out = append(out, d.Measurements()...)
	}
	return out
}

func gridLine(t *testing.T, at time.Time, v float64) string {
	t.Helper()
	b, err := realdays.EncodeLine(realdays.Measurement{Received: at, Source: at, Role: realdays.RoleSite, Name: realdays.NameGrid, Origin: realdays.OriginReal, Value: v})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func craft(t *testing.T, dir, day, name, content string, _ time.Time) string {
	t.Helper()
	d := filepath.Join(dir, day)
	if err := os.MkdirAll(d, 0o755); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(d, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// REQ-SITE-RECORDER-001.C1: a short write when the disk fills mid-line is cut
// back, so the file reads back whole with the lines written before it.
func TestRecorderShortWriteLeavesAFileTheReaderAccepts(t *testing.T) {
	dir := t.TempDir()
	t0 := local(5, 12, 0, 0)
	var calls int
	r := New(Options{Dir: dir, Zone: zone, Clock: &fakeClock{now: t0}, RunID: "r1", Log: &safeBuf{},
		Write: func(f *os.File, b []byte) (int, error) {
			calls++
			if calls == 3 {
				n, _ := f.Write(b[:len(b)/2])
				return n, io.ErrShortWrite
			}
			return f.Write(b)
		}})
	for i := 1; i <= 3; i++ {
		r.Observe(obs(rd(float64(i), t0.Add(time.Duration(i)*time.Second))))
	}
	r.Close()
	if got := measurements(t, dir); len(got) != 2 {
		t.Errorf("read back %d lines, want the 2 written whole", len(got))
	}
	if r.Dropped() == 0 {
		t.Error("the failed line was not counted as dropped")
	}
}

// REQ-SITE-RECORDER-001.C1: a failed first write leaves no file at all.
func TestRecorderFailedFirstWriteLeavesNoFile(t *testing.T) {
	dir := t.TempDir()
	t0 := local(5, 12, 0, 0)
	r := New(Options{Dir: dir, Zone: zone, Clock: &fakeClock{now: t0}, RunID: "r1", Log: &safeBuf{},
		Write: func(*os.File, []byte) (int, error) { return 0, io.ErrClosedPipe }})
	r.Observe(obs(rd(1, t0.Add(time.Second))))
	r.Close()
	if got := feeds(t, dir); len(got) != 0 {
		t.Errorf("files left after a failed first write: %v", got)
	}
	if r.Dropped() != 1 {
		t.Errorf("dropped %d, want 1", r.Dropped())
	}
}

// REQ-SITE-RECORDER-001.C1: a plain file ending in a partial line from a
// crashed run is repaired at start and read back; a file with no whole line is
// removed; a file whose last line the reader cannot parse loses that line.
func TestRecorderRepairsACrashedRunsFileAtStart(t *testing.T) {
	dir := t.TempDir()
	now := local(5, 12, 0, 0)
	old := now.Add(-4 * time.Hour)
	l1, l2 := gridLine(t, local(5, 8, 0, 1), 1), gridLine(t, local(5, 8, 0, 2), 2)
	craft(t, dir, "2026-03-05", "feed-crash.jsonl", l1+l2+l2[:len(l2)/2], old)
	empty := craft(t, dir, "2026-03-05", "feed-empty.jsonl", l1[:len(l1)/2], old)
	craft(t, dir, "2026-03-03", "feed-garbled.jsonl", gridLine(t, local(3, 8, 0, 1), 7)+"{\"not\":\"a line\"}\n", old)
	r, _, _ := newRec(t, dir, 0, now, false)
	r.Close()
	if exists(empty) {
		t.Error("a file with no whole line was kept")
	}
	got := measurements(t, dir)
	if len(got) != 3 {
		t.Errorf("read back %d lines, want 3 (two repaired, one before the unparseable)", len(got))
	}
}

// REQ-SITE-RECORDER-001.C2: a crashed run's partial file in a finished day is
// repaired before compression, so the compressed copy reads back.
func TestRecorderRepairsAPartialFileBeforeCompressing(t *testing.T) {
	dir := t.TempDir()
	now := local(5, 12, 0, 0)
	l1 := gridLine(t, local(4, 8, 0, 1), 1)
	p := craft(t, dir, "2026-03-04", "feed-crash.jsonl", l1+gridLine(t, local(4, 8, 0, 2), 2)[:20], now.Add(-4*time.Hour))
	r, _, _ := newRec(t, dir, 0, now, false)
	r.Close()
	if exists(p) || !exists(p+".gz") {
		t.Errorf("plain file kept or no compressed copy: plain=%v gz=%v", exists(p), exists(p+".gz"))
	}
	if got := measurements(t, dir); len(got) != 1 {
		t.Errorf("read back %d lines, want 1", len(got))
	}
}

// REQ-SITE-RECORDER-001.C1, DEC-RECORD-ONLY-SITE-MEASUREMENTS: held lines
// released by a grid line whose single write fails leave no file, and every
// line of the batch is counted dropped, exactly.
func TestRecorderFailedBatchLeavesNoFileAndCountsEveryLine(t *testing.T) {
	dir := t.TempDir()
	t0 := local(5, 12, 0, 0)
	r := New(Options{Dir: dir, Zone: zone, Clock: &fakeClock{now: t0}, RunID: "r1", Log: &safeBuf{},
		Write: func(*os.File, []byte) (int, error) { return 0, io.ErrClosedPipe }})
	r.Observe(loop.Observation{Real: site.Inputs{PV: rd(4000, t0.Add(time.Second))}, Loads: []loop.LoadView{draw("ev", rd(1000, t0.Add(time.Second)))}})
	r.Observe(obs(rd(-100, t0.Add(2*time.Second))))
	r.Close()
	if got := feeds(t, dir); len(got) != 0 {
		t.Errorf("files left after a failed first batch: %v", got)
	}
	if r.Dropped() != 3 {
		t.Errorf("dropped %d, want 3 (two held and the grid line)", r.Dropped())
	}
}

// REQ-SITE-RECORDER-001.C1, DEC-RECORD-ONLY-SITE-MEASUREMENTS: a short write of
// a later batch is cut back to the last whole batch and the whole batch is
// counted, exactly; the file keeps its grid line.
func TestRecorderShortBatchWriteKeepsEarlierBatchesAndCountsTheBatch(t *testing.T) {
	dir := t.TempDir()
	t0 := local(5, 12, 0, 0)
	var calls int
	r := New(Options{Dir: dir, Zone: zone, Clock: &fakeClock{now: t0}, RunID: "r1", Log: &safeBuf{},
		Write: func(f *os.File, b []byte) (int, error) {
			calls++
			if calls == 2 {
				n, _ := f.Write(b[:len(b)-3])
				return n, io.ErrShortWrite
			}
			return f.Write(b)
		}})
	r.Observe(obs(rd(1, t0.Add(time.Second))))
	r.Observe(obs(rd(2, t0.Add(2*time.Second)), draw("ev", rd(3, t0.Add(2*time.Second)))))
	r.Observe(obs(rd(4, t0.Add(3*time.Second))))
	r.Close()
	if got := measurements(t, dir); len(got) != 1 {
		t.Errorf("read back %d lines, want the 1 of the first batch", len(got))
	}
	if r.Dropped() != 2+1 {
		t.Errorf("dropped %d, want 3 (the failed observation's line and the next one fall with the day)", r.Dropped())
	}
}

// REQ-SITE-RECORDER-001.C1, DEC-RECORD-ONLY-SITE-MEASUREMENTS: a crashed run's
// file with a recent modification time is repaired at start at once, and a
// final line that parses but lacks its newline is cut, so a later append
// cannot fuse two lines.
func TestRecorderRepairsAtOnceAndCutsAFinalLineWithoutNewline(t *testing.T) {
	dir := t.TempDir()
	now := local(5, 12, 0, 0)
	l1, l2 := gridLine(t, local(5, 11, 59, 58), 1), gridLine(t, local(5, 11, 59, 59), 2)
	p := craft(t, dir, "2026-03-05", "feed-crash.jsonl", l1+strings.TrimSuffix(l2, "\n"), now)
	r, _, _ := newRec(t, dir, 0, now, false)
	r.Close()
	if b, _ := os.ReadFile(p); string(b) != l1 {
		t.Errorf("file holds %q, want only the whole first line", b)
	}
}

// REQ-SITE-RECORDER-001.C1, DEC-RECORD-ONLY-SITE-MEASUREMENTS: a file of whole
// lines with no grid reading is removed by the repair, as the reader refuses it.
func TestRecorderRemovesAFileWithNoGridReading(t *testing.T) {
	dir := t.TempDir()
	pv, err := realdays.EncodeLine(realdays.Measurement{Received: local(5, 8, 0, 1), Role: realdays.RoleSite, Name: realdays.NamePV, Origin: realdays.OriginReal, Value: 1})
	if err != nil {
		t.Fatal(err)
	}
	p := craft(t, dir, "2026-03-05", "feed-nogrid.jsonl", string(pv), time.Time{})
	r, _, _ := newRec(t, dir, 0, local(5, 12, 0, 0), false)
	r.Close()
	if exists(p) {
		t.Error("a file with no grid reading was kept")
	}
}

// REQ-SITE-RECORDER-001.C2, DEC-RECORD-ONLY-SITE-MEASUREMENTS: a feed file
// removed between its creation and its lock is created again, so the day is
// written to the file at the path, never into an unlinked one.
func TestRecorderWriterReplacesAFileRemovedBeforeItsLock(t *testing.T) {
	dir := t.TempDir()
	t0 := local(5, 12, 0, 0)
	removed := 0
	r := New(Options{Dir: dir, Zone: zone, Clock: &fakeClock{now: t0}, RunID: "r1", Log: &safeBuf{},
		afterCreate: func(p string) {
			if removed == 0 {
				removed++
				_ = os.Remove(p)
			}
		}})
	r.Observe(obs(rd(-100, t0.Add(time.Second))))
	r.Observe(obs(rd(-200, t0.Add(2*time.Second))))
	r.Close()
	if removed != 1 {
		t.Fatalf("hook removed %d files, want 1", removed)
	}
	if got := measurements(t, dir); len(got) != 2 {
		t.Errorf("read back %d lines, want 2", len(got))
	}
	if r.Dropped() != 0 {
		t.Errorf("dropped %d, want 0", r.Dropped())
	}
}

// OBL-SAFETY-001.C11: a panic after the held lines joined the batch counts the
// whole batch as dropped.
func TestRecorderWriterPanicCountsTheWholeBatch(t *testing.T) {
	dir := t.TempDir()
	t0 := local(5, 12, 0, 0)
	r := New(Options{Dir: dir, Zone: zone, Clock: &fakeClock{now: t0}, RunID: "r1", Log: &safeBuf{},
		panicOn: func(entry) { panic("boom") }})
	r.Observe(loop.Observation{Real: site.Inputs{PV: rd(4000, t0.Add(time.Second))}, Loads: []loop.LoadView{draw("ev", rd(1000, t0.Add(time.Second)))}})
	r.Observe(obs(rd(-100, t0.Add(2*time.Second))))
	r.Close()
	if r.Dropped() != 3 {
		t.Errorf("dropped %d, want 3 (two held and the grid line)", r.Dropped())
	}
}

func newWindowRec(t *testing.T, dir string, window time.Duration) (*Recorder, *safeBuf) {
	t.Helper()
	log := &safeBuf{}
	return New(Options{Dir: dir, Zone: zone, Clock: &fakeClock{now: local(5, 12, 0, 0)}, RunID: "r1", Simulated: true, Log: log, ReorderWindow: window}), log
}

// feedOrder feeds a grid line at t0+10s, then a draw received late seconds-ish
// before it, through Observe, and returns the recorded draw values and drops.
func feedLate(t *testing.T, window, late time.Duration) (draws []float64, dropped int64, log string) {
	t.Helper()
	dir := t.TempDir()
	r, l := newWindowRec(t, dir, window)
	t0 := local(5, 12, 0, 0)
	r.Observe(obs(rd(1, t0)))
	r.Observe(obs(rd(2, t0.Add(10*time.Second))))
	r.Observe(obs(site.Reading{}, draw("ev", rd(7, t0.Add(10*time.Second-late)))))
	r.Close()
	days, err := realdays.Days(dir) // the reader refuses receive times that go backwards
	if err != nil {
		t.Fatalf("the recording is unreadable: %v", err)
	}
	var prev time.Time
	for _, m := range days[0].Measurements() {
		if m.Received.Before(prev) {
			t.Errorf("receive times go backwards at %v", m.Received)
		}
		prev = m.Received
		if m.Name == "ev" {
			draws = append(draws, m.Value)
		}
	}
	return draws, r.Dropped(), l.String()
}

// SOL-MAINT-RECORDER-KEEPS-RACING-READINGS.C1: a reading received earlier
// than a line already seen, within the window, is recorded in its place; one
// later than the window is dropped, counted and reported once; one late by
// exactly the window is kept.
func TestRecorderKeepsAReadingLateWithinTheWindow(t *testing.T) {
	w := 100 * time.Millisecond
	for _, c := range []struct {
		name string
		late time.Duration
		kept bool
	}{
		{"within the window", 40 * time.Millisecond, true},
		{"exactly the window", w, true},
		{"just past the window", w + time.Nanosecond, false},
		{"far past the window", 2 * time.Second, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			draws, dropped, log := feedLate(t, w, c.late)
			if c.kept {
				if len(draws) != 1 || dropped != 0 {
					t.Errorf("draws %v dropped %d, want the draw kept and none dropped", draws, dropped)
				}
				return
			}
			if len(draws) != 0 || dropped != 1 || strings.Count(log, "dropped") != 1 {
				t.Errorf("draws %v dropped %d log %q, want the draw dropped, counted and reported once", draws, dropped, log)
			}
		})
	}
}

// SOL-MAINT-RECORDER-KEEPS-RACING-READINGS.C1, .C2: a window of zero is
// today's strict receipt order, so a reading even a nanosecond late is dropped.
func TestRecorderWithAZeroWindowKeepsStrictOrder(t *testing.T) {
	if draws, dropped, _ := feedLate(t, 0, time.Nanosecond); len(draws) != 0 || dropped != 1 {
		t.Errorf("draws %v dropped %d, want the late draw dropped", draws, dropped)
	}
	if draws, dropped, _ := feedLate(t, 0, 0); len(draws) != 1 || dropped != 0 {
		t.Errorf("draws %v dropped %d, want a draw received with the grid line kept", draws, dropped)
	}
}

// SOL-MAINT-RECORDER-KEEPS-RACING-READINGS.C1: held lines are written sorted
// by receipt, and the held ones reach the file when the recorder closes.
func TestRecorderWritesHeldLinesInReceiptOrderAtClose(t *testing.T) {
	dir := t.TempDir()
	r, _ := newWindowRec(t, dir, time.Second)
	t0 := local(5, 12, 0, 0)
	r.Observe(obs(rd(1, t0)))
	r.Observe(obs(site.Reading{}, draw("a", rd(3, t0.Add(600*time.Millisecond)))))
	r.Observe(obs(site.Reading{}, draw("b", rd(2, t0.Add(300*time.Millisecond)))))
	r.Observe(obs(site.Reading{}, draw("c", rd(4, t0.Add(900*time.Millisecond)))))
	r.Close()
	var got []string
	for _, m := range measurements(t, dir) {
		got = append(got, m.Name)
	}
	if want := "grid b a c"; strings.Join(got, " ") != want {
		t.Errorf("lines in order %v, want %s", got, want)
	}
	if r.Dropped() != 0 {
		t.Errorf("dropped %d", r.Dropped())
	}
}

// SOL-MAINT-RECORDER-KEEPS-RACING-READINGS.C1: holding never blocks Observe
// past the queue's length: the oldest are queued early.
func TestRecorderHoldIsBoundedByTheQueue(t *testing.T) {
	dir := t.TempDir()
	r, _ := newWindowRec(t, dir, time.Hour)
	t0 := local(5, 12, 0, 0)
	r.Observe(obs(rd(0, t0)))
	for i := 1; i <= QueueLen+10; i++ {
		r.Observe(obs(rd(float64(i), t0.Add(time.Duration(i)*time.Millisecond))))
	}
	r.mu.Lock()
	held := len(r.held)
	r.mu.Unlock()
	if held > QueueLen {
		t.Errorf("%d lines held, want at most %d", held, QueueLen)
	}
	r.Close() // a full writer queue drops as it always did; holding adds no drop
}

// SOL-MAINT-RECORDER-KEEPS-RACING-READINGS.C1, .C2: the boundary tracks the
// configured window, also when the late reading arrives behind several lines
// already held: exactly the window is kept, a nanosecond past it is dropped,
// counted and reported once.
func TestRecorderWindowBoundaryTracksTheConfiguredValueBehindHeldLines(t *testing.T) {
	for _, w := range []time.Duration{100 * time.Millisecond, time.Second} {
		for _, c := range []struct {
			name string
			late time.Duration
			kept bool
		}{
			{"exactly the window", w, true},
			{"a nanosecond past the window", w + time.Nanosecond, false},
		} {
			t.Run(w.String()+" "+c.name, func(t *testing.T) {
				dir := t.TempDir()
				r, l := newWindowRec(t, dir, w)
				t0 := local(5, 12, 0, 0)
				newest := t0.Add(10 * time.Second)
				r.Observe(obs(rd(1, t0)))
				r.Observe(obs(rd(2, newest)))
				r.Observe(obs(site.Reading{}, draw("a", rd(3, newest.Add(-w/2)))))
				r.Observe(obs(site.Reading{}, draw("b", rd(4, newest.Add(-w/4)))))
				r.Observe(obs(site.Reading{}, draw("ev", rd(7, newest.Add(-c.late)))))
				r.Close()
				var draws int
				for _, m := range measurements(t, dir) { // the reader refuses a recording that goes backwards
					if m.Name == "ev" {
						draws++
					}
				}
				if c.kept {
					if draws != 1 || r.Dropped() != 0 {
						t.Errorf("draws %d dropped %d, want kept and none dropped", draws, r.Dropped())
					}
					return
				}
				if draws != 0 || r.Dropped() != 1 || strings.Count(l.String(), "dropped") != 1 {
					t.Errorf("draws %d dropped %d log %q, want dropped, counted and reported once", draws, r.Dropped(), l.String())
				}
			})
		}
	}
}

// SOL-MAINT-RECORDER-KEEPS-RACING-READINGS.C1: once the queue-cap early release
// has written lines past a time, a reading inside the window but older than
// those is dropped, counted and reported once, and the file stays in order.
func TestRecorderDropsAReadingOlderThanWhatAnEarlyReleaseWrote(t *testing.T) {
	dir := t.TempDir()
	r, l := newWindowRec(t, dir, time.Hour)
	t0 := local(5, 12, 0, 0)
	r.Observe(obs(rd(0, t0)))
	for i := 1; i <= QueueLen+10; i++ {
		r.Observe(obs(rd(float64(i), t0.Add(time.Duration(i)*time.Millisecond))))
	}
	// Let the writer empty the queue first, so the QueueLen lines Close
	// releases fit and the only drop is the out-of-order reading.
	for deadline := time.Now().Add(10 * time.Second); len(r.ch) > 0 && time.Now().Before(deadline); {
		time.Sleep(time.Millisecond)
	}
	if len(r.ch) > 0 {
		t.Fatal("the writer did not drain the queue")
	}
	r.Observe(obs(site.Reading{}, draw("ev", rd(7, t0.Add(5*time.Millisecond)))))
	r.Close()
	if r.Dropped() != 1 || strings.Count(l.String(), "dropped") != 1 {
		t.Errorf("dropped %d log %q, want the old reading dropped, counted and reported once", r.Dropped(), l.String())
	}
	var prev time.Time
	for _, m := range measurements(t, dir) {
		if m.Name == "ev" {
			t.Error("the reading older than the written watermark was recorded")
		}
		if m.Received.Before(prev) {
			t.Errorf("receive times go backwards at %v", m.Received)
		}
		prev = m.Received
	}
}
