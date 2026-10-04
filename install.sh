#!/bin/sh
set -eu

usage() {
	cat <<EOF
用法：$0 [--mode daemon|proxy] [-F|--replace-hooks] [AGENTMATE_BINARY]

AGENTMATE_BINARY 默认为脚本所在目录下的 agentmate。
安装后配置用户级登录自启动并立即启动服务。

  --mode daemon|proxy       安装模式，默认 daemon；proxy 不配置 hooks
  -F, --replace-hooks  替换现有 hooks，而不是合并
  -h, --help           显示此帮助
EOF
}

step() {
	printf '=> '
	printf "$@"
	printf '\n'
}

script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
source_binary=$script_dir/agentmate
replace_hooks=false
mode=daemon

while [ "$#" -gt 0 ]; do
	case "$1" in
		--mode)
			[ "$#" -ge 2 ] || { printf '%s\n' '--mode requires daemon or proxy' >&2; exit 2; }
			mode=$2
			shift 2
			;;
		-F|--replace-hooks)
			replace_hooks=true
			shift
			;;
		-h|--help)
			usage
			exit 0
			;;
		--)
			shift
			break
			;;
		-*)
			printf '未知参数：%s\n' "$1" >&2
			usage >&2
			exit 2
			;;
		*)
			if [ -n "${source_binary_set:-}" ]; then
				printf '%s\n' '多余的参数。' >&2
				usage >&2
				exit 2
			fi
			source_binary=$1
			source_binary_set=true
			shift
			;;
	esac
done

if [ "$#" -gt 0 ]; then
	if [ -n "${source_binary_set:-}" ] || [ "$#" -ne 1 ]; then
		printf '%s\n' '多余的参数。' >&2
		usage >&2
		exit 2
	fi
	source_binary=$1
fi
case "$mode" in daemon|proxy) ;; *) printf '%s\n' 'mode must be daemon or proxy' >&2; exit 2;; esac
os_name=$(uname -s)
os_arch=$(uname -m)

step '检查系统：%s / %s' "$os_name" "$os_arch"

case "$os_name" in
	Darwin|Linux) step '系统检查通过：支持 %s。' "$os_name" ;;
	*)
		printf '系统检查失败：不支持 %s。\n' "$os_name"
		printf 'agentmate installer: unsupported operating system: %s\n' "$(uname -s)" >&2
		exit 1
		;;
esac

user_id=$(id -u)
user_name=$(id -un)
step '检查运行用户：%s（UID %s）' "$user_name" "$user_id"
if [ "$user_id" -eq 0 ] || [ -n "${SUDO_USER:-}" ]; then
	printf '%s\n' '用户检查失败：请以普通用户身份运行，不要使用 sudo。'
	printf '%s\n' 'agentmate installer: run this installer as your regular user, without sudo.' >&2
	exit 1
fi
step '%s' '用户检查通过：以普通用户身份运行。'

if [ -z "${HOME:-}" ] || [ "${HOME#/}" = "$HOME" ]; then
	printf 'HOME 检查失败：%s\n' "${HOME:-（未设置）}"
	printf '%s\n' 'agentmate installer: HOME must be set to an absolute path.' >&2
	exit 1
fi
step 'HOME 检查通过：%s' "$HOME"

target_dir=$HOME/.agentmate/bin
target=$target_dir/agentmate
step '检查源程序：%s' "$source_binary"

if [ ! -f "$source_binary" ] || [ ! -x "$source_binary" ]; then
	printf '源程序检查失败：文件不存在或不可执行（%s）。\n' "$source_binary"
	printf 'agentmate installer: binary is missing or not executable: %s\n' "$source_binary" >&2
	exit 1
fi
step '%s' '源程序检查通过：文件存在且可执行。'

step '安装目录：%s' "$target_dir"
umask 077
if ! mkdir -p "$target_dir"; then
	printf '创建安装目录失败：%s\n' "$target_dir"
	exit 1
fi
step '安装目录已准备：%s' "$target_dir"
if [ -L "$target" ] || { [ -e "$target" ] && [ ! -f "$target" ]; }; then
	printf '拒绝替换非普通文件或符号链接：%s\n' "$target" >&2
	exit 1
fi
temporary_binary=$(mktemp "$target_dir/.agentmate-install.XXXXXX")
trap 'rm -f "$temporary_binary"' 0
trap 'exit 1' HUP INT TERM
if ! install -m 0755 "$source_binary" "$temporary_binary" || ! mv -f "$temporary_binary" "$target"; then
	printf '安装文件失败：%s\n' "$target"
	exit 1
fi
step '安装文件完成：%s（权限 0755）' "$target"

if [ "$mode" = daemon ]; then
	step '%s' '开始检查并配置 Claude Code / Codex hooks。'
	if [ "$replace_hooks" = true ]; then
		"$target" configure-hooks --replace-hooks
	else
		"$target" configure-hooks
	fi

fi
step '%s' '开始配置用户级登录自启动并启动服务。'
configure_service() {
	if [ "$mode" = proxy ]; then
		"$target" configure-service --mode proxy
	else
		"$target" configure-service
	fi
}
if configure_service; then
	step '安装完成，用户级自启动已启用：%s' "$target"
else
	printf '%s\n' '自启动配置或启动失败；请查看上面的诊断与日志路径。' >&2
	step '二进制已安装，自启动未完成：%s' "$target"
	printf '可手动启动："%s" %s\n' "$target" "$mode"
	printf '修复服务管理器后重试："%s" configure-service --mode %s\n' "$target" "$mode"
fi
printf '%s\n' '如需在终端直接运行 agentmate，请将 ~/.agentmate/bin 加入 PATH。'
