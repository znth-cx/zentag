package main

import (
	"context"
	"time"

	"github.com/znth-cx/zentag/core/adscrub"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/sources/audnexus"
)

// audnexusHit is one successful lookup: the merge source plus what only the TUI shows (the ad diff).
type audnexusHit struct {
	Meta *metadata.Metadata
	// DescriptionPlain is the HTML-free summary before ad scrubbing; Removed are the scrubbed spans (offsets into it).
	DescriptionPlain string
	Removed          []adscrub.Span
}

// configureAudnexus applies --refresh and the audnexus config keys to a wrapper from newAudnexusWrapper.
func configureAudnexus(w *audnexus.Wrapper, opts transformOptions) *audnexus.Wrapper {
	w.Refresh = opts.Refresh
	if cfg != nil {
		w.NoRegionFallback = !cfg.RegionFallback
		if w.Cache != nil && cfg.AudnexusCacheTTL > 0 {
			c := *w.Cache // copy: never mutate a cache another wrapper shares
			c.TTL = cfg.AudnexusCacheTTL
			w.Cache = &c
		}
	}
	return w
}

// transformAudnexus is the configured audnexus client for one transform run.
func transformAudnexus(opts transformOptions) *audnexus.Wrapper {
	return configureAudnexus(newAudnexusWrapper(""), opts)
}

// lookupAudnexus runs audnexus.Lookup and turns it into a merge source with metadata.Audnexus filled (chapters with timing,
// runtime, brand intro/outro, release year, ISBN, edition). audnexus's ISBN may be the print edition's, so it is a
// suggestion only (Audnexus.ISBN) and never a merge candidate.
func lookupAudnexus(ctx context.Context, w *audnexus.Wrapper, asin, region string) (*audnexusHit, error) {
	r, err := audnexus.Lookup(ctx, w, asin, region)
	if err != nil {
		return nil, err
	}
	m := r.Metadata
	info := &metadata.AudnexusInfo{ReleaseYear: r.ReleaseYear(), ISBN: r.ISBN, Edition: m.Edition}
	if ch := r.Chapters; ch != nil {
		info.Chapters = ch.Metadata()
		info.ChaptersAccurate = ch.Accurate
		info.RuntimeMs = ch.RuntimeLengthMs
		info.BrandIntroMs = ch.BrandIntroDurationMs
		info.BrandOutroMs = ch.BrandOutroDurationMs
	}
	if info.RuntimeMs == 0 && r.RuntimeLengthMin > 0 {
		info.RuntimeMs = int64(r.RuntimeLengthMin) * int64(time.Minute/time.Millisecond)
	}
	m.Audnexus = info
	m.ISBN = ""
	if r.Region != "" && region != "" && r.Region != region {
		logger.InfoContext(ctx, "transform: audnexus found the book in another region", "asin", asin, "asked", region, "found", r.Region)
	}
	return &audnexusHit{Meta: m, DescriptionPlain: r.DescriptionPlain, Removed: r.DescriptionRemoved}, nil
}

// audnexusChapterSet rebuilds the audnexus chapter model from a (possibly session-restored) AudnexusInfo, for chapter fitting.
func audnexusChapterSet(info *metadata.AudnexusInfo) *audnexus.Chapters {
	if info == nil || len(info.Chapters) == 0 {
		return nil
	}
	c := &audnexus.Chapters{
		Accurate:             info.ChaptersAccurate,
		RuntimeLengthMs:      info.RuntimeMs,
		BrandIntroDurationMs: info.BrandIntroMs,
		BrandOutroDurationMs: info.BrandOutroMs,
	}
	for _, ch := range info.Chapters {
		c.Chapters = append(c.Chapters, audnexus.Chapter{
			Title:         ch.Title,
			StartOffsetMs: ch.Start.Milliseconds(),
			LengthMs:      (ch.End - ch.Start).Milliseconds(),
		})
	}
	return c
}

// chapterFit compares a single-file M4B with the audnexus chapter list.
type chapterFit struct {
	Fit          audnexus.Fit
	FileDuration time.Duration // 0 = unknown
	Runtime      time.Duration // audnexus runtimeLengthMs
	Delta        time.Duration // file − the matched variant (or the full runtime when nothing fits)
	Chapters     []metadata.Chapter
}

// fitAudnexusChapters compares meta's single M4B track with its audnexus chapters; ok is false when there is nothing to compare.
func fitAudnexusChapters(meta *metadata.Metadata) (chapterFit, bool) {
	set := audnexusChapterSet(meta.Audnexus)
	if set == nil || len(meta.Tracks) != 1 || meta.Tracks[0].Container != "M4B" {
		return chapterFit{}, false
	}
	f := chapterFit{FileDuration: time.Duration(meta.Tracks[0].DurationMs) * time.Millisecond, Runtime: set.Runtime()}
	f.Fit = set.Fit(f.FileDuration)
	f.Chapters = set.For(f.Fit)
	variant := f.Runtime
	switch f.Fit {
	case audnexus.FitNoIntro:
		variant -= set.BrandIntro()
	case audnexus.FitNoOutro:
		variant -= set.BrandOutro()
	case audnexus.FitNoBrand:
		variant -= set.BrandIntro() + set.BrandOutro()
	}
	if f.FileDuration > 0 {
		f.Delta = f.FileDuration - variant
	}
	return f, true
}

// useAudnexusChapters replaces the single M4B track's chapters with the fitted audnexus list.
func useAudnexusChapters(meta *metadata.Metadata, chapters []metadata.Chapter) {
	tr := &meta.Tracks[0]
	tr.Chapters = append([]metadata.Chapter(nil), chapters...)
	tr.ChapterSource = metadata.ChapterSourceAudnexus
	tr.NeroChapters = nil
}

// applyAudnexusChaptersFlag is --audnexus-chapters: it applies them only when the file duration fits the runtime
// (or the runtime minus the brand intro/outro) within max(2 s, 0.1 %). It reports whether the chapters changed.
func applyAudnexusChaptersFlag(ctx context.Context, meta *metadata.Metadata) bool {
	f, ok := fitAudnexusChapters(meta)
	if !ok {
		logger.InfoContext(ctx, "transform: --audnexus-chapters: no audnexus chapters for this item")
		return false
	}
	if f.Fit == audnexus.FitNone {
		logger.WarnContext(ctx, "transform: --audnexus-chapters: file duration does not match the audnexus runtime, keeping the file's chapters",
			"file", f.FileDuration, "runtime", f.Runtime, "tolerance", audnexus.Tolerance(f.Runtime))
		return false
	}
	useAudnexusChapters(meta, f.Chapters)
	logger.InfoContext(ctx, "transform: using audnexus chapters", "count", len(f.Chapters), "fit", f.Fit.String(), "delta", f.Delta)
	return true
}
