package state

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// REQ-COMMISSIONING-CHECK-001.C5, REQ-COMMISSIONING-VALIDITY-001.C1: the file
// carries a schema version and named sections, and what is written is read
// back whole, each section by its name.
func TestSectionsRoundTripWithASchemaVersion(t *testing.T) {
	dir := t.TempDir()
	f, err := Empty().With("alpha", map[string]int{"n": 1})
	if err != nil {
		t.Fatal(err)
	}
	if f, err = f.With("beta", []string{"x"}); err != nil {
		t.Fatal(err)
	}
	if err := Write(dir, f); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(Path(dir))
	if !strings.Contains(string(b), `"schema_version": 1`) {
		t.Errorf("the file carries no schema version:\n%s", b)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	var a map[string]int
	var bb []string
	if ok, err := got.Get("alpha", &a); !ok || err != nil || a["n"] != 1 {
		t.Errorf("section alpha: %v %v %v", ok, err, a)
	}
	if ok, _ := got.Get("beta", &bb); !ok || len(bb) != 1 {
		t.Errorf("section beta: %v", bb)
	}
	if ok, _ := got.Get("gamma", &bb); ok {
		t.Error("a section never written is found")
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE, DEC-STATE-IN-ONE-ATOMIC-FILE: a missing,
// corrupt or newer-versioned file reads as empty, with the reason.
func TestUnreadableFilesReadAsEmptyWithTheReason(t *testing.T) {
	for _, c := range []struct {
		name, content string
		want          error
	}{
		{"missing", "", ErrMissing},
		{"corrupt", "{not json", ErrCorrupt},
		{"empty object", "{}", ErrCorrupt},
		{"newer", `{"schema_version": 2, "sections": {}}`, ErrNewer},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if c.content != "" {
				if err := os.WriteFile(Path(dir), []byte(c.content), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			f, err := Read(dir)
			if !errors.Is(err, c.want) {
				t.Fatalf("error %v, want %v", err, c.want)
			}
			if len(f.Sections) != 0 {
				t.Errorf("a file that cannot be read gives sections: %v", f.Sections)
			}
		})
	}
}

// REQ-COMMISSIONING-CHECK-001.C5: a write replaces the file atomically: a
// failed write leaves the old file whole and no stray file behind.
func TestWriteReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	old, _ := Empty().With("a", 1)
	if err := Write(dir, old); err != nil {
		t.Fatal(err)
	}
	before, _ := os.ReadFile(Path(dir))
	// A directory where the rename must put the file makes the write fail
	// after the content was written beside it.
	bad := filepath.Join(t.TempDir(), "d")
	if err := os.MkdirAll(Path(bad), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := Write(bad, old); err == nil {
		t.Fatal("a write over a directory succeeded")
	}
	if entries, _ := os.ReadDir(bad); len(entries) != 1 {
		t.Errorf("a failed write left %d entries, want the one directory", len(entries))
	}
	next, _ := Empty().With("a", 2)
	if err := Write(dir, next); err != nil {
		t.Fatal(err)
	}
	after, _ := os.ReadFile(Path(dir))
	if string(after) == string(before) {
		t.Error("the file was not replaced")
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("a write left %d files, want the one state file", len(entries))
	}
}

// REQ-COMMISSIONING-CHECK-001.C5: writes run off the caller's path, so
// putting content never waits on storage, and only the newest content waiting
// is written; close writes what is pending.
func TestWriterNeverMakesThePutterWait(t *testing.T) {
	release := make(chan struct{})
	var mu sync.Mutex
	var written []int
	w := newWriter(t.TempDir(), func(_ string, f File) error {
		<-release
		mu.Lock()
		defer mu.Unlock()
		var n int
		_, _ = f.Get("n", &n)
		written = append(written, n)
		return nil
	})
	done := make(chan struct{})
	go func() {
		for i := 1; i <= 5; i++ {
			f, _ := Empty().With("n", i)
			w.Put(f)
		}
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("putting content waited on a write that was blocked")
	}
	close(release)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(written) == 0 || written[len(written)-1] != 5 {
		t.Errorf("the writes were %v, want the last to be the newest content", written)
	}
}

// REQ-RECORDS-PERSIST-001.C1: a section put to the writer replaces only
// that section of the file as it is when written and keeps every other section
// exactly as read; the outcome of each write is told.
func TestPutSectionReplacesOnlyItsSection(t *testing.T) {
	dir := t.TempDir()
	f, _ := Empty().With("commissioning", map[string]int{"n": 1})
	if err := Write(dir, f); err != nil {
		t.Fatal(err)
	}
	was, _ := Read(dir)
	var outcomes []error
	var mu sync.Mutex
	w := NewNotifyingWriter(dir, func(err error) { mu.Lock(); outcomes = append(outcomes, err); mu.Unlock() })
	_ = w.PutSection("energy", map[string]int{"wh": 5})
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := Read(dir)
	if err != nil {
		t.Fatal(err)
	}
	if string(got.Sections["commissioning"]) != string(was.Sections["commissioning"]) {
		t.Errorf("the commissioning section changed: %s, was %s", got.Sections["commissioning"], was.Sections["commissioning"])
	}
	var e map[string]int
	if ok, _ := got.Get("energy", &e); !ok || e["wh"] != 5 {
		t.Errorf("energy section = %v", e)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(outcomes) == 0 || outcomes[len(outcomes)-1] != nil {
		t.Errorf("write outcomes = %v, want a successful write told", outcomes)
	}
}

// DEC-STATE-IN-ONE-ATOMIC-FILE: a file of a newer version is never overwritten
// by a section put, and the refusal is told.
func TestPutSectionNeverOverwritesNewerFile(t *testing.T) {
	dir := t.TempDir()
	const newer = `{"schema_version": 9, "sections": {"x": 1}}`
	if err := os.WriteFile(Path(dir), []byte(newer), 0o600); err != nil {
		t.Fatal(err)
	}
	var told error
	var mu sync.Mutex
	w := NewNotifyingWriter(dir, func(err error) { mu.Lock(); told = err; mu.Unlock() })
	_ = w.PutSection("energy", 1)
	if err := w.Close(); !errors.Is(err, ErrNewer) {
		t.Errorf("close = %v, want %v", err, ErrNewer)
	}
	if b, _ := os.ReadFile(Path(dir)); string(b) != newer {
		t.Errorf("the newer file was overwritten: %s", b)
	}
	mu.Lock()
	defer mu.Unlock()
	if !errors.Is(told, ErrNewer) {
		t.Errorf("told %v, want %v", told, ErrNewer)
	}
}

// REQ-RECORDS-PERSIST-001.C1: a section put keeps the file's other sections;
// a missing file is written fresh, a malformed one has nothing to keep and is
// replaced, and one that is there but cannot be read is left untouched and the
// failed write is told.
func TestPutSectionByReadFailure(t *testing.T) {
	cases := []struct {
		name    string
		setup   func(t *testing.T, dir string)
		wantErr error
		written bool
	}{
		{"missing", func(*testing.T, string) {}, nil, true},
		{"malformed", func(t *testing.T, dir string) {
			if err := os.WriteFile(Path(dir), []byte("{not json"), 0o600); err != nil {
				t.Fatal(err)
			}
		}, nil, true},
		{"a directory in place of the file", func(t *testing.T, dir string) {
			if err := os.MkdirAll(filepath.Join(Path(dir), "sub"), 0o750); err != nil {
				t.Fatal(err)
			}
		}, ErrUnreadable, false},
		{"permission denied", func(t *testing.T, dir string) {
			if os.Getuid() == 0 {
				t.Skip("root reads any file")
			}
			f, _ := Empty().With("commissioning", 1)
			if err := Write(dir, f); err != nil {
				t.Fatal(err)
			}
			if err := os.Chmod(Path(dir), 0o000); err != nil {
				t.Fatal(err)
			}
		}, ErrUnreadable, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			c.setup(t, dir)
			var told error
			var mu sync.Mutex
			w := NewNotifyingWriter(dir, func(err error) { mu.Lock(); told = err; mu.Unlock() })
			_ = w.PutSection("energy", 1)
			err := w.Close()
			mu.Lock()
			defer mu.Unlock()
			if c.wantErr != nil {
				if !errors.Is(err, c.wantErr) || !errors.Is(told, c.wantErr) {
					t.Errorf("close = %v, told = %v, want %v", err, told, c.wantErr)
				}
				if fi, e := os.Stat(Path(dir)); e != nil {
					t.Errorf("the file is gone: %v", e)
				} else if fi.IsDir() {
					if _, e := os.Stat(filepath.Join(Path(dir), "sub")); e != nil {
						t.Errorf("the directory in its place was replaced: %v", e)
					}
				} else if _ = os.Chmod(Path(dir), 0o600); true {
					if b, _ := os.ReadFile(Path(dir)); !strings.Contains(string(b), "commissioning") {
						t.Errorf("the file was overwritten: %s", b)
					}
				}
				return
			}
			if err != nil || told != nil {
				t.Fatalf("close = %v, told = %v, want a write", err, told)
			}
			got, rerr := Read(dir)
			if rerr != nil {
				t.Fatal(rerr)
			}
			if _, ok := got.Sections["energy"]; !ok {
				t.Errorf("energy section not written")
			}
		})
	}
}

// PER-MAINTAINER-001.C2: the writer's pending view counts content from the
// moment it is handed over until its write has finished and been told, so a
// test that moves a virtual clock can hold it until the file holds what was
// handed over; a write that fails is finished too.
func TestWriterPendingCountsContentUntilItsWriteIsTold(t *testing.T) {
	for _, fail := range []bool{false, true} {
		entered, release := make(chan struct{}), make(chan struct{})
		w := newWriter(t.TempDir(), func(dir string, f File) error {
			close(entered)
			<-release
			if fail {
				return errors.New("storage refused")
			}
			return Write(dir, f)
		})
		if w.Pending() {
			t.Fatal("a writer handed nothing has a write pending")
		}
		if err := w.PutSection("n", 1); err != nil {
			t.Fatal(err)
		}
		if !w.Pending() {
			t.Errorf("failing %v: content handed over and not yet written is not pending", fail)
		}
		<-entered
		if !w.Pending() {
			t.Errorf("failing %v: a write under way is not pending", fail)
		}
		close(release)
		err := w.Close()
		if w.Pending() {
			t.Errorf("failing %v: a write that has finished is still pending", fail)
		}
		if fail != (err != nil) {
			t.Errorf("failing %v: the writer gave %v", fail, err)
		}
	}
}
