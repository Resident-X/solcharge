// Package recorder writes the site's measurements, as a run receives them, to
// a recording location in the format internal/realdays reads
// (REQ-SITE-RECORDER-001.C1, REQ-LIVE-SIMULATION-001.C6).
//
// The writer never delays a decision (OBL-SAFETY-001.C11): lines pass through
// a bounded queue to a goroutine that does the file work, and a line that
// cannot be queued or written is dropped and counted, the run saying so once.
package recorder

import (
	"bytes"
	"compress/gzip"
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

// activeWindow is how recently a plain feed file must have been written for it
// to be taken as another run's open file: compression leaves it for a later
// pass, and a temporary compression file that new is left too.
const activeWindow = time.Hour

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
	// Log is where the one notice of dropped lines is written.
	Log io.Writer

	// panicOn, when set, is called with each line the writer takes, so a test
	// can force a panic inside the writer.
	panicOn func(entry)
	// writeFn, when set, replaces the file write, so a test can force a short or
	// failed write.
	writeFn func(f *os.File, b []byte) (int, error)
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
	close(r.ch)
	r.mu.Unlock()
	<-r.done
}

// Observe queues each reading the observation holds that is newer than the
// last one written for that measurement, in order of receipt. It never
// blocks.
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
		if m.Received.Before(r.lastW) {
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
		select {
		case r.ch <- entry{m, b}:
			r.lastW = m.Received
		default:
			r.drop("the queue to the writer is full")
		}
	}
}

// drop counts a dropped line and says so once.
func (r *Recorder) drop(why string) {
	r.dropped.Add(1)
	r.noted.Do(func() {
		if r.o.Log != nil {
			fmt.Fprintf(r.o.Log, "recording: lines are being dropped (%s); the run goes on, and later drops are counted, not repeated\n", why)
		}
	})
}

// writer is the file work, on its own goroutine.
type writer struct {
	r      *Recorder
	f      *os.File
	off    int64  // bytes of whole lines in f, the point a failed write is cut back to
	day    string // the day f, or the held lines, belong to
	failed string // a day whose file failed; its lines are dropped
	held   []entry
	maint  string          // the local date maintenance last ran for
	dead   bool            // a panic stopped recording for the rest of the run
	own    map[string]bool // plain feed files this run wrote and closed
}

func (r *Recorder) write() {
	defer close(r.done)
	w := &writer{r: r, own: map[string]bool{}}
	w.guard(w.maintain)
	for e := range r.ch {
		if w.dead {
			r.drop("recording has stopped")
			continue
		}
		w.guard(func() {
			if r.o.panicOn != nil {
				r.o.panicOn(e)
			}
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
			w.r.drop(fmt.Sprintf("the recorder failed: %v; recording has stopped", p))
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

// openPath is the file being written, empty when none is.
func (w *writer) openPath() string {
	if w.f == nil {
		return ""
	}
	return w.f.Name()
}

func (w *writer) closeFile() {
	if w.f != nil {
		_ = w.f.Close() // every line was written whole; a close error loses nothing more
		w.own[w.f.Name()] = true
		w.f = nil
	}
}

func (w *writer) put(e entry) {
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
		f, err := w.open(day)
		if err != nil {
			w.fail(day, err, 1+len(w.held))
			return
		}
		w.f = f
		held := w.held
		w.held = nil
		for _, h := range held {
			if !w.out(h) {
				return
			}
		}
	}
	w.out(e)
}

// fail gives up the day's file and drops n lines.
func (w *writer) fail(day string, err error, n int) {
	w.failed, w.held = day, nil
	w.closeFile()
	for i := 0; i < n; i++ {
		w.r.drop("the recording location cannot be written: " + err.Error())
	}
}

func (w *writer) out(e entry) bool {
	write := func(f *os.File, b []byte) (int, error) { return f.Write(b) }
	if w.r.o.writeFn != nil {
		write = w.r.o.writeFn
	}
	n, err := write(w.f, e.line)
	if err != nil || n != len(e.line) {
		if err == nil {
			err = io.ErrShortWrite
		}
		w.rollback()
		w.fail(w.day, err, 1)
		return false
	}
	w.off += int64(len(e.line))
	return true
}

// rollback cuts the open file back to its last whole line after a failed or
// short write, and removes it when no whole line was ever written to it, so
// the file never holds a partial line (REQ-SITE-RECORDER-001.C1).
func (w *writer) rollback() {
	if w.f == nil {
		return
	}
	_ = w.f.Truncate(w.off) // a failure here is left to the repair at the next start
	if w.off == 0 {
		_ = os.Remove(w.f.Name())
		_ = w.f.Close()
		w.f = nil
	}
}

// repairFile cuts a trailing partial line, or a final line the reader cannot
// parse, off a plain feed file, and removes the file when no whole line
// remains, so a crash or a full disk never leaves a file the reader refuses
// (REQ-SITE-RECORDER-001.C1).
func repairFile(p string) {
	data, err := os.ReadFile(p)
	if err != nil {
		return
	}
	keep := bytes.LastIndexByte(data, '\n') + 1
	if keep > 0 {
		start := bytes.LastIndexByte(data[:keep-1], '\n') + 1
		last := data[start:keep]
		if len(bytes.TrimSpace(last)) > 0 {
			if _, perr := realdays.ReadRecording(bytes.NewReader(last)); perr != nil {
				keep = start
			}
		}
	}
	if len(bytes.TrimSpace(data[:keep])) == 0 {
		_ = os.Remove(p)
		return
	}
	if keep != len(data) {
		_ = os.Truncate(p, int64(keep))
	}
}

// repairDay repairs each plain feed file of a day that this run does not have
// open and that is not another run's recently written file; this run's own
// closed files are repaired too.
func repairDay(dir, skip string, now time.Time, own map[string]bool) {
	plain, _ := filepath.Glob(filepath.Join(dir, "feed*.jsonl"))
	for _, p := range plain {
		if p == skip || (!own[p] && recent(p, now)) {
			continue
		}
		repairFile(p)
	}
}

func (w *writer) open(day string) (*os.File, error) {
	dir := filepath.Join(w.r.o.Dir, day)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	f, err := os.OpenFile(filepath.Join(dir, "feed-"+w.r.o.RunID+".jsonl"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return nil, err
	}
	w.off = 0
	if fi, err := f.Stat(); err == nil {
		w.off = fi.Size()
	}
	return f, nil
}

// maintain compresses each finished day and removes the days past the
// retention, for the local date now. It touches only day folders under the
// recording location.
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
			repairDay(dir, w.openPath(), w.r.o.Clock.Now(), w.own)
			continue
		}
		if n := w.r.o.Retention; n > 0 && int(now.Sub(d).Hours()/24) > n {
			_ = os.RemoveAll(dir) // a failed removal is tried again at the next start or day
			continue
		}
		compressDay(dir, w.openPath(), w.r.o.Clock.Now(), w.own)
	}
}

// compressDay compresses each plain feed file of a finished day: to a name the
// reader ignores, renamed into place, then the plain file removed. A plain file
// that already has its compressed copy is removed, so no day is read twice.
func compressDay(dir, skip string, now time.Time, own map[string]bool) {
	stale, _ := filepath.Glob(filepath.Join(dir, ".tmp-feed*.gz"))
	for _, t := range stale {
		if recent(t, now) {
			continue // another run may be writing it
		}
		_ = os.Remove(t) // left by a crash mid-compression
	}
	repairDay(dir, skip, now, own)
	plain, _ := filepath.Glob(filepath.Join(dir, "feed*.jsonl"))
	for _, p := range plain {
		if p == skip || (!own[p] && recent(p, now)) {
			continue
		}
		gz := p + ".gz"
		if _, err := os.Stat(gz); err == nil {
			_ = os.Remove(p)
			continue
		}
		tmp := filepath.Join(dir, ".tmp-"+strings.TrimSuffix(filepath.Base(p), ".jsonl")+".gz")
		if err := gzipFile(p, tmp); err != nil {
			_ = os.Remove(tmp)
			continue
		}
		if err := os.Rename(tmp, gz); err != nil {
			_ = os.Remove(tmp)
			continue
		}
		_ = os.Remove(p)
	}
}

// recent says the file was modified within the active window of now.
func recent(p string, now time.Time) bool {
	fi, err := os.Stat(p)
	if err != nil {
		return false // gone: nothing to take as another run's open file
	}
	d := now.Sub(fi.ModTime())
	return d < activeWindow && d > -activeWindow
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
