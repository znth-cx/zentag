package mediainfo

import (
	"context"
	"fmt"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
)

// freeform is the MP4 iTunes freeform location prefix.
const freeform = "----:com.apple.iTunes:"

// KeyRow is one key-table row: a RULES field, the tag location zentag writes it to, and the MediaInfo JSON key(s) that show it.
// Keys[0] is the key calibrated on MediaInfo 26.05; later entries are aliases other MediaInfo versions use.
type KeyRow struct {
	Field    string // metadata.Field*
	Location string // tag location, spelled as metadata.FieldSource.Location
	Required bool   // RULES §4 requires the field at this location
	Keys     []string
}

// keyTable maps each tag location to the MediaInfo keys that show it. The keys were calibrated on MediaInfo 26.05 with files
// written by mutagen, AtomicParsley, mid3v2 and ffmpeg; the integration test in this package re-checks them.
// MediaInfo drops '-' from extra key names (SERIES-PART -> SERIESPART), so the hyphenated and underscored spellings are aliases.
var keyTable = map[string][]KeyRow{
	"M4B": {
		{metadata.FieldAuthor, "©ART", true, []string{"General.Performer"}},
		{metadata.FieldAuthor, "aART", false, []string{"General.Album_Performer"}},
		{metadata.FieldTitle, "©nam", true, []string{"General.Title", "General.Track"}},
		{metadata.FieldTitle, "©alb", false, []string{"General.Album"}},
		{metadata.FieldYear, "©day", true, []string{"General.Recorded_Date"}},
		{metadata.FieldYear, freeform + "YEAR", false, []string{"General.extra.YEAR"}},
		{metadata.FieldNarrator, "©wrt", true, []string{"General.Composer"}},
		{metadata.FieldNarrator, "©nrt", false, nil},
		{metadata.FieldSeries, freeform + "SERIES", true, []string{"General.extra.SERIES"}},
		{metadata.FieldSeriesPart, freeform + "SERIES-PART", true, []string{"General.extra.SERIESPART", "General.extra.SERIES-PART", "General.extra.SERIES_PART"}},
		{metadata.FieldISBN, freeform + "ISBN", true, []string{"General.ISBN", "General.extra.ISBN"}},
		{metadata.FieldASIN, freeform + "ASIN", true, []string{"General.extra.ASIN"}},
		{metadata.FieldPublisher, freeform + "PUBLISHER", false, []string{"General.Publisher", "General.extra.PUBLISHER"}},
		{metadata.FieldDescription, "desc", false, []string{"General.Description"}},
		{metadata.FieldGenre, "©gen", false, []string{"General.Genre"}},
		{metadata.FieldSubtitle, freeform + "SUBTITLE", false, []string{"General.extra.SUBTITLE"}},
		{metadata.FieldCover, "covr", true, []string{"General.Cover"}},
		{metadata.FieldLanguage, "mdhd", true, []string{"Audio.Language"}},
		{"zentag", freeform + "ZENTAG", false, []string{"General.extra.ZENTAG"}},
	},
	"MP3": {
		{metadata.FieldTitle, "TIT2", true, []string{"General.Title", "General.Track"}},
		{metadata.FieldAuthor, "TPE1", true, []string{"General.Performer"}},
		{metadata.FieldYear, "TDRC", true, []string{"General.Recorded_Date"}},
		{metadata.FieldLanguage, "TLAN", true, []string{"Audio.Language"}},
		{metadata.FieldNarrator, "TCOM", true, []string{"General.Composer"}},
		{metadata.FieldSeries, "TXXX:SERIES", true, []string{"General.extra.SERIES"}},
		{metadata.FieldSeriesPart, "TXXX:SERIES-PART", true, []string{"General.extra.SERIESPART", "General.extra.SERIES-PART", "General.extra.SERIES_PART"}},
		{metadata.FieldISBN, "TXXX:ISBN", true, []string{"General.ISBN", "General.extra.ISBN"}},
		{metadata.FieldASIN, "TXXX:ASIN", true, []string{"General.extra.ASIN"}},
		{metadata.FieldTitle, "TALB", false, []string{"General.Album"}},
		{metadata.FieldPublisher, "TPUB", false, []string{"General.Publisher"}},
		{metadata.FieldYear, "TXXX:YEAR", false, []string{"General.extra.YEAR"}},
		{metadata.FieldDescription, "COMM", false, []string{"General.Comment"}},
		{metadata.FieldGenre, "TCON", false, []string{"General.Genre"}},
		{metadata.FieldSubtitle, "TIT3", false, []string{"General.Title_More"}},
		{metadata.FieldNarrator, "TXXX:NARRATOR", false, []string{"General.extra.NARRATOR"}},
		{metadata.FieldAuthor, "TPE2", false, []string{"General.Album_Performer"}},
		{metadata.FieldCover, "APIC", false, []string{"General.Cover"}},
		{"zentag", "TXXX:ZENTAG", false, []string{"General.extra.ZENTAG"}},
	},
	"FLAC": {
		{metadata.FieldAuthor, "AUTHOR", true, []string{"General.WrittenBy"}},
		{metadata.FieldTitle, "TITLE", true, []string{"General.Title", "General.Track"}},
		{metadata.FieldYear, "YEAR", true, []string{"General.Recorded_Date", "General.extra.YEAR"}},
		{metadata.FieldNarrator, "NARRATOR", true, []string{"General.extra.NARRATOR"}},
		{metadata.FieldSeries, "SERIES", true, []string{"General.extra.SERIES"}},
		{metadata.FieldSeriesPart, "SERIES-PART", true, []string{"General.extra.SERIESPART", "General.extra.SERIES-PART", "General.extra.SERIES_PART"}},
		{metadata.FieldLanguage, "LANGUAGE", true, []string{"Audio.Language"}},
		{metadata.FieldISBN, "ISBN", true, []string{"General.ISBN", "General.extra.ISBN"}},
		{metadata.FieldASIN, "ASIN", true, []string{"General.extra.ASIN"}},
		{metadata.FieldAuthor, "ARTIST", false, []string{"General.Performer"}},
		{metadata.FieldSubtitle, "SUBTITLE", false, []string{"General.extra.SUBTITLE"}},
		{metadata.FieldPublisher, "PUBLISHER", false, []string{"General.Publisher"}},
		{metadata.FieldNarrator, "COMPOSER", false, []string{"General.Composer"}},
		{metadata.FieldDescription, "DESCRIPTION", false, []string{"General.Description"}},
		{metadata.FieldGenre, "GENRE", false, []string{"General.Genre"}},
		{metadata.FieldTitle, "ALBUM", false, []string{"General.Album"}},
		{metadata.FieldYear, "DATE", false, []string{"General.Recorded_Date"}},
		{metadata.FieldCover, "PICTURE", false, []string{"General.Cover"}},
		{"zentag", "ZENTAG", false, []string{"General.extra.ZENTAG"}},
	},
}

// KeyTable returns the key-table rows for format ("M4B", "MP3", "FLAC"); nil for an unknown format.
func KeyTable(format string) []KeyRow {
	return keyTable[format]
}

// RowFor returns the row for a tag location in format (case-insensitive, as tag keys are compared elsewhere).
func RowFor(format, location string) (KeyRow, bool) {
	for _, r := range keyTable[format] {
		if strings.EqualFold(r.Location, location) {
			return r, true
		}
	}
	return KeyRow{}, false
}

// RequiredRow returns the RULES-location row of field in format.
func RequiredRow(format, field string) (KeyRow, bool) {
	for _, r := range keyTable[format] {
		if r.Field == field && r.Required {
			return r, true
		}
	}
	return KeyRow{}, false
}

// coverMajor, coverMinor is the first MediaInfo version with General.Cover for every format.
const coverMajor, coverMinor = 25, 7

// Seen is MediaInfo's view of one tag location.
type Seen struct {
	Field    string
	Location string
	// Key is the MediaInfo key that showed the value, or the calibrated key when none did.
	Key     string
	Value   string
	Visible bool
	// Judged is false when MediaInfo cannot show this location at all (no key, or General.Cover before 25.07).
	Judged bool
}

// VisibilityReport is MediaInfo's view of every key-table location of one file (RULES §4: a tag MediaInfo does not show does not count).
type VisibilityReport struct {
	Format  string
	Version string
	// Locations maps each key-table location of Format to what MediaInfo shows there.
	Locations map[string]Seen
	// Cover is General.Cover == "Yes"; CoverJudged is false before MediaInfo 25.07, when the key may be absent for a present cover.
	Cover       bool
	CoverJudged bool
	// Menus counts Menu tracks; an M4B with chapters shows at least one (QT and Nero show as separate menus).
	Menus int
	// AudioLanguage is Audio.Language as shown (a 639-1 code like "en" on 26.05; absent for "und").
	AudioLanguage string
}

// Location returns MediaInfo's view of a tag location (case-insensitive).
func (v *VisibilityReport) Location(loc string) (Seen, bool) {
	if s, ok := v.Locations[loc]; ok {
		return s, true
	}
	for k, s := range v.Locations {
		if strings.EqualFold(k, loc) {
			return s, true
		}
	}
	return Seen{}, false
}

// Field returns MediaInfo's view of field at its RULES location.
func (v *VisibilityReport) Field(field string) (Seen, bool) {
	row, ok := RequiredRow(v.Format, field)
	if !ok {
		return Seen{}, false
	}
	return v.Location(row.Location)
}

// Visible reports whether MediaInfo shows a value at loc's key that equals want after trimming (want "" = any non-empty value).
// MediaInfo joins several data children with " / ", so a joined value never equals one written value.
func (v *VisibilityReport) Visible(loc, want string) bool {
	s, ok := v.Location(loc)
	if !ok || !s.Visible {
		return false
	}
	return want == "" || strings.TrimSpace(s.Value) == strings.TrimSpace(want)
}

// Visibility runs MediaInfo on path and reports, for every key-table location of format, whether it is visible and with what value,
// plus the cover and Menu tracks. core/verify uses it to check a written file.
func (w *Wrapper) Visibility(ctx context.Context, path, format string) (*VisibilityReport, error) {
	r, err := w.Inspect(ctx, path)
	if err != nil {
		return nil, fmt.Errorf("mediainfo visibility: %w", err)
	}
	return r.Visibility(format), nil
}

// Visibility judges this report against the key table for format.
func (r *Report) Visibility(format string) *VisibilityReport {
	v := &VisibilityReport{
		Format:        format,
		Version:       r.Version,
		Locations:     map[string]Seen{},
		Cover:         strings.EqualFold(strings.TrimSpace(r.General.Get("Cover")), "Yes"),
		CoverJudged:   r.AtLeast(coverMajor, coverMinor),
		Menus:         r.Menus,
		AudioLanguage: r.Audio.Get("Language"),
	}
	for _, row := range keyTable[format] {
		s := Seen{Field: row.Field, Location: row.Location, Judged: len(row.Keys) > 0}
		if len(row.Keys) > 0 {
			s.Key = row.Keys[0]
		}
		for _, k := range row.Keys {
			if val := strings.TrimSpace(r.Get(k)); val != "" {
				s.Key, s.Value, s.Visible = k, val, true
				break
			}
		}
		if row.Field == metadata.FieldCover {
			s.Visible = v.Cover
			s.Judged = v.CoverJudged
		}
		v.Locations[row.Location] = s
	}
	return v
}
