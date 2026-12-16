// Package M4BEngine writes single M4B items and "Disc N.m4b" files:
//
//	source ─┬─ preflight clean ──► byte copy ─────────┐
//	        └─ preflight trigger ─► ffmpeg R-N ───────┤ (Dolby: refused unless --force-remux; dec3 compared)
//	           m4b_chapter_writer=ffmpeg ─► ffmpeg R-C ┤ (never for Dolby)
//	                                                   ▼
//	   ffmpeg output contract (after a remux) → one TagLib handle: merged ilst + covr + mdhd + QT + Nero → save
//	                                                   ▼
//	                                      core/verify → staging file kept, or removed
//
// The ilst keeps every existing item and rewrites only conflicts (tagwrite.MergeM4B). The existing items come from
// the working copy in the same TagLib handle, or, when a remux or concat dropped them, from the source (the first
// part of a merge), and are carried over byte for byte. ffmpeg never writes tag metadata into an MP4; sources are
// only read.
package M4BEngine

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"slices"
	"time"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/verify"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/taglib"
)

const engineName = "M4BEngine"

// Seams for tests.
var (
	walk       = isobmff.Walk
	openTagLib = taglib.Open
	copyFile   = writers.CopyFile
	verifyM4B  = verify.M4B
)

// Engine writes M4B files. FFmpeg is needed only when a file must be normalised, for the ffmpeg chapter writer,
// for Options.Deep, and by MergeEngine.
type Engine struct {
	FFmpeg  *ffmpeg.Wrapper
	Options writers.Options
}

// Write writes every file of req: one M4B, or one per disc.
func (e *Engine) Write(ctx context.Context, req writers.Request) (*writers.Result, error) {
	if err := req.Check(); err != nil {
		return nil, err
	}
	if err := e.Options.Validate(); err != nil {
		return nil, err
	}
	res := &writers.Result{}
	for _, pf := range req.Plan.Files {
		src := req.Meta.Tracks[pf.Track].Path
		fr, err := e.WriteFile(ctx, req.Meta, pf.Track, src, req.OutputPath(pf))
		if fr != nil {
			res.Files = append(res.Files, *fr)
		}
		if err != nil {
			writers.RemoveOutputs(ctx, engineName, keepFailed(res, e.Options.KeepFailed, fr))
			return res, err
		}
	}
	return res, nil
}

// keepFailed lists the outputs to remove after a failure: every earlier file, and the failed one unless kept.
func keepFailed(res *writers.Result, keep bool, failed *writers.FileResult) []string {
	var out []string
	for _, f := range res.Files {
		if failed != nil && f.Path == failed.Path && keep {
			continue
		}
		if _, err := os.Stat(f.Path); err == nil {
			out = append(out, f.Path)
		}
	}
	return out
}

// WriteFile runs the pipeline for track i of meta from src to dst.
func (e *Engine) WriteFile(ctx context.Context, meta *metadata.Metadata, i int, src, dst string) (*writers.FileResult, error) {
	return e.write(ctx, meta, i, src, dst, nil)
}

// WritePrepared tags and verifies dst, an ffmpeg concat output already at its staging path (MergeEngine);
// sources are the parts whose audio, concatenated, dst must hold.
func (e *Engine) WritePrepared(ctx context.Context, meta *metadata.Metadata, i int, dst string, sources []string) (*writers.FileResult, error) {
	return e.write(ctx, meta, i, dst, dst, sources)
}

// fileJob carries one file through the pipeline.
type fileJob struct {
	meta    *metadata.Metadata
	track   int
	src     string
	dst     string
	sources []string // audio reference for verify; nil = [src]
	base    string   // where the existing ilst items come from: "" = the working copy itself, else the source
	res     *writers.FileResult
	merge   tagwrite.M4BMerge

	cover    []byte
	coverFmt taglib.CoverFormat
	chapters tagwrite.ChapterPlan
	language string
	duration time.Duration // first soun track duration of the source, 0 when unknown
	viaRC    bool          // R-C wrote the chapters and mdhd; TagLib writes only ilst + covr
}

func (e *Engine) write(ctx context.Context, meta *metadata.Metadata, i int, src, dst string, sources []string) (*writers.FileResult, error) {
	if i < 0 || i >= len(meta.Tracks) {
		return nil, fmt.Errorf("%s: no track %d", engineName, i)
	}
	j := &fileJob{meta: meta, track: i, src: src, dst: dst, sources: sources, res: &writers.FileResult{Track: i, Path: dst}}
	if j.sources == nil {
		j.sources = []string{src}
	} else {
		j.base = j.sources[0] // MergeEngine: the concat dropped the tags; the first part's are the base
	}
	var err error
	if j.cover, j.coverFmt, err = tagwrite.PrepareCover(ctx, meta.CoverImage, tagwrite.M4B); err != nil {
		return j.res, fmt.Errorf("%s %q: %w", engineName, dst, err)
	}
	j.language = tagwrite.MediaLanguage(meta)

	created, err := e.prepare(ctx, j)
	if err != nil {
		if created {
			return j.res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, err)
		}
		return j.res, err
	}
	if err := e.tag(ctx, j); err != nil {
		return j.res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, err)
	}
	exp := verify.M4BExpect{Sources: j.sources, Language: j.language, Chapters: j.chapters, Items: j.merge.Written, Kept: j.merge.Kept}
	exp.Visible = tagwrite.Visible(tagwrite.M4B, e.Options.Input(meta, i, tagwrite.M4B), len(j.cover) > 0)
	ps := verifyM4B(ctx, dst, exp, verify.Options{FFmpeg: e.FFmpeg, Deep: e.Options.Deep})
	j.res.Problems = append(j.res.Problems, ps...)
	if verify.Failed(ps) {
		slog.ErrorContext(ctx, "M4BEngine: verification failed", "path", dst, "problems", verify.Summary(verify.Errors(ps)))
		return j.res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, &writers.VerifyError{Path: dst, Problems: ps})
	}
	slog.InfoContext(ctx, "M4BEngine: wrote and verified", "path", dst, "recipe", j.res.Recipe, "chapters", len(j.chapters.QT))
	return j.res, nil
}

// prepare makes the working copy at j.dst: a byte copy when TagLib may edit the file in place, otherwise an R-N
// (or, for the ffmpeg chapter writer, an R-C) remux checked against the ffmpeg output contract. created reports whether
// j.dst now exists.
func (e *Engine) prepare(ctx context.Context, j *fileJob) (created bool, err error) {
	f, err := walk(j.src)
	if err != nil {
		return false, fmt.Errorf("%s %q: %w", engineName, j.src, err)
	}
	ai := f.FirstAudio()
	inPlace := j.src == j.dst // MergeEngine: the concat output is already the working copy
	if f.DRM() {
		return inPlace, fmt.Errorf("%s %q: %w: DRM-protected audio", engineName, j.src, writers.ErrRefused)
	}
	j.duration = audioDuration(f)
	if j.chapters, err = tagwrite.Chapters(j.meta.Tracks[j.track].Chapters, j.duration); err != nil {
		return inPlace, fmt.Errorf("%s %q: %w", engineName, j.dst, err)
	}
	if j.chapters.Note != "" {
		j.res.Notes = append(j.res.Notes, j.chapters.Note)
	}

	growth := max(isobmff.DefaultGrowth, int64(len(j.cover))+1<<20+int64(len(j.chapters.QT))*512)
	a := Assess(f, e.Options, growth, TagLibReasons(j.src)...)
	for _, r := range a.Reasons {
		j.res.Reasons = append(j.res.Reasons, r.String())
	}
	for _, r := range a.Deferred {
		j.res.Notes = append(j.res.Notes, "left to the TagLib chapter replace, checked by verify: "+r.String())
	}
	if a.Refuse != nil {
		return inPlace, fmt.Errorf("%s %q: %w", engineName, j.src, a.Refuse)
	}
	entry, dolby, reasons := a.SampleEntry, a.Dolby, a.Reasons
	fallback := a.Recipe == ffmpeg.RecipeChapters
	if a.Recipe == "" {
		if inPlace {
			e.repairDec3(ctx, j)
			return true, nil
		}
		if fix := e.planDec3(ctx, j, f, ai); fix != nil {
			err := writers.CopyRepairingDec3(f, j.dst, fix)
			if err == nil {
				e.noteDec3(ctx, j, fix)
				return true, nil
			}
			j.res.Notes = append(j.res.Notes, "could not add the missing Atmos flag to dec3, copied unchanged: "+err.Error())
		}
		if err := copyFile(j.src, j.dst); err != nil {
			return false, fmt.Errorf("%s: %w", engineName, err)
		}
		return true, nil
	}
	if e.FFmpeg == nil {
		return inPlace, fmt.Errorf("%s %q: needs ffmpeg to normalise (%s)", engineName, j.src, reasonList(reasons))
	}
	if len(reasons) > 0 {
		slog.InfoContext(ctx, "M4BEngine: normalising before the TagLib write", "path", j.src, "reasons", reasonList(reasons))
	}
	remuxSrc := j.src
	if inPlace {
		// ffmpeg cannot read and write the same file: move the concat output aside first.
		remuxSrc = j.dst + ".zentag-in.m4b"
		if err := os.Rename(j.dst, remuxSrc); err != nil {
			return true, fmt.Errorf("%s: %w", engineName, err)
		}
		defer os.Remove(remuxSrc)
	}
	if err := e.remux(ctx, j, remuxSrc, entry, fallback); err != nil {
		return true, err
	}
	if j.base == "" {
		j.base = j.src // the remux dropped every tag item; carry the source's
	}
	for _, r := range reasons {
		if r.Code == isobmff.ReasonMdtaMetadata {
			j.res.Notes = append(j.res.Notes, mdtaNote)
		}
	}
	if dolby {
		e.compareDec3(ctx, j, f, ai)
	}
	e.repairDec3(ctx, j)
	return true, nil
}

// planDec3 returns the dec3 repair f's track ai needs (add the Atmos flag when the frames carry it), or nil.
func (e *Engine) planDec3(ctx context.Context, j *fileJob, f *isobmff.File, ai int) *writers.Dec3Repair {
	fix, err := writers.PlanDec3Repair(f, ai)
	if err != nil {
		j.res.Notes = append(j.res.Notes, "could not check dec3 for a missing Atmos flag: "+err.Error())
		return nil
	}
	return fix
}

func (e *Engine) noteDec3(ctx context.Context, j *fileJob, fix *writers.Dec3Repair) {
	slog.InfoContext(ctx, "M4BEngine: "+fix.String(), "path", j.dst)
	j.res.Notes = append(j.res.Notes, fix.String())
}

// repairDec3 applies planDec3 to a working copy that already exists (a remux or the merge concat): the
// repaired copy is written beside it and renamed over it.
func (e *Engine) repairDec3(ctx context.Context, j *fileJob) {
	f, err := walk(j.dst)
	if err != nil {
		return
	}
	fix := e.planDec3(ctx, j, f, f.FirstAudio())
	if fix == nil {
		return
	}
	tmp := j.dst + ".zentag-dec3.m4b"
	if err := writers.CopyRepairingDec3(f, tmp, fix); err != nil {
		os.Remove(tmp)
		j.res.Notes = append(j.res.Notes, "could not add the missing Atmos flag to dec3: "+err.Error())
		return
	}
	if err := os.Rename(tmp, j.dst); err != nil {
		os.Remove(tmp)
		j.res.Notes = append(j.res.Notes, "could not add the missing Atmos flag to dec3: "+err.Error())
		return
	}
	e.noteDec3(ctx, j, fix)
}

// remux runs R-N or R-C from src to j.dst and checks the ffmpeg output contract and a fresh preflight (a second
// trigger is a hard error).
func (e *Engine) remux(ctx context.Context, j *fileJob, src, entry string, fallback bool) error {
	contract := ffmpeg.Contract{Recipe: ffmpeg.RecipeNormalise}
	var err error
	if fallback {
		titles := make([]string, len(j.chapters.QT))
		for k, c := range j.chapters.QT {
			titles[k] = c.Title
		}
		contract = ffmpeg.Contract{Recipe: ffmpeg.RecipeChapters, Chapters: titles, Language: j.language}
		if len(titles) == 0 && j.language == "" {
			contract = ffmpeg.Contract{Recipe: ffmpeg.RecipeNormalise}
			err = e.FFmpeg.Normalise(ctx, src, j.dst, entry)
		} else {
			d := j.duration
			if d == 0 {
				d, _ = e.duration(src)
			}
			marks := tagwrite.FFChapters(j.chapters.QT, d)
			err = e.FFmpeg.ChapterRemux(ctx, src, j.dst, marks, j.language, entry)
			j.viaRC = true
		}
	} else {
		err = e.FFmpeg.Normalise(ctx, src, j.dst, entry)
	}
	if err != nil {
		return fmt.Errorf("%s: %w", engineName, err)
	}
	j.res.Recipe = string(contract.Recipe)
	out, err := walk(j.dst)
	if err != nil {
		return fmt.Errorf("%s %q: %w", engineName, j.dst, err)
	}
	if v := ffmpeg.CheckOutput(out, contract); len(v) > 0 {
		return &ffmpeg.ContractError{Path: j.dst, Recipe: contract.Recipe, Violations: v}
	}
	if again := out.PreflightGrowth(isobmff.DefaultGrowth); len(again) > 0 {
		return fmt.Errorf("%s %q: still needs normalisation after %s: %s", engineName, j.dst, contract.Recipe, reasonList(again))
	}
	return nil
}

// duration is the audio duration TagLib reports for path (0 when unknown).
func (e *Engine) duration(path string) (time.Duration, error) {
	f, err := openTagLib(path, taglib.OpenOptions{ReadOnly: true})
	if err != nil {
		return 0, err
	}
	defer f.Close()
	p, err := f.Properties()
	return p.Length, err
}

// compareDec3 is the --force-remux dec3 check: warn loudly when the remux lost Atmos signalling in dec3 (the flag gone or a
// lower complexity index); any other change, a gained flag included, is a note.
func (e *Engine) compareDec3(ctx context.Context, j *fileJob, src *isobmff.File, ai int) {
	before, err := writers.SampleEntry(src, ai)
	if err != nil {
		j.res.Notes = append(j.res.Notes, "could not read the source dec3 box: "+err.Error())
		return
	}
	out, err := walk(j.dst)
	if err != nil || out.FirstAudio() < 0 {
		j.res.Notes = append(j.res.Notes, "could not read the remuxed dec3 box")
		return
	}
	after, err := writers.SampleEntry(out, out.FirstAudio())
	if err != nil {
		j.res.Notes = append(j.res.Notes, "could not read the remuxed dec3 box: "+err.Error())
		return
	}
	if writers.SameDec3(before, after) {
		j.res.Notes = append(j.res.Notes, "--force-remux: the Dolby dec3/dac3 box is byte-identical after the remux")
		return
	}
	drop := writers.Dec3AtmosDrop(before, after)
	if drop == "" {
		j.res.Notes = append(j.res.Notes, "--force-remux: the Dolby dec3/dac3 box changed in the remux; no Atmos (JOC) signalling was lost")
		return
	}
	msg := "--force-remux: Atmos (JOC) signalling lost in the ffmpeg remux: " + drop + " (ffmpeg trac #9996)"
	slog.WarnContext(ctx, "M4BEngine: "+msg, "path", j.dst)
	j.res.Notes = append(j.res.Notes, msg)
	j.res.Problems = append(j.res.Problems, verify.Problem{Step: verify.StepStructure, Severity: verify.Warn, Code: "dec3_changed", Path: j.dst, Detail: msg})
}

// mdtaNote records a limitation: mdta metadata is not ilst, so the remux drops what gather did not map.
const mdtaNote = "the source's mdta metadata cannot be carried over as ilst items; gather took the written fields from MediaInfo, any other mdta item is dropped"

// tag is the single TagLib session: the merged ilst (covr included), the mdhd language and both chapter lists,
// then one save.
func (e *Engine) tag(ctx context.Context, j *fileJob) error {
	f, err := openTagLib(j.dst, taglib.OpenOptions{})
	if err != nil {
		return fmt.Errorf("%s: %w", engineName, err)
	}
	defer f.Close()
	if f.Kind() != taglib.KindMP4 {
		return fmt.Errorf("%s %q: TagLib opened it as %s, not MP4", engineName, j.dst, f.Kind())
	}
	if p, err := f.Properties(); err == nil && p.Length > 0 && len(j.chapters.QT) > 0 {
		// Re-validate against TagLib's own duration, which MP4SetChapters enforces.
		if _, err := tagwrite.Chapters(j.meta.Tracks[j.track].Chapters, p.Length); err != nil {
			return fmt.Errorf("%s %q: %w", engineName, j.dst, err)
		}
	}
	in := e.Options.Input(j.meta, j.track, tagwrite.M4B)
	written, err := tagwrite.M4BItems(in, j.cover, j.coverFmt)
	if err != nil {
		return fmt.Errorf("%s %q: %w", engineName, j.dst, err)
	}
	existing, atoms, err := existingItems(f, j.dst, j.base)
	if err != nil {
		return fmt.Errorf("%s %q: existing tags: %w", engineName, j.dst, err)
	}
	var partDecisions []tagwrite.Decision
	if len(j.sources) > 1 {
		// A merge carries the first part's items; its track and disc numbers describe that part, not the merged
		// file, so they conflict with the result and go.
		existing = slices.DeleteFunc(existing, func(it taglib.MP4Item) bool {
			if it.Key != "trkn" && it.Key != "disk" {
				return false
			}
			partDecisions = append(partDecisions, tagwrite.Decision{Key: it.Key, Action: tagwrite.ActionRemove,
				Reason: "the first part's " + it.Key + " does not describe the merged file"})
			return true
		})
	}
	j.merge = tagwrite.MergeM4B(in, written, existing, atoms)
	j.merge.Decisions = append(j.merge.Decisions, partDecisions...)
	j.res.Tags = j.merge.Decisions
	if n := writers.TagNote(j.merge.Decisions); n != "" {
		j.res.Notes = append(j.res.Notes, n)
	}
	items := j.merge.Items()
	steps := []step{{"replace ilst items", func() error { return f.MP4ReplaceItems(items) }}}
	switch {
	case !j.viaRC:
		if j.language != "" {
			steps = append(steps, step{"set mdhd language", func() error { return f.MP4SetMediaLanguage(j.language) }})
		}
		steps = append(steps,
			step{"set QuickTime chapters", func() error { return f.MP4SetChapters(taglib.ChapterQT, j.chapters.QT) }},
			step{"set Nero chapters", func() error { return f.MP4SetChapters(taglib.ChapterNero, j.chapters.Nero) }})
	case j.chapters.Nero == nil && len(j.chapters.QT) > 0:
		// R-C writes a chpl even above 255 chapters, where only QT chapters are wanted (chpl's count is a u8).
		steps = append(steps, step{"remove Nero chapters", func() error { return f.MP4SetChapters(taglib.ChapterNero, nil) }})
	}
	for _, s := range steps {
		if err := s.fn(); err != nil {
			return fmt.Errorf("%s %q: %s: %w", engineName, j.dst, s.what, err)
		}
	}
	if err := f.Save(); err != nil {
		return fmt.Errorf("%s %q: TagLib save: %w", engineName, j.dst, err)
	}
	slog.DebugContext(ctx, "M4BEngine: TagLib save done", "path", j.dst, "items", len(items))
	return nil
}

// existingItems reads the ilst items the merge starts from: through the session's own handle f on path, or from base
// (read-only) when a remux or concat dropped them from the working copy. An ilst under an mdta meta holds
// ffmpeg's index-named items, not iTunes ones, so it yields none.
func existingItems(f *taglib.File, path, base string) ([]taglib.MP4Item, map[string][]byte, error) {
	from := path
	if base != "" {
		from = base
	}
	w, err := walk(from)
	if err != nil {
		return nil, nil, err
	}
	for _, m := range w.Metas {
		if m.Box.Path == "/moov/udta/meta" && (m.Handler == "mdta" || m.HasKeys) {
			return nil, nil, nil
		}
	}
	if base != "" {
		bf, err := openTagLib(base, taglib.OpenOptions{ReadOnly: true})
		if err != nil {
			return nil, nil, err
		}
		defer bf.Close()
		f = bf
	}
	items, err := f.MP4Items()
	if err != nil {
		return nil, nil, err
	}
	atoms, err := f.MP4ItemAtoms()
	return items, atoms, err
}

// step is one TagLib setter of the session, named for the error message.
type step struct {
	what string
	fn   func() error
}

// audioDuration is the first soun track's mdhd duration (mvhd as a fallback), 0 when unknown (fragmented).
func audioDuration(f *isobmff.File) time.Duration {
	if i := f.FirstAudio(); i >= 0 {
		if m := f.Tracks[i].Mdhd; m != nil && m.Timescale > 0 && m.Duration > 0 {
			return time.Duration(float64(m.Duration) / float64(m.Timescale) * float64(time.Second))
		}
	}
	if f.Mvhd != nil && f.Mvhd.Timescale > 0 && f.Mvhd.Duration > 0 {
		return time.Duration(float64(f.Mvhd.Duration) / float64(f.Mvhd.Timescale) * float64(time.Second))
	}
	return 0
}

// IsRefused reports a refusal (DRM, Dolby without --force-remux).
func IsRefused(err error) bool { return errors.Is(err, writers.ErrRefused) }
