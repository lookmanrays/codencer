package common

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"agent-bridge/internal/domain"
	"golang.org/x/sys/unix"
)

const (
	linuxSupervisorArg = "--codencer-internal-opencode-supervisor"
	linuxResultVersion = 1
	linuxStopGrace     = 2 * time.Second
	linuxStopLimit     = 4 * time.Second
	linuxStopPoll      = 25 * time.Millisecond
)

type linuxSupervisorResult struct {
	Version      int    `json:"version"`
	CommandError string `json:"command_error"`
	CleanupError string `json:"cleanup_error"`
}

func init() {
	if len(os.Args) < 4 || os.Args[1] != linuxSupervisorArg {
		return
	}
	control := os.NewFile(3, "opencode-stop")
	result := os.NewFile(4, "opencode-result")
	for _, pipe := range []*os.File{control, result} {
		if info, err := pipe.Stat(); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
			os.Exit(2)
		}
		unix.CloseOnExec(int(pipe.Fd()))
	}
	outcome := superviseLinuxCommand(control, os.Args[2], os.Args[3:])
	outcome.Version = linuxResultVersion
	if err := json.NewEncoder(result).Encode(outcome); err != nil {
		os.Exit(2)
	}
	os.Exit(0)
}

// RunProcessTree uses a subreaper dedicated to this invocation. It adopts
// detached orphans without inspecting the environments of other processes.
func RunProcessTree(ctx context.Context, cmd *exec.Cmd) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	stopRead, stopWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	defer stopRead.Close()
	defer stopWrite.Close()
	resultRead, resultWrite, err := os.Pipe()
	if err != nil {
		return err
	}
	defer resultRead.Close()
	defer resultWrite.Close()

	args := append([]string{linuxSupervisorArg, cmd.Path}, cmd.Args...)
	supervisor := exec.Command("/proc/self/exe", args...)
	supervisor.Dir = cmd.Dir
	supervisor.Env = cmd.Environ()
	supervisor.Stdin, supervisor.Stdout, supervisor.Stderr = cmd.Stdin, cmd.Stdout, cmd.Stderr
	supervisor.ExtraFiles = []*os.File{stopRead, resultWrite}
	supervisor.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := supervisor.Start(); err != nil {
		return fmt.Errorf("start OpenCode supervisor: %w", err)
	}
	_ = stopRead.Close()
	_ = resultWrite.Close()

	finished := make(chan error, 1)
	go func() {
		result, readErr := readLinuxSupervisorResult(resultRead)
		if err := errors.Join(readErr, supervisor.Wait()); err != nil {
			finished <- fmt.Errorf("%w: OpenCode supervisor result unavailable: %v", domain.ErrAdapterStopUnconfirmed, err)
			return
		}
		finished <- result
	}()

	select {
	case err := <-finished:
		return err
	case <-ctx.Done():
		// Closing the pipe also stops the attempt if the daemon itself exits.
		_ = stopWrite.Close()
	}
	timer := time.NewTimer(linuxStopLimit + 500*time.Millisecond)
	defer timer.Stop()
	select {
	case err := <-finished:
		return errors.Join(ctx.Err(), err)
	case <-timer.C:
		// The supervisor continues cleanup if the caller has stopped waiting.
		return errors.Join(ctx.Err(), domain.ErrAdapterStopUnconfirmed)
	}
}

// The helper is the only writer. Require one complete record before
// trusting its outcome, including on a clean helper exit.
func readLinuxSupervisorResult(input io.Reader) (outcome error, protocolErr error) {
	data, err := io.ReadAll(io.LimitReader(input, 16*1024))
	if err != nil {
		return nil, err
	}
	var result linuxSupervisorResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if result.Version != linuxResultVersion {
		return nil, errors.New("unknown OpenCode supervisor result format")
	}
	if result.CleanupError != "" {
		return fmt.Errorf("%w: %s", domain.ErrAdapterStopUnconfirmed, result.CleanupError), nil
	}
	if result.CommandError != "" {
		return errors.New(result.CommandError), nil
	}
	return nil, nil
}

func superviseLinuxCommand(control *os.File, program string, args []string) linuxSupervisorResult {
	if err := checkLinuxProcNamespace(); err != nil {
		return linuxSupervisorResult{CommandError: err.Error()}
	}
	if err := unix.Prctl(unix.PR_SET_CHILD_SUBREAPER, 1, 0, 0, 0); err != nil {
		return linuxSupervisorResult{CommandError: fmt.Sprintf("enable OpenCode child supervisor: %v", err)}
	}
	childExit := make(chan os.Signal, 1)
	signal.Notify(childExit, syscall.SIGCHLD)
	defer signal.Stop(childExit)

	// A closed pipe before startup means there is no command to start.
	for {
		pending, err := unix.Poll([]unix.PollFd{{Fd: int32(control.Fd()), Events: unix.POLLIN}}, 0)
		if errors.Is(err, unix.EINTR) {
			continue
		}
		if err != nil {
			return linuxSupervisorResult{CommandError: fmt.Sprintf("check OpenCode supervisor control: %v", err)}
		}
		if pending != 0 {
			return linuxSupervisorResult{CommandError: "OpenCode execution cancelled before launch"}
		}
		break
	}
	cancelled := make(chan struct{})
	go func() {
		var buf [1]byte
		_, _ = control.Read(buf[:])
		close(cancelled)
	}()

	child, err := os.StartProcess(program, args, &os.ProcAttr{
		Env:   os.Environ(),
		Files: []*os.File{os.Stdin, os.Stdout, os.Stderr},
		Sys:   &syscall.SysProcAttr{Setpgid: true},
	})
	if err != nil {
		return linuxSupervisorResult{CommandError: err.Error()}
	}
	rootPID := child.Pid
	// The supervisor's wait4 loop owns reaping for the command and its adopted
	// descendants. Release Go's process handle without performing another wait.
	_ = child.Release()
	return reapLinuxTree(rootPID, cancelled, childExit)
}

func reapLinuxTree(rootPID int, cancelled <-chan struct{}, childExit <-chan os.Signal) linuxSupervisorResult {
	var result linuxSupervisorResult
	var stopStarted time.Time
	var rootReaped bool
	var lastSignalError error
	termSent := make(map[int]bool)
	ticker := time.NewTicker(linuxStopPoll)
	defer ticker.Stop()

	for {
		// Limit the batch so shutdown can still progress if tools fork continuously.
		for n := 0; n < 256; n++ {
			var status unix.WaitStatus
			pid, err := unix.Wait4(-1, &status, unix.WNOHANG|unix.WALL, nil)
			if errors.Is(err, unix.EINTR) {
				continue
			}
			if errors.Is(err, unix.ECHILD) {
				if !rootReaped {
					result.CleanupError = "OpenCode command exit status is missing"
				}
				return result
			}
			if err != nil {
				result.CleanupError = fmt.Sprintf("wait for OpenCode children: %v", err)
				return result
			}
			if pid == 0 {
				break
			}
			if status.Exited() || status.Signaled() {
				delete(termSent, pid)
				if pid == rootPID && !rootReaped {
					rootReaped = true
					switch {
					case status.Signaled():
						result.CommandError = "signal: " + status.Signal().String()
					case status.ExitStatus() != 0:
						result.CommandError = fmt.Sprintf("exit status %d", status.ExitStatus())
					}
				}
			}
		}

		if stopStarted.IsZero() && rootReaped {
			stopStarted = time.Now()
		}
		if !stopStarted.IsZero() {
			elapsed := time.Since(stopStarted)
			if elapsed >= linuxStopLimit {
				result.CleanupError = "OpenCode descendants are still running"
				if lastSignalError != nil {
					result.CleanupError += ": " + lastSignalError.Error()
				}
				return result
			}
			children, err := linuxChildPIDs()
			if err != nil {
				lastSignalError = err
			}
			for _, pid := range children {
				sig := unix.SIGTERM
				if elapsed >= linuxStopGrace {
					sig = unix.SIGKILL
				} else if termSent[pid] {
					continue
				}
				// Validate direct ownership without reaping. Once checked, the
				// child retains its PID until this supervisor reaps it.
				var info unix.Siginfo
				err := unix.Waitid(unix.P_PID, pid, &info, unix.WEXITED|unix.WNOHANG|unix.WNOWAIT|unix.WALL, nil)
				if errors.Is(err, unix.ECHILD) || errors.Is(err, unix.ESRCH) || errors.Is(err, unix.EINTR) {
					continue
				}
				if err != nil {
					lastSignalError = fmt.Errorf("identify child %d: %w", pid, err)
					continue
				}
				if err := unix.Kill(pid, sig); err != nil && !errors.Is(err, unix.ESRCH) {
					lastSignalError = fmt.Errorf("signal child %d: %w", pid, err)
				} else {
					termSent[pid] = true
				}
			}
		}
		select {
		case <-cancelled:
			cancelled = nil
			if stopStarted.IsZero() {
				stopStarted = time.Now()
			}
		case <-childExit:
		case <-ticker.C:
		}
	}
}

// A procfs mount from an ancestor PID namespace exposes different numeric
// IDs. Verify that procfs and wait/kill use the same IDs before starting work.
func checkLinuxProcNamespace() error {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return fmt.Errorf("read OpenCode supervisor PID namespace: %w", err)
	}
	for _, line := range strings.Split(string(data), "\n") {
		if ids, ok := strings.CutPrefix(line, "NStgid:"); ok {
			fields := strings.Fields(ids)
			if len(fields) == 1 && fields[0] == strconv.Itoa(os.Getpid()) {
				return nil
			}
			break
		}
	}
	return errors.New("OpenCode supervisor requires procfs in its PID namespace")
}

func linuxChildPIDs() ([]int, error) {
	tasks, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return nil, err
	}
	var children []int
	for _, task := range tasks {
		dir := filepath.Join("/proc/self/task", task.Name())
		data, err := os.ReadFile(filepath.Join(dir, "children"))
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
					continue // the thread exited during the scan
				}
				return linuxChildPIDsFromStat()
			}
			return children, err
		}
		for _, field := range strings.Fields(string(data)) {
			if pid, err := strconv.Atoi(field); err == nil && pid > 0 {
				children = append(children, pid)
			}
		}
	}
	return children, nil
}

// Some Linux kernels omit the per-thread children file. The PPID field is
// enough to identify direct children; an unreadable entry never certifies a
// clean stop. That decision still belongs to wait4.
func linuxChildPIDsFromStat() ([]int, error) {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return nil, err
	}
	var children []int
	parent := strconv.Itoa(os.Getpid())
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil || pid <= 0 {
			continue
		}
		data, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "stat"))
		if err != nil {
			continue
		}
		// The parenthesized command name can itself contain spaces and ')' characters.
		end := strings.LastIndexByte(string(data), ')')
		if end < 0 {
			continue
		}
		fields := strings.Fields(string(data[end+1:]))
		if len(fields) > 1 && fields[1] == parent {
			children = append(children, pid)
		}
	}
	return children, nil
}
