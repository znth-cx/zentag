#!/usr/bin/env bash
# Rebuilds internal/taglib/taglib.wasm from a committed TagLib revision and records its
# provenance in UPSTREAM.md. Runs in Git Bash on Windows and in bash on Linux/macOS. See build/README.md.
#
# Inputs (environment):
#   WASI_SDK     wasi-sdk 27 root.            Default: <repo>/../toolchains/wasi-sdk-27
#   WASM_OPT     binaryen 124 wasm-opt.       Default: wasm-opt on PATH, else $BINARYEN/bin/wasm-opt
#   TAGLIB_SRC   a ready TagLib source tree (with 3rdparty/utfcpp/source). When set, TAGLIB_COMMIT
#                must name the commit it was made from. When unset, the script snapshots
#                TAGLIB_REV (default: zentag) of TAGLIB_REPO (default: <repo>/../taglib-zentag)
#                with git archive, so a dirty working tree there is never built.
#   UTFCPP_SRC   utfcpp source/ dir for a snapshot. Default: TAGLIB_REPO's submodule, else
#                <repo>/../TAGLIB_TESTING/tools/utfcpp/source (pinned 4.2.0 @ 2d8e20b).
#   BUILD_DIR    scratch dir (default: a new mktemp -d dir, removed afterwards unless KEEP_BUILD=1).
#   BUILD_JOBS   parallel compile jobs (default 4).
set -euo pipefail

here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
pkg="$(dirname "$here")"
repo="$(cd "$pkg/../.." && pwd)"

# native turns a POSIX path into one native Windows tools accept (cmake, clang); a no-op elsewhere.
native() {
	if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else printf '%s' "$1"; fi
}

die() { echo "build.sh: $*" >&2; exit 1; }

WASI_SDK="${WASI_SDK:-$repo/../toolchains/wasi-sdk-27}"
[ -f "$WASI_SDK/share/cmake/wasi-sdk.cmake" ] || die "WASI_SDK=$WASI_SDK is not a wasi-sdk root"
WASI_SDK="$(cd "$WASI_SDK" && pwd)"

if [ -z "${WASM_OPT:-}" ]; then
	if command -v wasm-opt >/dev/null 2>&1; then WASM_OPT="wasm-opt"
	elif [ -n "${BINARYEN:-}" ] && [ -x "$BINARYEN/bin/wasm-opt" ]; then WASM_OPT="$BINARYEN/bin/wasm-opt"
	else die "wasm-opt not found; set WASM_OPT or BINARYEN"; fi
fi

keep_build="${KEEP_BUILD:-0}"
if [ -z "${BUILD_DIR:-}" ]; then
	BUILD_DIR="$(mktemp -d)"
else
	keep_build=1
	mkdir -p "$BUILD_DIR"
fi
BUILD_DIR="$(cd "$BUILD_DIR" && pwd)"
cleanup() { if [ "$keep_build" != "1" ]; then rm -rf "$BUILD_DIR"; fi; }
trap cleanup EXIT

if [ -n "${TAGLIB_SRC:-}" ]; then
	[ -n "${TAGLIB_COMMIT:-}" ] || die "TAGLIB_SRC is set, so TAGLIB_COMMIT must name its commit"
	TAGLIB_SRC="$(cd "$TAGLIB_SRC" && pwd)"
	commit="$TAGLIB_COMMIT"
else
	TAGLIB_REPO="${TAGLIB_REPO:-$repo/../taglib-zentag}"
	TAGLIB_REV="${TAGLIB_REV:-zentag}"
	[ -d "$TAGLIB_REPO" ] || die "TAGLIB_REPO=$TAGLIB_REPO not found"
	commit="$(git -C "$TAGLIB_REPO" rev-parse --verify "$TAGLIB_REV^{commit}")"
	TAGLIB_SRC="$BUILD_DIR/taglib-src"
	# A kept BUILD_DIR reuses an unchanged snapshot, so only the shim recompiles.
	if [ "$(cat "$TAGLIB_SRC/.zentag-rev" 2>/dev/null || true)" != "$commit" ]; then
		rm -rf "$TAGLIB_SRC"
		mkdir -p "$TAGLIB_SRC"
		git -C "$TAGLIB_REPO" archive "$commit" | tar -x -C "$TAGLIB_SRC"
		if [ -z "${UTFCPP_SRC:-}" ]; then
			if [ -f "$TAGLIB_REPO/3rdparty/utfcpp/source/utf8.h" ]; then UTFCPP_SRC="$TAGLIB_REPO/3rdparty/utfcpp/source"
			else UTFCPP_SRC="$repo/../TAGLIB_TESTING/tools/utfcpp/source"; fi
		fi
		[ -f "$UTFCPP_SRC/utf8/unchecked.h" ] || die "UTFCPP_SRC=$UTFCPP_SRC has no utf8/unchecked.h"
		mkdir -p "$TAGLIB_SRC/3rdparty/utfcpp"
		cp -R "$UTFCPP_SRC" "$TAGLIB_SRC/3rdparty/utfcpp/source"
		echo "$commit" >"$TAGLIB_SRC/.zentag-rev"
	fi
fi

generator=()
if command -v ninja >/dev/null 2>&1; then generator=(-G Ninja); fi

w="$(native "$WASI_SDK")"
cmake "${generator[@]}" \
	-S "$(native "$here")" \
	-B "$(native "$BUILD_DIR/cmake")" \
	-DTAGLIB_SRC="$(native "$TAGLIB_SRC")" \
	-DWASI_SDK_PREFIX="$w" \
	-DCMAKE_TOOLCHAIN_FILE="$w/share/cmake/wasi-sdk.cmake"
cmake --build "$(native "$BUILD_DIR/cmake")" --target taglib -j "${BUILD_JOBS:-4}"

"$WASM_OPT" --strip -c -O3 "$(native "$BUILD_DIR/cmake/taglib.wasm")" -o "$(native "$pkg/taglib.wasm")"

sum="$(sha256sum "$pkg/taglib.wasm" | cut -d' ' -f1)"
size="$(wc -c <"$pkg/taglib.wasm" | tr -d ' ')"
clang_ver="$("$WASI_SDK/bin/clang" --version | head -n1)"
opt_ver="$("$WASM_OPT" --version | head -n1)"

# Provenance lines in UPSTREAM.md are rewritten in place; TestWasmProvenance checks the sha256.
up="$pkg/UPSTREAM.md"
if [ -f "$up" ]; then
	sed -i.bak \
		-e "s|^- TagLib commit: .*|- TagLib commit: \`$commit\`|" \
		-e "s|^- wasm sha256: .*|- wasm sha256: \`$sum\`|" \
		-e "s|^- wasm size: .*|- wasm size: $size bytes|" \
		-e "s|^- clang: .*|- clang: $clang_ver|" \
		-e "s|^- wasm-opt: .*|- wasm-opt: $opt_ver|" \
		"$up"
	rm -f "$up.bak"
fi

echo "taglib.wasm: $size bytes, sha256 $sum"
echo "TagLib commit: $commit"
echo "clang: $clang_ver"
echo "wasm-opt: $opt_ver"
