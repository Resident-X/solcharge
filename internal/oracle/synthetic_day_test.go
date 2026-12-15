package oracle

import (
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/Resident-X/solcharge/internal/core"
	"github.com/Resident-X/solcharge/internal/parity"
	"github.com/Resident-X/solcharge/internal/realdays"
)

// The synthetic day: the released artefact's own simulated day, recorded by its
// release tests as readings in and commands out (cmd/solcharge/testdata), is
// replayed here, on the recording's own virtual clock, through the predecessor
// inside the parity harness, so every reach of the predecessor's decision step
// stays observed and the oracle-import guard is left as it is
// (DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS,
// DEC-ACCOUNTING-REPLAY-ADMITTED-BY-ORACLE-GUARD).

const (
	syntheticDayFile     = "../../cmd/solcharge/testdata/synthetic/day.jsonl"
	syntheticFullDayFile = "../../cmd/solcharge/testdata/synthetic/full_day.jsonl"

	syntheticDayTest     = "TestSyntheticDayCommandsMatchThePredecessor"
	syntheticFullDayTest = "TestSyntheticFullDayCommandsMatchThePredecessor"
)

// syntheticAttribution assigns each way a tick of the synthetic day can differ
// from the predecessor to the divergence of DEC-PREDECESSOR-DIVERGENCES it
// rests on. It only reads the list: an entry citing a key the list lacks is
// refused, and an entry no tick uses is reported.
var syntheticAttribution = map[parity.Difference]string{
	// A rise where the predecessor's evidence rule was still holding: the core
	// counts the site measurements taken once the load's response time has
	// passed.
	{Binding: core.BindingHysteresis, Direction: parity.Above, Hold: string(HoldEvidence), Measured: parity.RunAny}: afterResponse,
	// A rise or start rests on surplus persisted from the first to the latest
	// site measurement showing it; the predecessor's own measured run fell
	// short and it counted time on to the decision.
	{Binding: core.BindingNoSustainedSurplus, Direction: parity.Below, Hold: string(HoldHyst), Measured: parity.RunFellShort}: persisted,
	// Import above the site's import limit reduces the load to off where the
	// predecessor held its floor.
	{Binding: core.BindingImportCap, Direction: parity.Below, Hold: string(HoldStopDelay), Measured: parity.RunAny}: importLimitCutsToOff,
	// The core commands a load's floor at once where the load is regained (a
	// first link, a re-link, or a regain after silence) and holds it until its
	// draw is confirmed; the predecessor, judging the charger itself, holds it
	// off for its own reason: stale site data, or its start delay.
	{Binding: core.BindingLost, Direction: parity.Above, Hold: string(HoldStale), Measured: parity.RunAny}:      linkEstablishmentCommandsFloor,
	{Binding: core.BindingLost, Direction: parity.Above, Hold: string(HoldStartDelay), Measured: parity.RunAny}: linkEstablishmentCommandsFloor,
}

// syntheticFullAttribution is the full day's, holding only what that day
// uses: a rise the predecessor's evidence rule still held, a start its start
// delay still held back (where the core's persisted surplus, counted to the
// latest site measurement, had come), the import limit cutting a load to off,
// and a regained load's floor where the predecessor held off for its start
// delay or because the surplus did not sustain its floor.
var syntheticFullAttribution = map[parity.Difference]string{
	{Binding: core.BindingHysteresis, Direction: parity.Above, Hold: string(HoldEvidence), Measured: parity.RunAny}:   afterResponse,
	{Binding: core.BindingHysteresis, Direction: parity.Above, Hold: string(HoldStartDelay), Measured: parity.RunAny}: persisted,
	{Binding: core.BindingImportCap, Direction: parity.Below, Hold: string(HoldStopDelay), Measured: parity.RunAny}:   importLimitCutsToOff,
	{Binding: core.BindingLost, Direction: parity.Above, Hold: string(HoldBelowFloor), Measured: parity.RunAny}:       linkEstablishmentCommandsFloor,
	{Binding: core.BindingLost, Direction: parity.Above, Hold: string(HoldStartDelay), Measured: parity.RunAny}:       linkEstablishmentCommandsFloor,
}

const (
	importLimitCutsToOff           = "import-limit-cuts-to-off"
	linkEstablishmentCommandsFloor = "link-establishment-commands-floor"
)

// syntheticDays is the harness the synthetic-day replay uses: its registry
// holds the replay alone, judged tick by tick through its own attribution map.
// The predecessor, not the core, is held on the command the load follows, so
// the harness takes the artefact's recorded command for the core's.
var syntheticDays = syntheticHarness(syntheticAttribution)

func syntheticHarness(attribution map[parity.Difference]string) *parity.Harness {
	return &parity.Harness{
		Registry: map[string]parity.Entry{
			syntheticDayTest:     {Status: parity.Attributed},
			syntheticFullDayTest: {Status: parity.Attributed},
		},
		Listed:      parity.ListedDivergences,
		Attribution: attribution,
	}
}

// syntheticStream is the sequence of ticks of one replayed day: its own
// harness, and the command the artefact recorded at the tick being replayed.
type syntheticStream struct {
	h   *parity.Harness
	rec *parity.Recorded
}

func (s *syntheticStream) harness() *parity.Harness   { return s.h }
func (s *syntheticStream) recorded() *parity.Recorded { return s.rec }

// syntheticParams are the predecessor's parameters for the day: its daemon
// defaults, with each field of the tuning the artefact ran the day with
// mapped onto the predecessor's own field. A tuning field the predecessor has
// no equivalent for leaves the predecessor's default, and any difference that
// follows must attribute to a listed key.
func syntheticParams(tu realdays.DayTuning) Params {
	p := daemonParams()
	p.HardMaxCurrent = tu.MaxW / tu.VoltageV
	p.StaleAfter = tu.GridFreshness
	// the artefact's draw freshness is the predecessor's fresh intervals of its
	// metering interval
	p.MeterInterval = tu.DrawFreshness / predecessorMeterFreshIntervals
	p.ExportMarginW = tu.ExportMarginW
	p.SmoothWindow = tu.SmoothWindow
	p.UpHysteresisA = tu.HysteresisA
	p.StartDelay = tu.StartTime
	p.EvidenceSPerA = tu.EvidencePerA.Seconds()
	p.EvidenceMin = tu.EvidenceMin
	p.ProvenWindow = tu.EvidenceFull
	p.StopImportWh = tu.FloorHoldImportWh
	p.StopDelay = tu.FloorHoldTime
	p.MinOff = tu.MinOffHold
	return p
}

func readSyntheticDay(t testing.TB, file string) realdays.SyntheticDay {
	t.Helper()
	f, err := os.Open(file)
	if err != nil {
		t.Fatalf("the recorded synthetic day cannot be read (the release tests write it with -update-synthetic-day): %v", err)
	}
	defer func() { _ = f.Close() }()
	d, err := realdays.ReadSyntheticDay(f)
	if err != nil {
		t.Fatalf("%s: %v", file, err)
	}
	return d
}

// replaySyntheticDay steps the predecessor at every decision instant of the
// recorded day, on its own readings, and has the harness compare its command
// with the one the artefact sent. The predecessor is held on the artefact's
// command at every tick (its offered current and when that last changed), so
// one difference does not carry into the next, and its state is begun afresh
// at the restart marker, as a daemon restarted.
func replaySyntheticDay(t testing.TB, h *parity.Harness, d realdays.SyntheticDay) {
	t.Helper()
	p := syntheticParams(d.Tuning)
	s := DefaultSettings(p.HardMaxCurrent)
	s.Mode = ModeSolar
	volts := d.Tuning.VoltageV
	stream := &syntheticStream{h: h}
	var st State
	var followedW float64
	var changedAt, lastLink time.Time
	connection := 0
	for i, k := range d.Ticks {
		if k.Restart {
			st = State{} // the daemon begins again; the load keeps what it was last sent
		}
		var link, gridAt, drawAt time.Time
		if k.Link != nil {
			link = *k.Link
		}
		if k.GridReceived != nil {
			gridAt = *k.GridReceived
		}
		if k.DrawReceived != nil {
			drawAt = *k.DrawReceived
		}
		// The predecessor is told only what the recording observed: the link is
		// present, and the charger was last heard from when its last draw frame
		// was received (the one receive time the recording holds for the
		// charger). It judges a silent or lost charger by its own staleness rules.
		lastHeard := drawAt
		if !link.IsZero() && !link.Equal(lastLink) {
			connection++
		}
		lastLink = link
		offeredA := floorStep(followedW/volts, p.StepA)
		status := StatusSuspendedEVSE
		switch {
		case !k.Available:
			status = StatusAvailable
		case k.Running == "running":
			status = StatusCharging
		}
		in := Inputs{
			Charger: ChargerState{Connected: !link.IsZero(), LastSeen: lastHeard, Status: status, TxActive: k.Available, TxID: 1,
				TxStart: d.Ticks[0].At, TxSeenStart: true, PowerW: k.DrawW, CurrentA: k.DrawW / volts, VoltageV: volts,
				OfferedA: offeredA, MeterAt: drawAt, MeterInterval: p.MeterInterval, FailsafeInstalled: true,
				Connection: connection, ConnectedSince: link},
			Solar: SolarInput{GridW: k.GridW, GridAt: gridAt, VoltageV: volts},
		}
		// the predecessor is held on the command the load follows
		st.Charging, st.LimitA, st.LastChange = followedW > 0, offeredA, changedAt
		cmd := core.Level(k.CommandW)
		switch {
		case k.None:
			cmd = core.NoCommand()
		case k.Keep:
			cmd = core.Hold(k.CommandW)
		}
		stream.rec = &parity.Recorded{Command: cmd, Binding: core.Binding(k.Binding)}
		// A regained load is commanded to its floor and no higher: the floor the
		// listed divergence excuses is checked here, since a difference key does
		// not carry the command's level (REQ-LINK-ESTABLISHMENT-001.C3).
		if k.Binding == string(core.BindingLost) && !k.None && k.CommandW > d.Tuning.FloorW {
			t.Errorf("tick %d, at %s: a load bound by %s was commanded %g W, above its floor of %g W",
				i+1, k.At.UTC().Format("2006-01-02 15:04:05 MST"), k.Binding, k.CommandW, d.Tuning.FloorW)
		}
		parityStep(t, stream, p, s, in, st, k.At)
		switch {
		case k.None: // nothing is sent to a lost load: it falls to its device fail-safe, the floor
			if floor := min(followedW, d.Tuning.FloorW); floor != followedW {
				followedW, changedAt = floor, k.At
			}
		case k.Keep: // nothing was sent that changes what the load follows
		case k.CommandW != followedW:
			followedW, changedAt = k.CommandW, k.At
		}
	}
}

// fakeTB is the test a replay is judged for when a test watches the verdict:
// the failures it reports are kept, and its cleanups run when the test says.
type fakeTB struct {
	testing.TB
	name     string
	errs     []string
	cleanups []func()
}

func (f *fakeTB) Name() string              { return f.name }
func (f *fakeTB) Helper()                   {}
func (f *fakeTB) Cleanup(c func())          { f.cleanups = append(f.cleanups, c) }
func (f *fakeTB) Error(a ...any)            { f.errs = append(f.errs, fmt.Sprint(a...)) }
func (f *fakeTB) Errorf(s string, a ...any) { f.errs = append(f.errs, fmt.Sprintf(s, a...)) }
func (f *fakeTB) Log(...any)                {}
func (f *fakeTB) Logf(string, ...any)       {}
func (f *fakeTB) Fatalf(s string, a ...any) {
	f.errs = append(f.errs, fmt.Sprintf(s, a...))
}

// verdict runs the cleanups, as the end of the test does, and gives what it reported.
func (f *fakeTB) verdict() string {
	for i := len(f.cleanups) - 1; i >= 0; i-- {
		f.cleanups[i]()
	}
	f.cleanups = nil
	return strings.Join(f.errs, "\n")
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS:
// at every tick of the artefact's recorded synthetic day, its command equals
// the predecessor's on the same readings, or the difference is attributed to a
// key DEC-PREDECESSOR-DIVERGENCES lists; a restart part-way through leaves the
// comparison running on the far side of it.
func TestSyntheticDayCommandsMatchThePredecessor(t *testing.T) {
	d := readSyntheticDay(t, syntheticDayFile)
	t.Run("short", func(t *testing.T) { replaySyntheticDay(t, syntheticDays, d) })
	syntheticDays.CheckAttributionUsed(t)
}

// DEC-BUILD-CHECKS-AFFECTED-FAST-ONLY, PER-MAINTAINER-001.C2: the same
// comparison over the full day, slow.
func TestSyntheticFullDayCommandsMatchThePredecessor(t *testing.T) {
	if testing.Short() {
		t.Skip("slow: replays a full scripted day; runs in the daily full run and on demand")
	}
	d := readSyntheticDay(t, syntheticFullDayFile)
	h := syntheticHarness(syntheticFullAttribution)
	t.Run("full", func(t *testing.T) { replaySyntheticDay(t, h, d) })
	h.CheckAttributionUsed(t)
}

// replayed is what a replay of the day through a harness of its own reports,
// judged as the end of a test would.
func replayed(t *testing.T, h *parity.Harness, d realdays.SyntheticDay) string {
	t.Helper()
	f := &fakeTB{TB: t, name: syntheticDayTest + "/watched"}
	replaySyntheticDay(f, h, d)
	return f.verdict()
}

// PER-MAINTAINER-001.C2, DEC-SYNTHETIC-DAY-COMMANDS-COMPARED-IN-PARITY-HARNESS:
// a recording in which one tick's recorded command differs by one step of the
// load's resolution fails, and the failure names the tick, its readings and
// both commands (near-miss); the comparison runs on every tick of the day,
// the far side of the restart included.
func TestSyntheticDayOneStepOffFailsNamingTheTick(t *testing.T) {
	d := readSyntheticDay(t, syntheticDayFile)
	base := replayed(t, syntheticHarness(syntheticAttribution), d)
	if base != "" {
		t.Fatalf("the day as recorded is not judged clean:\n%s", base)
	}
	restart := -1
	for i, k := range d.Ticks {
		if k.Restart {
			restart = i
		}
	}
	if restart < 0 {
		t.Fatal("the recorded day holds no restart")
	}
	n := -1
	for i := restart + 1; i < len(d.Ticks); i++ { // a tick on the far side of the restart
		k := d.Ticks[i]
		if k.CommandW > d.Tuning.FloorW+230 && !k.Keep && !k.None {
			n = i
			break
		}
	}
	if n < 0 {
		t.Fatal("no tick after the restart sits above the floor")
	}
	moved := d
	moved.Ticks = append([]realdays.DayTick(nil), d.Ticks...)
	moved.Ticks[n].CommandW -= 0.5 * d.Tuning.VoltageV // one step of the load's resolution
	got := replayed(t, syntheticHarness(syntheticAttribution), moved)
	at := d.Ticks[n].At.UTC().Format("2006-01-02 15:04:05 MST")
	for _, want := range []string{
		fmt.Sprintf("tick %d, at %s", n+1, at), "predecessor command:", "new core command:", "inputs: grid",
		fmt.Sprintf("%g W", moved.Ticks[n].CommandW), "attributed to no divergence",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("the failure for a command one step off does not hold %q:\n%s", want, got)
		}
	}
}

// REQ-LINK-ESTABLISHMENT-001.C3, DEC-PREDECESSOR-DIVERGENCES: the floor a
// regained load is commanded is the floor the listed divergence excuses; a
// recording in which that tick commands one step above the floor fails, naming
// the tick and the command (near-miss), though the difference key alone would
// still match the divergence.
func TestSyntheticDayRegainAboveTheFloorFails(t *testing.T) {
	d := readSyntheticDay(t, syntheticDayFile)
	n := -1
	for i, k := range d.Ticks {
		if k.Binding == string(core.BindingLost) && !k.None && k.CommandW == d.Tuning.FloorW {
			n = i
			break
		}
	}
	if n < 0 {
		t.Fatal("the recorded day holds no regained load commanded to its floor")
	}
	moved := d
	moved.Ticks = append([]realdays.DayTick(nil), d.Ticks...)
	moved.Ticks[n].CommandW += 0.5 * d.Tuning.VoltageV // one step of the load's resolution
	got := replayed(t, syntheticHarness(syntheticAttribution), moved)
	for _, want := range []string{fmt.Sprintf("tick %d, at ", n+1), fmt.Sprintf("commanded %g W, above its floor", moved.Ticks[n].CommandW)} {
		if !strings.Contains(got, want) {
			t.Errorf("a regained load one step above its floor is not refused with %q:\n%s", want, got)
		}
	}
}

// PER-MAINTAINER-001.C2, DEC-PREDECESSOR-DIVERGENCES: an attribution citing a
// key the list does not hold is refused, and an attribution no tick uses is
// reported once the whole day is replayed (boundary).
func TestSyntheticDayRefusesAnUnlistedKeyAndReportsAnUnusedEntry(t *testing.T) {
	d := readSyntheticDay(t, syntheticDayFile)
	unlisted := map[parity.Difference]string{}
	for k, v := range syntheticAttribution {
		unlisted[k] = v
	}
	unlisted[parity.Difference{Binding: core.BindingMaximum, Direction: parity.Above, Hold: string(HoldMax), Measured: parity.RunAny}] = "no-such-divergence"
	if got := replayed(t, syntheticHarness(unlisted), d); !strings.Contains(got, `"no-such-divergence", which DEC-PREDECESSOR-DIVERGENCES does not list`) {
		t.Errorf("an attribution citing an unlisted key was not refused:\n%s", got)
	}
	unused := map[parity.Difference]string{}
	for k, v := range syntheticAttribution {
		unused[k] = v
	}
	unused[parity.Difference{Binding: core.BindingMaximum, Direction: parity.Above, Hold: string(HoldMax), Measured: parity.RunAny}] = paired
	h := syntheticHarness(unused)
	f := &fakeTB{TB: t, name: syntheticDayTest}
	replaySyntheticDay(f, h, d)
	f.verdict()
	h.CheckAttributionUsed(f)
	if got := strings.Join(f.errs, "\n"); !strings.Contains(got, "binding constraint load-maximum") || !strings.Contains(got, "matched no difference") {
		t.Errorf("an attribution no tick uses was not reported:\n%s", got)
	}
}
