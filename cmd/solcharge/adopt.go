package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Resident-X/solcharge/internal/commission"
	"github.com/Resident-X/solcharge/internal/config"
	"github.com/Resident-X/solcharge/internal/ctlchan"
	"github.com/Resident-X/solcharge/internal/device"
	"github.com/Resident-X/solcharge/internal/load"
	"github.com/Resident-X/solcharge/internal/loop"
	"github.com/Resident-X/solcharge/internal/state"
)

// adoptKind is the kind of request on the control channel that asks for a
// commissioning proposal to be adopted. Nothing the system offers through the
// message broker or home automation reaches it
// (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH, DEC-REQUEST-AUTHORITY-FROM-HOME-AUTOMATION).
const adoptKind = "adopt"

// backupSuffix names the backup of the configuration file an adoption keeps,
// beside the file with its mode: it holds the file's credentials, so it is
// never placed in the state directory (DEC-STATE-HOLDS-NO-CREDENTIALS).
const backupSuffix = ".previous"

// The seams of an adoption's file work; a test replaces them to make a step
// fail.
var (
	// adoptWrite replaces the file at path with b atomically.
	adoptWrite = writeAtomic
	// adoptReread reads the written configuration again with full strictness.
	adoptReread = func(path string) (*config.Installation, error) {
		return config.ReadFileEnv(path, device.Compiled(), getenv)
	}
	// adoptRestore puts the previous bytes back in place of the written file.
	adoptRestore = writeAtomic
	// adoptChecked is called once the first check of the file against the
	// loaded configuration has passed, before anything is written.
	adoptChecked = func() {}
	// adoptPutInForce gives the gate the written configuration.
	adoptPutInForce = func(p load.Paths, inst *config.Installation) error { return p.Commissioning.Replace(inst) }
)

// writeAtomic replaces the file at path with b, keeping mode, so a reader sees
// the whole old file or the whole new one.
func writeAtomic(path string, b []byte, mode fs.FileMode) error {
	f, err := os.CreateTemp(filepath.Dir(path), filepath.Base(path)+".tmp*")
	if err != nil {
		return err
	}
	tmp := f.Name()
	fail := func(err error) error {
		_ = f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if _, err := f.Write(b); err != nil {
		return fail(err)
	}
	if err := f.Chmod(mode); err != nil {
		return fail(err)
	}
	if err := f.Sync(); err != nil {
		return fail(err)
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, path); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	return nil
}

// adopter carries out the adoption requests of the control channel inside the
// running system: it alone writes the configuration file and the state record
// (DEC-PROPOSAL-IS-A-BOUND-PATCH-APPLIED-BY-ONE-PATH).
type adopter struct {
	mu sync.Mutex
	// inst is the configuration in force.
	inst   *config.Installation
	path   string
	loads  load.Paths
	passes *commission.Coverage
	loop   *loop.Loop
	now    func() time.Time
	log    io.Writer
}

// adopt applies the proposal the request names, or refuses it naming why and
// leaves the file, the configuration in force and the state record as they were.
func (a *adopter) adopt(_ context.Context, req ctlchan.Request, send func(ctlchan.Message)) ctlchan.Message {
	refuse := func(format string, args ...any) ctlchan.Message {
		return ctlchan.Message{Type: ctlchan.Refused, Text: fmt.Sprintf(format, args...)}
	}
	if req.Proposal == "" {
		return refuse("name the proposal to adopt: solcharge adopt %s <proposal>", a.path)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	dir := a.inst.StateDir()
	if _, _, err := commission.Read(dir); state.Protected(err) {
		return refuse("state file %s: %v; it is not overwritten", state.Path(dir), err)
	}
	end := a.passes.BeginAdopt()
	defer end()
	name, p, why := a.pending(req.Proposal)
	if why != "" {
		return refuse("%s", why)
	}
	// A check of the load under way ends by replacing its proposal, so it is
	// refused rather than raced.
	release, err := a.loads.Commissioning.Claim(name)
	if err != nil {
		return refuse("a check of load %s is under way, and its result replaces the proposal: %v; adopt again once it has ended", name, err)
	}
	defer release()
	if name2, p2, why := a.pending(req.Proposal); why != "" || name2 != name || p2.ID != p.ID {
		return refuse("proposal %s is no longer pending: a check of load %s has ended meanwhile; run the adopt command again with the newer proposal it reports", req.Proposal, name)
	}
	const changed = "the configuration has changed since the proposal was made"
	if p.Fingerprint != a.loads.Control.Fingerprint() {
		return refuse("proposal %s was made against another configuration: %s; commission load %s again for a proposal on the configuration now in force", p.ID, changed, name)
	}
	b, digest, err := config.ReadRaw(a.path)
	if err != nil {
		return refuse("the configuration file %s cannot be read, so nothing is adopted: %v", a.path, err)
	}
	if digest != a.inst.RawDigest() {
		return refuse("proposal %s: %s: the configuration file or a profile file it names was edited after the running system loaded it; restart the system on the file, commission load %s again and adopt the proposal it makes", p.ID, changed, name)
	}
	adoptChecked()
	edits, bad := p.Edits()
	if bad != "" {
		return refuse("proposal %s is refused: %s", p.ID, bad)
	}
	nb, err := config.RewriteLoadEntry(b, name, edits)
	if err != nil {
		return refuse("proposal %s cannot be written to the file, which is left as it was: %v", p.ID, err)
	}
	checked, err := config.ParseFileEnv(nb, a.path, device.Compiled(), getenv)
	if err != nil {
		return refuse("proposal %s is refused, as its result fails the configuration's strict validation: %v", p.ID, err)
	}
	if bad := a.judge(checked, name, p); bad != "" {
		return refuse("proposal %s is refused: %s", p.ID, bad)
	}
	st, err := os.Stat(a.path)
	if err != nil {
		return refuse("the configuration file %s cannot be read, so nothing is adopted: %v", a.path, err)
	}
	mode, backup := st.Mode().Perm(), a.path+backupSuffix
	if err := adoptWrite(backup, b, mode); err != nil {
		return refuse("the backup %s of the configuration cannot be written, so nothing is adopted: %v; the system's user needs write access to the configuration file's directory", backup, err)
	}
	// The file and the profiles it names are read once more immediately before
	// the replace, so an edit made while the proposal was being checked is not
	// overwritten (REQ-COMMISSIONING-ADOPT-001.C3).
	if !a.unchangedSince(b, digest) {
		_ = os.Remove(backup)
		return refuse("proposal %s: %s: the configuration file or a profile file it names was edited while the proposal was being adopted, so nothing is adopted and the file is as the edit left it; commission load %s again and adopt the proposal it makes", p.ID, changed, name)
	}
	if err := adoptWrite(a.path, nb, mode); err != nil {
		return refuse("the configuration file %s cannot be replaced, so nothing is adopted: %v; the system's user needs write access to the configuration file's directory", a.path, err)
	}
	send(ctlchan.Message{Type: ctlchan.Progress, Text: fmt.Sprintf("the entry of load %s is written; the previous file is kept as %s", name, backup)})
	next, err := adoptReread(a.path)
	if err == nil {
		if bad := a.judge(next, name, p); bad != "" {
			err = errors.New(bad)
		}
	}
	if err != nil {
		return a.undo(b, mode, backup, fmt.Sprintf("the written configuration is refused by the strict re-read: %v", err))
	}
	// The pass is withdrawn first, then the gate takes the configuration, so no
	// decision is judged by the new values under the old pass
	// (REQ-COMMISSIONING-VALIDITY-001.C2).
	a.passes.Replace(next)
	if err := adoptPutInForce(a.loads, next); err != nil {
		a.passes.Replace(a.inst)
		return a.undo(b, mode, backup, fmt.Sprintf("the written configuration cannot be put in force: %v", err))
	}
	a.inst = next
	sec, _ := a.passes.EndProposal(name, p.ID, a.now())
	msg := fmt.Sprintf("proposal %s adopted: the entry of load %s now holds the proposed values and the load is held until it is commissioned again: solcharge commission %s %s\nthe previous file is kept as %s\n",
		p.ID, name, a.path, name, backup)
	if err := a.loop.Keep(commission.SectionName, sec); err != nil {
		msg += fmt.Sprintf("the outcome could not be kept in the state record: %v\n", err)
	}
	a.loop.CheckEnded(name, "")
	a.loop.Measured()
	send(ctlchan.Message{Type: ctlchan.Report, Text: msg})
	return ctlchan.Message{Type: ctlchan.Done, Passed: true}
}

// unchangedSince says whether the configuration file and the profile files it
// names are still the bytes the adoption was judged on.
func (a *adopter) unchangedSince(b []byte, digest string) bool {
	nowB, nowDigest, err := config.ReadRaw(a.path)
	return err == nil && nowDigest == digest && bytes.Equal(nowB, b)
}

// judge says why the written configuration is not the one in force with only
// the proposal's load entry changed to the proposed values, or "".
func (a *adopter) judge(next *config.Installation, name string, p commission.Proposal) string {
	if bad := commission.OnlyEntryChanged(a.inst, next, name); bad != "" {
		return bad
	}
	for _, l := range next.Loads() {
		if l.Name == name {
			return p.Applied(commission.EntryOf(l))
		}
	}
	return "the written configuration has no load " + name
}

// undo puts the previous file back after a written one could not be put in
// force: the previous configuration stays in force and the proposal stays
// pending. Where the previous file cannot be put back, the system still keeps
// the configuration it loaded and controls nothing on the written file, and
// reports the fault naming the backup.
func (a *adopter) undo(prev []byte, mode fs.FileMode, backup, why string) ctlchan.Message {
	if err := adoptRestore(a.path, prev, mode); err != nil {
		text := fmt.Sprintf("FAULT: %s, and the previous file could not be restored: %v; the file %s now holds the written configuration, the previous one is in %s; the system keeps in force the configuration it loaded and controls nothing on the written file: restore the file from %s", why, err, a.path, backup, backup)
		say(a.log, "%s: %s\n", a.path, text)
		return ctlchan.Message{Type: ctlchan.Refused, Text: text}
	}
	text := fmt.Sprintf("%s; the previous file was restored from %s, the previous configuration stays in force and the proposal is still pending", why, backup)
	say(a.log, "%s: %s\n", a.path, text)
	return ctlchan.Message{Type: ctlchan.Refused, Text: text}
}

// pending is the load and proposal the identity names among the pending ones,
// or why there is none, naming the pending proposals.
func (a *adopter) pending(id string) (string, commission.Proposal, string) {
	all := a.passes.Pending()
	for n, p := range all {
		if p.ID == id {
			return n, p, ""
		}
	}
	if len(all) == 0 {
		return "", commission.Proposal{}, fmt.Sprintf("proposal %s is not pending: no load has a pending proposal", id)
	}
	var names []string
	for n := range all {
		names = append(names, n)
	}
	sort.Strings(names)
	var parts []string
	for _, n := range names {
		parts = append(parts, fmt.Sprintf("load %s: %s", n, all[n].ID))
	}
	return "", commission.Proposal{}, fmt.Sprintf("proposal %s is no longer pending, or never was; the pending proposals are %s", id, strings.Join(parts, "; "))
}

// notRunningAdopt is what the adopt command says when no system serves the
// installation's control channel.
const notRunningAdopt = "%s: the system is not running on this installation, so nothing can be adopted: start it with: solcharge run %s, then run this command again\n"

// adoptProposal is the adopt command: a client of the running system's local
// control channel that asks it to adopt the proposal the identity names. The
// system, not this command, writes the configuration; the command exits 0
// when the proposal was adopted and 1 otherwise.
func adoptProposal(path string, inst *config.Installation, id string, stdout, stderr io.Writer) int {
	stderr = &lockedWriter{w: stderr}
	ctx, cancel := interrupted()
	defer cancel()
	end, err := ctlchan.Call(ctx, inst.StateDir(), ctlchan.Request{Kind: adoptKind, Proposal: id}, func(m ctlchan.Message) {
		if m.Type == ctlchan.Report {
			say(stdout, "%s", m.Text)
			return
		}
		say(stdout, "%s\n", m.Text)
	})
	switch {
	case errors.Is(err, ctlchan.ErrNotRunning):
		say(stderr, notRunningAdopt, path, path)
		return exitRefused
	case errors.Is(err, ctlchan.ErrNoAccess):
		say(stderr, "%s: this caller has not the installer's access to the installation's control channel: %v\n", path, err)
		return exitRefused
	case err != nil:
		say(stderr, "%s: the adoption ended before it finished (%v): look at the configuration file and its backup before trying again\n", path, err)
		return exitRefused
	case end.Type == ctlchan.Refused:
		say(stderr, "%s: %s\n", path, end.Text)
		return exitRefused
	case !end.Passed:
		return exitRefused
	}
	return exitOK
}
