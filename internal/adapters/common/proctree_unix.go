//go:build darwin || linux

package common

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"syscall"
	"time"

	"agent-bridge/internal/domain"
)

const (
	processTreeGrace = 2 * time.Second
	processTreePoll  = 50 * time.Millisecond
	processMarkerEnv = "CODENCER_PROCESS_TREE"
)

type processInfo struct {
	pid, parent, group int
	start              uint64
	zombie             bool
}

type processTree struct {
	root   processInfo
	marker string
	known  map[int]processInfo
}

func prepareProcessTree(cmd *exec.Cmd) (*processTree, error) {
	if _, err := processTable(); err != nil {
		return nil, fmt.Errorf("inspect local process table: %w", err)
	}
	// OpenCode's shell tool inherits its environment but uses its own session.
	// Identify those processes even after the OS has reparented them.
	marker := processMarkerEnv + "=" + rand.Text()
	cmd.Env = append(cmd.Environ(), marker)
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	return &processTree{marker: marker, known: make(map[int]processInfo)}, nil
}

func (t *processTree) identifyRoot(pid int) error {
	root, err := readProcess(pid)
	if err != nil {
		return err
	}
	t.root = root
	t.known[pid] = root
	return nil
}

func (t *processTree) stop() error {
	killAt := time.Now().Add(processTreeGrace)
	deadline := killAt.Add(processTreeKillWait)
	terminated := make(map[int]uint64)
	clear := false
	for {
		live, err := t.refresh()
		if err == nil && len(live) == 0 {
			if clear {
				return nil
			}
			clear = true
		} else {
			clear = false
		}
		now := time.Now()
		for _, proc := range live {
			if !now.Before(killAt) {
				signalProcess(proc, syscall.SIGKILL)
			} else if start, ok := terminated[proc.pid]; !ok || start != proc.start {
				signalProcess(proc, syscall.SIGTERM)
				terminated[proc.pid] = proc.start
			}
		}
		if !now.Before(deadline) {
			if err != nil {
				return fmt.Errorf("%w: inspect descendants: %v", domain.ErrAdapterStopUnconfirmed, err)
			}
			return domain.ErrAdapterStopUnconfirmed
		}
		time.Sleep(processTreePoll)
	}
}

func (t *processTree) refresh() ([]processInfo, error) {
	table, err := processTable()
	if err != nil {
		// The previously identified processes can still be signalled after
		// checking their identities, but an incomplete scan cannot confirm cleanup.
		live := make([]processInfo, 0, len(t.known))
		for _, proc := range t.known {
			live = append(live, proc)
		}
		return live, err
	}

	for pid, previous := range t.known {
		if proc, ok := table[pid]; !ok || proc.start != previous.start {
			delete(t.known, pid)
		}
	}
	root, rootPresent := table[t.root.pid]
	if !rootPresent || root.start == t.root.start {
		for _, proc := range table {
			if proc.group == t.root.pid {
				t.known[proc.pid] = proc
			}
		}
	}
	t.followParents(table)

	var scanErr error
	for _, proc := range table {
		if proc.zombie || proc.start < t.root.start || proc.pid == os.Getpid() {
			continue
		}
		if _, known := t.known[proc.pid]; known {
			continue
		}
		marked, err := processHasMarker(proc.pid, t.marker)
		if processDisappeared(err) {
			// The process table and environment are read separately. A process
			// that exited in between cannot write, and its children get their
			// own entries in the next scan.
			continue
		}
		if err != nil {
			current, readErr := readProcess(proc.pid)
			if !processDisappeared(readErr) && (readErr != nil || !current.zombie && current.start == proc.start) {
				scanErr = fmt.Errorf("read process %d: %w", proc.pid, err)
			}
			continue
		}
		if marked {
			t.known[proc.pid] = proc
		}
	}
	t.followParents(table)

	live := make([]processInfo, 0, len(t.known))
	for pid, proc := range t.known {
		if current := table[pid]; !current.zombie {
			live = append(live, proc)
		}
	}
	return live, scanErr
}

func (t *processTree) followParents(table map[int]processInfo) {
	for changed := true; changed; {
		changed = false
		for _, proc := range table {
			_, parentKnown := t.known[proc.parent]
			if _, known := t.known[proc.pid]; parentKnown && !known {
				t.known[proc.pid] = proc
				changed = true
			}
		}
	}
}

func signalProcess(proc processInfo, sig syscall.Signal) {
	current, err := readProcess(proc.pid)
	if err == nil && !current.zombie && current.start == proc.start {
		_ = syscall.Kill(proc.pid, sig)
	}
}

func processDisappeared(err error) bool {
	return errors.Is(err, os.ErrNotExist) || errors.Is(err, syscall.ESRCH)
}

func hasProcessMarker(data []byte, marker string) bool {
	for entry := range bytes.SplitSeq(data, []byte{0}) {
		if string(entry) == marker {
			return true
		}
	}
	return false
}
