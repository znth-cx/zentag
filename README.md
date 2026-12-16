# zentag

Renames, retags and checks audiobooks (M4B, MP3, FLAC) against RULES, and organizes and tags ebooks (EPUB, PDF, MOBI, AZW3, DJVU).

> **You are responsible for metadata correctness.** zentag suggests metadata from the files' own tags and external sources. Fix anything wrong in the edit form; a wrong suggestion is not zentag's fault.

## Requirements

Install these and put them on your `PATH`, or set their paths in the config:

- [`ffmpeg`](https://ffmpeg.org/) and `ffprobe`, 6.0 or newer recommended. They read chapters, remux M4B files that cannot be tagged in place, merge split M4B parts, repair FLAC MD5s and run the `--deep` checks. They never write tags.
- [`mediainfo`](https://mediaarea.net/en/MediaInfo) CLI (not the GUI), 25.07 or newer. It confirms written tags are visible (RULES §4) and reports codec and bitrate. Older versions cannot see embedded covers.
- [`ebook-meta`](https://calibre-ebook.com/) from calibre, only for the `ebook` command.

TagLib is built into the binary; `flac` and `metaflac` are not needed. Run `zentag doctor` to check your setup.

## Install

**Linux:** download a release from https://github.com/znth-cx/zentag/releases, extract it (`tar -xzf zentag_<version>_linux_amd64.tar.gz`) and put `zentag` on your `PATH` (for example `~/.local/bin`).

**Windows:** download a release, extract `zentag.exe` and put it on your `PATH`. Run it from a terminal; double-clicking it does nothing useful.

**macOS:** you get the darwin award.

On first run zentag writes a default config to your user config folder (`~/.config/zentag/zentag.yaml` on Linux, `%APPDATA%\zentag\zentag.yaml` on Windows). Set at least `output_dir`, and the tool paths if they are not on `PATH`; see [Configuration](#configuration).

## Quick start

```
zentag doctor                       # check tools, tag engine and free space
zentag transform --dry-run ./MyBook # preview names, tags and problems
zentag transform ./MyBook           # review, then write a corrected copy to output_dir
zentag check <output_dir>/<item>    # check the result
zentag info <output_dir>/<item>     # torrent title and MediaInfo text for the upload page
```

## Commands

| Command | What it does |
|---|---|
| `zentag doctor` | Checks ffmpeg/ffprobe (6.0+ recommended), MediaInfo (25.07+ required), `ebook-meta` (optional), the built-in TagLib engine and free space in `output_dir`. Exits nonzero if something required is missing. |
| `zentag check <path>...` | Reports RULES violations. Never writes. |
| `zentag transform <path>...` | Gathers metadata, lets you review it, and writes a RULES-compliant copy to `output_dir`. Never modifies the source. |
| `zentag info <path>` | Prints the torrent title (the item folder's name) and the MediaInfo text of the first audio file, ready to paste (RULES §7). "Complete name" is cut to the file name so it does not reveal your folders. Warns if the tags give a different RULES §3 name. |
| `zentag ebook [path]` | Names, organizes and tags one ebook. |
| `zentag completion <shell>` | Prints a shell completion script (`bash`, `zsh`, `fish`, `powershell`). |
| `zentag help [command]` | Help for any command; every command also takes `-h`/`--help`. |

Global flags: `--config <path>` (config file to use), `-v`/`--verbose` (debug logging), `--version`.

### check

> check catches the obvious problems; you still have to verify the upload. See [What check can't verify](#what-check-cant-verify).

```
zentag check ./MyBook
zentag check -r --json ./Library
```

| Flag | What it does |
|---|---|
| `-r`, `--recursive` | Check every item below each path. A folder that holds audio files directly, or `Disc N` subfolders, is one item. |
| `--json` | Machine-readable output: an array of violations for one path, or `{"path", "violations"}` objects for several paths or `-r`. Each violation has `Rule`, `Severity` (`trumpable`, `upgradable`, `prohibited`, `warn`), `Message`, and when known `Field`, `Fixable` (transform fixes it) and `Hint`. |
| `--deep` | Also decode FLAC audio and compare it with the STREAMINFO MD5 (slow). |

Exits nonzero when a trumpable, upgradable or prohibited violation remains; warnings alone exit 0. If the item has an ASIN, check also looks it up on audnexus (advisory); `offline: true` or `ZENTAG_OFFLINE=1` skips that.

### transform

```
zentag transform ./MyBook --asin B0XXXXXXX
zentag transform --dry-run ./MyBook             # show the plan, write nothing
zentag transform --yes ./Book1 ./Book2 ./Book3  # unattended; one failure does not stop the others
```

Metadata comes from the files' tags, an audnexus lookup by ASIN, and your flags; a flag always wins. On a terminal, transform asks for the ASIN, shows conflicting values side by side, and opens an edit form:

- required fields are marked `*`, and each field shows the problems the planned output would have, live; the Submit tab lists them all;
- suggestions you can undo: the title in APA title case with any subtitle split off, comma-joined names and genres split into separate values, the series part from `tone`'s PART tag;
- text removed as advertising is listed;
- for a single M4B, a tab compares audnexus chapters with the file's and offers to use them;
- it asks before merging a split M4B or re-encoding FLAC files with a missing MD5.

Without a terminal (and without `--yes`) it asks for conflicts and a final `Proceed? [y/N]` as plain text; merging and the FLAC re-encode then need `--merge` and `--fix-flac-md5`.

After writing, transform runs `check` on the output. It exits nonzero if the output still has a violation transform should have fixed, or if an item was refused or failed.

Disc releases (`Disc N/` folders or `Disc N.m4b` files) are not supported: transform refuses them and you tag them yourself. `check` still reports on them.

| Flag | What it does |
|---|---|
| `-y`, `--yes` | Accept every recommended value without asking. Refuses to write while a required field (author, title, year, narrator, language, ISBN or ASIN, cover) is empty, and names the flag that fills it. |
| `--dry-run` | Print the planned names, tags, MP4 preflight and planned-output violations, then exit 0. Writes nothing, not even a session. |
| `--json` | Machine-readable plan and result (`{"version": 1, "dry_run", "items": [...]}`). Off a terminal it needs `--yes` or `--dry-run`. |
| `--merge` | Join split M4B/M4A parts into one M4B without re-encoding. |
| `--fix-flac-md5` | Re-encode FLAC with a missing or wrong STREAMINFO MD5; accepted only if the decoded audio is identical. |
| `--audnexus-chapters` | Use audnexus chapters for a single M4B when its duration matches the audnexus runtime (within 2 s or 0.1 %, also without the Audible intro/outro). |
| `--tone-part` | Fill an empty series part from `tone`'s PART tag (`----:com.pilabor.tone:PART`, MP3 `TXXX:PART`). The editor offers it without the flag. |
| `--force-remux` | Allow the ffmpeg remux on Dolby audio (E-AC-3, AC-3, TrueHD, AC-4) when the file needs one. Refused otherwise, because a remux can drop the Atmos signalling. |
| `--overwrite` | Replace an existing output folder; the old one moves to `.zentag-trash-<time>/` in `output_dir`. |
| `--keep-failed` | Keep the staging folder when verification fails. |
| `--deep` | Also fully decode every written file during verification (same as `verify_deep: true`). |
| `--refresh` | Ignore cached audnexus responses. |
| `--region <code>` | audnexus region (default `us`; see `region_fallback`). |
| `--clean` | Discard this item's saved session and start over. |
| `--author`, `--narrator`, `--publisher`, `--genre` | Comma-separated, primary first. Write `\,` for a comma inside a name: `--author "Martin Luther King\, Jr., Sam Smith"`. |
| `--title`, `--subtitle`, `--year`, `--series`, `--series-part`, `--language` (ISO 639-3), `--isbn`, `--asin`, `--edition` (e.g. `Abridged`, `Full-Cast`), `--source` (`WEB`, `CD`, `VINYL`, `CASSETTE`) | Set that field. |
| `--cover <file or URL>` | Cover image. |

Multi-value fields are written `;`-separated (RULES §4).

**Sessions.** Choices and edits are saved per item in `session_dir`, so an interrupted run resumes where it stopped. A session is ignored, with a warning, if the item's audio changed since. An interrupted write leaves nothing in `output_dir`; the next run removes the half-written staging folder.

### ebook

```
zentag ebook ./book.epub --author "Patrick Rothfuss" --isbn 9780756404741
```

Reads the ebook's metadata with `ebook-meta`, merges your flags, opens an edit form on a terminal, then copies the file into `output_dir` and tags the copy:

```
Author - Title [LANG FORMAT]/
  Author - Title (Year) [LANG FORMAT ISBN].epub
```

A series becomes `Author - Series - Title [...]` with `Series #Part` in the file name. EPUB, PDF, MOBI and AZW3 are tagged; DJVU is only renamed.

| Flag | What it does |
|---|---|
| `--author`, `--publisher` | Comma-separated, primary first; `\,` keeps a comma in a name. |
| `--title`, `--year`, `--series`, `--series-part`, `--language` (ISO 639-3), `--description` | Set that field. |
| `--tags` | Comma-separated tags/genres. |
| `--isbn` | Required unless `--retail` is set. |
| `--asin` | Identifier for retail releases. |
| `--retail` | Unmodified digital retail release (ASIN allowed instead of ISBN). Naming only. |
| `--edition` | Edition; omit for a first edition. Naming only. |

## Configuration

zentag reads `zentag.yaml` from the current folder, then `<user config dir>/zentag/`, or the file given with `--config`. Missing keys take their defaults.

| Key | Default | What it does |
|---|---|---|
| `ffmpeg_path`, `ffprobe_path`, `mediainfo_path`, `ebook_meta_path` | the tool name | Tool locations: a name on `PATH` or a full path. |
| `output_dir` | `./zentag-output` | Where transform and ebook write. |
| `session_dir` | `<user config dir>/zentag/sessions` | Saved transform sessions. |
| `m4b_chapter_writer` | `taglib` | `taglib` writes chapters, language and tags in one save; `ffmpeg` has a remux write the chapter track and language first. Dolby audio always uses `taglib`. |
| `embed_cover_multifile` | `false` | Also embed the cover in each MP3/FLAC file, replacing existing pictures. By default the cover is only written as `cover.jpg` (RULES §8). |
| `extra_tags` | empty | Extra tags to write, per format (below). |
| `verify_deep` | `false` | Always verify with a full decode, as with `--deep`. |
| `audnexus_cache_ttl` | `24h` | How long audnexus responses are cached (Go duration, e.g. `12h`). |
| `region_fallback` | `true` | If the book is not found in the requested region, try `us, uk, ca, au, de, fr, es, it, in, jp` in order. |
| `offline` | `false` | No network requests: no audnexus lookup, no cover URLs. `ZENTAG_OFFLINE=1` does the same. |

`extra_tags` keys use each format's own spelling: an MP4 atom or `----:mean:name` freeform for `m4b`, an ID3v2 frame or `TXXX:<description>` for `mp3`, a Vorbis field for `flac`. They cannot replace a field zentag writes; empty values are skipped.

```yaml
extra_tags:
  m4b:
    - "----:com.apple.iTunes:MOOD=calm"
  mp3:
    - "TXXX:MOOD=calm"
  flac:
    - "MOOD=calm"
```

## How transform writes files

transform copies the source into a staging folder in `output_dir`, edits the copies, verifies them, and only then renames the folder into place. On failure the staging folder is deleted (`--keep-failed` keeps it). It checks free space first (1.1 × the input plus 64 MiB) and never replaces an existing output without `--overwrite`.

- **M4B** (`.m4a`/`.mp4` become `.m4b`): TagLib writes tags, cover, language and QuickTime + Nero chapters in place. Files TagLib cannot edit safely (fragmented, ffmpeg `mdta` metadata, extra tracks and similar) first get a lossless remux of the audio track only. Dolby audio is never remuxed without `--force-remux`. A `dec3` box missing the Atmos flag is fixed when the audio frames carry it.
- **MP3:** ID3v1 and APE tags are removed; zentag's frames are merged into the ID3v2 tag, saved as ID3v2.4.
- **FLAC:** zentag's fields are merged into the Vorbis comments and stray ID3 tags removed; STREAMINFO, seek table, padding and pictures are kept.
- **Split M4B/M4A parts** with matching codec settings are joined into one M4B without re-encoding.

**Existing tags are kept.** zentag writes the RULES §4 fields (author, title, year, narrator, series and part, ISBN/ASIN, publisher, description, genre, language, cover, chapters; MP3/FLAC also subtitle and track/disc numbers) plus a `ZENTAG` version tag. Every other tag stays byte for byte. A tag conflicts when it sits at a key zentag writes, or holds one of those fields elsewhere (an old `AUTHOR` freeform, `TXXX:PUBLISHER`, FLAC `PERFORMER`, …) with a different value; conflicts get zentag's value. `--dry-run` shows what is kept and rewritten. Kept tags can still contain ads such as "Ripped by…"; remove those yourself.

**Verification** of every output file:

1. **Structure:** well formed; for M4B, chunk offsets point into the audio, one chapter track referenced by the audio track, language set, one cover.
2. **Audio unchanged:** the audio samples (M4B), frames plus STREAMINFO MD5 (FLAC) or audio between the tags (MP3) hash the same as the source.
3. **Read-back:** a fresh TagLib instance reads back exactly what was written, and every kept tag unchanged.
4. **MediaInfo:** every required field and the cover are visible (a warning with MediaInfo older than 25.07).
5. **Deep** (`--deep`/`verify_deep`): ffmpeg decodes the whole file cleanly; FLAC's decoded MD5 matches STREAMINFO.

Details (preflight triggers, ffmpeg commands, the tag table): [docs/pipeline.md](docs/pipeline.md).

## What check can't verify

Passing check does not prove an upload is compliant. Check these yourself:

- spelling of titles, names and descriptions;
- advertisements ("Ripped by…", URLs, release-group tags, promos); transform only cleans the description it writes;
- whether the retail source had chapters (RULES §9 requires them only then);
- the edition (abridged, full cast, dramatised…);
- that the ISBN or ASIN is the audiobook edition's;
- that the cover is the digital retail cover, not a photo or scan;
- recording problems: clipping, dropouts, noise, missing parts;
- whether a better source exists (the bitrate check only uses the fixed 60 kbps threshold).

## Build

Requires Go 1.26.6+. No C toolchain: the binary is pure Go (`CGO_ENABLED=0`) and TagLib runs as embedded WebAssembly.

```
go build -o zentag ./cmd/cli/
```

Releases are built with goreleaser for linux, darwin and windows on amd64 and arm64.

```
go vet ./... && go test ./...                                  # unit tests
go test -tags integration ./...                                # needs ffmpeg, ffprobe, MediaInfo; mutagen optional (set PYTHON)
go test -tags fixtures ./...                                   # needs an external TagLib test corpus; not run in CI
go test -run='^$' -fuzz=FuzzWalk -fuzztime=30s ./core/isobmff  # fuzz the MP4 parser
```

Tests skip with a message when a tool is missing. `TestWasmProvenance` checks that the embedded `taglib.wasm` matches [internal/taglib/UPSTREAM.md](internal/taglib/UPSTREAM.md); to rebuild it, see [internal/taglib/build/README.md](internal/taglib/build/README.md).

## Third-party licences

zentag is BSD-2-Clause ([LICENSE.md](LICENSE.md)). The binary includes the components below.

**Tag engine.** `internal/taglib` is a vendored fork of [go-taglib](https://github.com/sentriz/go-taglib) v0.15.0, licensed **LGPL-2.1** (its [LICENSE](internal/taglib/LICENSE) is kept). Its embedded `taglib.wasm` is compiled from:

| Component | Licence | Where |
|---|---|---|
| [TagLib](https://taglib.org/), [zentag fork](https://github.com/znth-cx/taglib-zentag), branch `zentag` | LGPL-2.1 or MPL-1.1 (dual) | commit recorded in [UPSTREAM.md](internal/taglib/UPSTREAM.md) (currently `d9dd3e8a`), built with wasi-sdk 27 and binaryen 124 |
| zentag/go-taglib shim | LGPL-2.1 | [internal/taglib/shim](internal/taglib/shim) |
| [utfcpp](https://github.com/nemtrif/utfcpp) 4.2.0 | BSL-1.0 | compiled into the wasm |
| [wasi-libc](https://github.com/WebAssembly/wasi-libc) (from wasi-sdk 27) | MIT / Apache-2.0 (with parts under BSD-2-Clause, BSD-3-Clause and CC0) | compiled into the wasm |
| libc++ / libc++abi (LLVM, from wasi-sdk 27) | Apache-2.0 WITH LLVM-exception | compiled into the wasm |

As the LGPL requires, you can use your own TagLib build without changing zentag's code: build a `taglib.wasm` (see [internal/taglib/build/README.md](internal/taglib/build/README.md)), then

```
go build -ldflags "-X 'github.com/znth-cx/zentag/internal/taglib.binaryPath=/path/to/taglib.wasm'" -o zentag ./cmd/cli/
```

That binary loads the wasm from that path instead of the embedded copy.

**Go modules** linked into the binary (from `go.mod`; each licence checked against the module's LICENSE file):

| Licence | Modules |
|---|---|
| Apache-2.0 | `github.com/tetratelabs/wazero` (the WebAssembly runtime), `github.com/spf13/cobra`, `github.com/spf13/afero`, `github.com/inconshreveable/mousetrap` |
| BSD-3-Clause | Go standard library, `golang.org/x/image`, `golang.org/x/net`, `golang.org/x/sys`, `golang.org/x/term`, `golang.org/x/text`, `github.com/spf13/pflag`, `github.com/fsnotify/fsnotify`, `github.com/atotto/clipboard` |
| MIT and Apache-2.0 | `go.yaml.in/yaml/v3` |
| MIT | `github.com/barbashov/iso639-3`, `github.com/hbollon/go-edlib`, `github.com/spf13/viper`, `github.com/spf13/cast`, `github.com/subosito/gotenv`, `github.com/sagikazarmark/locafero`, `github.com/sourcegraph/conc`, `github.com/go-viper/mapstructure/v2`, `github.com/pelletier/go-toml/v2`, `github.com/mitchellh/hashstructure/v2`, `github.com/dustin/go-humanize`, `github.com/charmbracelet/bubbles`, `github.com/charmbracelet/bubbletea`, `github.com/charmbracelet/colorprofile`, `github.com/charmbracelet/huh`, `github.com/charmbracelet/huh/spinner`, `github.com/charmbracelet/lipgloss`, `github.com/charmbracelet/x/ansi`, `github.com/charmbracelet/x/cellbuf`, `github.com/charmbracelet/x/exp/strings`, `github.com/charmbracelet/x/term`, `github.com/catppuccin/go`, `github.com/clipperhouse/displaywidth`, `github.com/clipperhouse/stringish`, `github.com/clipperhouse/uax29/v2`, `github.com/aymanbagabas/go-osc52/v2`, `github.com/erikgeiser/coninput`, `github.com/lucasb-eyer/go-colorful`, `github.com/mattn/go-isatty`, `github.com/mattn/go-localereader`, `github.com/mattn/go-runewidth`, `github.com/muesli/ansi`, `github.com/muesli/cancelreader`, `github.com/muesli/termenv`, `github.com/rivo/uniseg`, `github.com/xo/terminfo` |

The external tools (ffmpeg, MediaInfo, calibre) are separate programs under their own licences; zentag runs them but does not include them.
