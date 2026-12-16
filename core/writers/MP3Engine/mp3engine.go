// Package MP3Engine writes multi-file MP3 items: byte copy, then one TagLib session that strips ID3v1 and APE,
// keeps every existing ID3v2 frame except where it conflicts with zentag's frames (tagwrite.MergeMP3),
// writes zentag's frames as UTF-8 and saves ID3v2.4, then core/verify. No ffmpeg touches the audio, so the
// Xing/LAME frame and every audio byte survive. zentag's cover goes to the loose cover.jpg (RULES §8); existing
// APIC frames stay, and embed_cover_multifile replaces them with zentag's cover.
package MP3Engine

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/verify"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/taglib"
)

const engineName = "MP3Engine"

// Seams for tests.
var (
	openTagLib    = taglib.Open
	copyFile      = writers.CopyFile
	verifyMP3     = verify.MP3
	embedPicture  = writers.EmbedPicture
	stripTrailing = writers.StripTrailing
)

// Engine writes MP3 items. FFmpeg is used only for Options.Deep.
type Engine struct {
	FFmpeg  *ffmpeg.Wrapper
	Options writers.Options
}

// Write writes every track of req and the loose cover.
func (e *Engine) Write(ctx context.Context, req writers.Request) (*writers.Result, error) {
	return writers.WriteMultiFile(ctx, req, engineName, e.WriteFile)
}

// WriteFile writes track i of meta from src to dst.
func (e *Engine) WriteFile(ctx context.Context, meta *metadata.Metadata, i int, src, dst string) (*writers.FileResult, error) {
	res := &writers.FileResult{Track: i, Path: dst}
	in := e.Options.Input(meta, i, tagwrite.MP3)
	written, err := tagwrite.MP3Frames(in)
	if err != nil {
		return res, fmt.Errorf("%s %q: %w", engineName, dst, err)
	}
	var jpg []byte
	if e.Options.EmbedCoverMultifile && len(meta.CoverImage) > 0 {
		if jpg, _, err = tagwrite.PrepareCover(ctx, meta.CoverImage, tagwrite.MP3); err != nil {
			return res, fmt.Errorf("%s %q: %w", engineName, dst, err)
		}
	}
	if err := copyFile(src, dst); err != nil {
		return res, writers.Fail(ctx, engineName, dst, false, fmt.Errorf("%s: %w", engineName, err))
	}
	m, err := e.tag(dst, in, written, jpg != nil)
	if err != nil {
		return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, err)
	}
	res.Tags = m.Decisions
	if n := writers.TagNote(m.Decisions); n != "" {
		res.Notes = append(res.Notes, n)
	}
	if jpg != nil {
		if err := embedPicture(dst, jpg); err != nil {
			return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, fmt.Errorf("%s %q: embed cover: %w", engineName, dst, err))
		}
	}
	ps := verifyMP3(ctx, dst, verify.MP3Expect{Source: src, Frames: m.Written, Kept: m.Kept, Picture: jpg != nil, Visible: tagwrite.Visible(tagwrite.MP3, in, false)},
		verify.Options{FFmpeg: e.FFmpeg, Deep: e.Options.Deep})
	res.Problems = ps
	if verify.Failed(ps) {
		slog.ErrorContext(ctx, "MP3Engine: verification failed", "path", dst, "problems", verify.Summary(verify.Errors(ps)))
		return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, &writers.VerifyError{Path: dst, Problems: ps})
	}
	slog.InfoContext(ctx, "MP3Engine: wrote and verified", "path", dst, "frames", len(m.Written), "kept", len(m.Kept))
	return res, nil
}

// tag is the TagLib session: read the existing ID3v2 frames, merge, strip ID3v1 and APE, keep the merged frames in
// place and add zentag's, save as ID3v2.4. With embed the existing APIC frames go, for zentag's picture.
func (e *Engine) tag(path string, in tagwrite.Input, written []taglib.ID3Frame, embed bool) (tagwrite.MP3Merge, error) {
	var m tagwrite.MP3Merge
	f, err := openTagLib(path, taglib.OpenOptions{})
	if err != nil {
		return m, fmt.Errorf("%s: %w", engineName, err)
	}
	defer f.Close()
	if f.Kind() != taglib.KindMPEG {
		return m, fmt.Errorf("%s %q: TagLib opened it as %s, not MPEG", engineName, path, f.Kind())
	}
	// TagLib's MPEG reader opens any bytes; no audio frames shows as zero length/sample rate.
	if p, err := f.Properties(); err != nil || p.Length <= 0 || p.SampleRate == 0 {
		return m, fmt.Errorf("%s %q: no MPEG audio frames found (length %v, sample rate %d, %v)", engineName, path, p.Length, p.SampleRate, err)
	}
	existing, err := f.ID3v2Frames()
	if err != nil {
		return m, fmt.Errorf("%s %q: existing ID3v2 frames: %w", engineName, path, err)
	}
	m = tagwrite.MergeMP3(in, written, existing, embed)
	if err := f.MPEGStrip(taglib.TagID3v1 | taglib.TagAPE); err != nil {
		return m, fmt.Errorf("%s %q: strip ID3v1/APE: %w", engineName, path, err)
	}
	if err := f.ID3v2UpdateFrames(m.Written, m.Keep); err != nil {
		return m, fmt.Errorf("%s %q: replace ID3v2 frames: %w", engineName, path, err)
	}
	if err := f.Save(); err != nil {
		return m, fmt.Errorf("%s %q: TagLib save: %w", engineName, path, err)
	}
	f.Close()
	return m, stripTrailing(path)
}
