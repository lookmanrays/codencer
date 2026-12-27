package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"agent-bridge/internal/local"
	"agent-bridge/internal/profile"
	"agent-bridge/internal/project"
	"agent-bridge/internal/projectconfig"
)

func requireStoredProfile(t *testing.T, home, repo, wantAdapter, wantProfile string) {
	t.Helper()
	registry, err := project.LoadRegistry(filepath.Join(home, "projects.json"))
	if err != nil {
		t.Fatal(err)
	}
	p, err := project.GetProject(registry, "fixture")
	if err != nil {
		t.Fatal(err)
	}
	if p.DefaultAdapter != wantAdapter || p.AdapterProfile != wantProfile {
		t.Fatalf("registry = %s/%s, want %s/%s", p.DefaultAdapter, p.AdapterProfile, wantAdapter, wantProfile)
	}
	if _, err := profile.Resolve(profile.ResolveOptions{ProjectDefaultAdapter: p.DefaultAdapter, ProjectProfile: p.AdapterProfile}); err != nil {
		t.Fatalf("submit would reject the stored project: %v", err)
	}
	if !projectconfig.Exists(repo) {
		return
	}
	cfg, _, err := projectconfig.Load(repo)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Execution.DefaultAdapter != wantAdapter || cfg.Execution.DefaultProfile != wantProfile {
		t.Fatalf("project config = %+v, want %s/%s", cfg.Execution, wantAdapter, wantProfile)
	}
}

func TestProjectInitSelectsProfileForAdapter(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODENCER_HOME", home)
	repo := makeTestRepo(t)
	run := func(args ...string) {
		t.Helper()
		args = append([]string{"project", "init", "--id", "fixture", "--repo", repo, "--json"}, args...)
		if stdout, _, err := runCLI(args...); err != nil {
			t.Fatalf("%v: %v %s", args, err, stdout)
		}
	}
	run("--adapter", "opencode")
	requireStoredProfile(t, home, repo, "opencode", "opencode-default")
	run("--adapter", "codex", "--profile", "codex-full", "--update-project-config")
	requireStoredProfile(t, home, repo, "codex", "codex-full")
	run("--adapter", "codex", "--update-project-config")
	requireStoredProfile(t, home, repo, "codex", "codex-full")
	run("--adapter", "opencode", "--update-project-config")
	requireStoredProfile(t, home, repo, "opencode", "opencode-default")
}

func TestSetupLocalSelectsOpenCodeProfile(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODENCER_HOME", home)
	repo := makeTestRepo(t)
	if stdout, _, err := runCLI("setup", "local", "--repo", repo, "--project-id", "fixture", "--adapter", "opencode", "--json"); err != nil {
		t.Fatalf("setup local: %v %s", err, stdout)
	}
	requireStoredProfile(t, home, repo, "opencode", "opencode-default")
}

func TestOpenCodeReadinessFollowsProjectAndBinaryOverride(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODENCER_HOME", home)
	missing := filepath.Join(t.TempDir(), "missing-opencode")
	t.Setenv("OPENCODE_BINARY", missing)
	repo := makeTestRepo(t)
	if _, _, err := runCLI("project", "init", "--id", "fixture", "--repo", repo, "--adapter", "opencode", "--json"); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI("executor", "test", "opencode-default", "--json"); err == nil {
		t.Fatal("executor test should fail for a missing override")
	}

	binary := filepath.Join(t.TempDir(), "my-opencode")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho 1.2.3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_BINARY", binary)
	stdout, _, err := runCLI("executor", "test", "opencode-default", "--json")
	if err != nil || !strings.Contains(stdout, `"installed": true`) {
		t.Fatalf("executor test should accept OPENCODE_BINARY outside PATH: %v %s", err, stdout)
	}
}

func TestDoctorChecksOpenCodeOnlyForItsProject(t *testing.T) {
	home := t.TempDir()
	t.Setenv("CODENCER_HOME", home)
	t.Setenv("OPENCODE_BINARY", "")
	for id, adapter := range map[string]string{"fixture": "opencode", "other": "codex"} {
		if _, _, err := runCLI("project", "init", "--id", id, "--repo", makeTestRepo(t), "--adapter", adapter, "--json"); err != nil {
			t.Fatal(err)
		}
	}
	paths, err := local.ResolvePaths("", "")
	if err != nil {
		t.Fatal(err)
	}
	missing := filepath.Join(t.TempDir(), "missing-opencode")
	t.Setenv("OPENCODE_BINARY", missing)
	for id, want := range map[string]string{"fixture": local.CheckWarning, "other": local.CheckSkipped} {
		report := local.BuildDoctorReport(local.DoctorOptions{Paths: paths, ProjectID: id, Probe: func(command string, _ ...string) local.ProbeResult {
			if command == missing {
				if id == "other" {
					t.Error("doctor should not probe an unused OpenCode override")
				}
				return local.ProbeResult{Err: os.ErrNotExist}
			}
			return local.ProbeResult{Path: command, Output: "ok"}
		}})
		found := false
		for _, check := range report.Checks {
			if check.Name == "opencode_cli" {
				found = true
				if check.Status != want {
					t.Errorf("project %s: opencode_cli = %s, want %s", id, check.Status, want)
				}
			}
		}
		if !found {
			t.Errorf("project %s: opencode_cli check missing", id)
		}
	}

	binary := filepath.Join(t.TempDir(), "local-opencode")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho 1.19.6\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_BINARY", binary)
	report := local.BuildDoctorReport(local.DoctorOptions{
		Paths: paths, ProjectID: "fixture",
		Probe: func(command string, args ...string) local.ProbeResult {
			if command == binary {
				return local.DefaultProbe(command, args...)
			}
			return local.ProbeResult{Path: command, Output: "ok"}
		},
	})
	for _, check := range report.Checks {
		if check.Name == "opencode_cli" && check.Status == local.CheckOK && check.Detail == "1.19.6" {
			return
		}
	}
	t.Fatal("doctor did not use the executable outside PATH for the OpenCode project")

}
