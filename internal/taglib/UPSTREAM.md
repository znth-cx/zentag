# internal/taglib: upstream and local changes

This package is a vendored fork of [go-taglib](https://github.com/sentriz/go-taglib) (`go.senan.xyz/taglib`),
licensed LGPL-2.1 (see `LICENSE`). zentag owns it so that the tag engine, the TagLib build and the shim
API move together. The embedded `taglib.wasm` stays replaceable at build time:

```sh
go build -ldflags="-X 'github.com/znth-cx/zentag/internal/taglib.binaryPath=/path/to/taglib.wasm'" ./cmd/...
```

## Upstream base

- go-taglib tag: `v0.15.0`
- go-taglib commit: `30044ec922654e0045f7d369f535f1f0f0b93d4b` (2026-10-12)
- The upstream `taglib/` git submodule (TagLib 2.1.1) is not used.

## Provenance of the committed taglib.wasm

`build/build.sh` rewrites the lines below on every rebuild; `TestWasmProvenance` checks the sha256 against the
embedded file.

- TagLib commit: `639b1f1ba33937bb5a42474a2fdbd9a4a152eeb8`
- TagLib source: https://github.com/znth-cx/taglib-zentag branch `zentag`, cloned as `../taglib-zentag` (git archive snapshot of the commit, never the working tree), utfcpp 4.2.0 @ `2d8e20b`
- wasm sha256: `d421cf1e21444de75c8f90cc4c2b90dfa5644b5417a460f2149f41a7b88ab57d`
- wasm size: 731870 bytes
- clang: clang version 20.1.8 (https://github.com/llvm/llvm-project 87f0227cb60147a26a1eeb4fb06e3b505e9c7261)
- wasm-opt: wasm-opt version 124 (version_124)
- wazero: v1.12.0 (direct requirement in go.mod; go-taglib v0.15.0 pins the pseudo-version `v1.11.1-0.20260428013916-2bbd517b7633`)

## Local changes

| Area | Change | Why |
|---|---|---|
| Package | Import path `github.com/znth-cx/zentag/internal/taglib`; tests adjusted | Vendored into zentag |
| Layout | `taglib.cpp` → `shim/taglib.cpp`, `utf8-nothrow/` → `shim/utf8-nothrow/`, root `CMakeLists.txt` → `build/CMakeLists.txt`, `build/build.sh` rewritten | Build against `../taglib-zentag` with `add_subdirectory(${TAGLIB_SRC})` instead of the submodule |
| `shim/utf8-nothrow/utf8.h` | Includes `<utf8/unchecked.h>`, found through `-idirafter <TAGLIB_SRC>/3rdparty/utfcpp/source` | The upstream relative include assumed the submodule layout |
| Build | `TRACE_IN_RELEASE=ON` | TagLib's debug messages reach `zt_last_error` |
| `shim/taglib.cpp` | MP4 inner codecs `ac3`, `eac3`, `flac`, `dts`, `opus` (the fork's `MP4::Properties::Codec`), bit depth for FLAC-in-MP4; `zt_format_codec_depth` wrapper | Dolby files take the TagLib path; shared with `zt_properties` |
| `shim/zentag.cpp` (new) | The zentag exports: `zt_open`, `zt_close`, `zt_save`, `zt_last_error`, `zt_last_status`, `zt_kind`, `zt_properties`, `zt_mp4_items`, `zt_mp4_replace_items`, `zt_mp4_media_language`, `zt_mp4_set_media_language`, `zt_mp4_chapters`, `zt_mp4_set_chapters`, `zt_mp4_structure`, `zt_id3v2_frames`, `zt_id3v2_replace_frames`, `zt_mpeg_strip`, `zt_xiph_fields`, `zt_xiph_replace_fields`, `zt_flac_md5`, `zt_flac_remove_pictures`, `free` | One module instance = one open file, as two writable handles to one file corrupt it; TLV payloads; every setter returns a status, so a value TagLib refuses is not dropped silently |
| `shim/zentag.cpp` (kept tags) | `zt_mp4_item_atoms` (each item as the whole atom TagLib's save writes); `zt_mp4_replace_items` takes raw atoms (`MP4::Item::fromRawAtom`); `zt_id3v2_replace_frames` takes `tKeep` positions of frames to leave in place | Existing tags are kept and only conflicts rewritten; kept MP4 items are carried byte for byte across a remux |
| `file.go`, `mp4.go`, `id3.go`, `flac.go`, `tlv.go` (new) | The `File` API over those exports | One typed API per format |
| `mp4.go`, `id3.go`, `flac.go` | `MP4ItemAtoms`, Raw items in `MP4ReplaceItems`, `ID3v2UpdateFrames(frames, keep)`, `XiphUpdateFields(fields, verbatim)` | Kept existing tags |
| `sanitize.go` (new) | String hygiene inside the API: valid UTF-8, no NUL, LF newlines, NFC, trimmed | TagLib drops a whole string on one invalid UTF-8 byte |
| `pathlock.go` (new) | One writable handle per path per process, also for `WriteTags`/`WriteImage*` | Two writable handles to one file corrupt it |
| `taglib.go` | `Encrypted` in `Properties`; sentinel errors; `recover` around every top-level helper (`ErrWasm`); 1 GiB wazero memory limit; `free` helper; `malloc(0)` guard; compilation cache dir `zentag-taglib-wasm-<uid>` | A malformed file cannot crash zentag; bounded memory |
| `testdata/zt-*` (new) | ffmpeg 9.0.2 / mutagen fixtures, ≤ 100 KB each, made by `testdata/gen.sh` | Library tests |

The old top-level helpers (`ReadTags`, `WriteTags`, `ReadProperties`, `ReadImage`, `WriteImage`,
`ReadImageOptions`, `WriteImageOptions`) keep their upstream behaviour.
