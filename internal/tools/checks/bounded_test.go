package main

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// testBound is a limit no check of these tests comes near.
func testBound() limited { return limited{context.Background(), time.Minute} }

// hangScript starts a child that outlives its parent's wait, records the
// child's pid, then waits on it.
func hangScript(pidFile string) string {
	return "sleep 30 & echo $! > " + pidFile + "; wait"
}

// gone reports whether pid names no running process, polling briefly for a
// killed one to be reaped.
func gone(pid int) bool {
	for range 100 {
		if err := syscall.Kill(pid, 0); errors.Is(err, syscall.ESRCH) {
			return true
		}
		time.Sleep(50 * time.Millisecond)
	}
	return false
}

// childPid reads the pid the hang script recorded, waiting for it to be
// written whole.
func childPid(t *testing.T, pidFile string) int {
	t.Helper()
	for range 100 {
		if raw, err := os.ReadFile(pidFile); err == nil {
			if pid, err := strconv.Atoi(strings.TrimSpace(string(raw))); err == nil {
				return pid
			}
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("the hang script never recorded its child's pid")
	return 0
}

// PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED: a command still
// running at the hard time limit is stopped promptly, with the child it
// started, and the failure names it with the limit, as a failure and not a
// time warning; a command that finishes well under the limit passes.
func TestBoundedRunStopsAHangWithItsChildren(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	var out bytes.Buffer
	b := limited{context.Background(), time.Second}
	began := time.Now()
	failed := step(&out, b, nil, "sh", "-c", hangScript(pidFile))
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("a hang at a 1s limit took %s", took)
	}
	want := "(sh -c " + hangScript(pidFile) + " stopped at the hard time limit 1s)"
	if len(failed) != 1 || failed[0] != want {
		t.Fatalf("failures %q, want [%q]", failed, want)
	}
	if strings.Contains(failed[0], "warning") {
		t.Errorf("a stop was worded as a warning: %q", failed[0])
	}
	pid := childPid(t, pidFile)
	if !gone(pid) {
		t.Errorf("the stopped command's child %d is still running", pid)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}

	// Near-miss: a command that finishes well under the limit passes.
	if failed := step(&out, limited{context.Background(), 10 * time.Second}, nil, "sh", "-c", "sleep 0.3"); failed != nil {
		t.Errorf("a command under its limit failed: %q", failed)
	}
	// A command that fails on its own is named as failed, not as stopped.
	if failed := step(&out, testBound(), nil, "sh", "-c", "exit 3"); len(failed) != 1 || !strings.HasSuffix(failed[0], " failed)") {
		t.Errorf("a failing command: %q", failed)
	}
}

// PER-MAINTAINER-001.C5: a stopped command whose child still holds its
// output does not keep the run waiting, whether its output streams or is
// collected, and a command that reads its output under the limit returns it.
func TestBoundedOutputReturnsWhenAChildHoldsThePipe(t *testing.T) {
	b := limited{context.Background(), 300 * time.Millisecond}
	began := time.Now()
	_, err := b.output("sh", "-c", "sleep 30 & wait")
	var stopped *stoppedError
	if !errors.As(err, &stopped) || stopped.limit != 300*time.Millisecond || !strings.Contains(err.Error(), "stopped at the hard time limit 300ms") {
		t.Errorf("a hung read: %v", err)
	}
	if took := time.Since(began); took > 20*time.Second {
		t.Errorf("a hung read at a 300ms limit took %s", took)
	}
	out, err := testBound().output("sh", "-c", "echo fine")
	if err != nil || out != "fine\n" {
		t.Errorf("a read under the limit: %q, %v", out, err)
	}
	if _, err := testBound().output("sh", "-c", "echo boom >&2; exit 1"); err == nil || !strings.Contains(err.Error(), "boom") || errors.As(err, &stopped) {
		t.Errorf("a failing read: %v", err)
	}
}

// PER-MAINTAINER-001.C5: an interrupt stops the running command and its
// children the same way, named as interrupted.
func TestBoundedRunStopsOnInterrupt(t *testing.T) {
	pidFile := filepath.Join(t.TempDir(), "pid")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		for {
			if _, err := os.Stat(pidFile); err == nil {
				time.Sleep(100 * time.Millisecond)
				cancel()
				return
			}
			time.Sleep(20 * time.Millisecond)
		}
	}()
	failed := step(&bytes.Buffer{}, limited{ctx, time.Minute}, nil, "sh", "-c", hangScript(pidFile))
	if len(failed) != 1 || !strings.HasSuffix(failed[0], " interrupted)") {
		t.Fatalf("an interrupted command: %q", failed)
	}
	pid := childPid(t, pidFile)
	if !gone(pid) {
		t.Errorf("the interrupted command's child %d is still running", pid)
		_ = syscall.Kill(pid, syscall.SIGKILL)
	}
}
