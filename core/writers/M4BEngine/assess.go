package M4BEngine

import (
	"fmt"
	"strings"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/taglib"
)

// Assessment is the preflight decision for one M4B source: write in place, normalise first, or refuse.
type Assessment struct {
	SampleEntry string           // first soun track's sample entry ("mp4a", "ec-3", ...)
	Dolby       bool             // never remuxed without --force-remux, never through R-C (ffmpeg can damage dec3)
	Reasons     []isobmff.Reason // triggers that force the ffmpeg normalise (R-N)
	Deferred    []isobmff.Reason // triggers the TagLib session resolves itself, proved by verify
	Normalise   bool             // len(Reasons) > 0: R-N before TagLib
	Recipe      ffmpeg.Recipe    // the remux to run: "" (byte copy), R-N, or R-C (ffmpeg chapter writer, non-Dolby)
	Refuse      error            // non-nil (wraps writers.ErrRefused): DRM, or Dolby needing R-N without --force-remux
}

// Assess decides how the M4B pipeline treats a walked source (pure: no file access beyond f). growth is the
// expected moov growth for the 32-bit stco overflow check (0 = isobmff.DefaultGrowth); extra are triggers found elsewhere,
// such as TagLibReasons. cmd/cli's pre-write gate and the engine both use it.
//
// `orphan_text_track` and `broken_chapter_ref` do not force the normalise when TagLib writes the chapters: the
// TagLib fork's QT chapter replace rewrites the audio tref/chap to exactly the new track, drops dangling ids and
// removes the old chapter trak(s) and orphan text traks, and core/verify step 1 fails the write if one survives.
// With the ffmpeg chapter writer R-C runs anyway. This keeps Dolby files such as E7 (Nero chapters plus an
// orphan text trak from ffmpeg -f mp4) on the TagLib path with dec3 untouched.
//
// `chapters_in_audio` is deferred whenever TagLib writes the chapters: Audible's files have this layout. The
// TagLib fork drops only the chapter trak and leaves the shared mdat alone (the apparent audio change in this
// layout is an ffmpeg reader artifact), and verify's native sample digest still proves the audio bytes. A remux
// is worse: ffmpeg drops samples outside the edit list, so an AAC book whose elst ends before its last frame
// fails verify step 2 (one sample short).
func Assess(f *isobmff.File, opts writers.Options, growth int64, extra ...isobmff.Reason) Assessment {
	var a Assessment
	if i := f.FirstAudio(); i >= 0 {
		a.SampleEntry = f.Tracks[i].SampleEntry
	}
	a.Dolby = ffmpeg.IsDolby(a.SampleEntry)
	if f.DRM() {
		a.Refuse = fmt.Errorf("%w: DRM-protected audio", writers.ErrRefused)
		return a
	}
	if growth <= 0 {
		growth = isobmff.DefaultGrowth
	}
	taglibChapters := opts.Writer() == writers.ChapterWriterTagLib || a.Dolby
	for _, r := range append(f.PreflightGrowth(growth), extra...) {
		if taglibChapters && (r.Code == isobmff.ReasonOrphanText || r.Code == isobmff.ReasonBrokenChapterRef ||
			r.Code == isobmff.ReasonChaptersInAudio) {
			a.Deferred = append(a.Deferred, r)
			continue
		}
		a.Reasons = append(a.Reasons, r)
	}
	a.Normalise = len(a.Reasons) > 0
	switch {
	case !taglibChapters:
		a.Recipe = ffmpeg.RecipeChapters
	case a.Normalise:
		a.Recipe = ffmpeg.RecipeNormalise
	}
	if a.Normalise && a.Dolby && !opts.ForceRemux {
		a.Refuse = fmt.Errorf("%w: Dolby audio (%s) needs normalisation (%s), and an ffmpeg remux can damage dec3 (ffmpeg trac #9996); rerun with --force-remux to allow it",
			writers.ErrRefused, a.SampleEntry, reasonList(a.Reasons))
	}
	return a
}

// TagLibReasons is the TagLib-side preflight trigger: isValid false, or 0 length / sample rate.
func TagLibReasons(path string) []isobmff.Reason {
	f, err := openTagLib(path, taglib.OpenOptions{ReadOnly: true})
	if err != nil {
		return []isobmff.Reason{{Code: isobmff.ReasonInvalidProperties, Detail: "TagLib cannot open the file: " + err.Error()}}
	}
	defer f.Close()
	p, err := f.Properties()
	switch {
	case err != nil:
		return []isobmff.Reason{{Code: isobmff.ReasonInvalidProperties, Detail: "TagLib properties: " + err.Error()}}
	case p.Length <= 0 || p.SampleRate == 0:
		return []isobmff.Reason{{Code: isobmff.ReasonInvalidProperties, Detail: fmt.Sprintf("TagLib reports length %v, sample rate %d", p.Length, p.SampleRate)}}
	}
	return nil
}

func reasonList(rs []isobmff.Reason) string {
	parts := make([]string, len(rs))
	for i, r := range rs {
		parts[i] = string(r.Code)
	}
	return strings.Join(parts, ", ")
}
