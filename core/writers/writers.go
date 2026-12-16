// Package writers holds what the per-format engines share: the options struct, the request/result types,
// staging paths, the byte copy and the loose cover.
//
// The engine API: build a plan.Plan, pick the engine for the item (ItemEngine.For does
// it from the first track), and call Write with a Request whose StagingDir is the directory that the CLI renames
// to output_dir/<Plan.Root> once Write returns without error. Every engine copies (or remuxes) the sources into
// StagingDir/<File.RelPath>, tags the copy through one internal/taglib handle (keeping the tags already there and
// rewriting only conflicts, core/tagwrite's merge), and runs core/verify on it; a file
// that fails verification is removed (unless Options.KeepFailed) and Write returns a *VerifyError. Sources are
// never opened for writing.
//
//	M4BEngine   single M4B and "Disc N.m4b" files: preflight → (R-N / R-C) → one TagLib save → verify
//	MergeEngine split M4B/M4A parts → ffmpeg concat (R-N flags) → the M4B pipeline
//	MP3Engine   byte copy → strip ID3v1/APE, merged ID3v2.4 frames (existing ones kept) → verify
//	FLACEngine  byte copy (or the --fix-flac-md5 re-encode) → merged Vorbis comment, pictures kept, no ID3 → verify
package writers

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/verify"
	"github.com/znth-cx/zentag/internal/taglib"
)

// m4b_chapter_writer values.
const (
	ChapterWriterTagLib = "taglib" // TagLib writes QT + Nero chapters and mdhd in the same save as the ilst
	ChapterWriterFFmpeg = "ffmpeg" // fallback: recipe R-C writes chapters + mdhd, TagLib writes ilst + covr only
)

// DefaultChapterWriter is the m4b_chapter_writer default. Dolby always takes the TagLib path, whatever the setting,
// because an ffmpeg remux can damage dec3 (ffmpeg trac #9996).
const DefaultChapterWriter = ChapterWriterTagLib

// Options are the engine settings the CLI maps from config keys and flags.
type Options struct {
	ChapterWriter       string             // m4b_chapter_writer: "taglib" | "ffmpeg"; "" = DefaultChapterWriter
	EmbedCoverMultifile bool               // embed_cover_multifile: also embed the cover in each MP3/FLAC
	ExtraTags           tagwrite.ExtraTags // extra_tags, default empty
	ForceRemux          bool               // --force-remux: let a Dolby file that needs normalisation go through R-N
	FixFLACMD5          bool               // --fix-flac-md5: re-encode FLACs whose STREAMINFO MD5 is unset
	KeepFailed          bool               // --keep-failed: keep a file that failed verification in staging
	Deep                bool               // verify_deep / --deep: verify step 5 (full decode)
	Version             string             // ZENTAG value; "" = internal/version.Version
}

// Writer returns the effective chapter writer.
func (o Options) Writer() string {
	if o.ChapterWriter == "" {
		return DefaultChapterWriter
	}
	return o.ChapterWriter
}

// Validate rejects unknown option values.
func (o Options) Validate() error {
	switch o.Writer() {
	case ChapterWriterTagLib, ChapterWriterFFmpeg:
		return nil
	}
	return fmt.Errorf("writers: m4b_chapter_writer %q is not %q or %q", o.ChapterWriter, ChapterWriterTagLib, ChapterWriterFFmpeg)
}

// Input returns the tagwrite input for track i.
func (o Options) Input(meta *metadata.Metadata, i int, f tagwrite.Format) tagwrite.Input {
	return tagwrite.Input{Meta: meta, Track: i, Version: o.Version, Extra: o.ExtraTags.For(f)}
}

// Request is one item write.
type Request struct {
	Meta *metadata.Metadata
	Plan *plan.Plan
	// StagingDir is output_dir/.zentag-staging-<random>/<Plan.Root>; it must exist. Outputs go to
	// StagingDir/<File.RelPath>; the CLI renames StagingDir into place after Write succeeds.
	StagingDir string
}

// Check validates the request against the metadata.
func (r Request) Check() error {
	switch {
	case r.Meta == nil || r.Plan == nil:
		return errors.New("writers: request needs Meta and Plan")
	case r.StagingDir == "":
		return errors.New("writers: request needs a StagingDir")
	case len(r.Plan.Files) == 0:
		return errors.New("writers: plan has no files")
	}
	for _, f := range r.Plan.Files {
		if f.Track < 0 || f.Track >= len(r.Meta.Tracks) {
			return fmt.Errorf("writers: plan file %q names track %d of %d", f.RelPath, f.Track, len(r.Meta.Tracks))
		}
	}
	return nil
}

// OutputPath is where plan file f lands inside the staging directory.
func (r Request) OutputPath(f plan.File) string {
	return filepath.Join(r.StagingDir, filepath.FromSlash(f.RelPath))
}

// FileResult is what happened to one output file.
type FileResult struct {
	Track     int
	Path      string           // absolute output path inside the staging directory
	Recipe    string           // ffmpeg recipe that produced the working copy ("R-N", "R-C", "concat+R-N"), "" for a byte copy
	Reasons   []string         // preflight triggers that caused the normalisation
	Reencoded bool             // FLAC --fix-flac-md5 re-encode
	Notes     []string         // informational notes (Nero skipped above 255 chapters, dec3 changed, MD5 unset, ...)
	Problems  []verify.Problem // every verification problem, warns included
	// Tags is the merge's verdict on every tag item the input file already had (kept, rewritten, replaced, removed).
	Tags []tagwrite.Decision
}

// TagNote is the FileResult note for a merge that rewrote or removed existing items; "" when it only kept them.
func TagNote(ds []tagwrite.Decision) string {
	s := tagwrite.Summarize(ds)
	if s.Rewritten == 0 && s.Removed == 0 {
		return ""
	}
	return "existing tags: " + s.String()
}

// Result is one item's outcome.
type Result struct {
	Files     []FileResult
	CoverPath string // loose cover.jpg written for MP3/FLAC, "" otherwise
}

// Paths lists every file written, cover included.
func (r *Result) Paths() []string {
	var out []string
	for _, f := range r.Files {
		out = append(out, f.Path)
	}
	if r.CoverPath != "" {
		out = append(out, r.CoverPath)
	}
	return out
}

// Problems lists every verification problem of every file.
func (r *Result) Problems() []verify.Problem {
	var out []verify.Problem
	for _, f := range r.Files {
		out = append(out, f.Problems...)
	}
	return out
}

// ErrRefused reports an input the pipeline will not write: DRM, a Dolby file that needs an ffmpeg
// remux without --force-remux, or an inconsistent split set.
var ErrRefused = errors.New("refused")

// VerifyError is a verification failure of one output file.
type VerifyError struct {
	Path     string
	Problems []verify.Problem
}

func (e *VerifyError) Error() string {
	return fmt.Sprintf("verification of %q failed: %s", e.Path, verify.Summary(verify.Errors(e.Problems)))
}

// CopyFile byte-copies src to a new dst, creating parent directories. It refuses to
// overwrite src and syncs dst before returning.
func CopyFile(src, dst string) (err error) {
	sa, err := filepath.Abs(src)
	if err != nil {
		return fmt.Errorf("copy %q: %w", src, err)
	}
	da, err := filepath.Abs(dst)
	if err != nil {
		return fmt.Errorf("copy %q: %w", dst, err)
	}
	if SamePath(sa, da) {
		return fmt.Errorf("copy %q: destination is the source, refusing to overwrite it", src)
	}
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("copy %q: %w", src, err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("copy %q: %w", dst, err)
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("copy %q: %w", dst, err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("copy %q: %w", dst, cerr)
		}
	}()
	if _, err := io.CopyBuffer(out, in, make([]byte, 1<<20)); err != nil {
		return fmt.Errorf("copy %q -> %q: %w", src, dst, err)
	}
	if err := out.Sync(); err != nil {
		return fmt.Errorf("copy %q: sync: %w", dst, err)
	}
	return nil
}

// SamePath reports whether two absolute paths name the same file; Windows and macOS file systems fold case.
func SamePath(a, b string) bool {
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		return strings.EqualFold(a, b)
	}
	return a == b
}

// WriteLooseCover writes the plan's loose cover (RULES §8: a real JPEG of at most 3 MiB) into the
// staging directory; it is a no-op for M4B plans and items without a cover.
func WriteLooseCover(ctx context.Context, req Request) (string, error) {
	if req.Plan.CoverFile == "" || len(req.Meta.CoverImage) == 0 {
		return "", nil
	}
	jpg, _, err := tagwrite.PrepareCover(ctx, req.Meta.CoverImage, tagwrite.MP3)
	if err != nil {
		return "", err
	}
	p := filepath.Join(req.StagingDir, filepath.FromSlash(req.Plan.CoverFile))
	if err := os.WriteFile(p, jpg, 0o644); err != nil {
		return "", fmt.Errorf("write cover %q: %w", p, err)
	}
	slog.DebugContext(ctx, "writers: loose cover written", "path", p, "bytes", len(jpg))
	return p, nil
}

// MakeDirs creates the plan's disc subdirectories inside the staging directory.
func MakeDirs(req Request) error {
	for _, d := range req.Plan.Dirs {
		if err := os.MkdirAll(filepath.Join(req.StagingDir, filepath.FromSlash(d)), 0o755); err != nil {
			return fmt.Errorf("create %q: %w", d, err)
		}
	}
	return nil
}

// Fail removes a failed output unless keep is set, then returns err; the M4B/MP3/FLAC engines call it on every
// error after the output was created.
func Fail(ctx context.Context, engine, path string, keep bool, err error) error {
	if keep {
		slog.WarnContext(ctx, engine+": keeping failed output", "path", path, "error", err)
		return err
	}
	RemoveOutputs(ctx, engine, []string{path})
	return err
}

// EmbedPicture adds jpg as the front cover of an MP3/FLAC already tagged by the engine (embed_cover_multifile).
// The File API has no picture setter, so it uses internal/taglib's WriteImageOptions, whose FileRef save
// may re-add an ID3v1 tag to an MP3; a second File session strips ID3v1/APE again and saves.
func EmbedPicture(path string, jpg []byte) error {
	if err := taglib.WriteImageOptions(path, jpg, 0, "Front Cover", "", "image/jpeg"); err != nil {
		return fmt.Errorf("embed cover %q: %w", path, err)
	}
	f, err := taglib.Open(path, taglib.OpenOptions{})
	if err != nil {
		return fmt.Errorf("embed cover %q: %w", path, err)
	}
	defer f.Close()
	var mask taglib.TagMask
	switch f.Kind() {
	case taglib.KindMPEG:
		mask = taglib.TagID3v1 | taglib.TagAPE
	case taglib.KindFLAC:
		mask = taglib.TagID3v1 | taglib.TagID3v2
	default:
		return nil
	}
	if err := f.MPEGStrip(mask); err != nil {
		return fmt.Errorf("embed cover %q: strip: %w", path, err)
	}
	if err := f.Save(); err != nil {
		return fmt.Errorf("embed cover %q: save: %w", path, err)
	}
	if f.Kind() == taglib.KindMPEG {
		f.Close()
		return StripTrailing(path)
	}
	return nil
}

// CarryPictures copies src's embedded pictures (image, type, description, MIME type) onto dst, a FLAC whose
// --fix-flac-md5 re-encode dropped them. Like EmbedPicture it goes through WriteImageOptions, then strips the ID3 tags its
// FileRef save may add.
func CarryPictures(src, dst string) error {
	p, err := taglib.ReadProperties(src)
	if err != nil {
		return fmt.Errorf("carry pictures %q: %w", src, err)
	}
	for i, im := range p.Images {
		data, err := taglib.ReadImageOptions(src, i)
		if err != nil {
			return fmt.Errorf("carry pictures %q: picture %d: %w", src, i+1, err)
		}
		if err := taglib.WriteImageOptions(dst, data, i, im.Type, im.Description, im.MIMEType); err != nil {
			return fmt.Errorf("carry pictures %q: picture %d: %w", dst, i+1, err)
		}
	}
	f, err := taglib.Open(dst, taglib.OpenOptions{})
	if err != nil {
		return fmt.Errorf("carry pictures %q: %w", dst, err)
	}
	defer f.Close()
	if err := f.MPEGStrip(taglib.TagID3v1 | taglib.TagID3v2); err != nil {
		return fmt.Errorf("carry pictures %q: strip: %w", dst, err)
	}
	return f.Save()
}

// TrailingTags reports an ID3v1 tag ("TAG" 128 bytes from the end) or an APEv2 footer at the end of a file or
// just before an ID3v1 tag.
func TrailingTags(path string) (id3v1, ape bool, err error) {
	fh, err := os.Open(path)
	if err != nil {
		return false, false, err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return false, false, err
	}
	at := func(off int64, magic string) bool {
		if off < 0 {
			return false
		}
		b := make([]byte, len(magic))
		_, err := fh.ReadAt(b, off)
		return err == nil && string(b) == magic
	}
	size := st.Size()
	id3v1 = at(size-128, "TAG")
	ape = at(size-32, "APETAGEX") || id3v1 && at(size-128-32, "APETAGEX")
	return id3v1, ape, nil
}

// StripTrailing removes ID3v1 and APEv2 tags TagLib missed in one pass. TagLib looks for APE only before an
// ID3v1 tag and for ID3v1 only at the very end, so an APE tag appended after an ID3v1 tag (as mutagen does)
// hides the ID3v1 tag until the APE tag is gone; each pass strips what TagLib sees, up to three passes.
func StripTrailing(path string) error {
	for range 3 {
		id3v1, ape, err := TrailingTags(path)
		if err != nil {
			return fmt.Errorf("strip trailing tags %q: %w", path, err)
		}
		if !id3v1 && !ape {
			return nil
		}
		f, err := taglib.Open(path, taglib.OpenOptions{})
		if err != nil {
			return fmt.Errorf("strip trailing tags %q: %w", path, err)
		}
		err = f.MPEGStrip(taglib.TagID3v1 | taglib.TagAPE)
		if err == nil {
			err = f.Save()
		}
		f.Close()
		if err != nil {
			return fmt.Errorf("strip trailing tags %q: %w", path, err)
		}
	}
	if id3v1, ape, _ := TrailingTags(path); id3v1 || ape {
		return fmt.Errorf("strip trailing tags %q: ID3v1/APE still present after three TagLib passes", path)
	}
	return nil
}
