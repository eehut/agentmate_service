#!/bin/sh
set -eu
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
source_binary=$script_dir/agentmate
# Script only resolves the binary. Installation and options are owned by Go.
for arg in "$@"; do
 case "$arg" in --help|-h) printf '%s\n' 'Usage: install.sh [--skip-hooks] [--providers codex,claude,agy] [--replace-hooks] [--binary PATH]'; exit 0;; esac
done
if [ "${1:-}" = --binary ]; then source_binary=$2; shift 2; fi
if [ ! -f "$source_binary" ] || [ ! -x "$source_binary" ]; then printf 'Binary missing or not executable: %s\n' "$source_binary" >&2; exit 1; fi
exec "$source_binary" install "$@"
