// Package simstate keeps the state a household has set on the simulated
// devices of a simulation run (a vehicle's connection and state of charge)
// across a restart of the run (REQ-LIVE-SIMULATION-001.C9,
// DEC-SIMULATED-STATE-SURVIVES-RESTART). It is kept in its own directory
// beside the site's state directory, apart from the site's own state, written
// with the state file's atomic writer, and holds no credential; the site's
// records are never read for it or rewritten by it.
package simstate

import (
	"path/filepath"

	"github.com/Resident-X/solcharge/internal/state"
)

// DirName is the directory, under the site's state directory, the simulated
// devices' state is kept in.
const DirName = "simulation"

// Section is the section of the file the devices' state is kept in.
const Section = "devices"

// Dir is where the simulated devices' state is kept for a site whose state
// directory is stateDir.
func Dir(stateDir string) string { return filepath.Join(stateDir, DirName) }

// Device is the household-set state of one simulated device: a charger's
// vehicle, or an on/off load's satisfied state.
type Device struct {
	// Plugged is whether its vehicle is connected, SoCPct its state of charge
	// in percent.
	Plugged bool    `json:"plugged"`
	SoCPct  float64 `json:"soc_pct"`
	// Satisfied is whether a simulated on/off load has all it needs; left out
	// when unset, so older records still read and a charger's entry is as it was.
	Satisfied bool `json:"satisfied,omitempty"`
}

// Devices are the simulated devices' state by load name.
type Devices map[string]Device

// Read reads the kept state in dir. A missing, unreadable or newer-versioned
// file gives no state and the reason, so a caller reports it once and goes on
// with the devices' defaults.
func Read(dir string) (Devices, error) {
	f, err := state.Read(dir)
	if err != nil {
		return Devices{}, err
	}
	var d Devices
	if _, err := f.Get(Section, &d); err != nil || d == nil {
		return Devices{}, err
	}
	return d, nil
}

// Writer keeps the state off the caller's path.
type Writer struct{ w *state.Writer }

// NewWriter is a writer of the state kept in dir.
func NewWriter(dir string) *Writer { return &Writer{w: state.NewWriter(dir)} }

// Put hands the writer the state to keep next and returns at once.
func (w *Writer) Put(d Devices) { _ = w.w.PutSection(Section, d) }

// Close waits for the last state put to be written.
func (w *Writer) Close() error { return w.w.Close() }
