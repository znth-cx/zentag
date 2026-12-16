# Rebuilding taglib.wasm

`taglib.wasm` is committed. Rebuild it whenever `shim/` changes or `../taglib-zentag` branch `zentag` gets a fix.
The build needs no Docker.

## Tools

- [wasi-sdk 27](https://github.com/WebAssembly/wasi-sdk/releases/tag/wasi-sdk-27) (clang 20.1.8)
- [binaryen 124](https://github.com/WebAssembly/binaryen/releases/tag/version_124) (`wasm-opt`)
- CMake ≥ 3.10, and Ninja (optional; used when found on `PATH`)
- git and tar (to snapshot the TagLib commit)

These are the versions upstream go-taglib's `Dockerfile` pins. If they live in `../toolchains/`, `. ../toolchains/env.sh`
(from the repo root, Git Bash) puts them on `PATH` and sets `WASI_SDK` and `BINARYEN`.

## Build

From the repo root (Git Bash on Windows, bash on Linux/macOS):

```sh
. ../toolchains/env.sh                 # or export WASI_SDK=… and put wasm-opt on PATH
internal/taglib/build/build.sh         # snapshots ../taglib-zentag at branch zentag
```

The script:

1. resolves `TAGLIB_REV` (default `zentag`) in `TAGLIB_REPO` (default `../taglib-zentag`) to a commit and extracts it with
   `git archive` into a scratch dir, so a dirty working tree is never built. utfcpp comes from the repo's
   `3rdparty/utfcpp` submodule checkout or, failing that, `../TAGLIB_TESTING/tools/utfcpp` (4.2.0 @ `2d8e20b`);
2. configures `build/CMakeLists.txt` with the wasi-sdk toolchain file and builds the `taglib` target;
3. runs `wasm-opt --strip -c -O3` into `internal/taglib/taglib.wasm`;
4. rewrites the provenance lines in `UPSTREAM.md` (TagLib commit, sha256, size, clang and wasm-opt versions).

Options (environment): `TAGLIB_SRC` + `TAGLIB_COMMIT` to build a prepared tree instead of a snapshot, `UTFCPP_SRC`,
`WASM_OPT`, `BUILD_DIR` (kept, and an unchanged snapshot is reused so only the shim recompiles), `KEEP_BUILD=1`,
`BUILD_JOBS` (default 4).

Then run the tests and commit `taglib.wasm` together with `UPSTREAM.md`:

```sh
go test ./internal/taglib/...          # includes TestWasmProvenance
```

## Fallback

If the portable toolchain cannot be made to work, upstream's Docker image (`build/Dockerfile`, wasi-sdk 27 +
binaryen 124) runs the same script: mount the repo and its `../taglib-zentag` sibling, then run
`WASI_SDK=/opt/wasi-sdk internal/taglib/build/build.sh` inside it.
