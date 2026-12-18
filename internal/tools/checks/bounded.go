package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
	"syscall"
	"time"
)

// limited is the hard time limit every non-test command the round and the full
// run start runs under, and the context an interrupt cancels
// (PER-MAINTAINER-001.C5, DEC-BUILD-TIME-REPORTED-NOT-JUDGED). The test
// binaries keep go test's own -timeout.
type limited struct {
	ctx   context.Context
	limit time.Duration
}

// killWait is how long a stopped command's output may stay open after its
// process group is killed before the wait gives up on it.
const killWait = 2 * time.Second

// stoppedError is a command the hard time limit, or an interrupt, stopped.
type stoppedError struct {
	label       string
	limit       time.Duration
	interrupted bool
}

func (e *stoppedError) Error() string {
	if e.interrupted {
		return e.label + " interrupted"
	}
	return e.label + " stopped at the hard time limit " + e.limit.String()
}

// run runs name with args, with env added to the environment, and returns an
// error when it fails. A command still running at the hard time limit, or when
// the context is cancelled, is stopped together with every process it started
// (its whole process group, so a child holding its output cannot keep the run
// waiting) and the error is a *stoppedError naming label.
func (b limited) run(label string, env []string, stdout, stderr io.Writer, name string, args ...string) error {
	ctx, cancel := context.WithTimeout(b.ctx, b.limit)
	defer cancel()
	err := runGroup(ctx, env, stdout, stderr, name, args...)
	if err == nil {
		return nil
	}
	switch {
	case b.ctx.Err() != nil:
		return &stoppedError{label: label, limit: b.limit, interrupted: true}
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		return &stoppedError{label: label, limit: b.limit}
	}
	return err
}

// runGroup runs a command in its own process group and, when ctx ends, kills
// the whole group.
func runGroup(ctx context.Context, env []string, stdout, stderr io.Writer, name string, args ...string) error {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.Env = append(os.Environ(), env...)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL) }
	cmd.WaitDelay = killWait
	return cmd.Run()
}

// output runs a command under the hard time limit and returns its standard
// output.
func (b limited) output(name string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer
	label := strings.Join(append([]string{name}, args...), " ")
	if err := b.run(label, nil, &stdout, &stderr, name, args...); err != nil {
		var stopped *stoppedError
		if errors.As(err, &stopped) {
			return "", err
		}
		return "", fmt.Errorf("%s: %v: %s", label, err, strings.TrimSpace(stderr.String()))
	}
	return stdout.String(), nil
}
