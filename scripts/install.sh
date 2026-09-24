#!/bin/sh
set -eu

usage() {
	printf '%s\n' "Usage: $0 PATH_TO_AGENTMATE_BINARY" >&2
}

if [ "$#" -ne 1 ]; then
	usage
	exit 2
fi

source_binary=$1
target=/usr/local/bin/agentmate

if [ ! -f "$source_binary" ] || [ ! -x "$source_binary" ]; then
	printf 'agentmate installer: binary is missing or not executable: %s\n' "$source_binary" >&2
	exit 1
fi

if [ "$(id -u)" -ne 0 ] && [ ! -w "$(dirname "$target")" ]; then
	printf '%s\n' 'agentmate installer: /usr/local/bin is not writable.' >&2
	printf '%s\n' "Re-run as root, for example: sudo $0 $source_binary" >&2
	exit 1
fi

install -m 0755 "$source_binary" "$target"

if [ -n "${SUDO_USER:-}" ] && [ "$(id -u)" -eq 0 ]; then
	user_home=$(getent passwd "$SUDO_USER" | awk -F: 'NR == 1 { print $6 }')
	if [ -z "$user_home" ]; then
		printf 'agentmate installer: cannot determine home for %s\n' "$SUDO_USER" >&2
		exit 1
	fi
	if command -v sudo >/dev/null 2>&1; then
		sudo -u "$SUDO_USER" env HOME="$user_home" PATH="${AGENTMATE_USER_PATH:-$PATH}" "$target" configure-hooks
	else
		printf '%s\n' 'agentmate installer: sudo is required to configure hooks for the original user.' >&2
		exit 1
	fi
else
	"$target" configure-hooks
fi

printf 'AgentMate installed at %s\n' "$target"
