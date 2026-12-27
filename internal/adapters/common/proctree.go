package common

import (
	"context"
	"errors"
	"os/exec"
	"time"
)

const (
	// processTreeGrace is how long a cancelled tree may shut down before it is killed.
	processTreeGrace = 2 * time.Second
	// processTreeKillWait bounds the wait for killed processes to disappear.
	processTreeKillWait = 2 * time.Second
	processTreePoll     = 50 * time.Millisecond
)

// ErrProcessTreeAlive reports that descendants survived a forced stop.
var ErrProcessTreeAlive = errors.New("process tree still running after forced stop")

// RunProcessTree runs cmd to completion. When ctx ends first, it stops cmd and
// every descendant, including children that moved to their own session or
// process group, and returns only once they are gone or the kill wait elapses.
//
// cmd must be created with exec.Command, not exec.CommandContext. Its standard
// streams should be files, so that waiting cannot block on inherited pipes.
func RunProcessTree(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	prepareProcessTree(cmd)
	if err := cmd.Start(); err != nil {
		return err
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()

	select {
	case err := <-exited:
		cleanupProcessGroup(cmd.Process.Pid)
		return err
	case <-ctx.Done():
	}

	stopErr := stopProcessTree(cmd.Process.Pid)
	select {
	case err := <-exited:
		return errors.Join(err, stopErr)
	case <-time.After(processTreeKillWait):
		return errors.Join(ctx.Err(), ErrProcessTreeAlive)
	}
}
