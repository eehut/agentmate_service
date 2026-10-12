#!/bin/sh
set -eu

# Run from any directory. Full macOS releases require Apple's cgo toolchain.
script_dir=$(CDPATH= cd -- "$(dirname -- "$0")" && pwd)
repo_dir=$(dirname -- "$script_dir")
cd "$repo_dir"

if [ "$#" -gt 1 ]; then
	printf 'Usage: %s [VERSION]\n' "$0" >&2
	exit 2
fi
release_version=${1:-$(sed -n 's/^var Version = "\([^"]*\)"$/\1/p' internal/version/version.go)}
if ! printf '%s\n' "$release_version" | awk '
	/^(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)\.(0|[1-9][0-9]*)(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$/ { valid = 1 }
	END { exit !valid }
'; then
	printf 'Invalid release version: %s\n' "$release_version" >&2
	exit 2
fi

targets=${TARGETS:-"darwin/arm64 darwin/amd64 linux/amd64 linux/arm64 windows/amd64 windows/arm64"}
for target in $targets; do
	case "$target" in
		darwin/arm64|darwin/amd64)
			if [ "$(uname -s)" != Darwin ]; then
				printf '%s\n' 'macOS releases require macOS and Xcode Command Line Tools for cgo USB discovery.' >&2
				printf '%s\n' 'Use TARGETS to build only linux/amd64 linux/arm64 windows/amd64 windows/arm64 on other hosts.' >&2
				exit 1
			fi
			darwin_cc=$(xcrun --find clang)
			darwin_sdk=$(xcrun --sdk macosx --show-sdk-path)
			;;
		linux/amd64|linux/arm64|windows/amd64|windows/arm64) ;;
		*) printf 'Unsupported release target: %s\n' "$target" >&2; exit 2 ;;
	esac
done

if command -v shasum >/dev/null 2>&1; then
	checksum() { shasum -a 256 "$@"; }
else
	checksum() { sha256sum "$@"; }
fi

mkdir -p "$script_dir/dist"
stage_dir=$(mktemp -d "$script_dir/.build.XXXXXX")
trap 'rm -rf "$stage_dir"' 0
trap 'exit 1' HUP INT TERM
checksums=$stage_dir/SHA256SUMS
: > "$checksums"

for target in $targets; do
	os=${target%/*}
	arch=${target#*/}
	name=agentmate-v$release_version-$os-$arch
	package_dir=$stage_dir/$name
	mkdir -p "$package_dir/docs"
	binary=agentmate
	if [ "$os" = windows ]; then binary=agentmate.exe; fi
	printf 'Building %s (version %s)\n' "$target" "$release_version"
	if [ "$os" = darwin ]; then
		CGO_ENABLED=1 GOOS=$os GOARCH=$arch CC=$darwin_cc SDKROOT=$darwin_sdk go build \
			-buildvcs=false -trimpath -ldflags "-s -w -X agentmate/internal/version.Version=$release_version" \
			-o "$package_dir/$binary" ./cmd/agentmate
		cp "$script_dir/INSTALL-macOS.md" "$package_dir/README.md"
		cgo=1
	else
		CGO_ENABLED=0 GOOS=$os GOARCH=$arch go build \
			-buildvcs=false -trimpath -ldflags "-s -w -X agentmate/internal/version.Version=$release_version" \
			-o "$package_dir/$binary" ./cmd/agentmate
		cp "$script_dir/INSTALL-$os.md" "$package_dir/README.md"
		cgo=0
	fi
	cp docs/unified_nodes.md docs/service_updates.md "$package_dir/docs/"
	if [ "$os" = windows ]; then
		cp install.ps1 install.cmd "$package_dir/"
	else
		cp install.sh "$package_dir/"
		chmod 755 "$package_dir/agentmate" "$package_dir/install.sh"
	fi
	{
		printf 'version=%s\ntarget=%s\ncgo_enabled=%s\n' "$release_version" "$target" "$cgo"
		go version
	} > "$package_dir/BUILDINFO.txt"
	if [ "$os" = windows ]; then
		archive=$name.zip
		(cd "$stage_dir" && zip -q -r "$archive" "$name")
	else
		archive=$name.tar.gz
		COPYFILE_DISABLE=1 tar -czf "$stage_dir/$archive" -C "$stage_dir" "$name"
	fi
	(cd "$stage_dir" && checksum "$archive") >> "$checksums"
done

# Publish only after all requested targets have built successfully.
for archive in "$stage_dir"/*.tar.gz "$stage_dir"/*.zip; do
	[ -f "$archive" ] || continue
	mv -f "$archive" "$script_dir/dist/"
done
mv -f "$checksums" "$script_dir/dist/SHA256SUMS"
printf 'Release packages and SHA256SUMS: %s/dist\n' "$script_dir"
