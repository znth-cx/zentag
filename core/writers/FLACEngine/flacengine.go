// Package FLACEngine writes multi-file FLAC items: byte copy, then one TagLib session that merges
// zentag's fields into the Vorbis comment (existing fields kept unless they conflict, tagwrite.MergeFLAC) and removes
// any ID3 tag stuck on the file, keeping STREAMINFO, SEEKTABLE, PADDING and the PICTURE blocks (embed_cover_multifile
// replaces those with zentag's cover), then core/verify. With Options.FixFLACMD5 a file whose STREAMINFO MD5
// is unset is re-encoded losslessly by ffmpeg first, and the decoded PCM is compared to the source; the
// re-encode drops the tags, so the source's fields and pictures are carried over.
package FLACEngine

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/znth-cx/zentag/core/audiohash"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/verify"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/taglib"
)

const engineName = "FLACEngine"

// Seams for tests.
var (
	openTagLib    = taglib.Open
	copyFile      = writers.CopyFile
	verifyFLAC    = verify.FLAC
	streamMD5     = audiohash.FLACStreamMD5
	embedPicture  = writers.EmbedPicture
	flacPictures  = verify.FLACPictures
	carryPictures = writers.CarryPictures
)

// Engine writes FLAC items. FFmpeg is needed for Options.FixFLACMD5 and Options.Deep.
type Engine struct {
	FFmpeg  *ffmpeg.Wrapper
	Options writers.Options
}

// Write writes every track of req and the loose cover.
func (e *Engine) Write(ctx context.Context, req writers.Request) (*writers.Result, error) {
	return writers.WriteMultiFile(ctx, req, engineName, e.WriteFile)
}

// UnsetMD5Note is the FileResult note for a zero STREAMINFO MD5 left as is (check reports flac_md5).
const UnsetMD5Note = "STREAMINFO MD5 is unset (all zero); check reports flac_md5 as trumpable; transform --fix-flac-md5 re-encodes losslessly"

// carriedPicturesNote records what a re-encode keeps of the source's PICTURE blocks.
const carriedPicturesNote = "re-encode: the source's PICTURE blocks were carried over (image, type, description, MIME type)"

// WriteFile writes track i of meta from src to dst.
func (e *Engine) WriteFile(ctx context.Context, meta *metadata.Metadata, i int, src, dst string) (*writers.FileResult, error) {
	res := &writers.FileResult{Track: i, Path: dst}
	in := e.Options.Input(meta, i, tagwrite.FLAC)
	written, err := tagwrite.FLACFields(in)
	if err != nil {
		return res, fmt.Errorf("%s %q: %w", engineName, dst, err)
	}
	var jpg []byte
	if e.Options.EmbedCoverMultifile && len(meta.CoverImage) > 0 {
		if jpg, _, err = tagwrite.PrepareCover(ctx, meta.CoverImage, tagwrite.FLAC); err != nil {
			return res, fmt.Errorf("%s %q: %w", engineName, dst, err)
		}
	}
	var keptPictures [][]byte
	if jpg == nil {
		if keptPictures, err = flacPictures(src); err != nil {
			return res, fmt.Errorf("%s %q: pictures: %w", engineName, src, err)
		}
	}
	md5, err := streamMD5(src)
	if err != nil {
		return res, fmt.Errorf("%s: %w", engineName, err)
	}
	unset := md5 == [16]byte{}
	switch {
	case unset && e.Options.FixFLACMD5:
		if e.FFmpeg == nil {
			return res, fmt.Errorf("%s %q: --fix-flac-md5 needs ffmpeg", engineName, src)
		}
		slog.InfoContext(ctx, "FLACEngine: re-encoding to set the STREAMINFO MD5", "path", src)
		if err := e.FFmpeg.ReencodeFLAC(ctx, src, dst); err != nil {
			return res, fmt.Errorf("%s: %w", engineName, err)
		}
		res.Reencoded = true
		res.Recipe = "flac re-encode"
	default:
		if unset {
			res.Notes = append(res.Notes, UnsetMD5Note)
		}
		if err := copyFile(src, dst); err != nil {
			return res, writers.Fail(ctx, engineName, dst, false, fmt.Errorf("%s: %w", engineName, err))
		}
	}
	base := ""
	if res.Reencoded {
		base = src // the re-encode dropped every tag and picture
	}
	m, bits, err := e.tag(dst, base, in, written, jpg != nil)
	if err != nil {
		return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, err)
	}
	res.Tags = m.Decisions
	if n := writers.TagNote(m.Decisions); n != "" {
		res.Notes = append(res.Notes, n)
	}
	switch {
	case jpg != nil:
		if err := embedPicture(dst, jpg); err != nil {
			return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, fmt.Errorf("%s %q: embed cover: %w", engineName, dst, err))
		}
	case res.Reencoded && len(keptPictures) > 0:
		if err := carryPictures(src, dst); err != nil {
			return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, fmt.Errorf("%s %q: carry pictures: %w", engineName, dst, err))
		}
		res.Notes = append(res.Notes, carriedPicturesNote)
	}
	exp := verify.FLACExpect{Source: src, Fields: m.Written, Kept: m.Kept, Picture: jpg != nil, KeptPictures: keptPictures,
		Reencoded: res.Reencoded, BitDepth: bits, Visible: tagwrite.Visible(tagwrite.FLAC, in, false)}
	ps := verifyFLAC(ctx, dst, exp, verify.Options{FFmpeg: e.FFmpeg, Deep: e.Options.Deep})
	res.Problems = ps
	if verify.Failed(ps) {
		slog.ErrorContext(ctx, "FLACEngine: verification failed", "path", dst, "problems", verify.Summary(verify.Errors(ps)))
		return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, &writers.VerifyError{Path: dst, Problems: ps})
	}
	slog.InfoContext(ctx, "FLACEngine: wrote and verified", "path", dst, "fields", len(m.Written), "kept", len(m.Kept), "reencoded", res.Reencoded)
	return res, nil
}

// step is one TagLib setter of the session, named for the error message.
type step struct {
	what string
	fn   func() error
}

// tag is the TagLib session: read the existing Vorbis fields (from base when a re-encode dropped them), merge,
// write the merged comment, remove the pictures only for embed, strip ID3, save. It returns the bit depth for the
// PCM comparisons.
func (e *Engine) tag(path, base string, in tagwrite.Input, written map[string][]string, embed bool) (tagwrite.FLACMerge, uint, error) {
	var m tagwrite.FLACMerge
	f, err := openTagLib(path, taglib.OpenOptions{})
	if err != nil {
		return m, 0, fmt.Errorf("%s: %w", engineName, err)
	}
	defer f.Close()
	if f.Kind() != taglib.KindFLAC {
		return m, 0, fmt.Errorf("%s %q: TagLib opened it as %s, not FLAC", engineName, path, f.Kind())
	}
	p, err := f.Properties()
	if err != nil {
		return m, 0, fmt.Errorf("%s %q: properties: %w", engineName, path, err)
	}
	existing, err := existingFields(f, base)
	if err != nil {
		return m, 0, fmt.Errorf("%s %q: existing Vorbis fields: %w", engineName, path, err)
	}
	m = tagwrite.MergeFLAC(in, written, existing)
	steps := []step{{"replace Vorbis comment", func() error { return f.XiphUpdateFields(m.Written, m.Kept) }}}
	if embed {
		steps = append(steps, step{"remove pictures", f.FLACRemovePictures})
	}
	steps = append(steps,
		step{"strip ID3", func() error { return f.MPEGStrip(taglib.TagID3v1 | taglib.TagID3v2) }},
		step{"save", f.Save})
	for _, s := range steps {
		if err := s.fn(); err != nil {
			return m, 0, fmt.Errorf("%s %q: %s: %w", engineName, path, s.what, err)
		}
	}
	return m, p.BitDepth, nil
}

// existingFields reads the Vorbis fields the merge starts from: through f, or from base (read-only).
func existingFields(f *taglib.File, base string) (map[string][]string, error) {
	if base == "" {
		return f.XiphFields()
	}
	bf, err := openTagLib(base, taglib.OpenOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer bf.Close()
	return bf.XiphFields()
}
