package mediainfo

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
)

// TagSet holds book metadata fields read from a file's tags.
type TagSet struct {
	Author, Narrator, Publisher, Genre []string
	Title, Subtitle, Description       string
	Year                               int
	Series                             []metadata.SeriesEntry
	Language, ISBN, ASIN               string

	// Extra holds all custom tags not in RULES.md fields. Writers preserve unrecognized tags to avoid data loss.
	Extra map[string]string

	// Format is the RULES tag format the report was read as ("M4B", "MP3", "FLAC"; "" unknown).
	Format string
	// Provenance maps a metadata.Field* key to the tag location MediaInfo's key stands for, so the
	// provenance rules work on this fallback too. Values seen only in zentag v0.3 extra keys are Legacy.
	Provenance map[string]metadata.FieldSource
}

// FormatOf maps MediaInfo's General.Format to the RULES tag format.
func FormatOf(generalFormat string) string {
	switch strings.ToLower(strings.TrimSpace(generalFormat)) {
	case "mpeg-4", "quicktime":
		return "M4B"
	case "mpeg audio":
		return "MP3"
	case "flac":
		return "FLAC"
	}
	return ""
}

// legacyExtra are the zentag v0.3 freeform/TXXX keys MediaInfo shows under extra; read last, flagged Legacy.
var legacyExtra = map[string]string{
	metadata.FieldAuthor:   "AUTHOR",
	metadata.FieldNarrator: "NARRATOR",
	metadata.FieldLanguage: "LANGUAGE",
}

// extraLocation spells a legacy extra key as a tag location of format.
func extraLocation(format, key string) string {
	switch format {
	case "M4B":
		return freeform + key
	case "MP3":
		return "TXXX:" + key
	}
	return key
}

// lookup reads field from the report: the key-table rows of format in table order (RULES location first), then the legacy extra key.
func (r *Report) lookup(format, field string) (string, metadata.FieldSource, bool) {
	visible := true
	for _, row := range keyTable[format] {
		if row.Field != field || field == metadata.FieldCover {
			continue
		}
		for _, k := range row.Keys {
			if v := strings.TrimSpace(r.Get(k)); v != "" {
				src := metadata.FieldSource{Location: row.Location, Raw: []string{v}, Visible: &visible}
				if field == metadata.FieldLanguage {
					src.Raw = nil // Audio.Language is a display form (639-1), not the stored code
				}
				return v, src, true
			}
		}
	}
	if k, ok := legacyExtra[field]; ok && format != "FLAC" {
		if v := strings.TrimSpace(r.General.Get("extra." + k)); v != "" {
			return v, metadata.FieldSource{Location: extraLocation(format, k), Legacy: true, Raw: []string{v}, Visible: &visible}, true
		}
	}
	return "", metadata.FieldSource{}, false
}

// TagSet reads the book fields from the report at their key-table MediaInfo keys.
func (r *Report) TagSet() TagSet {
	format := FormatOf(r.General.Get("Format"))
	table := format
	if table == "" {
		table = "M4B" // the General key names are shared; an unknown container still gets the named keys
	}
	tags := TagSet{Format: format, Extra: r.General.Extra, Provenance: map[string]metadata.FieldSource{}}
	get := func(field string) string {
		v, src, ok := r.lookup(table, field)
		if !ok {
			// unknown container: the legacy extra keys are all there is
			v = strings.TrimSpace(r.General.Get("extra." + field))
			if v == "" {
				return ""
			}
			src = metadata.FieldSource{Location: "mediainfo:extra." + field, Legacy: true, Raw: []string{v}}
		}
		tags.Provenance[field] = src
		return v
	}
	split := func(v string) []string {
		// MediaInfo shows several data children as " / "; RULES' ';' escapes still apply inside each
		var out []string
		for _, part := range strings.Split(v, " / ") {
			for _, s := range metadata.SplitTags(part) {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	}

	tags.Author = split(get(metadata.FieldAuthor))
	tags.Narrator = split(get(metadata.FieldNarrator))
	tags.Publisher = split(get(metadata.FieldPublisher))
	tags.Genre = split(get(metadata.FieldGenre))
	tags.Title = get(metadata.FieldTitle)
	tags.Subtitle = get(metadata.FieldSubtitle)
	tags.Description = get(metadata.FieldDescription)
	if tags.Description == "" {
		tags.Description = r.General.Get("Comment")
	}
	tags.ISBN = get(metadata.FieldISBN)
	tags.ASIN = get(metadata.FieldASIN)
	tags.Language = get(metadata.FieldLanguage)
	if tags.Language == "" {
		// ID3 TLAN / Vorbis LANGUAGE / mdhd surface only as the Audio track's named Language
		tags.Language = strings.TrimSpace(r.Audio.Get("Language"))
	}
	if y := parseYear(get(metadata.FieldYear)); y > 0 && y <= metadata.MaxYear {
		tags.Year = y
	}

	names := split(get(metadata.FieldSeries))
	parts := split(get(metadata.FieldSeriesPart))
	for i := range names {
		part := ""
		if i < len(parts) {
			part = parts[i]
		}
		tags.Series = append(tags.Series, metadata.SeriesEntry{Name: names[i], Part: part})
	}
	if len(tags.Provenance) == 0 {
		tags.Provenance = nil
	}
	return tags
}

// parseYear reads the leading year of a date ("2019", "2019-05-01"); a digit run other than four digits is returned as is
// (so check can flag "19"), and 0 means no digits.
func parseYear(s string) int {
	s = strings.TrimSpace(s)
	n := 0
	for n < len(s) && s[n] >= '0' && s[n] <= '9' {
		n++
	}
	if n == 0 || n > 9 {
		return 0
	}
	y, _ := strconv.Atoi(s[:n])
	return y
}

// ParseYear is parseYear for other readers (core/tagread), so both judge dates the same way.
func ParseYear(s string) int { return parseYear(s) }

// ReadTags reads book tags from MediaInfo's key-table keys. It is the fallback for files TagLib cannot open; core/tagread is the reader.
func (w *Wrapper) ReadTags(ctx context.Context, path string) (TagSet, error) {
	slog.DebugContext(ctx, "mediainfo read tags starting", "path", path)
	r, err := w.Inspect(ctx, path)
	if err != nil {
		return TagSet{}, fmt.Errorf("mediainfo read tags: %w", err)
	}
	slog.DebugContext(ctx, "mediainfo read tags succeeded", "path", path)
	return r.TagSet(), nil
}

// ReadTagsGreedy is ReadTags plus transform's best-effort fallbacks (Audible CDEK as ASIN).
func (w *Wrapper) ReadTagsGreedy(ctx context.Context, path string) (TagSet, error) {
	slog.DebugContext(ctx, "mediainfo read tags (greedy) starting", "path", path)
	tags, err := w.ReadTags(ctx, path)
	if err != nil {
		return TagSet{}, fmt.Errorf("mediainfo read tags greedy: %w", err)
	}
	if tags.ASIN == "" {
		if asin := strings.TrimSpace(Fields{Extra: tags.Extra}.Get("extra.CDEK")); asin != "" {
			slog.DebugContext(ctx, "mediainfo read tags (greedy): ASIN found in CDEK tag", "path", path)
			tags.ASIN = asin
		}
	}
	slog.DebugContext(ctx, "mediainfo read tags (greedy) succeeded", "path", path)
	return tags, nil
}
