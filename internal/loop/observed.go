package loop

import "time"

// ObservedStepSection is the section of the state file each load's observed
// step is kept in, by load name, beside the sections of other records
// (DEC-STATE-IN-ONE-ATOMIC-FILE): a load is commanded as coarsely immediately
// after a restart (DEC-RUNTIME-RESOLUTION-FROM-WHAT-THE-DEVICE-REPORTS).
const ObservedStepSection = "observed-step"

// observedStep is one load's kept record: the step in amps, and when it was
// last coarsened, so a commissioning check passed since clears it.
type observedStep struct {
	StepA float64   `json:"step_a"`
	At    time.Time `json:"at"`
}

// restoreObserved tells the load interface each kept step, dropping one a
// commissioning check has passed since.
func (l *Loop) restoreObserved(kept map[string]observedStep) {
	for _, n := range l.o.Loads.Names() {
		r, ok := kept[n]
		if !ok || l.o.CheckedAt != nil && l.o.CheckedAt(n).After(r.At) {
			continue
		}
		l.observed[n] = r
		l.o.Loads.SetObservedStepA(n, r.StepA)
	}
}

// keepObserved hands a step that changed to the writer. The caller holds mu.
func (l *Loop) keepObserved(now time.Time) {
	changed := false
	for _, n := range l.o.Loads.Names() {
		if a := l.o.Loads.ObservedStepA(n); a != l.observed[n].StepA && a > 0 {
			l.observed[n], changed = observedStep{StepA: a, At: now}, true
		}
	}
	if changed {
		l.putObserved()
	}
}

func (l *Loop) putObserved() {
	if l.saver == nil {
		return
	}
	if err := l.saver.PutSection(ObservedStepSection, l.observed); err != nil {
		l.written(err)
	}
}

// ForgetObservedStep clears the named load's observed step: a new
// commissioning check of it has passed, so it is commanded at the configured
// step again, without a restart.
func (l *Loop) ForgetObservedStep(name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.o.Loads.SetObservedStepA(name, 0)
	if _, ok := l.observed[name]; ok {
		delete(l.observed, name)
		l.putObserved()
	}
}
