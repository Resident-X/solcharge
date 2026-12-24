package simstate_test

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/Resident-X/solcharge/internal/simstate"
	"github.com/Resident-X/solcharge/internal/state"
)

// REQ-LIVE-SIMULATION-001.C9, DEC-SIMULATED-STATE-SURVIVES-RESTART: the state a
// household set on a simulated device is read back as it was written, from a
// directory apart from the site's, and the site's own state file is neither
// read nor written.
func TestKeptStateIsReadBackApartFromTheSites(t *testing.T) {
	site := t.TempDir()
	dir := simstate.Dir(site)
	if dir == site {
		t.Fatal("the simulation's state is kept in the site's own directory")
	}
	if _, err := simstate.Read(dir); !errors.Is(err, state.ErrMissing) {
		t.Fatalf("nothing kept reads as %v, want a missing file", err)
	}
	w := simstate.NewWriter(dir)
	want := simstate.Devices{"car": {Plugged: false, SoCPct: 63.5}, "other": {Plugged: true, SoCPct: 10}}
	w.Put(simstate.Devices{"car": {Plugged: true, SoCPct: 1}})
	w.Put(want)
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	got, err := simstate.Read(dir)
	if err != nil || len(got) != 2 || got["car"] != want["car"] || got["other"] != want["other"] {
		t.Errorf("read back %v (%v), want %v", got, err, want)
	}
	if _, err := os.Stat(filepath.Join(site, state.FileName)); err == nil {
		t.Error("the site's state file was written")
	}
}

// REQ-LIVE-SIMULATION-001.C9:
// A kept file that cannot be read is reported, never overwritten.
func TestUnreadableKeptStateIsNotOverwritten(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(state.Path(dir), []byte(`{"schema_version": 99, "sections": {}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := simstate.Read(dir); !errors.Is(err, state.ErrNewer) {
		t.Fatalf("a newer file reads as %v", err)
	}
	w := simstate.NewWriter(dir)
	w.Put(simstate.Devices{"car": {Plugged: true}})
	_ = w.Close()
	b, _ := os.ReadFile(state.Path(dir))
	if string(b) != `{"schema_version": 99, "sections": {}}` {
		t.Errorf("a newer-versioned file was overwritten: %s", b)
	}
}
