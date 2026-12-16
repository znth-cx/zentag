# How zentag writes and verifies audiobooks

This is the reference for what `zentag transform` does to your files and how it proves the result. The
[README](../README.md) has the short version. Section numbers like "RULES §4" refer to [RULES.md](../RULES.md).

## Ground rules

- **Source files are never modified.** zentag only reads them. Every output is written into a staging
  directory, `output_dir/.zentag-staging-<random>/<DirName>/`, and renamed to `output_dir/<DirName>` only after
  every file in it has passed verification.
- Before it writes, transform checks that `output_dir` has at least 1.1 × the input size plus 64 MiB free.
- If `output_dir/<DirName>` already exists, transform refuses unless you pass `--overwrite`. With `--overwrite`
  the old directory first moves to `output_dir/.zentag-trash-<time>/`, and moves back if the final rename fails.
- If anything fails, the staging directory is deleted. `--keep-failed` keeps it so you can inspect it.
- All tag reading and writing goes through one engine: TagLib, compiled to WebAssembly and embedded in the zentag
  binary (see [Third-party licences](../README.md#third-party-licences)). ffmpeg never writes tags into an MP4.

## Disc releases

Items with `Disc N/` folders or `Disc N.m4b` files are out of zentag's scope. transform refuses them before reading
or writing anything (a dry run reports the refusal), and they have to be tagged and named by hand. `check` still runs
on them; its `disc_naming` finding is report-only.

## M4B (single file and `.m4a`/`.mp4` inputs)

M4A and audio-only MP4 inputs are written as `.m4b`. DRM-protected files (`aax`, `aaxc`, `drms`) are refused.

```
source ─┬─ preflight clean ────► byte copy ───────────┐
        ├─ preflight trigger ──► ffmpeg normalise ────┤  Dolby audio: refused unless --force-remux
        └─ m4b_chapter_writer: ffmpeg ─► ffmpeg remux─┤  (never for Dolby)
                                                      ▼
        one TagLib session: replace every tag item, cover, mdhd language, QuickTime + Nero chapters → save
                                                      ▼
                                 verify (below) ── fail ──► delete the file (or keep it with --keep-failed)
                                                      ▼
                                         rename staging into output_dir
```

1. **Copy.** The source is copied byte for byte into staging.
2. **Preflight.** zentag's own read-only MP4 parser (`core/isobmff`) walks the file and decides whether TagLib can
   safely edit it in place. These layouts are normalised first, because editing them in place is known to break:

   | Trigger | Why |
   |---|---|
   | fragmented MP4 (`moof`/`mfra`) | saving chapters fails, fragment offsets go stale |
   | `mdta`/`keys` metadata (ffmpeg `-movflags +use_metadata_tags`) | items become invisible to players and MediaInfo |
   | more than one audio track, a video track (MJPEG cover), or a stray text/subtitle track | the audio track must be the only one |
   | `moov` at the head with 32-bit chunk offsets close to 4 GiB | offsets would wrap |
   | QuickTime-brand (`qt  `) metadata layout | MediaInfo would not show the tags |
   | `mdat` running to end of file, no `ftyp`, no audio track, zero duration/sample rate, structural errors | unsafe to edit |

   Chapter text inside the audio `mdat` with `moov` before it (Audible's layout) is **not** a trigger for any
   codec: TagLib replaces the chapter track and leaves the shared `mdat` alone, and verify proves the audio bytes. A
   remux was worse here: ffmpeg drops samples outside the edit list, so an AAC book whose `elst` ends before its last
   frame lost that frame and failed verification.
   With `m4b_chapter_writer: ffmpeg` the ffmpeg chapter remux still runs for non-Dolby files.

   Normalising is a lossless ffmpeg remux of the first audio track only, with no metadata and no chapters
   (`-map 0:a:0 -map_metadata -1 -map_chapters -1 -c copy -fflags +bitexact`). Its output is checked again (no
   `keys` atom, empty tag list, one audio track, no video, no chapter references) before TagLib opens it; a
   second trigger is a hard error.

   **Dolby audio** (E-AC-3/Atmos, AC-3, TrueHD, AC-4) is never remuxed by default, because an ffmpeg remux can
   drop the Atmos (JOC) signalling from the `dec3` box (ffmpeg trac #9996). If a Dolby file needs normalising,
   transform refuses with a message. `--force-remux` allows it, compares the `dec3`/`dac3` box before and after,
   and warns loudly if the remux lost Atmos signalling (the flag gone, or a lower complexity index). Any other
   change, such as ffmpeg rebuilding a missing flag from the bitstream, is only a note.

   **Missing Atmos flag.** Every E-AC-3 frame of an Atmos stream says so in its `addbsi` field
   (`flag_ec3_extension_type_a` plus the complexity index); the `dec3` box should repeat it in the byte after the
   substream fields (ETSI TS 102 366 F.6). Some files lack that byte, usually after an old ffmpeg remux, so players
   that read only the container miss Atmos. When the `dec3` has no Atmos flag, transform reads the first frame of
   256 chunks spread over the track; if every one carries the flag with the same complexity index, the working
   copy gets a `dec3` with the flag and that index. Only `moov` changes: the box sizes on the way to `dec3` grow,
   and when `moov` comes before the audio, every chunk offset after it moves by the same amount. The audio bytes
   are unchanged and verify checks them as usual. If the frames disagree or do not carry the flag, the box is
   left alone.
3. **Tag.** One TagLib session replaces the whole tag list with exactly the fields below, writes the cover,
   sets the language in the audio track's `mdhd` box, writes QuickTime chapters (a text track plus `tref/chap`)
   and Nero chapters (`chpl`, only when there are 255 chapters or fewer; titles are cut to 255 bytes on a
   character boundary), and saves once. A TagLib rejection or a failed save fails the file.
   Chapters are checked before they are written: the first starts at 0, starts strictly increase, the last
   starts before the end, titles are trimmed, and an empty title becomes `Chapter N`.
4. **Verify**, then the staging rename (see [Verification](#verification)).

**Chapter writer.** `m4b_chapter_writer` (default `taglib`) picks who writes the chapter track. With `ffmpeg`,
every non-Dolby M4B goes through an ffmpeg remux that writes the chapter track and `mdhd` language from a
chapters-only FFMETADATA file (`-map 0:a:0 -map_metadata 1 -map_chapters 1 -metadata:s:a:0 language=… -c copy
-fflags +bitexact`), and TagLib then writes only the tag list and cover. The chapter track and language are
then verified rather than set. Dolby files always use the TagLib path.

**Split M4B/M4A parts** (several files that are not `Disc N`) are merged into one M4B with a lossless ffmpeg
concat, but only when codec, profile, sample rate, channel count and audio object type match across the parts.
Interactive runs ask first; non-interactive runs need `--merge`. Chapters are each part's own chapters, offset
by the part's start, or one chapter per part. The merged file then goes through the M4B pipeline above, and
verification checks that its audio samples equal the parts' samples in order.

## MP3 and FLAC (multi-file items)

No ffmpeg is involved in tagging these.

- **MP3:** copy → remove ID3v1 and APE tags → merge zentag's frames (UTF-8 text) into the ID3v2 tag, keeping
  every other frame → save as ID3v2.4 → verify.
- **FLAC:** copy → merge zentag's fields into the Vorbis comment → remove any ID3 tags stuck on the file →
  verify. STREAMINFO, the seek table, padding and picture blocks are kept.
- zentag's cover goes in `cover.jpg` in the item root (RULES §8). Embedded pictures already in the files stay.
  `embed_cover_multifile: true` replaces them with an embedded copy of zentag's cover.
- Tracks get `TRCK` (MP3) or `TRACKNUMBER`/`TRACKTOTAL` (FLAC).
- **FLAC MD5.** A FLAC whose STREAMINFO MD5 is all zeros is flagged by `check`. `transform --fix-flac-md5`
  re-encodes it losslessly with ffmpeg's FLAC encoder (`-compression_level 8`), which writes a correct MD5, and
  accepts the result only if the decoded audio is identical to the source.

## Cover

zentag produces covers of at most 3 MiB (3,145,728 bytes; RULES §6/§8 "3MB" is read as 3 MiB). A JPEG that
already fits is kept byte for byte. Anything else, including PNG, is re-encoded as JPEG at quality 92 and scaled
down until it fits. Covers are never upscaled; `check` warns below 500 px. An M4B gets exactly one embedded
cover. A multi-file item gets a real JPEG `cover.jpg`.

## What gets written (existing tags kept)

zentag writes the items in the table below. Every tag item already in the file is kept, byte for byte, and only
conflicts are rewritten:

- An item at a key zentag writes (the table below, `covr`, your `extra_tags`) gets zentag's value, or is removed
  when zentag has no value for it.
- An item at another location of a field zentag writes (the locations `check` reads, legacy ones included: M4B
  `----:com.apple.iTunes:AUTHOR`/`NARRATOR`/`LANGUAGE`, `©pub`, `ldes`, `©des`; MP3 `TXXX:AUTHOR`/`PUBLISHER`/`LANGUAGE`/
  `DESCRIPTION`, `TYER`; FLAC `PERFORMER`, `ORGANIZATION`, `LABEL`) is rewritten to zentag's value at its own key,
  as text, when zentag has a value and the stored one differs. Values are compared after the RULES §4 `;` grammar
  and trimming; a year location matches on its year. M4B freeforms match by name whatever their domain (for example
  `----:com.pilabor.tone:SERIES`), because MediaInfo joins same-named items as `a / b`; `check` reports such a value as
  `tag_visibility`.
- Everything else stays: unknown items, encoder strings, comments, items TagLib cannot parse (written back as the
  same atom), Audible's `ASIN`/`CDEK` atoms and `AUDIBLE_ASIN`, and the comments `check` only uses when there is no
  description (M4B `©cmt`, FLAC `COMMENT`). MP3 ID3v1 and APE tags are still removed, and TagLib saves ID3v2.4.
- After an ffmpeg remux (normalise, the ffmpeg chapter writer, a merge), which drops every tag, the items are read
  from the source (the first part of a merge) and carried over atom for atom. `mdta` metadata (ffmpeg's
  `use_metadata_tags`) is not an `ilst` item and cannot be carried: transform fills the fields it writes from
  MediaInfo, and other `mdta` items are lost. A FLAC re-encode (`--fix-flac-md5`) carries the source's fields and
  pictures (image, type, description, MIME type).

The dry-run plan shows how many items are kept and which are rewritten. A kept item can still break RULES (a
"Ripped by" comment, say): `check` reports it, as not fixable by transform, and you remove it yourself.

Multi-value fields (several authors, narrators, series…) are joined
with `;` into one value, escaping `;` as `\;` and `\` as `\\` (RULES §4). Text is cleaned before writing:
invalid UTF-8 is replaced, NUL removed, line endings normalised, whitespace trimmed, and Unicode NFC applied.

| Field | M4B | MP3 (ID3v2.4) | FLAC (Vorbis) |
|---|---|---|---|
| Author | `©ART`, `aART` | `TPE1`, `TPE2` | `AUTHOR`, `ARTIST` |
| Title | `©nam`, `©alb` | `TIT2`, `TALB` | `TITLE`, `ALBUM` |
| Subtitle | – | `TIT3` | `SUBTITLE` |
| Year | `©day`, `----:com.apple.iTunes:YEAR` | `TDRC`, `TXXX:YEAR` | `YEAR`, `DATE` |
| Narrator | `©wrt`, `©nrt` | `TCOM`, `TXXX:NARRATOR` | `NARRATOR`, `COMPOSER` |
| Series / part | `----:com.apple.iTunes:SERIES` / `SERIES-PART` | `TXXX:SERIES` / `TXXX:SERIES-PART` | `SERIES` / `SERIES-PART` |
| ISBN, ASIN | `----:com.apple.iTunes:ISBN`, `…:ASIN` | `TXXX:ISBN`, `TXXX:ASIN` | `ISBN`, `ASIN` |
| Publisher | `----:com.apple.iTunes:PUBLISHER` | `TPUB` | `PUBLISHER` |
| Description | `desc` | `COMM` (language = `TLAN`) | `DESCRIPTION` |
| Genre | `©gen` | `TCON` | `GENRE` |
| Language | `mdhd` of the audio track | `TLAN` | `LANGUAGE` |
| Cover | `covr` (one image) | `cover.jpg` | `cover.jpg` |
| Chapters | QuickTime + Nero (≤ 255) | – | – |
| Track / disc | `disk` (disc files only) | `TRCK`, `TPOS` | `TRACKNUMBER`, `TRACKTOTAL`, `DISCNUMBER`, `DISCTOTAL` |
| zentag version | `----:com.apple.iTunes:ZENTAG` | `TXXX:ZENTAG` | `ZENTAG` |

- ISBN-10 is converted to ISBN-13 when written. Language is stored as ISO 639-2/T where one exists (`mdhd`,
  `TLAN`), otherwise ISO 639-3; FLAC `LANGUAGE` gets ISO 639-3.
- `ZENTAG` records which zentag version wrote the tags (`dev` for local builds). It is not an advertisement, and
  `check` never reports it as one.
- zentag no longer writes the M4B `AUTHOR`, `NARRATOR`, `LANGUAGE` or `SUBTITLE` freeforms, the M4B `©cmt`, or
  MP3 `TXXX:AUTHOR`/`PUBLISHER`/`LANGUAGE`/`PERFORMER` (zentag 0.3.x wrote some of these). Existing ones are kept
  (a conflicting value rewritten, see above). `check` still reads them as a last resort and reports them as
  `legacy_tags`, a warning transform does not fix.
- To add your own items, use [`extra_tags`](../README.md#configuration). They cannot replace a field above.

## Verification

Every output file is verified in staging before the rename. Any error deletes the file (unless `--keep-failed`)
and fails the transform.

1. **Structure.** M4B: the MP4 parser finds no errors, every chunk offset lies inside an `mdat`, there is exactly
   one QuickTime chapter track when chapters were written and the audio track references exactly that track, the
   chapter track is no longer than the movie, the Nero chapter count is right, the `mdhd` language is the
   expected one, there is one audio track and no video, and there is exactly one cover of the right type.
   MP3: an ID3v2.4 tag at the start, no ID3v1, no APE. FLAC: `fLaC` at the start (no ID3 in front), STREAMINFO
   first, no trailing ID3v1, and the input's picture blocks with the same images (exactly one, zentag's, with
   `embed_cover_multifile`).
2. **Audio unchanged.** M4B: every audio sample of the first audio track is streamed from source and output (by
   the sample tables, so moved offsets do not matter) and their SHA-256 must match; after a normalise or merge
   the comparison is still against the source files. MP3: the SHA-256 of the audio between the tags. FLAC: the
   SHA-256 of the audio frames, and the STREAMINFO MD5 must equal the source's.
3. **Read-back.** A fresh TagLib instance reopens the file and must return exactly the items, frames or fields
   that were written, plus chapters (title, start within 1 ms) and language. Every kept input item must read
   back identical (an unparsed one byte for byte; an MP3 frame by its body, since the ID3v2.4 save rewrites frame
   headers), no kept item may be missing, and nothing else may be there.
4. **MediaInfo visibility.** `mediainfo --Output=JSON` must show every required RULES field that was written,
   with the same value (RULES §4: a tag MediaInfo does not show does not count). The cover must show as
   `General.Cover = Yes`; MediaInfo older than 25.07 cannot report that, so the cover check becomes a warning
   there. M4B chapters must show as a Menu track.
5. **Deep (optional).** With `--deep` or `verify_deep: true`: ffmpeg decodes the whole audio stream without
   errors, and for FLAC the decoded MD5 equals STREAMINFO.

## What `check` cannot verify

`check` reads an item and reports every rule it can test mechanically. Passing it does not mean an upload is
compliant. These need a human:

- **Spelling** of titles, names and descriptions.
- **Advertisements** other than the known patterns zentag looks for ("Listen to…", "Download…", "Visit…", URLs,
  "Ripped/Encoded by…", release-group tags).
- **Whether the retail source had chapters.** RULES §9 requires chapters only when the source had them;
  `check` can only warn when a file has none, or when audnexus lists chapters the file lacks.
- **Edition judgement**: abridged versus unabridged, full cast, dramatised, and so on.
- **Whether the ISBN or ASIN belongs to the audiobook edition** rather than the print or ebook edition
  (audnexus' ISBN is often the print one).
- **Whether the cover is the digital retail cover** and not a photo or scan of a physical copy.
- **Recording problems**: clipping, dropouts, noise, wrong speed, missing or repeated parts.
- **Whether this is the best available source.** The bitrate check only compares against the fixed 60 kbps
  threshold; it cannot know that a better release exists.
