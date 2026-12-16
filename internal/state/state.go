// Package state is the one state file: what the system keeps across restarts
// (commissioning passes now, energy totals and records later) in one file in
// the configured state directory, apart from the installation configuration
// (DEC-STATE-IN-ONE-ATOMIC-FILE). The file carries a schema version and named
// sections, each owned by the package that writes it. A write replaces the file
// atomically and runs off the decision path ([Writer]), so deciding never waits
// on storage. A missing, corrupt or newer-versioned file reads as an error the
// caller reports once and starts from empty state.
package state

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
)

// SchemaVersion is the version of the file's layout this package reads and
// writes. A file of a newer version is never read or overwritten.
const SchemaVersion = 1

// FileName is the name of the state file in the state directory.
const FileName = "state.json"

// The reasons a state file reads as empty.
var (
	// ErrMissing: there is no state file in the directory.
	ErrMissing = errors.New("there is no state file")
	// ErrCorrupt: the file cannot be read as a state file.
	ErrCorrupt = errors.New("the state file cannot be read")
	// ErrUnreadable: the file is there but reading it failed (permissions, an
	// I/O error, a directory in its place). Its content is unknown, so it is
	// never overwritten.
	ErrUnreadable = errors.New("the state file could not be read")
	// ErrNewer: the file is of a newer schema version than this system reads.
	ErrNewer = errors.New("the state file is of a newer version than this system reads")
)

// File is the content of the state file: its schema version and its named
// sections.
type File struct {
	SchemaVersion int                        `json:"schema_version"`
	Sections      map[string]json.RawMessage `json:"sections"`
}

// Path is the state file in dir.
func Path(dir string) string { return filepath.Join(dir, FileName) }

// Empty is a file with no section.
func Empty() File { return File{SchemaVersion: SchemaVersion, Sections: map[string]json.RawMessage{}} }

// Read reads the state file in dir. It gives an empty file, with the reason as
// the error, for a missing ([ErrMissing]), unreadable or malformed
// ([ErrCorrupt]) or newer-versioned ([ErrNewer]) file, so a caller that
// reports the error once and goes on starts from empty state.
func Read(dir string) (File, error) {
	b, err := os.ReadFile(Path(dir))
	switch {
	case errors.Is(err, os.ErrNotExist):
		return Empty(), ErrMissing
	case err != nil:
		return Empty(), fmt.Errorf("%w: %v", ErrUnreadable, err)
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	var f File
	if err := dec.Decode(&f); err != nil {
		return Empty(), fmt.Errorf("%w: %v", ErrCorrupt, err)
	}
	switch {
	case f.SchemaVersion > SchemaVersion:
		return Empty(), fmt.Errorf("%w: it is version %d and this system reads version %d", ErrNewer, f.SchemaVersion, SchemaVersion)
	case f.SchemaVersion < 1 || f.Sections == nil:
		return Empty(), fmt.Errorf("%w: it has no schema version or no sections", ErrCorrupt)
	}
	return f, nil
}

// Get reads the named section into v, and reports whether the file holds it. A
// section that cannot be read as v is an error.
func (f File) Get(section string, v any) (bool, error) {
	raw, ok := f.Sections[section]
	if !ok {
		return false, nil
	}
	if err := json.Unmarshal(raw, v); err != nil {
		return false, fmt.Errorf("%w: section %s: %v", ErrCorrupt, section, err)
	}
	return true, nil
}

// With is a copy of the file with the named section set to v.
func (f File) With(section string, v any) (File, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return f, err
	}
	out := File{SchemaVersion: SchemaVersion, Sections: map[string]json.RawMessage{}}
	for k, s := range f.Sections {
		out.Sections[k] = s
	}
	out.Sections[section] = raw
	return out, nil
}

// Write replaces the state file in dir with f atomically: it is written whole
// to a file beside it, flushed, then renamed over it, so a reader sees the
// whole old file or the whole new one and a crash leaves one of them.
func Write(dir string, f File) error {
	f.SchemaVersion = SchemaVersion
	if f.Sections == nil {
		f.Sections = map[string]json.RawMessage{}
	}
	b, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, FileName+".*.tmp")
	if err != nil {
		return err
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		return fail(err)
	}
	if err := tmp.Sync(); err != nil {
		return fail(err)
	}
	if err := tmp.Close(); err != nil {
		_ = os.Remove(name)
		return err
	}
	if err := os.Rename(name, Path(dir)); err != nil {
		_ = os.Remove(name)
		return err
	}
	return nil
}

// Writer writes the state file off the caller's path: [Writer.Put] hands it the
// latest content and returns at once, and a goroutine of its own writes it, so
// the caller never waits on storage. Content put while a write is under way
// replaces any waiting, so only the newest is written next.
type Writer struct {
	dir   string
	write func(dir string, f File) error

	// onWrite, where set, is told the outcome of each write.
	onWrite func(error)

	mu      sync.Mutex
	pending *File
	// sections wait to replace only their own section of the file as it is
	// when written ([Writer.PutSection]).
	sections map[string]json.RawMessage
	err      error
	wake     chan struct{}
	done     chan struct{}
	closed   bool
	// writing is a write taken from pending and not yet finished, its outcome
	// told; under mu.
	writing bool
}

// NewWriter is a writer of the state file in dir.
func NewWriter(dir string) *Writer { return newWriter(dir, Write) }

// NewNotifyingWriter is a writer of the state file in dir that tells onWrite
// the outcome of each write, from its own goroutine.
func NewNotifyingWriter(dir string, onWrite func(error)) *Writer {
	w := newWriter(dir, Write)
	w.onWrite = onWrite
	return w
}

// NewNotifyingWriterWith is [NewNotifyingWriter] writing with write instead of
// [Write]; nil write means [Write]. It is the seam by which a scenario gives
// the writer slow, blocked or failing storage.
func NewNotifyingWriterWith(dir string, write func(string, File) error, onWrite func(error)) *Writer {
	if write == nil {
		write = Write
	}
	w := newWriter(dir, write)
	w.onWrite = onWrite
	return w
}

// newWriter is a writer that writes with write, which a test replaces.
func newWriter(dir string, write func(string, File) error) *Writer {
	w := &Writer{dir: dir, write: write, wake: make(chan struct{}, 1), done: make(chan struct{})}
	go w.run()
	return w
}

// Put hands the writer the content the state file is to hold next, and
// returns at once.
func (w *Writer) Put(f File) {
	w.mu.Lock()
	if !w.closed {
		w.pending = &f
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// PutSection hands the writer the content one section is to hold next, and
// returns at once. The write reads the file as it is then and replaces only
// that section, so every other section stays exactly as read; a file of a
// newer version, or one that could not be read, is never overwritten
// ([ErrNewer], [ErrUnreadable]). Content put while a write
// is under way replaces any waiting for the same section.
func (w *Writer) PutSection(section string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	w.mu.Lock()
	if !w.closed {
		if w.sections == nil {
			w.sections = map[string]json.RawMessage{}
		}
		w.sections[section] = raw
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return nil
}

// Protected reports whether a failed [Read] left a file that must not be
// replaced: one a newer version wrote or one that could not be read, either
// of which may hold what a rewrite would lose. A missing file and a malformed
// one hold nothing to keep. Every writer of the state file decides a failed
// read through this one judgement (DEC-STATE-IN-ONE-ATOMIC-FILE).
func Protected(err error) bool {
	return errors.Is(err, ErrNewer) || errors.Is(err, ErrUnreadable)
}

// merged is the file in the writer's directory with the waiting sections set,
// or the error that refuses the write.
func (w *Writer) merged(sections map[string]json.RawMessage) (File, error) {
	f, err := Read(w.dir)
	// A missing file writes fresh and a malformed one holds nothing to keep;
	// a newer file or one whose read failed may hold what a rewrite would lose.
	if Protected(err) {
		return f, err
	}
	out := File{SchemaVersion: SchemaVersion, Sections: map[string]json.RawMessage{}}
	for k, s := range f.Sections {
		out.Sections[k] = s
	}
	for k, s := range sections {
		out.Sections[k] = s
	}
	return out, nil
}

func (w *Writer) run() {
	defer close(w.done)
	for {
		w.mu.Lock()
		f, closed, secs := w.pending, w.closed, w.sections
		w.pending, w.sections = nil, nil
		w.writing = f != nil || secs != nil
		w.mu.Unlock()
		if f != nil || secs != nil {
			var err error
			if f == nil {
				var m File
				if m, err = w.merged(secs); err == nil {
					f = &m
				}
			} else {
				for k, s := range secs {
					g, _ := f.With(k, s)
					f = &g
				}
			}
			if err == nil {
				err = w.write(w.dir, *f)
			}
			if err != nil {
				w.mu.Lock()
				w.err = err
				w.mu.Unlock()
			}
			if w.onWrite != nil {
				w.onWrite(err)
			}
			w.mu.Lock()
			w.writing = false
			w.mu.Unlock()
			continue
		}
		if closed {
			return
		}
		<-w.wake
	}
}

// Pending reports whether content has been handed to the writer and is not yet
// written, its outcome told: the file may not hold the newest content yet. It
// is a count-only view for a test that moves a virtual clock and must hold it
// until what the system handed to storage is on it (PER-MAINTAINER-001.C2); it
// changes nothing the writer does.
func (w *Writer) Pending() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.pending != nil || w.sections != nil || w.writing
}

// Close writes whatever is pending, stops the writer, and gives the last
// error a write met.
func (w *Writer) Close() error {
	w.mu.Lock()
	w.closed = true
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	<-w.done
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.err
}
