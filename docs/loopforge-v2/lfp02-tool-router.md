# LFP-02 trusted tool router and Docker executor candidate

2026-11-14. This is an internal candidate. `LFPCapabilities.Native` and the default/public PM service remain disabled. An explicit loopback-only candidate configuration in the compiled PM executable now installs authenticated execution routes and constructs the production native transport. Independent review and real-account/model validation remain separate.

## Authority and durable dispatch

`LFPToolRouter` pins admission, project, issue, subject, connection, generation, authorization revision, native thread and turn. Only `item/tool/call` enters the router. `meldloop_exec`, `meldloop_apply_patch` (standard unified diff) and `meldloop_write_stdin` have closed schemas. Callers cannot choose host cwd, environment, container, admission or mounting policy. Native exec/patch/stdin, MCP, browser, computer and agent-spawn names are not aliases for these tools.

`PMRepo.AuthorizeTool` rechecks authoritative permissions and connection availability. The router uses a private canonical 0700 journal, process-shared lock, fsynced intent and receipt, and checks authority before intent, after intent and before returning a result. Matching completed replays require current authorization; changed payloads, unfinished predecessors, corrupt state, errors/panics/timeouts or post-dispatch revocation freeze the admission. Unknown operations never resubmit automatically. Loss of current authority also requests containment.

## Independent task executor

`LFPToolDockerExecutor` creates a separate container for each exec/patch command. Long commands return a controller-issued session ID. Stdin/poll requests must address the same admission's current live session, and are reauthorized. One admission cannot start a second command while the first is unresolved.

The pinned tool image is `sha256:3053dcaff4567d97b6ddb4f913570cd709ba29c439fb8d8b163851eab60683b4`. It derives from the existing Codex fixture image and adds Git `1:2.39.5-0+deb12u3` for `git apply`; the first test run correctly failed because the original image had no git. The build Dockerfile's local base tag must resolve to `LFPTaskImage` before building. A rebuild is not automatically accepted: runtime requires the exact resulting image ID. This is identity pinning, not a promise that apt-based rebuilds are byte-reproducible.

Network is none; root filesystem is read-only; resources are bounded; only the task workspace and read-only embedded supervisor are mounted. Task commands run as UID/GID 1000 with empty effective/permitted capabilities and no supplementary groups. The root PID 1 supervisor retains only SETUID/SETGID to launch the child. It has no provider credentials, database, control API, host socket or task-selected code. Task processes cannot read PID 1's environment/control fd, overwrite its script or signal it. This policy differs from the original all-UID1000 boundary and has separate image/policy hashes and actual tests.

The controller exclusively owns supervisor stdin. Pipe EOF exits PID 1 and terminates the PID namespace, including detached descendants. This works after an actual SIGKILL of the Go controller process; killing only a Docker CLI is not treated as proof. Each command completes only after container inspection confirms it is stopped. Intent, immutable identity, start/finish/PID and state are retained per session plus the admission pointer. Unknown remains blocked after restart. Isolate first cancels in-flight dispatch, then closes the pipe, verifies immutable configuration and exact container identity, and if necessary kills only that inspected container. Context cancellation and supplementary authority watching also contain the task; watching does not replace the pipe or per-call checks.

## Actual native integration evidence

`scripts/lfp02_native_tools.py` drives fixed Codex 0.162.1 with a deterministic Responses API substitute. The model container has an ephemeral workspace and a delegated socket, with no task mount. A separate trusted proxy holds a synthetic raw credential; the tool container receives neither credential nor socket. A Go test helper forwards actual app-server requests into this production router/executor and uses the real PMRepo/MySQL authority. The helper and provider are fixtures, not the deployed native transport.

The native run advertised only request_user_input and the three dynamic tools. Five calls performed exec, patch, a long-running command, stdin, and readback. Forced requests for exec_command, shell_command, shell, apply_patch, write_stdin, spawn_agent, unregistered MCP, browser and computer returned unsupported errors. No native command/file-change event or model-workspace write occurred. Public/legacy entrypoints remain denied.

Final package command:

```sh
bash scripts/lfp02-isolation.sh --fixture-root '<PM root>/runtime-loopforge-v2/lfp02/<new-run>' --evidence-dir '<PM root>/reports/loopforge-v2/LFP-02/<new-run>'
```

Use fresh absolute package paths. The 20261114-final run passed 23 top-level tests / 50 test events, including all 14 required tests. Exit 2 intentionally denotes a passing internal suite with full-package acceptance still pending; exit 1 denotes test failure. Evidence is under the PM root's `reports/loopforge-v2/LFP-02/20261114-final/`. Controller death, explicit stop, timeout, wrong stdin session and cancellation include 10-second no-write observations. Stop timings are fixture observations, not a production SLA.

The subsequent application integration is described in `lfp02-application-lifecycle.md`. The final script now requires the original tests plus compiled-service lifecycle, isolation, revocation/expiry/stop/SIGKILL, shared-member continuation, provider timeout, identity-corruption recovery and missing-boundary checks, and LFP-01 regression. It builds the service and tests with the race detector. Exit 0 means all required execution-window candidate checks passed; exit 1 means failure. The earlier exit-2 run remains historical internal-helper evidence. Independent review, real-account/model validation, public activation and LFP-03 product rollout are separate gates. Unsupported legacy routes are not declared implemented by these tests.
