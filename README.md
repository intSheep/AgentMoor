# AgentMoor

Run native coding agent CLIs on Kubernetes and keep the same conversation going after the Pod is gone.

**v0.1 technical preview** · [MIT License](LICENSE) · Go `1.27.4` · [简体中文](README.zh-CN.md) · [Documentation Index](docs/README.md)

> **Note:** Detailed guides under `docs/` are currently written in Chinese.

AgentMoor lets a SaaS application run tasks with native agent CLIs on Kubernetes while storing each agent's session, workspace, skills, and output files independently of the Pod that did the work. Eight adapters share one HTTPS API for submitting tasks, polling progress, cancelling active runs, and downloading checksum-verified versions.

For example, your app can ask an agent to total a CSV, download the report, and delete the Pod. If a user later asks how a number was calculated, your app submits a follow-up with the same `session_id`: AgentMoor schedules a new Pod, restores the workspace and native session, and publishes the new answer for download.

## How it works

```mermaid
flowchart LR
    SaaS["Your SaaS App"] -- "HTTPS API (Submit / Poll / Follow-up)" --> CP["AgentMoor Control Plane"]
    CP <--> Store[("SQLite / PostgreSQL + S3")]
    CP --> W1["Trusted Worker Job (Keys & Cursors)"]
    W1 --> G1["Isolated gVisor Guest Pod #1 (Native CLI + Workspace)"]
    G1 -. "Pod deleted; Session & Artifacts saved" .-> Store
    Store -. "Follow-up with same session_id" .-> W2["New Worker + Guest Pod #2 (Restored Session & Workspace)"]
```

A minimal SaaS integration uses one scoped bearer token per task over HTTPS:

```http
# 1. Submit an immutable task (put instruction, input text, and expected output filename)
PUT /v1/tasks/{id}
{"instruction": "Total amount_cents by region as JSON.", "input": "region,amount_cents\neast,105\n", "output": "report.json"}

# 2. Poll task status and download checksum-verified artifacts from assets[].content_path
GET /v1/tasks/{id}

# 3. Continue the same native session in a fresh Pod (or cancel via POST .../cancel)
PUT /v1/tasks/{id}/turns/{uuid}
{"session_id": "<native-session-id>", "message": "Which region had the highest total?"}
```

See the [SaaS API & task contract](docs/task-contract.md) and [client resume guide](docs/client-resume.md) for request limits, error codes, and retry-safe downloads.

### What gets saved

| Asset | What AgentMoor saves and how it restores it |
| --- | --- |
| Session | Preserves the native transcript, session ID, and adapter-recognized state. File-based agents use bulk session recovery; OpenCode uses native CLI export/import. |
| Skill | Packages the manifest, scripts, and reference files with name, version, dependencies, and management source; restores to a new path. |
| Artifact | Scans the control-plane output directory. Each change creates an immutable version while earlier versions stay downloadable. |
| Workspace | Snapshots the directory tree, files, permissions, and supported relative symlinks; verifies SHA-256 on restore and fails on existing destinations. |

Runtime hooks can call `sync` once, or `watch` can scan periodically. Workers receive short-lived scoped credentials; AgentMoor defaults to SQLite and local disk, and supports PostgreSQL and S3-compatible object storage.

## Choose an agent

| Agent | Pinned CLI | Text tasks & same-session follow-ups | File tools & pinned Skill scripts | gVisor report, Skill & text | [Code tasks](docs/code-workflow.md) |
| --- | --- | --- | --- | --- | --- |
| Codex CLI | `0.171.0-alpha.13` | Yes | Yes | Yes | Yes |
| [Pi](docs/pi-adapter.md) | `1.7.0` | Yes | Yes | Yes | Not supported |
| [Claude Code](docs/claude-adapter.md) | `2.1.330` | Yes | Yes | Yes | Not supported |
| [Gemini CLI](docs/gemini-adapter.md) | `0.70.0` | Yes | Yes | Yes | Not supported |
| [OpenCode](docs/opencode-adapter.md) | `1.19.6` | Yes | Yes | Yes | Not supported |
| [Kimi Code](docs/kimi-adapter.md) | `2.8.1` | Yes | Yes* | Yes | Not supported |
| [GitHub Copilot CLI](docs/copilot-adapter.md) | `1.0.117` | Yes | Yes* | Yes | Not supported |
| [Qwen Code](docs/qwen-adapter.md) | `0.29.0` / Node `24.22.3` | Yes (fixed control path) | Yes | Yes | Not supported |

- All eight adapters preserve Session, Skill, Workspace, and Artifact assets and have verified gVisor report, Skill, and text workflows. Full project code edits and fixed test replay ([Code tasks](docs/code-workflow.md)) are currently available on Codex; OpenCode code support is planned.
- `*` Kimi Code and GitHub Copilot CLI execute file and Skill workflows through the isolated launcher; their direct trusted-worker path supports text tasks only.
- Qwen Code requires the same absolute control path across turns while recreating physical control directories, `HOME`, and workspaces. Linux gVisor execution is verified on ARM64 with synthetic models; x64 has source verification only.

See [v0.1 acceptance results](docs/mvp.md) for full matrices, verified commits, and known limits.

## Security and isolation

- **Untrusted code runs isolated:** Customer code and third-party Skills run inside operator-configured Linux/gVisor guest Pods (`untrusted-isolated.v1`), never inside the trusted worker container.
- **Secrets stay on the trusted side:** Platform signing keys, Write/Execute credentials, database/S3 credentials, worker cursors/journals, and shared upstream model keys never enter the guest; model calls go through an external scoped gateway.
- **Fail closed:** Execution policy, RuntimeClass, mounts, and network policy come from trusted deployment configuration and cannot be overridden by SaaS prompts. Missing or unverified isolation rejects execution instead of falling back to local subprocesses or plain `runc`.
- **Separate trusted test paths:** Direct local execution is reserved for explicitly trusted development and synthetic verification. See [Untrusted execution boundary](docs/security-boundary.md) and [Linux/gVisor provider](docs/sandbox-provider.md).

## Quick start

### Choose your path

| Goal | Where to start |
| --- | --- |
| Try local asset sync & restore (~2 min) | `make demo` (below) |
| Run real CLI cross-Pod follow-ups in `kind` (no API key) | `make test-k8s AGENT=codex` (below) |
| Deploy to your Linux/gVisor cluster & run a SaaS task | [First SaaS task](docs/first-task.md) · [Client resume](docs/client-resume.md) · [Report consumer](examples/report-consumer/README.md) |
| Upload a project, edit code & run tests (Codex preview) | [Code workflow](docs/code-workflow.md) |
| Build a custom adapter in your own Go module | [Go Adapter SDK](docs/adapter-sdk.md) (`github.com/intSheep/AgentMoor/sdk@v0.1.0-alpha.3`) · [Starter](examples/sdk-adapter/README.md) |

### 1. Local asset recovery demo

On macOS or Linux, install Go `1.27.4`, a C compiler, Make, and Python 3, then run:

```sh
make demo
```

The demo starts a local server, saves one asset of each type, repeats the sync, restores the workspace, and verifies the restored file (`v1` records followed by `Workspace restored and verified.`). You can also inspect the built binary directly:

```sh
./bin/agentmoor adapters
./bin/agentmoor detect testdata/codex
./bin/agentmoor skills codex testdata/codex
```

### 2. Kubernetes cross-Pod workflow (`kind`, no API key needed)

```sh
make check-kind-prereqs  # Check Docker, kind, kubectl, and host tools
make test-k8s AGENT=codex
```

`make test-k8s` starts a disposable `kind` cluster with a deterministic model endpoint (no model API key needed; network access is needed for first-time image and CLI downloads). It verifies task delivery, in-flight cancellation, and two consecutive follow-ups in fresh Pods. See [prerequisites and expected results](docs/task-contract.md#一条命令复验).

## Development and testing

```sh
make check                 # Format check, go vet, race tests, and build
make demo                  # Upload, re-sync, and restore assets against the local server
make test-k8s              # Delivery, cancellation, and cross-Pod follow-ups in kind
make test-k8s-file-report  # Codex file tools and edits across fresh Pods
make test-k8s-skills       # Pinned native Skills, scripts, and cross-Pod loading
make test-k8s-code CODE_OUTPUT=/tmp/code-acceptance.json  # Codex code edits + independent gVisor replay
make test-services         # PostgreSQL and S3-compatible storage via Docker Compose
make test-k8s-persistent   # Codex file/Skill workflows on PostgreSQL + S3 with API restart
```

Native CLI recovery tests can also run outside Kubernetes against a local model endpoint (`python3 tests/native_roundtrip.py <adapter> <cli-path>`). For worker configuration, file/Skill contract details, and conflict recovery, see the [Operations guide](docs/operations.md) and [File task contract](docs/task-contract.md#文件交付和多份产物).

## Status and non-goals

- **Technical preview (`v0.1`):** Acceptance suites run real pinned CLIs against deterministic scripted model endpoints in local `kind`/gVisor clusters; live-model feedback with CLI and model versions is welcome via [Contributing](CONTRIBUTING.md).
- **Go Adapter SDK (`0.x`):** Pin `github.com/intSheep/AgentMoor/sdk@v0.1.0-alpha.3`; `0.x` APIs may change before `1.0` based on external integration feedback via the [adapter feedback template](.github/ISSUE_TEMPLATE/adapter-integration.md).
- **Non-goals:** No cross-CLI native session migration, no live checkpoint/migration of running processes, and no rollback of external side effects after cancellation.
- **Scope & roadmap:** See [v0.1 acceptance results](docs/mvp.md) and the [Roadmap](docs/roadmap.md).

## Documentation

Guides under `docs/` are in Chinese. Browse the [full documentation index](docs/README.md) or jump to key guides:

- **Getting started:** [First SaaS task](docs/first-task.md) · [Code workflow](docs/code-workflow.md) · [Task contract](docs/task-contract.md) · [Operations guide](docs/operations.md)
- **Architecture & security:** [Untrusted execution boundary](docs/security-boundary.md) · [Linux/gVisor provider](docs/sandbox-provider.md) · [Asset lifecycle](docs/asset-lifecycle.md) · [Credential lifecycle](docs/authentication-policy.md)
- **SDK, status & repo:** [Go Adapter SDK](docs/adapter-sdk.md) · [v0.1 acceptance results](docs/mvp.md) · [Roadmap](docs/roadmap.md) · [Repository guide](AGENTS.md)

## Contributing and license

See [CONTRIBUTING.md](CONTRIBUTING.md) for how to test scenarios, submit adapter feedback, and open pull requests. Released under the [MIT License](LICENSE).
