# Executor Profiles

Codencer is not the agent. Codencer routes approved tasks or manifests to the
selected executor profile and records the resulting state, evidence, report, and
audit events.

The current public repository exposes executor profiles as a thin user-facing
layer over existing adapter/profile configuration:

- Project default executor: stored in committed `.codencer/project.json` under
  `execution.default_adapter` and `execution.default_profile`.
- Local registry executor: adopted into `$CODENCER_HOME/projects.json` for the
  local machine and connector.
- Task override: `profile` / `adapter_profile` on CLI, Gateway API, and MCP
  calls can override the project default for a single run.

Built-in profiles include:

- `fake-success`, `fake-failure`, `fake-blocker`, `fake-timeout` for
  deterministic plumbing and CI smoke tests.
- `codex-workspace`, `codex-full`, `codex-danger-bypass` for Codex CLI.
- `claude-default` for Claude CLI.
- `opencode-default` for OpenCode CLI.

Use the CLI to inspect and select profiles:

```bash
codencer executor list --json
codencer executor scan --json
codencer executor test codex-workspace --json
codencer executor default codex-workspace --repo . --json
```

`executor default` updates `.codencer/project.json` and updates the local
registry if the project is already adopted. It does not require reinitializing
the project per agent.

For one run only:

```bash
codencer submit --project codencer --profile codex-workspace --goal "Run the approved task" --wait --json
```

OpenCode runs use the locally authenticated `opencode` CLI. Set `OPENCODE_BINARY`
when it is not on `PATH`, or set `OPENCODE_SIMULATION_MODE=1` for deterministic
adapter testing. Codencer invokes `opencode run` with structured JSON events and
OpenCode's unattended permission flag; explicit deny rules in the local OpenCode
configuration remain enforced. A run counts as completed only when OpenCode
reports a completed step with a terminal `stop` reason. Final text is optional.
On macOS and Linux (including WSL), Codencer stops the CLI and its tracked child
processes before it reports completion, cancellation, or timeout. Linux uses
a per-attempt supervisor that adopts and reaps orphaned children, including
shell tools that start a separate session. On macOS, tracking follows process
groups, ancestry, and the inherited execution environment.
If Codencer cannot confirm cleanup, the run requires manual attention and Codencer
preserves the worktree for inspection. Process tracking is not a sandbox or a
guarantee for independently launched services. Native Windows execution is
outside the supported daemon platforms.

Gateway MCP tools accept the same override:

```json
{
  "project_id": "codencer",
  "relay_profile_id": "default",
  "machine_id": "mach_...",
  "profile": "codex-workspace",
  "goal": "Run the approved task"
}
```

The Gateway Console shows the selected Relay, connector/machine, project
default executor, and optional task-level override before submitting a run.

## Real Executor RC Gate

The public self-host RC verifier always runs deterministic fake executor
plumbing. A `GO` verdict additionally requires configured real executor gates
for the current release scope: Codex and Claude Code. Antigravity is
optional/deferred unless an operator explicitly adds it to
`CODENCER_E2E_REQUIRED_REAL_EXECUTORS`.

Codex example:

```bash
CODENCER_E2E_REAL_EXECUTOR=codex \
CODENCER_E2E_REAL_EXECUTOR_COMMAND=codex \
make verify-public-selfhost-rc
```

The RC verifier exercises artifact-backed `codencer setup self-host` and
`codencer setup relay` before the live run. For real Codex E2E, Gateway
`relay_request_timeout_seconds` and Relay `proxy_timeout_seconds` must be at
least `300` seconds and at least as large as
`CODENCER_E2E_EXECUTOR_TIMEOUT_SECONDS` when that environment variable is set.

If any required real executor is missing or unproven, the verifier reports
`NO-GO`. Deterministic fake executor plumbing is useful CI smoke, but it is not
live product proof and cannot satisfy the public self-host RC gate.
