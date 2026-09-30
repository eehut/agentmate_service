# AgentMate

AgentMate is a local Go daemon that collects Codex and Claude Code lifecycle hooks and aggregates agent session status.

Provider behavior lives in `internal/adapter`: `CodexAdapter` and `ClaudeAdapter` implement the same `Adapter` interface for hook mapping, hook configuration, CLI detection, and process boundaries. The hook runner, installer, and process discovery use the adapter registry; the daemon receives normalized `AgentEvent` values. To add a provider, implement the interface and register it in `adapter.All()` / `adapter.Get()` through the registry in that package. Provider-specific payload fields can be read from `Payload.Raw`.

## Build

```bash
go build -buildvcs=false -o agentmate ./cmd/agentmate
```

To build for macOS, use `GOOS=darwin GOARCH=arm64` for Apple Silicon or `GOOS=darwin GOARCH=amd64` for Intel Macs. The installer also supports Linux binaries.

## Install

```bash
./scripts/install.sh ./agentmate
```

If existing hooks should be replaced, use:

```bash
./scripts/install.sh --replace-hooks ./agentmate
```

This option replaces the entire `hooks` object in existing Claude Code and Codex JSON settings, and removes inline hooks from `~/.codex/config.toml`. Other settings are preserved. Each existing configuration file is backed up as `*.agentmate-TIMESTAMP.bak` before it is changed. Without this option, JSON hooks are merged; an existing Codex inline hook configuration stops setup and requires manual merging.

After installing the binary, the option can also be used directly:

```bash
~/.agentmate/bin/agentmate configure-hooks --replace-hooks
```

The installer supports macOS and Linux and copies AgentMate to `~/.agentmate/bin/agentmate`. Run it as your regular user without `sudo`. It prints system and binary checks, detected providers, configuration backups, and hook configuration writes as it proceeds. Hooks are configured for providers found on PATH (`codex` and/or `claude`) and call the installed executable by its absolute path, so they work even when `~/.agentmate/bin` is not on PATH.

To run `agentmate` directly from a terminal, add `~/.agentmate/bin` to your shell PATH. For example, add `export PATH="$HOME/.agentmate/bin:$PATH"` to your shell startup file.

## Run the daemon

```bash
./agentmate daemon
```

The daemon serves browser and API requests on `127.0.0.1:8765` by default. Hooks use the private Unix socket at `~/.agentmate/run/agentmate.sock`, so changing `-listen` does not change where hooks send events.
Use `-log-level` to set the daemon log threshold: `debug`, `info` (default), `warn`, or `error`. For example, `./agentmate daemon -log-level debug` includes HTTP request logs.

For example, `agentmate daemon -listen 0.0.0.0:8000` serves the browser and API on port 8000 while Codex and Claude Code hooks continue to use the socket. To send hooks to an HTTP endpoint instead, set `AGENTMATE_ENDPOINT=http://127.0.0.1:8000/v1/events` in the environment that starts the agent, or pass `hook -endpoint` explicitly. Restart the daemon and reinstall the updated binary so configured hooks use the new socket default.

Open `http://127.0.0.1:8765/` in a browser to view all detected sessions as live panels (use port 8000 if you changed `-listen` as above). The page shares the daemon's HTTP port with `/v1/status` and refreshes every two seconds; ended sessions remain visible until the daemon restarts.

The page also shows Codex account quota windows: used percentage and reset time. AgentMate reads `account/rateLimits/read` through the local shared Codex app-server's Unix socket once per minute and serves the cached result at `/v1/codex-usage`. This requires a running local Codex app-server and a Codex login that provides ChatGPT rate limits. If either is unavailable, the quota section shows an unavailable message; session monitoring continues.

Each session panel can also show its context-window occupancy, separately from account quota. For Claude Code, `configure-hooks` installs an AgentMate `statusLine` wrapper that forwards Claude's `context_window.used_percentage` and then runs any existing status-line command with the original JSON input. Claude's percentage is unavailable before the first model response and briefly after compaction. For Codex, AgentMate subscribes to already-loaded threads in the local shared app-server and uses `thread/tokenUsage/updated` with the latest context reading and model window size. Standalone Codex sessions that cannot be subscribed to, and sessions without a reported window size, show “未知” rather than an estimated percentage. The optional `context_usage` object appears in `/v1/status` and `/v1/sessions`; `POST /v1/context-usage` accepts the Claude status-line reading over the existing local event transport.

Codex may require reviewing and trusting the new hook with `/hooks`.

## Test an event manually

```bash
curl -X POST http://127.0.0.1:8765/v1/events \
  -H 'Content-Type: application/json' \
  -d '{"provider":"codex","session_id":"demo-1","event":"working","cwd":"/tmp/demo","project":"demo"}'

curl http://127.0.0.1:8765/v1/status
curl http://127.0.0.1:8765/v1/sessions
```

The hook command reads the provider payload from stdin and never writes to stdout, so it does not alter the agent's normal behavior:

```bash
printf '%s' '{"session_id":"demo-1","cwd":"/tmp/demo","hook_event_name":"SessionStart"}' \
  | ./agentmate hook --provider codex
```

Session state is in memory only. A new session starts as `initializing`; `SessionStart` moves it to `ready`, prompt and tool activity to `working`, and `Stop`, `Interrupt`, or a reported task failure back to `ready`. `PermissionRequest` is `permission_required`, and `SessionEnd` is `ended`. An explicit `waiting_for_input` event remains available for clients that can identify a real input request. The separate optional `last_task` object preserves the most recent task result across later work and session end: `status` (`completed`, `cancelled`, or `failed`), optional `turn_id`, `finished_at`, and optional `message`. Codex `Stop` reports completion and `Interrupt` reports cancellation; Claude Code `StopFailure` reports failure. Codex connection failures that produce no failure hook cannot be classified from hooks alone, so AgentMate does not infer a result from silence. A Codex `Stop` hook may also be followed by continuation from another Stop hook.

While `working`, a session with no new event for five minutes becomes `stale` (status not recently updated); use `-session-timeout` to change this threshold. Idle `ready` and user-action states do not become stale merely because time passes. AgentMate associates Codex and Claude Code sessions with a CLI PID at `SessionStart`, retries discovery for sessions without a PID every five seconds, and checks associated processes on the same interval. If a process exits without a `SessionEnd` hook, its session becomes `ended` on the next check. On Linux, when a hook runs through a shared server or outside the CLI process tree, AgentMate searches CLI processes whose `PWD` matches the session working directory; it only associates a PID when that directory identifies one CLI process tree unambiguously. Multiple matching CLI trees, unsupported platforms, or inaccessible process information leave the PID unavailable, and those sessions rely on lifecycle hooks and the existing working-session timeout. Re-run `configure-hooks` after upgrading; existing AgentMate hook entries are updated without removing other hooks.
