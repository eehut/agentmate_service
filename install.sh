#!/bin/sh
set -eu

usage() {
	printf '%s\n' "Usage: $0 [--replace-hooks] PATH_TO_AGENTMATE_BINARY" >&2
}

replace_hooks=false
if [ "${1:-}" = "--replace-hooks" ]; then
	replace_hooks=true
	shift
fi

if [ "$#" -ne 1 ]; then
	usage
	exit 2
fi

source_binary=$1
os_name=$(uname -s)
os_arch=$(uname -m)

printf '检查系统：%s / %s\n' "$os_name" "$os_arch"

case "$os_name" in
	Darwin|Linux) printf '系统检查通过：支持 %s。\n' "$os_name" ;;
	*)
		printf '系统检查失败：不支持 %s。\n' "$os_name"
		printf 'agentmate installer: unsupported operating system: %s\n' "$(uname -s)" >&2
		exit 1
		;;
esac

user_id=$(id -u)
user_name=$(id -un)
printf '检查运行用户：%s（UID %s）\n' "$user_name" "$user_id"
if [ "$user_id" -eq 0 ] || [ -n "${SUDO_USER:-}" ]; then
	printf '%s\n' '用户检查失败：请以普通用户身份运行，不要使用 sudo。'
	printf '%s\n' 'agentmate installer: run this installer as your regular user, without sudo.' >&2
	exit 1
fi
printf '%s\n' '用户检查通过：以普通用户身份运行。'

if [ -z "${HOME:-}" ] || [ "${HOME#/}" = "$HOME" ]; then
	printf 'HOME 检查失败：%s\n' "${HOME:-（未设置）}"
	printf '%s\n' 'agentmate installer: HOME must be set to an absolute path.' >&2
	exit 1
fi
printf 'HOME 检查通过：%s\n' "$HOME"

target_dir=$HOME/.agentmate/bin
target=$target_dir/agentmate
printf '检查源程序：%s\n' "$source_binary"

if [ ! -f "$source_binary" ] || [ ! -x "$source_binary" ]; then
	printf '源程序检查失败：文件不存在或不可执行（%s）。\n' "$source_binary"
	printf 'agentmate installer: binary is missing or not executable: %s\n' "$source_binary" >&2
	exit 1
fi
printf '%s\n' '源程序检查通过：文件存在且可执行。'

printf '安装目录：%s\n' "$target_dir"
if ! mkdir -p "$target_dir"; then
	printf '创建安装目录失败：%s\n' "$target_dir"
	exit 1
fi
printf '安装目录已准备：%s\n' "$target_dir"
if ! install -m 0755 "$source_binary" "$target"; then
	printf '安装文件失败：%s\n' "$target"
	exit 1
fi
printf '安装文件完成：%s（权限 0755）\n' "$target"

printf '%s\n' '开始检查并配置 Claude Code / Codex hooks。'
if [ "$replace_hooks" = true ]; then
	"$target" configure-hooks --replace-hooks
else
	"$target" configure-hooks
fi

printf '安装完成：%s\n' "$target"
printf '%s\n' '如需在终端直接运行 agentmate，请将 ~/.agentmate/bin 加入 PATH。'
