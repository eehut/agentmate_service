# AgentMate

AgentMate is a local Go daemon that collects Codex and Claude Code lifecycle hooks and aggregates agent session status.

## Build

```bash
go build -buildvcs=false -o agentmate ./cmd/agentmate
```

For a cross-compiled binary, set `GOOS` and `GOARCH` before building, then pass the resulting executable to the installer.

## Install

```bash
./scripts/install.sh ./agentmate
```

The installer copies AgentMate to `/usr/local/bin/agentmate`. If `/usr/local/bin` requires root, rerun the command with `sudo`. When run through `sudo`, hook configuration is performed for the original user rather than root. Set `AGENTMATE_USER_PATH` if the user's provider binaries are not on the inherited PATH.

The installer configures only providers found on PATH: `codex` and/or `claude`. Hooks always call `/usr/local/bin/agentmate`, so they do not depend on the build directory.

## Run the daemon

```bash
./agentmate daemon
```

The daemon listens on `127.0.0.1:8765` by default.

Existing JSON settings are preserved and a timestamped backup is created before changing a configuration file. Codex may require reviewing and trusting the new hook with `/hooks`. If `~/.codex/config.toml` already contains inline hooks, configuration stops before changing either provider configuration and prints a manual-merge instruction.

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

Session state is in memory only. Active sessions become `offline` after five minutes without an event by default; use `-session-timeout` to change it.
