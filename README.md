# AgentMate

AgentMate is a local Go daemon that collects Codex and Claude Code lifecycle hooks and aggregates agent session status.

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

The daemon listens on `127.0.0.1:8765` by default.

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

Session state is in memory only. A new session starts as `initializing`; `SessionStart` moves it to `ready`, prompt and tool activity to `working`, and `Stop` or `Interrupt` back to `ready`. `PermissionRequest` is `permission_required`, and `SessionEnd` is `ended`. An explicit `waiting_for_input` event remains available for clients that can identify a real input request.

While `working`, a session with no new event for five minutes becomes `stale` (status not recently updated); use `-session-timeout` to change this threshold. Idle `ready` and user-action states do not become stale merely because time passes. AgentMate associates Codex and Claude Code sessions with a CLI PID at `SessionStart` and checks associated processes every five seconds. If a process exits without a `SessionEnd` hook, its session becomes `ended` on the next check. On Linux, when a hook runs through a shared server or outside the CLI process tree, AgentMate searches CLI processes whose `PWD` matches the session working directory; it only associates a PID when that directory identifies one CLI process tree unambiguously. Multiple matching CLI trees, unsupported platforms, or inaccessible process information leave the PID unavailable, and those sessions rely on lifecycle hooks and the existing working-session timeout. Re-run `configure-hooks` after upgrading; existing AgentMate hook entries are updated without removing other hooks.
