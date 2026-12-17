// Package recorder writes the site's measurements, as a run receives them, to
// a recording location in the format internal/realdays reads
// (REQ-SITE-RECORDER-001.C1, REQ-LIVE-SIMULATION-001.C6).
//
// The writer never delays a decision (OBL-SAFETY-001.C11): lines pass through
// a bounded queue to a goroutine that does the file work, and a line that
// cannot be queued or written is dropped and counted, the run saying so once.
// Lines are held for a short reorder window and queued sorted by receive time,
// so a reading that reaches the recorder slightly out of receipt order is
// recorded in its place (REQ-SITE-RECORDER-001.C2).
package recorder

import (
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Resident-X/solcharge/internal/clock"
	"github.com/Resident-X/solcharge/internal/core/site"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/realdays"
)

// DayLayout names a day's folder: the local date, so name order is date order.
const DayLayout = "2006-01-02"

// QueueLen is how many lines may wait for the writer before more are dropped.
const QueueLen = 4096

// maxHeld is how many lines are held for a day until its first grid line.
const maxHeld = 64

// Options configures a Recorder.
type Options struct {
	// Dir is the recording location; Retention how many days a day is kept
	// (zero keeps every day).
	Dir       string
	Retention int
	// Zone is the site's time zone, which decides each line's day.
	Zone  *time.Location
	Clock clock.Clock
	// RunID names this run's feed files; unique to the run.
	RunID string
	// Simulated marks each load's draw as a simulated device's, not real.
	Simulated bool
	// ReorderWindow is how far behind the newest receive time seen a reading
	// may be and still be recorded in its place; zero is strict receipt order.
	ReorderWindow time.Duration
	// Log is where the one notice of dropped lines is written.
	Log io.Writer
	// Write, when set, replaces the file write of each batch of lines, so a
	// test can give the recorder a slow, blocked or failing recording
	// location; unset is the file write.
	Write func(f *os.File, b []byte) (int, error)

	// panicOn, when set, is called with each line the writer takes, so a test
	// can force a panic inside the writer.
	panicOn func(entry)
	// afterCreate, when set, is called between creating a feed file and
	// locking it, so a test can remove the file there.
	afterCreate func(path string)
}

type entry struct {
	m    realdays.Measurement
	line []byte
}

// Recorder records what a control loop observes.
type Recorder struct {
	o  Options
	ch chan entry

	mu     sync.Mutex // guards the observer's state and closed
	closed bool
	last   map[string]time.Time // latest received time written per measurement
	lastW  time.Time            // receive time of the latest line queued
	newest time.Time            // latest receive time seen
	held   []entry              // lines held for the reorder window, sorted by receive time

	dropped atomic.Int64
	noted   sync.Once
	done    chan struct{}
}

// New starts a recorder. At start the writer compresses each finished day and
// removes the days older than the retention.
func New(o Options) *Recorder {
	if o.Zone == nil {
		o.Zone = time.UTC
	}
	r := &Recorder{o: o, ch: make(chan entry, QueueLen), last: map[string]time.Time{}, done: make(chan struct{})}
	go r.write()
	return r
}

// Dropped is how many lines were dropped.
func (r *Recorder) Dropped() int64 { return r.dropped.Load() }

// Close writes what is queued and closes the file.
func (r *Recorder) Close() {
	r.mu.Lock()
	if r.closed {
		r.mu.Unlock()
		return
	}
	r.closed = true
	r.release(true)
	close(r.ch)
	r.mu.Unlock()
	<-r.done
}

// Observe takes each reading the observation holds that is newer than the
// last one taken for that measurement and holds it for the reorder window,
// queuing lines sorted by receive time once they are older than the window
// behind the newest seen. A reading later than the window is dropped and
// counted; one late by exactly the window is kept (REQ-SITE-RECORDER-001.C2).
// It never blocks.
func (r *Recorder) Observe(o loop.Observation) {
	var ms []realdays.Measurement
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.closed {
		return
	}
	add := func(key, role, name, origin string, rd site.Reading) {
		if rd.Replayed || rd.Received.IsZero() || !rd.Received.After(r.last[key]) {
			return
		}
		r.last[key] = rd.Received
		ms = append(ms, realdays.Measurement{Received: rd.Received, Source: rd.SourceTime, Role: role, Name: name, Origin: origin, Value: rd.Value})
	}
	in := o.Real
	add("site/grid", realdays.RoleSite, realdays.NameGrid, realdays.OriginReal, in.Grid)
	add("site/pv", realdays.RoleSite, realdays.NamePV, realdays.OriginReal, in.PV)
	if o.Cfg.BatteryDeclared {
		add("site/battery", realdays.RoleSite, realdays.NameBattery, realdays.OriginReal, in.Battery)
	}
	origin := realdays.OriginReal
	if r.o.Simulated {
		origin = realdays.OriginSimulated
	}
	for _, l := range o.Loads {
		add("load/"+l.Name, realdays.RoleLoad, l.Name, origin, l.Draw)
	}
	sort.SliceStable(ms, func(i, j int) bool { return ms[i].Received.Before(ms[j].Received) })
	for _, m := range ms {
		if m.Received.After(r.newest) {
			r.newest = m.Received
		}
		if r.newest.Sub(m.Received) > r.o.ReorderWindow || m.Received.Before(r.lastW) {
			r.drop("a reading arrived out of order of receipt")
			continue
		}
		if math.IsInf(m.Value, 0) {
			m.Value = math.NaN()
		}
		b, err := realdays.EncodeLine(m)
		if err != nil {
			r.drop(err.Error())
			continue
		}
		i := sort.Search(len(r.held), func(i int) bool { return r.held[i].m.Received.After(m.Received) })
		r.held = append(r.held, entry{})
		copy(r.held[i+1:], r.held[i:])
		r.held[i] = entry{m, b}
	}
	r.release(false)
}

// release queues the held lines older than the reorder window behind the
// newest receive time seen, all of them when all is set, and the oldest ones
// early when more are held than the queue holds; none is dropped for being
// held. A zero window holds nothing.
func (r *Recorder) release(all bool) {
	n := 0
	for n < len(r.held) && (all || r.o.ReorderWindow == 0 || r.newest.Sub(r.held[n].m.Received) > r.o.ReorderWindow || len(r.held)-n > QueueLen) {
		e := r.held[n]
		select {
		case r.ch <- e:
			r.lastW = e.m.Received
		default:
			r.drop("the queue to the writer is full")
		}
		n++
	}
	r.held = append(r.held[:0], r.held[n:]...)
}

// drop counts a dropped line and says so once.
func (r *Recorder) drop(why string) {
	r.dropped.Add(1)
	r.noted.Do(func() {
		if r.o.Log != nil {
			_, _ = fmt.Fprintf(r.o.Log, "recording: lines are being dropped (%s); the run goes on, and later drops are counted, not repeated\n", why)
		}
	})
}

// writer is the file work, on its own goroutine.
type writer struct {
	r      *Recorder
	f      *os.File // locked for as long as it is open
	off    int64    // end of the last whole batch in f, the point a failed write is cut back to
	day    string   // the day f, or the held lines, belong to
	failed string   // a day whose file failed; its lines are dropped
	held   []entry
	batch  []entry // the batch in flight, counted whole if the writer panics
	maint  string  // the local date maintenance last ran for
	dead   bool    // a panic stopped recording for the rest of the run
}

func (r *Recorder) write() {
	defer close(r.done)
	w := &writer{r: r}
	w.guard(w.maintain)
	for e := range r.ch {
		if w.dead {
			r.drop("recording has stopped")
			continue
		}
		w.guard(func() {
			w.put(e)
		})
	}
	w.guard(func() {
		w.closeFile()
		w.discardHeld()
	})
}

// guard runs file work so that no defect in it can stop the run
// (OBL-SAFETY-001.C11): a panic stops recording for the rest of the run, the
// line in hand and the held lines are dropped, and the run says so once.
func (w *writer) guard(f func()) {
	defer func() {
		if p := recover(); p != nil {
			w.dead = true
			n := len(w.batch) // the line in hand is in the batch once it is formed
			if n == 0 {
				n = 1
			}
			for i := 0; i < n; i++ {
				w.r.drop(fmt.Sprintf("the recorder failed: %v; recording has stopped", p))
			}
			w.batch = nil
			for range w.held {
				w.r.drop("recording has stopped")
			}
			w.held = nil
			if w.f != nil {
				_ = w.f.Close()
				w.f = nil
			}
		}
	}()
	f()
}

// discardHeld drops each line held for a day that saw no grid line.
func (w *writer) discardHeld() {
	for range w.held {
		w.r.drop("no grid reading yet")
	}
	w.held = nil
}

func (w *writer) today() string { return w.r.o.Clock.Now().In(w.r.o.Zone).Format(DayLayout) }

// closeFile closes the open file, which releases its lock; every batch in it
// was written whole, so a close error loses nothing more.
func (w *writer) closeFile() {
	if w.f != nil {
		_ = w.f.Close()
		w.f = nil
	}
}

func (w *writer) put(e entry) {
	w.batch = nil
	day := e.m.Received.In(w.r.o.Zone).Format(DayLayout)
	if day != w.day {
		w.closeFile()
		w.discardHeld()
		w.day = day
	}
	if t := w.today(); t != w.maint {
		w.maintain()
	}
	if day == w.failed {
		w.r.drop("the recording location cannot be written")
		return
	}
	batch := []entry{e}
	if w.f == nil {
		isGrid := e.m.Role == realdays.RoleSite && e.m.Name == realdays.NameGrid
		if !isGrid {
			if len(w.held) >= maxHeld {
				w.r.drop("no grid reading yet")
				return
			}
			w.held = append(w.held, e)
			return
		}
		// The first batch of a file holds its first grid line: held lines are
		// released only by it.
		batch = append(w.held, e)
		w.held = nil
		w.batch = batch
		if w.r.o.panicOn != nil {
			w.r.o.panicOn(e)
		}
		f, err := w.open(day)
		if err != nil {
			w.fail(day, err, len(batch))
			return
		}
		w.f = f
	}
	if w.batch == nil {
		w.batch = batch
		if w.r.o.panicOn != nil {
			w.r.o.panicOn(e)
		}
	}
	w.out(batch)
	w.batch = nil
}

// fail gives up the day's file and drops n lines.
func (w *writer) fail(day string, err error, n int) {
	w.failed, w.held = day, nil
	w.closeFile()
	for i := 0; i < n; i++ {
		w.r.drop("the recording location cannot be written: " + err.Error())
	}
}

// out writes a batch, the lines of one observation with any lines held for it,
// in a single write. A failed or short write cuts the file back to the end of
// the last whole batch, counts the whole batch as dropped, and removes a file
// left empty, so a feed file is always whole lines holding a grid line
// (REQ-SITE-RECORDER-001.C1, DEC-RECORD-ONLY-SITE-MEASUREMENTS).
func (w *writer) out(batch []entry) {
	var buf []byte
	for _, e := range batch {
		buf = append(buf, e.line...)
	}
	write := func(f *os.File, b []byte) (int, error) { return f.Write(b) }
	if w.r.o.Write != nil {
		write = w.r.o.Write
	}
	n, err := write(w.f, buf)
	if err == nil && n != len(buf) {
		err = io.ErrShortWrite
	}
	if err != nil {
		_ = w.f.Truncate(w.off) // a failure here is left to the repair at the next start
		if w.off == 0 {
			_ = os.Remove(w.f.Name())
		}
		w.fail(w.day, err, len(batch))
		return
	}
	w.off += int64(len(buf))
}

// open opens the run's feed file for the day and locks it for as long as it
// stays open.
func (w *writer) open(day string) (*os.File, error) {
	dir := filepath.Join(w.r.o.Dir, day)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	p := filepath.Join(dir, "feed-"+w.r.o.RunID+".jsonl")
	var f *os.File
	for try := 0; f == nil; try++ {
		c, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
		if err != nil {
			return nil, err
		}
		if w.r.o.afterCreate != nil {
			w.r.o.afterCreate(p)
		}
		held, same := lockVerified(c, p)
		if !held {
			return nil, errors.New("the feed file is held by another run")
		}
		if same {
			f = c
		} else if try > 0 {
			return nil, errors.New("the feed file was replaced while it was being locked")
		}
	}
	w.off = 0
	if fi, err := f.Stat(); err == nil {
		w.off = fi.Size()
	}
	return f, nil
}

// lockPlain opens a plain feed file and takes its lock without waiting; nil
// means a live run owns it (or it is gone), and it is left alone.
func lockPlain(p string) *os.File {
	f, err := os.OpenFile(p, os.O_RDWR, 0)
	if err != nil {
		return nil
	}
	if _, same := lockVerified(f, p); !same {
		return nil
	}
	return f
}

// lockVerified is the one way a feed file is locked: it takes the lock without
// waiting and checks the handle is still the file at the path, so a lock is
// never held on a file another run removed or replaced. When it reports not
// held, or not the same file, the handle is closed (DEC-RECORD-ONLY-SITE-MEASUREMENTS).
func lockVerified(f *os.File, p string) (held, same bool) {
	if !tryLock(f) {
		_ = f.Close()
		return false, false
	}
	if a, err := f.Stat(); err == nil {
		if b, err := os.Stat(p); err == nil && os.SameFile(a, b) {
			return true, true
		}
	}
	_ = f.Close() // replaced or removed since it was opened
	return true, false
}

// repair keeps the longest prefix of whole lines the reader parses of a locked
// feed file, and removes the file when that prefix is empty or holds no grid
// reading, so a crash or a full disk never leaves a file the reader refuses
// (REQ-SITE-RECORDER-001.C1). It says whether the file remains.
func repair(f *os.File) bool {
	data, err := io.ReadAll(f)
	if err != nil {
		return false
	}
	keep, hasGrid := realdays.ValidPrefix(data)
	if keep == 0 || !hasGrid {
		_ = os.Remove(f.Name())
		return false
	}
	if keep != len(data) {
		_ = f.Truncate(int64(keep))
	}
	return true
}

// maintain repairs every feed file no live run holds, compresses each
// finished day and removes the days past the retention, for the local date
// now. It touches only day folders under the recording location.
func (w *writer) maintain() {
	today := w.today()
	w.maint = today
	ents, err := os.ReadDir(w.r.o.Dir)
	if err != nil {
		return
	}
	now, _ := time.Parse(DayLayout, today)
	for _, e := range ents {
		d, err := time.Parse(DayLayout, e.Name())
		if err != nil || !e.IsDir() {
			continue
		}
		dir := filepath.Join(w.r.o.Dir, e.Name())
		if e.Name() >= today {
			repairDay(dir)
			continue
		}
		if n := w.r.o.Retention; n > 0 && int(now.Sub(d).Hours()/24) > n {
			if !dayLocked(dir) {
				_ = os.RemoveAll(dir) // a failed removal is tried again at the next start or day
			}
			continue
		}
		compressDay(dir)
	}
}

// dayLocked says a live run holds a feed file of the day.
func dayLocked(dir string) bool {
	plain, _ := filepath.Glob(filepath.Join(dir, "feed*.jsonl"))
	for _, p := range plain {
		f := lockPlain(p)
		if f == nil {
			if exists(p) {
				return true
			}
			continue
		}
		_ = f.Close()
	}
	return false
}

func exists(p string) bool { _, err := os.Stat(p); return err == nil }

// repairDay repairs each plain feed file of a day that no live run holds.
func repairDay(dir string) {
	plain, _ := filepath.Glob(filepath.Join(dir, "feed*.jsonl"))
	for _, p := range plain {
		if f := lockPlain(p); f != nil {
			repair(f)
			_ = f.Close()
		}
	}
}

// compressDay compresses each plain feed file of a finished day that no live
// run holds, once repaired: to a name the reader ignores, renamed into place,
// then the plain file removed. A plain file that already has its compressed
// copy is removed, so no day is read twice.
func compressDay(dir string) {
	stale, _ := filepath.Glob(filepath.Join(dir, ".tmp-feed*.gz"))
	for _, t := range stale {
		// A temporary file belongs to the compression of its plain file, which
		// the compressing run holds locked; with it free or gone, the temporary
		// file was left by a crash mid-compression.
		src := filepath.Join(dir, strings.TrimSuffix(strings.TrimPrefix(filepath.Base(t), ".tmp-"), ".gz")+".jsonl")
		if f := lockPlain(src); f != nil {
			_ = os.Remove(t)
			_ = f.Close()
		} else if !exists(src) {
			_ = os.Remove(t)
		}
	}
	plain, _ := filepath.Glob(filepath.Join(dir, "feed*.jsonl"))
	for _, p := range plain {
		f := lockPlain(p)
		if f == nil {
			continue
		}
		compressLocked(dir, p, f)
		_ = f.Close()
	}
}

func compressLocked(dir, p string, f *os.File) {
	if !repair(f) {
		return
	}
	gz := p + ".gz"
	if exists(gz) {
		_ = os.Remove(p)
		return
	}
	tmp := filepath.Join(dir, ".tmp-"+strings.TrimSuffix(filepath.Base(p), ".jsonl")+".gz")
	if err := gzipFile(p, tmp); err != nil {
		_ = os.Remove(tmp)
		return
	}
	if err := os.Rename(tmp, gz); err != nil {
		_ = os.Remove(tmp)
		return
	}
	_ = os.Remove(p)
}

func gzipFile(src, dst string) (err error) {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer func() { _ = in.Close() }() // read-only
	out, err := os.OpenFile(dst, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o644)
	if err != nil {
		return err
	}
	zw := gzip.NewWriter(out)
	_, err = io.Copy(zw, in)
	if e := zw.Close(); err == nil {
		err = e
	}
	if e := out.Sync(); err == nil {
		err = e
	}
	if e := out.Close(); err == nil {
		err = e
	}
	return err
}
