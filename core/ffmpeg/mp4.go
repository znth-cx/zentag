package ffmpeg

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
)

// ffmpeg's mov/mp4 muxer is safe for zentag only in two pinned recipes. NormaliseArgs (R-N) and
// ChapterRemuxArgs (R-C) are the only MP4-output argv builders, ConcatArgs ends in exactly their flags,
// and every MP4-output run goes through CheckMP4Argv before ffmpeg starts and CheckOutput before TagLib opens
// the result. ffmpeg never writes tag metadata into an MP4: with use_metadata_tags it writes mdta keys that
// players and MediaInfo do not show, and without it non-iTunes keys are silently dropped.

// Recipe names one of the two pinned MP4-output recipes.
type Recipe string

const (
	// RecipeNormalise (R-N) copies the first audio stream and nothing else: no metadata, no chapters.
	RecipeNormalise Recipe = "R-N"
	// RecipeChapters (R-C) is the fallback chapter writer: R-N plus a QT chapter track and the mdhd language,
	// taken from an FFMETADATA input that holds only [CHAPTER] blocks.
	RecipeChapters Recipe = "R-C"
)

// ErrDolby reports a Dolby sample entry offered to a forbidden ffmpeg MP4 remux.
var ErrDolby = errors.New("ffmpeg: Dolby audio must not be remuxed by ffmpeg")

// ErrForbiddenArgv reports an MP4-output argv that breaks the remux contract.
var ErrForbiddenArgv = errors.New("ffmpeg: MP4 argv violates the remux contract")

// IsDolby reports the sample entries kept away from an ffmpeg remux: a stream-copy remux can drop the
// E-AC-3 JOC complexity index from dec3 (ffmpeg trac #9996).
func IsDolby(sampleEntry string) bool {
	switch sampleEntry {
	case "ec-3", "ac-3", "mlpa", "ac-4":
		return true
	}
	return false
}

// MuxerFor returns the -f value for a sample entry: ipod for AAC (mp4a) and ALAC, mp4 otherwise.
// ffmpeg's ipod muxer refuses E-AC-3, AC-3 and TrueHD.
func MuxerFor(sampleEntry string) string {
	switch sampleEntry {
	case "mp4a", "alac":
		return "ipod"
	}
	return "mp4"
}

// mp4Head is the common prefix: quiet, non-interactive, overwrite the (staging) output.
func mp4Head() []string { return []string{"-nostdin", "-v", "error", "-y"} }

// normaliseTail is R-N after the inputs.
func normaliseTail(out, sampleEntry string) []string {
	return []string{"-map", "0:a:0", "-map_metadata", "-1", "-map_chapters", "-1",
		"-c", "copy", "-fflags", "+bitexact", "-f", MuxerFor(sampleEntry), out}
}

// chaptersTail is R-C after the inputs; input 1 is the FFMETADATA chapter file.
func chaptersTail(out, language, sampleEntry string) []string {
	args := []string{"-map", "0:a:0", "-map_metadata", "1", "-map_chapters", "1"}
	if language != "" {
		// Stream-level metadata: the mov muxer packs it into the audio track's mdhd, never into ilst.
		args = append(args, "-metadata:s:a:0", "language="+language)
	}
	return append(args, "-c", "copy", "-fflags", "+bitexact", "-f", MuxerFor(sampleEntry), out)
}

// NormaliseArgs builds recipe R-N: in's first audio stream copied into a fresh MP4 at out, without metadata or
// chapters. It is used when the preflight says TagLib must not edit in place. Dolby entries are allowed
// here because --force-remux may normalise them (the caller then compares dec3).
func NormaliseArgs(in, out, sampleEntry string) []string {
	return append(append(mp4Head(), "-i", in), normaliseTail(out, sampleEntry)...)
}

// ChapterRemuxArgs builds recipe R-C, the m4b_chapter_writer=ffmpeg fallback: R-N plus the chapters of the
// FFMETADATA file chapters (only [CHAPTER] blocks, see WriteChapterFile) and the mdhd language.
//
// Dolby entries are refused: a stream-copy remux can drop the E-AC-3 JOC complexity index from dec3 (ffmpeg
// trac #9996). Measured on ffmpeg 9.0.2 (TestMP4Contract_DolbyFindings): `-f ipod` refuses E-AC-3
// ("Could not find tag for codec eac3"), so R-C's pinned `-f ipod` cannot run; `-f mp4` R-C on a stream copy did
// write a valid chapter track, but the broken layout (chpl plus tref/chap -> 0) appears whenever -map_chapters
// is left to its default, so Dolby chapters stay on the TagLib path, which never remuxes.
func ChapterRemuxArgs(in, chapters, out, language, sampleEntry string) ([]string, error) {
	if IsDolby(sampleEntry) {
		return nil, fmt.Errorf("%w: R-C on %q (%s)", ErrDolby, sampleEntry, in)
	}
	return append(append(mp4Head(), "-i", in, "-i", chapters), chaptersTail(out, language, sampleEntry)...), nil
}

// ConcatArgs builds the lossless concat of the parts listed in the concat-demuxer file list, ending in
// the R-N flags (chapters == "") or the R-C flags (chapters = FFMETADATA file, fallback writer only).
func ConcatArgs(list, chapters, out, language, sampleEntry string) ([]string, error) {
	head := append(mp4Head(), "-f", "concat", "-safe", "0", "-i", list)
	if chapters == "" {
		return append(head, normaliseTail(out, sampleEntry)...), nil
	}
	if IsDolby(sampleEntry) {
		return nil, fmt.Errorf("%w: R-C concat on %q", ErrDolby, sampleEntry)
	}
	return append(append(head, "-i", chapters), chaptersTail(out, language, sampleEntry)...), nil
}

// CheckMP4Argv checks an MP4-output argv: no metadata-writing or layout-changing flags, and
// exactly the pinned R-N or R-C map/copy/bitexact flags.
func CheckMP4Argv(args []string) error {
	var bad []string
	has := func(k, v string) bool {
		for i := 0; i+1 < len(args); i++ {
			if args[i] == k && args[i+1] == v {
				return true
			}
		}
		return false
	}
	maps := 0
	for i, a := range args {
		next := ""
		if i+1 < len(args) {
			next = args[i+1]
		}
		switch {
		case strings.Contains(a, "use_metadata_tags"):
			bad = append(bad, "use_metadata_tags (mdta keys)")
		case a == "-metadata" || strings.HasPrefix(a, "-metadata:g"):
			bad = append(bad, a+" (global tag metadata)")
		case a == "-map_metadata" && next == "0":
			bad = append(bad, "-map_metadata 0 (carries source tags)")
		case a == "-movflags" && strings.Contains(next, "faststart"):
			bad = append(bad, "-movflags faststart (moov at head shifts every chunk on the TagLib write)")
		case a == "-write_tmcd":
			bad = append(bad, "-write_tmcd")
		case a == "-map":
			maps++
		}
	}
	switch {
	case !has("-map", "0:a:0") || maps != 1:
		bad = append(bad, "must map exactly -map 0:a:0")
	case !has("-c", "copy"):
		bad = append(bad, "must stream-copy (-c copy)")
	case !has("-fflags", "+bitexact"):
		bad = append(bad, "must set -fflags +bitexact")
	}
	rn := has("-map_chapters", "-1") && has("-map_metadata", "-1")
	rc := has("-map_chapters", "1") && has("-map_metadata", "1")
	if rn == rc {
		bad = append(bad, "must use either -map_metadata -1 -map_chapters -1 (R-N) or -map_metadata 1 -map_chapters 1 (R-C)")
	}
	if !has("-f", "ipod") && !has("-f", "mp4") {
		bad = append(bad, "output format must be -f ipod or -f mp4")
	}
	if len(bad) > 0 {
		return fmt.Errorf("%w: %s", ErrForbiddenArgv, strings.Join(bad, "; "))
	}
	return nil
}

// RecipeOf reports which pinned recipe a checked argv runs.
func RecipeOf(args []string) Recipe {
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-map_chapters" && args[i+1] == "1" {
			return RecipeChapters
		}
	}
	return RecipeNormalise
}

// RunMP4 runs an MP4-output argv after CheckMP4Argv. out is the argv's output path; a failed run removes it.
func (w *Wrapper) RunMP4(ctx context.Context, args []string) error {
	if err := CheckMP4Argv(args); err != nil {
		return err
	}
	if len(args) == 0 {
		return fmt.Errorf("%w: empty argv", ErrForbiddenArgv)
	}
	out := args[len(args)-1]
	if err := checkInputs(args, out); err != nil {
		return err
	}
	slog.DebugContext(ctx, "ffmpeg mp4 remux starting", "recipe", RecipeOf(args), "args", args)
	if b, err := w.Runner.Run(ctx, w.BinPath, args); err != nil {
		_ = os.Remove(out)
		slog.ErrorContext(ctx, "ffmpeg mp4 remux failed", "recipe", RecipeOf(args), "output", out, "error", err, "ffmpeg", string(b))
		return fmt.Errorf("ffmpeg %s remux to %q: %w: %s", RecipeOf(args), out, err, strings.TrimSpace(string(b)))
	}
	slog.InfoContext(ctx, "ffmpeg mp4 remux succeeded", "recipe", RecipeOf(args), "output", out)
	return nil
}

// checkInputs refuses an argv whose output is one of its inputs: sources are never modified.
func checkInputs(args []string, out string) error {
	outAbs, err := filepath.Abs(out)
	if err != nil {
		return fmt.Errorf("ffmpeg: resolve output %q: %w", out, err)
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] != "-i" {
			continue
		}
		inAbs, err := filepath.Abs(args[i+1])
		if err != nil {
			return fmt.Errorf("ffmpeg: resolve input %q: %w", args[i+1], err)
		}
		if samePath(inAbs, outAbs) {
			return fmt.Errorf("ffmpeg: output path equals input path %q, refusing to overwrite source", args[i+1])
		}
	}
	return nil
}

// Normalise runs R-N from in to out.
func (w *Wrapper) Normalise(ctx context.Context, in, out, sampleEntry string) error {
	return w.RunMP4(ctx, NormaliseArgs(in, out, sampleEntry))
}

// ChapterRemux runs R-C from in to out with chapters (Start/End set, titles final) and the mdhd language.
func (w *Wrapper) ChapterRemux(ctx context.Context, in, out string, chapters []metadata.Chapter, language, sampleEntry string) error {
	path, cleanup, err := WriteChapterFile(chapters)
	if err != nil {
		return err
	}
	defer cleanup()
	args, err := ChapterRemuxArgs(in, path, out, language, sampleEntry)
	if err != nil {
		return err
	}
	return w.RunMP4(ctx, args)
}

// Concat runs the lossless concat of parts into out: R-N flags when chapters is nil, R-C flags otherwise.
func (w *Wrapper) Concat(ctx context.Context, parts []string, out string, chapters []metadata.Chapter, language, sampleEntry string) error {
	list, err := os.CreateTemp("", "zentag-concat-*.txt")
	if err != nil {
		return fmt.Errorf("ffmpeg concat: create list: %w", err)
	}
	defer os.Remove(list.Name())
	for _, p := range parts {
		abs, err := filepath.Abs(p)
		if err != nil {
			list.Close()
			return fmt.Errorf("ffmpeg concat: resolve %q: %w", p, err)
		}
		// concat demuxer syntax: file '<path>' with ' escaped as '\'' (ffmpeg-formats "concat").
		fmt.Fprintf(list, "file '%s'\n", strings.ReplaceAll(filepath.ToSlash(abs), "'", `'\''`))
	}
	if err := list.Close(); err != nil {
		return fmt.Errorf("ffmpeg concat: write list: %w", err)
	}
	chPath := ""
	if chapters != nil {
		p, cleanup, err := WriteChapterFile(chapters)
		if err != nil {
			return err
		}
		defer cleanup()
		chPath = p
	}
	args, err := ConcatArgs(list.Name(), chPath, out, language, sampleEntry)
	if err != nil {
		return err
	}
	return w.RunMP4(ctx, args)
}

// samePath reports whether two absolute paths address the same file. Windows and macOS default filesystems are case-insensitive, so fold there; Linux compares exact.
func samePath(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// isMP4Output reports an output path the remux contract covers.
func isMP4Output(path string) bool {
	return slices.Contains([]string{".m4b", ".m4a", ".mp4", ".mov", ".3gp"}, strings.ToLower(filepath.Ext(path)))
}
