// Package files constructs Metadata from files/dirs. Tags come from core/tagread (TagLib, with provenance), technical facts and the
// visibility judgement from one MediaInfo run per file, chapters from TagLib (QT and Nero separately) with ffprobe only for MP3/FLAC
// chapter frames. Gather is check's strict reader, GatherGreedy adds transform's best-effort fallbacks.
package files

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/lang"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
	"github.com/znth-cx/zentag/core/tagread"
)

// ErrDRM is returned for DRM-protected audio (aax/aaxc/drms sample entries), which zentag rejects.
var ErrDRM = errors.New("DRM-protected audio is not supported")

// Options configures GatherWith.
type Options struct {
	// Greedy enables transform's best-effort fallbacks (Audible CDEK as ASIN); check leaves it off.
	Greedy bool
	// PartNumberRe is nil for the default leading-digits part numbers, or a caller-validated pattern with one capture group.
	PartNumberRe *regexp.Regexp
	// Deep decodes FLAC audio with ffmpeg and compares it with the STREAMINFO MD5 (check --deep). Without it no audio is read.
	Deep bool
}

// readTags is the TagLib reader seam; tests swap it.
var readTags = tagread.Read

// Gather constructs Metadata from path (single file or directory) for check: tags from their RULES §4 locations with provenance.
// partNumberRe is nil for default leading-digits or a caller-validated pattern.
func Gather(ctx context.Context, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper, path string, partNumberRe *regexp.Regexp) (*metadata.Metadata, error) {
	return GatherWith(ctx, fw, mi, path, Options{PartNumberRe: partNumberRe})
}

// GatherGreedy constructs Metadata like Gather but also tries transform's fallback tag locations.
func GatherGreedy(ctx context.Context, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper, path string, partNumberRe *regexp.Regexp) (*metadata.Metadata, error) {
	return GatherWith(ctx, fw, mi, path, Options{Greedy: true, PartNumberRe: partNumberRe})
}

// fileFacts is what was read from one media file.
type fileFacts struct {
	mf     MediaFile
	tags   *tagread.File // nil when TagLib could not open the file
	report *mediainfo.Report
}

// GatherWith constructs Metadata from path with explicit options.
func GatherWith(ctx context.Context, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper, path string, opts Options) (*metadata.Metadata, error) {
	layout, err := Discover(path, opts.PartNumberRe)
	if err != nil {
		return nil, err
	}
	meta := &metadata.Metadata{
		OriginalPath:   path,
		MetadataOrigin: metadata.OriginFileMetadata,
		Source:         metadata.ReleaseSource(sourceFromName(filepath.Base(path))),
		DiscLayout:     layout.DiscLayout,
		Discs:          layout.Discs,
	}

	facts := make([]fileFacts, 0, len(layout.Files))
	for _, mf := range layout.Files {
		ff := fileFacts{mf: mf}
		tags, err := readTags(ctx, mf.Path, tagread.Options{Greedy: opts.Greedy})
		if err != nil {
			slog.WarnContext(ctx, "gather: TagLib could not read the file, falling back to MediaInfo tags", "path", mf.Path, "error", err)
		} else {
			if tags.Properties.Encrypted {
				return nil, fmt.Errorf("gather %q: %q: %w", path, mf.Path, ErrDRM)
			}
			ff.tags = tags
		}
		if ff.report, err = mi.Inspect(ctx, mf.Path); err != nil {
			return nil, fmt.Errorf("gather %q: probe %q: %w", path, mf.Path, err)
		}
		facts = append(facts, ff)
	}

	for _, ff := range facts {
		tr, err := buildTrack(ctx, fw, ff, opts)
		if err != nil {
			return nil, fmt.Errorf("gather %q: %w", path, err)
		}
		meta.Tracks = append(meta.Tracks, tr)
	}

	first := facts[0]
	if first.tags != nil {
		applyTags(meta, first.tags)
		judgeVisibility(meta, first.tags.Format, first.report)
		if opts.Greedy {
			fillFromMediaInfo(meta, first.report.TagSet())
		}
	} else {
		applyTagSet(meta, first.report.TagSet(), opts.Greedy)
	}
	multiFileTitles(meta, facts)

	if err := selectItemCover(ctx, fw, meta, layout, first); err != nil {
		return nil, fmt.Errorf("gather %q: read cover: %w", path, err)
	}
	if !opts.Greedy {
		chapterNamesFromFileNames(ctx, meta)
	}
	return meta, nil
}

// buildTrack turns one file's facts into a Track: RULES tokens from MediaInfo, chapters, FLAC MD5.
func buildTrack(ctx context.Context, fw *ffmpeg.Wrapper, ff fileFacts, opts Options) (metadata.Track, error) {
	tech := ff.report.Technical()
	container, codec, err := mediainfo.NormalizeAudioFormat(ff.mf.Path, tech)
	if err != nil {
		return metadata.Track{}, fmt.Errorf("normalize format %q: %w", ff.mf.Path, err)
	}
	tr := metadata.Track{
		Path:       ff.mf.Path,
		PartNumber: ff.mf.PartNumber,
		Disc:       ff.mf.Disc,
		Container:  container,
		Codec:      codec,
		Bitrate:    tech.Bitrate,
		DurationMs: tech.DurationMs,
		AudioBytes: tech.AudioBytes,
		Atmos:      &tech.Atmos,
	}
	if tr.DurationMs == 0 && ff.tags != nil {
		tr.DurationMs = ff.tags.Properties.Length.Milliseconds()
	}
	dur := time.Duration(tr.DurationMs) * time.Millisecond

	switch {
	case ff.tags != nil && ff.tags.Format == "M4B":
		qt, nero := endAt(ff.tags.QTChapters, dur), endAt(ff.tags.NeroChapters, dur)
		tr.ChapterKinds = []metadata.ChapterSource{}
		if len(qt) > 0 {
			tr.ChapterKinds = append(tr.ChapterKinds, metadata.ChapterSourceQT)
			tr.Chapters, tr.ChapterSource = qt, metadata.ChapterSourceQT
		}
		if len(nero) > 0 {
			tr.ChapterKinds = append(tr.ChapterKinds, metadata.ChapterSourceNero)
			tr.NeroChapters = nero
			if len(qt) == 0 {
				tr.Chapters, tr.ChapterSource = nero, metadata.ChapterSourceNero
			}
		}
	case fw != nil && (ff.tags == nil || ff.tags.HasChapterFrames):
		// MP3 CHAP / FLAC CHAPTERxxx (or a file TagLib cannot read): ffprobe is the chapter reader
		chapters, err := fw.ReadChapters(ctx, ff.mf.Path)
		if err != nil {
			return metadata.Track{}, fmt.Errorf("read chapters %q: %w", ff.mf.Path, err)
		}
		tr.Chapters = chapters
		if len(chapters) > 0 {
			tr.ChapterSource = metadata.ChapterSourceFile
		}
	}

	if ff.tags != nil && ff.tags.Format == "FLAC" {
		tr.FLACMD5 = ff.tags.FLACMD5
		if opts.Deep && fw != nil && tr.FLACMD5 != "" && tr.FLACMD5 != zeroMD5 {
			match, err := verifyFLACMD5(ctx, fw, ff.mf.Path, ff.tags.Properties.BitDepth, tr.FLACMD5)
			if err != nil {
				slog.WarnContext(ctx, "gather: --deep FLAC decode failed, MD5 not verified", "path", ff.mf.Path, "error", err)
			} else {
				tr.FLACMD5Match = &match
			}
		}
	}
	return tr, nil
}

// endAt sets the last chapter's End to the measured duration (TagLib's length can differ).
func endAt(chs []metadata.Chapter, dur time.Duration) []metadata.Chapter {
	if len(chs) == 0 || dur <= 0 {
		return chs
	}
	out := append([]metadata.Chapter(nil), chs...)
	if last := &out[len(out)-1]; last.Start < dur {
		last.End = dur
	}
	return out
}

// applyTags copies the TagLib reader's fields and provenance into meta.
func applyTags(meta *metadata.Metadata, t *tagread.File) {
	meta.Author = t.Author
	meta.Title = t.Title
	meta.Subtitle = t.Subtitle
	meta.Publisher = t.Publisher
	meta.Year = t.Year
	meta.Narrator = t.Narrator
	meta.Description = t.Description
	meta.Genre = t.Genre
	meta.Series = t.Series
	meta.Language = t.Language
	meta.ISBN = t.ISBN
	meta.ASIN = t.ASIN
	meta.Provenance = t.Provenance
	meta.FileTags = t.Items
	if meta.FileTags == nil {
		meta.FileTags = []metadata.TagItem{}
	}
	if t.Format == "M4B" {
		meta.CoverCount = len(t.Covers)
		if len(t.Covers) > 0 {
			if meta.Provenance == nil {
				meta.Provenance = map[string]metadata.FieldSource{}
			}
			meta.Provenance[metadata.FieldCover] = metadata.FieldSource{Location: "covr"}
		}
	}
}

// applyTagSet copies MediaInfo's fallback tags (files TagLib cannot open).
func applyTagSet(meta *metadata.Metadata, tags mediainfo.TagSet, greedy bool) {
	meta.Author = tags.Author
	meta.Title = tags.Title
	meta.Subtitle = tags.Subtitle
	meta.Publisher = tags.Publisher
	meta.Year = tags.Year
	meta.Narrator = tags.Narrator
	meta.Description = tags.Description
	meta.Genre = tags.Genre
	meta.Series = tags.Series
	meta.Language = tags.Language
	if code, ok := lang.Normalize(tags.Language); ok {
		meta.Language = code
	}
	meta.ISBN = tags.ISBN
	meta.ASIN = tags.ASIN
	if greedy && meta.ASIN == "" {
		meta.ASIN = strings.TrimSpace(mediainfo.Fields{Extra: tags.Extra}.Get("extra.CDEK"))
	}
	meta.Provenance = tags.Provenance
}

// fillFromMediaInfo is transform's (greedy) last resort for fields TagLib found nothing for: MediaInfo's tags, then its raw
// extra keys (artist, composer, date). ffmpeg's -movflags +use_metadata_tags stores everything in an mdta keys table whose
// items TagLib cannot read but MediaInfo shows; transform rewrites them at the RULES locations. Only empty
// fields are filled, so check (never greedy) still judges the file as it is.
func fillFromMediaInfo(meta *metadata.Metadata, tags mediainfo.TagSet) {
	extra := func(keys ...string) string {
		for _, k := range keys {
			if v := strings.TrimSpace(tags.Extra[k]); v != "" {
				return v
			}
		}
		return ""
	}
	people := func(keys ...string) []string {
		if v := extra(keys...); v != "" {
			return metadata.SplitTags(v)
		}
		return nil
	}
	if len(meta.Author) == 0 {
		if meta.Author = tags.Author; len(meta.Author) == 0 {
			meta.Author = people("artist", "album_artist", "author")
		}
	}
	if len(meta.Narrator) == 0 {
		if meta.Narrator = tags.Narrator; len(meta.Narrator) == 0 {
			meta.Narrator = people("composer", "narrator")
		}
	}
	if meta.Title == "" {
		if meta.Title = tags.Title; meta.Title == "" {
			meta.Title = extra("title", "album")
		}
	}
	if meta.Year == 0 {
		if meta.Year = tags.Year; meta.Year == 0 {
			if d := extra("date", "year"); len(d) >= 4 {
				if y, err := strconv.Atoi(d[:4]); err == nil && y > 0 && y <= metadata.MaxYear {
					meta.Year = y
				}
			}
		}
	}
	if meta.Subtitle == "" {
		meta.Subtitle = tags.Subtitle
	}
	if len(meta.Publisher) == 0 {
		meta.Publisher = tags.Publisher
	}
	if meta.Description == "" {
		meta.Description = tags.Description
	}
	if len(meta.Genre) == 0 {
		meta.Genre = tags.Genre
	}
	if len(meta.Series) == 0 {
		meta.Series = tags.Series
	}
	if meta.Language == "" {
		if code, ok := lang.Normalize(tags.Language); ok {
			meta.Language = code
		}
	}
	if meta.ISBN == "" {
		meta.ISBN = tags.ISBN
	}
	if meta.ASIN == "" {
		meta.ASIN = tags.ASIN
	}
}

// judgeVisibility sets Provenance[f].Visible for every field found at its RULES location: RULES §4 says a tag MediaInfo does not show
// does not count (tag_visibility). Values at other locations are tag_location's, and an "und" language is already missing.
func judgeVisibility(meta *metadata.Metadata, format string, r *mediainfo.Report) {
	if r == nil || len(meta.Provenance) == 0 {
		return
	}
	vis := r.Visibility(format)
	for field, src := range meta.Provenance {
		row, ok := mediainfo.RequiredRow(format, field)
		if !ok || !strings.EqualFold(row.Location, src.Location) {
			continue
		}
		if field == metadata.FieldLanguage && meta.Language == "" {
			continue
		}
		s, ok := vis.Location(row.Location)
		if !ok || !s.Judged {
			continue
		}
		visible := s.Visible
		if visible && len(src.Raw) == 1 && joinedWith(s.Value, src.Raw[0]) {
			visible, src.Shown = false, s.Value
		}
		src.Visible = &visible
		meta.Provenance[field] = src
	}
}

// joinedWith reports whether MediaInfo's shown value is raw joined with another item's value: it merges same-named items as "a / b".
func joinedWith(shown, raw string) bool {
	shown, raw = strings.TrimSpace(shown), strings.TrimSpace(raw)
	const sep = " / "
	return raw != "" && shown != raw &&
		(strings.HasPrefix(shown, raw+sep) || strings.HasSuffix(shown, sep+raw) || strings.Contains(shown, sep+raw+sep))
}

// multiFileTitles handles multi-file MP3/FLAC whose title tag differs per file (chapter titles): the book title is then the
// album tag, and each file's own title becomes its ChapterName when it has no chapters (RULES §3).
func multiFileTitles(meta *metadata.Metadata, facts []fileFacts) {
	if len(facts) < 2 || facts[0].tags == nil || facts[0].tags.Format == "M4B" {
		return
	}
	distinct := false
	for _, ff := range facts {
		if ff.tags == nil {
			return
		}
		if ff.tags.Title != facts[0].tags.Title {
			distinct = true
		}
	}
	if !distinct {
		return
	}
	album, albumLoc := albumOf(facts[0].tags)
	if album == "" {
		return
	}
	meta.Title = album
	if meta.Provenance == nil {
		meta.Provenance = map[string]metadata.FieldSource{}
	}
	meta.Provenance[metadata.FieldTitle] = metadata.FieldSource{Location: albumLoc, Raw: []string{album}}
	for i, ff := range facts {
		tr := &meta.Tracks[i]
		if len(tr.Chapters) > 0 || ff.tags.Title == "" || ff.tags.Title == album {
			continue
		}
		dur := time.Duration(tr.DurationMs) * time.Millisecond
		tr.Chapters = []metadata.Chapter{{Title: ff.tags.Title, End: dur}}
		tr.ChapterSource = metadata.ChapterSourceFile
	}
}

// albumOf returns the album tag (TALB / ALBUM) and its location.
func albumOf(t *tagread.File) (string, string) {
	loc := "TALB"
	if t.Format == "FLAC" {
		loc = "ALBUM"
	}
	for _, it := range t.Items {
		if strings.EqualFold(it.Key, loc) && strings.TrimSpace(it.Value) != "" {
			return strings.TrimSpace(it.Value), it.Key
		}
	}
	return "", ""
}

// chapterToken stands in for the ChapterName while a track name is split into its fixed parts.
const chapterToken = "ZENTAGCHAPTERNAMETOKEN"

// chapterNamesFromFileNames takes a multi-file track's ChapterName from its file name when no chapter supplies one: ChapterName is free
// text (RULES §3), so check accepts whatever the name holds and judges the rest of the name. Transform names files itself.
func chapterNamesFromFileNames(ctx context.Context, meta *metadata.Metadata) {
	if len(meta.Tracks) < 2 || meta.Tracks[0].Container == "M4B" || len(meta.Author) == 0 || meta.Title == "" {
		return
	}
	for i := range meta.Tracks {
		tr := &meta.Tracks[i]
		if len(tr.Chapters) > 0 {
			continue
		}
		probe := *meta
		probe.Tracks = append([]metadata.Track(nil), meta.Tracks...)
		probe.Tracks[i].Chapters = []metadata.Chapter{{Title: chapterToken}}
		want, err := naming.TrackName(ctx, &probe, i)
		if err != nil {
			return
		}
		prefix, suffix, ok := strings.Cut(want, chapterToken)
		if !ok {
			continue
		}
		base := strings.TrimSuffix(filepath.Base(tr.Path), filepath.Ext(tr.Path))
		if len(base) <= len(prefix)+len(suffix) || !strings.HasPrefix(base, prefix) || !strings.HasSuffix(base, suffix) {
			continue
		}
		name := strings.TrimSpace(base[len(prefix) : len(base)-len(suffix)])
		if name == "" {
			continue
		}
		dur := time.Duration(tr.DurationMs) * time.Millisecond
		tr.Chapters = []metadata.Chapter{{Title: name, End: dur}}
		tr.ChapterSource = metadata.ChapterSourceFile
	}
}
