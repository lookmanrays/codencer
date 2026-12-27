//go:build windows

package common

import (
	"context"
	"fmt"
	"os/exec"
	"strconv"
)

func prepareProcessTree(*exec.Cmd) {}

func cleanupProcessGroup(int) {}

// stopProcessTree force-stops the tree; Windows has no SIGTERM equivalent for
// console processes that is safe to send to an arbitrary child.
func stopProcessTree(root int) error {
	ctx, cancel := context.WithTimeout(context.Background(), processTreeKillWait)
	defer cancel()
	if out, err := exec.CommandContext(ctx, "taskkill", "/T", "/F", "/PID", strconv.Itoa(root)).CombinedOutput(); err != nil {
		return fmt.Errorf("taskkill: %w: %s", err, out)
	}
	return nil
}
