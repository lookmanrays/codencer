//go:build !windows

package common

import (
	"context"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func prepareProcessTree(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
}

// cleanupProcessGroup removes background children left behind by a normal exit.
func cleanupProcessGroup(pid int) {
	_ = syscall.Kill(-pid, syscall.SIGKILL)
}

type processInfo struct {
	pid, ppid, pgid int
	zombie          bool
}

// stopProcessTree sends SIGTERM to the tree rooted at root, then SIGKILL to
// whatever outlives the grace period. Signalling the process group alone is not
// enough: OpenCode starts shell tools in their own session. Descendants are
// therefore tracked by parentage from before the first signal, because orphans
// are reparented and can no longer be found from root.
func stopProcessTree(root int) error {
	tracked := map[int]bool{root: true}
	refreshTree(root, tracked)
	signalTree(root, tracked, syscall.SIGTERM)
	if waitForTree(root, tracked, processTreeGrace, 0) {
		return nil
	}
	if waitForTree(root, tracked, processTreeKillWait, syscall.SIGKILL) {
		return nil
	}
	return ErrProcessTreeAlive
}

func waitForTree(root int, tracked map[int]bool, limit time.Duration, sig syscall.Signal) bool {
	deadline := time.Now().Add(limit)
	for {
		refreshTree(root, tracked)
		if len(tracked) == 0 && !groupAlive(root) {
			return true
		}
		if sig != 0 {
			signalTree(root, tracked, sig)
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(processTreePoll)
	}
}

// groupAlive only matters when the process table is unavailable; otherwise
// refreshTree already tracks group members and ignores zombies.
func groupAlive(root int) bool {
	if _, err := listProcesses(); err == nil {
		return false
	}
	return syscall.Kill(-root, 0) == nil
}

func signalTree(root int, tracked map[int]bool, sig syscall.Signal) {
	_ = syscall.Kill(-root, sig)
	for pid := range tracked {
		_ = syscall.Kill(pid, sig)
	}
}

// refreshTree adds new descendants to tracked and drops processes that are gone.
func refreshTree(root int, tracked map[int]bool) {
	processes, err := listProcesses()
	if err != nil {
		for pid := range tracked {
			if syscall.Kill(pid, 0) == syscall.ESRCH {
				delete(tracked, pid)
			}
		}
		return
	}
	for changed := true; changed; {
		changed = false
		for _, p := range processes {
			if !tracked[p.pid] && (tracked[p.ppid] || p.pgid == root) {
				tracked[p.pid] = true
				changed = true
			}
		}
	}
	alive := make(map[int]bool, len(processes))
	for _, p := range processes {
		if !p.zombie {
			alive[p.pid] = true
		}
	}
	for pid := range tracked {
		if !alive[pid] {
			delete(tracked, pid)
		}
	}
}

func listProcesses() ([]processInfo, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "ps", "-axo", "pid=,ppid=,pgid=,stat=").Output()
	if err != nil {
		return nil, err
	}
	var processes []processInfo
	for _, line := range strings.Split(string(out), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 4 {
			continue
		}
		pid, errPID := strconv.Atoi(fields[0])
		ppid, errPPID := strconv.Atoi(fields[1])
		pgid, errPGID := strconv.Atoi(fields[2])
		if errPID != nil || errPPID != nil || errPGID != nil {
			continue
		}
		processes = append(processes, processInfo{pid: pid, ppid: ppid, pgid: pgid, zombie: strings.HasPrefix(fields[3], "Z")})
	}
	return processes, nil
}
