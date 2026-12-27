//go:build darwin || linux

package app

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
	"time"

	"agent-bridge/internal/domain"
)

func TestOpenCodeProcessFixture(t *testing.T) {
	dir := os.Getenv("CODENCER_TEST_PROCESS_FIXTURE")
	if dir == "" {
		return
	}
	if os.Getenv("CODENCER_TEST_PROCESS_CHILD") == "1" {
		// Keep a workspace file open so worktree removal cannot hide a late write.
		file, err := os.Create("fixture-output")
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := os.WriteFile(filepath.Join(dir, "ready"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if waitForTestFile(filepath.Join(dir, "release"), 10*time.Second) {
			if _, err := file.WriteString("late"); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "late"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}
		os.Exit(0)
	}

	child := exec.Command(os.Args[0], "-test.run=^TestOpenCodeProcessFixture$")
	child.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	child.Env = append(os.Environ(), "CODENCER_TEST_PROCESS_CHILD=1")
	if runtime.GOOS == "linux" {
		// The Linux supervisor must still adopt a detached child that did not
		// retain its original environment.
		child.Env = []string{"CODENCER_TEST_PROCESS_FIXTURE=" + dir, "CODENCER_TEST_PROCESS_CHILD=1"}
	}
	if err := child.Start(); err != nil {
		t.Fatal(err)
	}
	if !waitForTestFile(filepath.Join(dir, "ready"), 5*time.Second) {
		_ = child.Process.Kill()
		t.Fatal("session child did not start")
	}
	if os.Getenv("CODENCER_TEST_PROCESS_MODE") != "complete" {
		time.Sleep(10 * time.Second)
	}
	fmt.Fprintln(os.Stdout, `{"type":"step_finish","part":{"type":"step-finish","reason":"stop"}}`)
	os.Exit(0)
}

func waitForTestFile(path string, timeout time.Duration) bool {
	deadline := time.Now().Add(timeout)
	for {
		if _, err := os.Stat(path); err == nil {
			return true
		}
		if time.Now().After(deadline) {
			return false
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func TestOpenCodeDaemonConfirmsDetachedChildStop(t *testing.T) {
	repo := createGitRepo(t)
	dir := t.TempDir()
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("CODENCER_TEST_PROCESS_EXE", executable)
	t.Setenv("OPENCODE_SIMULATION_MODE", "0")
	t.Setenv("ALL_ADAPTERS_SIMULATION_MODE", "0")
	wrapper := filepath.Join(dir, "opencode")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec \"$CODENCER_TEST_PROCESS_EXE\" -test.run='^TestOpenCodeProcessFixture$'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_BINARY", wrapper)

	// Workspace provisioning requires Git, but process cleanup must work without ps.
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(git, filepath.Join(dir, "git")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)

	cfgPath := filepath.Join(dir, "daemon.json")
	if err := os.WriteFile(cfgPath, []byte(`{"db_path":"db/test.sqlite","artifact_root":"artifacts","workspace_root":"workspaces"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	app, err := Bootstrap(context.Background(), cfgPath, repo)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = app.Close() })

	for _, tc := range []struct {
		mode    string
		timeout int
		want    domain.StepState
	}{
		{"complete", 0, domain.StepStateCompleted},
		{"cancel", 0, domain.StepStateCancelled},
		{"timeout", 1, domain.StepStateTimeout},
	} {
		t.Run(tc.mode, func(t *testing.T) {
			fixtureDir := t.TempDir()
			t.Setenv("CODENCER_TEST_PROCESS_FIXTURE", fixtureDir)
			t.Setenv("CODENCER_TEST_PROCESS_MODE", tc.mode)
			release := filepath.Join(fixtureDir, "release")
			t.Cleanup(func() { _ = os.WriteFile(release, nil, 0o600) })

			run := "/api/v1/runs/" + tc.mode
			step := "step-" + tc.mode
			lifecycleRequest(t, app.Server.Handler, http.MethodPost, "/api/v1/runs", fmt.Sprintf(`{"id":%q}`, tc.mode), http.StatusCreated)
			task := fmt.Sprintf(`{"step_id":%q,"title":"Process lifecycle","goal":"Verify workspace cleanup","adapter_profile":"opencode","timeout_seconds":%d}`, step, tc.timeout)
			lifecycleRequest(t, app.Server.Handler, http.MethodPost, run+"/steps", task, http.StatusAccepted)
			if !waitForTestFile(filepath.Join(fixtureDir, "ready"), 5*time.Second) {
				t.Fatal("OpenCode's detached child never began the task")
			}
			if tc.mode == "cancel" {
				lifecycleRequest(t, app.Server.Handler, http.MethodPatch, run, `{"action":"abort"}`, http.StatusOK)
			}
			result := waitForLifecycleResult(t, app.Server.Handler, step)
			if result.State != tc.want {
				t.Fatalf("state = %s, want %s: %s", result.State, tc.want, result.Summary)
			}
			if err := os.WriteFile(release, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			if waitForTestFile(filepath.Join(fixtureDir, "late"), 300*time.Millisecond) {
				t.Fatal("detached child wrote after Codencer reported the outcome")
			}
		})
	}
}

type uncertainStopAdapter struct{ apiTestAdapter }

func (uncertainStopAdapter) Poll(context.Context, string) (bool, error) {
	return true, nil
}

func (uncertainStopAdapter) Cancel(context.Context, string) error {
	return domain.ErrAdapterStopUnconfirmed
}

func TestDaemonTimeoutWithUnconfirmedStopRequiresManualAttention(t *testing.T) {
	env := newAPIRouteProofEnv(t, map[string]domain.Adapter{"uncertain-stop": uncertainStopAdapter{}})
	lifecycleRequest(t, env.mux, http.MethodPost, "/api/v1/runs", `{"id":"uncertain-stop"}`, http.StatusCreated)
	task := `{"step_id":"step-uncertain","title":"Uncertain stop","goal":"Verify timeout handling","adapter_profile":"uncertain-stop","timeout_seconds":1}`
	lifecycleRequest(t, env.mux, http.MethodPost, "/api/v1/runs/uncertain-stop/steps", task, http.StatusAccepted)
	result := waitForLifecycleResult(t, env.mux, "step-uncertain")
	if result.State != domain.StepStateNeedsManualAttention || !strings.Contains(result.Summary, "stop could not be confirmed") {
		t.Fatalf("expected manual attention, got %s: %s", result.State, result.Summary)
	}
	if _, err := os.Stat(filepath.Join(env.workspaceRoot, "uncertain-stop", "README.md")); err != nil {
		t.Fatalf("the worktree should remain available for inspection: %v", err)
	}
}

func lifecycleRequest(t *testing.T, handler http.Handler, method, path, body string, want int) {
	t.Helper()
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, httptest.NewRequest(method, path, strings.NewReader(body)))
	if rec.Code != want {
		t.Fatalf("%s %s = %d, want %d: %s", method, path, rec.Code, want, rec.Body.String())
	}
}

func waitForLifecycleResult(t *testing.T, handler http.Handler, stepID string) domain.ResultSpec {
	t.Helper()
	deadline := time.Now().Add(8 * time.Second)
	for {
		rec := httptest.NewRecorder()
		handler.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/v1/steps/"+stepID+"/result", nil))
		var result domain.ResultSpec
		if rec.Code == http.StatusOK && json.Unmarshal(rec.Body.Bytes(), &result) == nil &&
			(result.State.IsTerminal() || result.State == domain.StepStateNeedsManualAttention) {
			return result
		}
		if time.Now().After(deadline) {
			t.Fatalf("step did not reach an outcome: %d %s", rec.Code, rec.Body.String())
		}
		time.Sleep(25 * time.Millisecond)
	}
}
