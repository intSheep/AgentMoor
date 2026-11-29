# AgentMoor

AgentMoor lets a SaaS application run tasks with native agent CLIs on Kubernetes and keep the conversation going after the Pod is gone. It stores each agent's session, workspace, skills, and output files independently of the Pod that did the work.

For example, your app can ask an agent to total a CSV, download the report, and delete the Pod. If a user later asks how the agent calculated a number, the app sends the question with the same session ID. With follow-up scheduling enabled, AgentMoor starts a new Pod, restores the workspace and native session, and makes the answer available for download.

Codex CLI, Gemini CLI, OpenCode, Claude Code, Pi, Kimi Code, GitHub Copilot CLI, and Qwen Code share one HTTPS API for submitting tasks, checking progress, cancelling work, and downloading a specific version of a result. Each adapter handles its agent's native formats. AgentMoor manages ownership, versions, checksums, and access. [SaaS API and Kubernetes setup](docs/task-contract.md) · [Pi setup and scope](docs/pi-adapter.md) · [Kimi Code setup and scope](docs/kimi-adapter.md) · [Copilot setup and scope](docs/copilot-adapter.md) · [Qwen setup and scope](docs/qwen-adapter.md)

**v0.1 technical preview** · [MIT license](LICENSE). The acceptance tests run real agent CLIs against a simulated model endpoint in a local kind cluster. They cover task delivery, cancellation during execution, and two consecutive follow-ups in fresh Pods. If you try your own SaaS workflow with a live model, include the CLI and model versions when sharing results. [Test results](docs/mvp.md) · [Contributing](CONTRIBUTING.md)

For a consumer-side example, see [Import a verified report](examples/report-consumer/README.md).

To deploy on an existing, verified Linux/gVisor cluster and submit your first
SaaS task, follow [Your first task and two follow-ups](docs/first-task.md).
It includes the initial Worker Job, model and credential configuration, and a
public HTTP client that downloads checksum-verified replies. Both public clients
support [resuming the original request after a disconnect](docs/client-resume.md).

For code changes, follow [Upload a project, run tests and continue editing](docs/code-workflow.md). The Codex preview uses native edit and exec tools inside verified gVisor guests, and downloads a patch, test receipt and logs. It preserves the last successful checkpoint when tests fail or work is cancelled. This code mode has separate acceptance from the report and text paths below.

To implement an adapter in your own Go module, use the [Go Adapter SDK preview](docs/adapter-sdk.md). Pin `github.com/intSheep/AgentMoor/sdk@v0.1.0-alpha.3`; 0.x APIs may change as independent integrations provide feedback. The older `alpha.1` release does not contain the SDK. [Published module and source verification](docs/evidence/sdk-alpha3-release-2026-11-29.json).

Start with the [standalone adapter example](examples/sdk-adapter/README.md) and share actual results through the [integration feedback template](.github/ISSUE_TEMPLATE/adapter-integration.md).

## Choose an agent

| Agent | Pinned CLI | Text tasks and same-session follow-ups | File tools and pinned Skill scripts | gVisor report, Skill and text | [Code tasks](docs/code-workflow.md) |
| --- | --- | --- | --- | --- | --- |
| Codex CLI | 0.171.0-alpha.13 | Yes | Yes | Yes | Yes |
| Pi | 1.7.0 | Yes | Yes | Yes | Not supported |
| [Claude Code](docs/claude-adapter.md) | 2.1.330 | Yes | Yes | Yes | Not supported |
| [Gemini CLI](docs/gemini-adapter.md) | 0.70.0 | Yes | Yes | Yes | Not supported |
| [OpenCode](docs/opencode-adapter.md) | 1.19.6 | Yes | Yes | Yes | Not supported |
| [Kimi Code](docs/kimi-adapter.md) | 2.8.1 | Yes | Yes | Yes | Not supported |
| [GitHub Copilot CLI](docs/copilot-adapter.md) | 1.0.117 | Yes | Yes | Yes | Not supported |
| [Qwen Code](docs/qwen-adapter.md) | 0.29.0 / Node 24.22.3 | Yes, with a stable control path | Yes | Yes | Not supported |

All eight agents have verified gVisor report, Skill and text workflows. Full CodeTurn project edits and fixed final tests are currently available with Codex; OpenCode code support is planned separately as INT120.

All eight adapters preserve Session, Skill, Workspace and Artifact assets. Executing a Skill requires the file-tool path in this table. Customer code and third-party Skills require the operator-configured [Linux/gVisor provider](docs/sandbox-provider.md); the ordinary text test Jobs use trusted synthetic tasks. The verified isolation configuration and scripted-model scope are recorded in the [acceptance results](docs/mvp.md). Kimi and Copilot file and Skill execution use the isolated launcher; their ordinary direct Worker paths support text tasks only.

Copilot standalone and gVisor acceptance passed at `bbcaa1c`; the seven-CLI trusted text matrix at the separate `b5c7f31` source passed 28 checks and 14 fresh-Pod follow-ups. [Source and scope](docs/copilot-adapter.md).

Qwen passed 14 real gVisor guests at `da3bb9b`. The current eight-CLI trusted text matrix passed 32 checks and 16 fresh-Pod follow-ups at `f351c01`. Qwen requires the same absolute control path across turns; the operator creates fresh physical control directories, HOME and workspaces, while preserving the native session unchanged. Linux execution was verified on ARM64 with synthetic models; x64 has source verification only. [Qwen acceptance and limits](docs/qwen-adapter.md).

## Quick start

On macOS or Linux, install Go 1.27.4, a C compiler, Make, and Python 3. Run the local asset recovery demo from the repository root.

```sh
make demo
```

The demo starts a local server, saves one asset of each type, and repeats the sync. It then restores the workspace and compares the restored file with the original. You should see four `v1` records followed by `Workspace restored and verified.` The demo cleans up its temporary directory on exit. If you already have `bin/agentmoor`, you can run `sh examples/demo.sh` directly.

To list the available adapters and inspect the sample Codex workspace, run the commands below. To inspect your own workspace, replace `testdata/codex` with its path.

```sh
./bin/agentmoor adapters
./bin/agentmoor detect testdata/codex
./bin/agentmoor skills codex testdata/codex
```

## What gets saved

| Asset | What AgentMoor saves and how it restores it |
| --- | --- |
| Session | Preserves the native transcript, session ID, and related files the adapter recognizes. File-based agents support bulk session recovery. The OpenCode adapter uses the native CLI to export and import sessions. |
| Skill | Packages the manifest with scripts and reference files from the skill directory. Records the name, declared version, dependencies, and management source. Restores the package to a new path. |
| Artifact | Scans the output directory assigned by the control plane. Each content change produces a new version, and earlier versions remain available for download. |
| Workspace | Snapshots the directory tree, regular files, standard permissions, and supported relative symlinks. Verifies the SHA-256 checksum during restore and reports a conflict if the destination already exists. |

A runtime hook can invoke `sync` once. For continuous sync, `watch` listens for changes and rescans periodically. Each worker receives short-lived credentials scoped to its assignment. By default, AgentMoor uses SQLite and local disk. It also supports PostgreSQL and S3-compatible object storage.

## Development and testing

```sh
make check          # Check formatting, run go vet and tests with the race detector, then build
make demo           # Upload, sync again, and restore assets using the local server
make test-k8s       # Test delivery, cancellation, and cross-Pod follow-ups in a disposable kind cluster
make test-k8s-file-report # Test Codex file tools and edits across fresh Pods
make test-k8s-skills # Test pinned native Skills, their scripts, and cross-Pod loading
make test-k8s-code CODE_OUTPUT=/tmp/code-acceptance.json # New output path; actual Codex code changes and independent gVisor replay
make test-services  # Test PostgreSQL and S3-compatible storage with Docker Compose
make test-k8s-persistent # Run Codex file/Skill workflows on PostgreSQL and S3, including API restart
```

To try the Kubernetes workflow with Codex:

```sh
make check-kind-prereqs  # Check host tools and Docker without building or creating a cluster
make test-k8s AGENT=codex
```

The second command also runs the preflight before it builds. The kind test uses a deterministic model endpoint and needs no model API key. It does need network access for first-time image and CLI downloads. See the [prerequisites and expected results](docs/task-contract.md#一条命令复验).

The native CLI recovery tests can also run outside Kubernetes. They require the matching CLI version and start a local model endpoint. Each test creates a conversation, removes the original directories, restores the session, and checks that the next model request contains a random marker from the first turn. [Reproduction steps](docs/operations.md)

The Codex file test uses a scripted model to request a deployment-selected MCP
tool. The tool reads CSV data, writes real report files, and revises them in new
Pods with the same native session. The SaaS client downloads pinned versions,
checks their bytes and amounts, and imports reports into its own SQLite database.
It also checks database failure retries and cancellation during a tool call.
No model account or API key is needed. [File task contract](docs/task-contract.md#文件交付和多份产物)

`make test-k8s-skills` adds a versioned Skill package to that workflow. It checks
native Skill body loading, execution of the restored package's script and
reference file, and retention of the selected version after a newer version is
published. It also verifies that the same input fails without the required Skill.

## Project documentation

The linked guides are in Chinese.

| Guide | What's inside |
| --- | --- |
| [First SaaS task](docs/first-task.md) | Configure a pinned Codex deployment, start the initial Worker Job, submit over HTTPS, download results, and continue twice in fresh Pods. |
| [Operations guide](docs/operations.md) | Start the platform, configure workers, restore sessions, and resolve version conflicts. |
| [Asset lifecycle](docs/asset-lifecycle.md) | Creation, updates, local deletion, fixed references, recovery, and garbage collection. |
| [Credential lifecycle](docs/authentication-policy.md) | Opt into live key rotation and individual credential revocation through a private operator-managed policy. |
| [Untrusted execution boundary](docs/security-boundary.md) | The customer-code decision, required separation from trusted workers, and the remaining sandbox acceptance work. |
| [gVisor runtime feasibility](docs/gvisor-feasibility.md) | Reproduce a pinned real runsc/systrap Pod and a missing-handler denial in a disposable kind cluster; separate from application isolation acceptance. |
| [v0.1 acceptance results](docs/mvp.md) | Tested CLI versions, product requirements, test coverage, and known limits. |
| [Adapter research](docs/research.md) | Design references from Magpie, CC Switch, and the supported agents. |
| [Go Adapter SDK](docs/adapter-sdk.md) | Install a fixed 0.x preview, implement public interfaces, and reuse the asset contract suite outside this repository. |
| [Repository guide](AGENTS.md) | Code layout, adapter conventions, and checks to run before submitting a change. |
| [Workspace upload baseline](docs/workspace-upload-baseline.md) | Measure actual upload bytes for large synthetic workspaces and check fixed-version recovery. |
| [Incremental workspace uploads](docs/workspace-incremental.md) | Enable content reuse while preserving complete tar downloads, and measure transfer and storage costs. |
| [Persistent publication faults and Pod loss](docs/persistent-faults-acceptance.md) | Run the PostgreSQL/S3 V2 suite or the explicit 15-minute fault combination, with recorded acceptance scopes. |
| [Original product requirements](docs/PRD-v0.1.md) | Archived first draft. The acceptance results list the agents included in this preview. |
