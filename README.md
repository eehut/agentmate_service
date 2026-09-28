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

The installer supports macOS and Linux and copies AgentMate to `~/.agentmate/bin/agentmate`. Run it as your regular user without `sudo`. It prints system and binary checks, detected providers, configuration backups, and hook configuration writes as it proceeds. Hooks are configured for providers found on PATH (`codex` and/or `claude`) and call the installed executable by its absolute path, so they work even when `~/.agentmate/bin` is not on PATH.

To run `agentmate` directly from a terminal, add `~/.agentmate/bin` to your shell PATH. For example, add `export PATH="$HOME/.agentmate/bin:$PATH"` to your shell startup file.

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
