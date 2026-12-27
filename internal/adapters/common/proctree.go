//go:build darwin || linux

package common

import (
	"context"
	"errors"
	"fmt"
	"os/exec"
	"time"

	"agent-bridge/internal/domain"
)

const processTreeKillWait = 2 * time.Second

// RunProcessTree waits for the command and its workspace writers on both exit
// and cancellation. Its standard streams must be files so waiting for the
// command does not also wait for inherited pipes.
func RunProcessTree(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	tree, err := prepareProcessTree(cmd)
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	// Read the root before Wait can reap it, even if the command exited immediately.
	rootErr := tree.identifyRoot(cmd.Process.Pid)
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }()
	if rootErr != nil {
		_ = cmd.Process.Kill()
		return errors.Join(fmt.Errorf("%w: identify command: %v", domain.ErrAdapterStopUnconfirmed, rootErr), waitForProcess(exited))
	}

	select {
	case err := <-exited:
		return errors.Join(err, tree.stop())
	case <-ctx.Done():
		stopErr := tree.stop()
		if stopErr != nil {
			_ = cmd.Process.Kill()
		}
		return errors.Join(ctx.Err(), stopErr, waitForProcess(exited))
	}
}

func waitForProcess(exited <-chan error) error {
	timer := time.NewTimer(processTreeKillWait)
	defer timer.Stop()
	select {
	case err := <-exited:
		return err
	case <-timer.C:
		return domain.ErrAdapterStopUnconfirmed
	}
}
