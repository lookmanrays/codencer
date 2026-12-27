package common

import (
	"bufio"
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"agent-bridge/internal/domain"
	"golang.org/x/sys/unix"
)

func TestLinuxCleanupIgnoresProtectedSibling(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 12*time.Second)
	defer cancel()
	dir := t.TempDir()
	cmd := exec.Command("/bin/sh", "-c", `
		test ! -e /proc/self/fd/3 && test ! -e /proc/self/fd/4 || exit 3
		: > started
		while test ! -f release; do /bin/sleep .02; done
	`)
	cmd.Dir = dir
	outcome := make(chan error, 1)
	go func() { outcome <- RunProcessTree(ctx, cmd) }()
	deadline := time.Now().Add(4 * time.Second)
	for {
		if _, err := os.Stat(filepath.Join(dir, "started")); err == nil {
			break
		}
		if time.Now().After(deadline) {
			select {
			case err := <-outcome:
				t.Fatalf("execution did not start: %v", err)
			default:
				t.Fatal("execution did not start")
			}
		}
		time.Sleep(10 * time.Millisecond)
	}

	// This process is started by the caller, outside the attempt's subtree.
	// A daemon with reduced Linux privileges cannot read its environment.
	protected := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestLinuxProtectedSiblingFixture$")
	protected.Env = append(os.Environ(), "CODENCER_TEST_PROTECTED_SIBLING=1")
	stdin, err := protected.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	defer stdin.Close()
	stdout, err := protected.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := protected.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		_ = protected.Process.Kill()
		_ = protected.Wait()
	}()
	if line, err := bufio.NewReader(stdout).ReadString('\n'); err != nil || line != "ready\n" {
		t.Fatalf("protected sibling did not start: %q %v", line, err)
	}
	if file, err := os.Open(filepath.Join("/proc", strconv.Itoa(protected.Process.Pid), "environ")); err == nil {
		_ = file.Close()
		t.Log("test runner can inspect the protected sibling; use the restricted-capability run for the permission regression")
	} else if !errors.Is(err, os.ErrPermission) {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0600); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-outcome:
		if err != nil {
			t.Fatalf("unrelated process interfered with cleanup: %v", err)
		}
	case <-ctx.Done():
		t.Fatal("attempt did not finish")
	}
	_ = stdin.Close()
	if err := protected.Wait(); err != nil {
		t.Fatalf("cleanup interfered with the protected sibling: %v", err)
	}
}

func TestLinuxProtectedSiblingFixture(t *testing.T) {
	if os.Getenv("CODENCER_TEST_PROTECTED_SIBLING") != "1" {
		return
	}
	if err := unix.Prctl(unix.PR_SET_DUMPABLE, 0, 0, 0, 0); err != nil {
		t.Fatal(err)
	}
	_, _ = io.WriteString(os.Stdout, "ready\n")
	if _, err := io.Copy(io.Discard, os.Stdin); err != nil {
		t.Fatal(err)
	}
}

func TestLinuxProcessSupervisorRejectsIncompleteResults(t *testing.T) {
	for _, input := range []string{"", "{}", `{"version":1`, `{"version":2}`, `{"version":1}unexpected`} {
		if _, err := readLinuxSupervisorResult(strings.NewReader(input)); err == nil {
			t.Errorf("accepted invalid supervisor record %q", input)
		}
	}
	outcome, err := readLinuxSupervisorResult(strings.NewReader(`{"version":1,"cleanup_error":"a child remains"}`))
	if err != nil || !errors.Is(outcome, domain.ErrAdapterStopUnconfirmed) {
		t.Fatalf("expected an unconfirmed stop, got outcome=%v record error=%v", outcome, err)
	}
}
