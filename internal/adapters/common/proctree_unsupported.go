//go:build !darwin && !linux

package common

import (
	"context"
	"errors"
	"os/exec"
)

func RunProcessTree(context.Context, *exec.Cmd) error {
	return errors.New("local OpenCode process supervision requires macOS or Linux (including WSL)")
}
