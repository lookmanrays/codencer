package supervisor

import (
	"os"
	"path/filepath"
	"testing"

	"agent-bridge/internal/local"
	"agent-bridge/internal/project"
)

func TestExecutorChecksCoverSelectedOpenCodeProject(t *testing.T) {
	opencode := project.Project{ID: "oc", DefaultAdapter: "opencode", AdapterProfile: "opencode-default"}
	other := project.Project{ID: "fake", DefaultAdapter: "fake", AdapterProfile: "fake-success"}
	registry := &project.Registry{Projects: []project.Project{opencode, other}}

	t.Setenv("OPENCODE_BINARY", filepath.Join(t.TempDir(), "missing"))
	checks := executorChecks(&runtimeContext{registry: registry, project: &opencode})
	if len(checks) != 1 || checks[0].Name != "executor_opencode" || checks[0].Status != local.CheckError {
		t.Fatalf("missing binary should be reported: %+v", checks)
	}
	if checks := executorChecks(&runtimeContext{registry: registry, project: &other}); len(checks) != 0 {
		t.Fatalf("unrelated project should not check OpenCode: %+v", checks)
	}

	binary := filepath.Join(t.TempDir(), "custom")
	if err := os.WriteFile(binary, []byte("#!/bin/sh\necho 1.2.3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OPENCODE_BINARY", binary)
	checks = executorChecks(&runtimeContext{registry: registry, project: &opencode})
	if len(checks) != 1 || checks[0].Status != local.CheckOK {
		t.Fatalf("override should be accepted: %+v", checks)
	}
}
