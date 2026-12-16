package ruleset

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
)

// These checks need the tag reader's provenance. With Metadata.Provenance/FileTags nil they report nothing.

// freeform is the MP4 iTunes freeform prefix used in RULES §4 locations.
const freeform = "----:com.apple.iTunes:"

// requiredLocations is RULES §4's required tag location per format and field.
var requiredLocations = map[string]map[string]string{
	"M4B": {
		metadata.FieldAuthor:     "©ART",
		metadata.FieldTitle:      "©nam",
		metadata.FieldYear:       "©day",
		metadata.FieldNarrator:   "©wrt",
		metadata.FieldSeries:     freeform + "SERIES",
		metadata.FieldSeriesPart: freeform + "SERIES-PART",
		metadata.FieldLanguage:   "mdhd",
		metadata.FieldISBN:       freeform + "ISBN",
		metadata.FieldASIN:       freeform + "ASIN",
		metadata.FieldCover:      "covr",
	},
	"MP3": {
		metadata.FieldTitle:      "TIT2",
		metadata.FieldAuthor:     "TPE1",
		metadata.FieldYear:       "TDRC",
		metadata.FieldLanguage:   "TLAN",
		metadata.FieldNarrator:   "TCOM",
		metadata.FieldSeries:     "TXXX:SERIES",
		metadata.FieldSeriesPart: "TXXX:SERIES-PART",
		metadata.FieldISBN:       "TXXX:ISBN",
		metadata.FieldASIN:       "TXXX:ASIN",
	},
	"FLAC": {
		metadata.FieldAuthor:     "AUTHOR",
		metadata.FieldTitle:      "TITLE",
		metadata.FieldYear:       "YEAR",
		metadata.FieldNarrator:   "NARRATOR",
		metadata.FieldSeries:     "SERIES",
		metadata.FieldSeriesPart: "SERIES-PART",
		metadata.FieldLanguage:   "LANGUAGE",
		metadata.FieldISBN:       "ISBN",
		metadata.FieldASIN:       "ASIN",
	},
}

// RequiredLocation returns RULES §4's location for field in format ("M4B", "MP3", "FLAC"); "" if the field has none there.
func RequiredLocation(format, field string) string {
	return requiredLocations[format][field]
}

// legacyKeys are tag items zentag v0.3.x wrote and zentag no longer writes: still read as a last resort, reported as legacy_tags.
var legacyKeys = map[string][]string{
	"M4B": {freeform + "AUTHOR", freeform + "NARRATOR", freeform + "LANGUAGE"},
	"MP3": {"TXXX:AUTHOR", "TXXX:PUBLISHER", "TXXX:LANGUAGE", "TXXX:PERFORMER"},
}

// sameLocation compares tag keys case-insensitively: Vorbis names are case-insensitive by spec, and readers differ in freeform/TXXX case.
func sameLocation(a, b string) bool {
	return strings.EqualFold(strings.TrimSpace(a), strings.TrimSpace(b))
}

// sortedProvenanceFields returns Provenance keys in a stable order for deterministic reports.
func sortedProvenanceFields(meta *metadata.Metadata) []string {
	fields := make([]string, 0, len(meta.Provenance))
	for f := range meta.Provenance {
		fields = append(fields, f)
	}
	sort.Strings(fields)
	return fields
}

// CheckTagLocation flags a required field whose value was found only at a non-RULES location (RULES §4), e.g. author only in an AUTHOR freeform.
func CheckTagLocation(meta *metadata.Metadata) []Violation {
	format := formatOf(meta)
	locs := requiredLocations[format]
	if len(meta.Provenance) == 0 || locs == nil {
		return nil
	}
	var violations []Violation
	for _, field := range sortedProvenanceFields(meta) {
		want, required := locs[field]
		src := meta.Provenance[field]
		if !required || src.Location == "" || sameLocation(src.Location, want) {
			continue
		}
		msg := fmt.Sprintf("%s found only in %s, RULES location is %s", field, src.Location, want)
		if src.Legacy {
			msg = fmt.Sprintf("%s found only in legacy %s, RULES location is %s", field, src.Location, want)
		}
		violations = append(violations, newViolation(RuleTagLocation, SeverityTrumpable, msg).
			withField(field).
			withHint(fmt.Sprintf("zentag transform writes %s to %s", field, want)))
	}
	return violations
}

// CheckTagVisibility flags a field present in the file that MediaInfo does not show at its RULES §4 key (RULES §4: it does not count).
func CheckTagVisibility(meta *metadata.Metadata) []Violation {
	var violations []Violation
	for _, field := range sortedProvenanceFields(meta) {
		src := meta.Provenance[field]
		if src.Visible == nil || *src.Visible {
			continue
		}
		where := src.Location
		if where == "" {
			where = "the file"
		}
		if src.Shown != "" {
			violations = append(violations, newViolation(RuleTagVisibility, SeverityTrumpable,
				fmt.Sprintf("%s in %s is %q but MediaInfo shows %q: another tag with the same name has a different value", field, where, strings.Join(src.Raw, "; "), src.Shown)).
				withField(field).
				withHint("RULES §4: the value must show up in MediaInfo; zentag transform rewrites the other tag"))
			continue
		}
		violations = append(violations, newViolation(RuleTagVisibility, SeverityTrumpable, fmt.Sprintf("%s is present in %s but not visible in MediaInfo", field, where)).
			withField(field).
			withHint("RULES §4: tags must show up in MediaInfo; zentag transform rewrites it at the visible location"))
	}
	return violations
}

// CheckMultiValueAtoms flags a field stored as several values (MP4 data children, ID3 NUL-separated, repeated Vorbis fields) instead of one ";"-joined string (RULES §4).
func CheckMultiValueAtoms(meta *metadata.Metadata) []Violation {
	var violations []Violation
	for _, field := range sortedProvenanceFields(meta) {
		src := meta.Provenance[field]
		if len(src.Raw) <= 1 {
			continue
		}
		where := src.Location
		if where == "" {
			where = field
		}
		violations = append(violations, newViolation(RuleMultiValueAtoms, SeverityTrumpable, fmt.Sprintf("%s stores %d separate values; RULES wants one value separated by ';'", where, len(src.Raw))).
			withField(field).
			withHint("MediaInfo shows several values as \" / \"; zentag transform joins them with ';'"))
	}
	return violations
}

// CheckLegacyTags warns about zentag v0.3.x freeforms (AUTHOR/NARRATOR/LANGUAGE, TXXX:AUTHOR/PUBLISHER/LANGUAGE/PERFORMER) that zentag no
// longer writes. Not fixable: transform keeps existing tags and only rewrites a conflicting value.
func CheckLegacyTags(meta *metadata.Metadata) []Violation {
	format := formatOf(meta)
	var found []string
	for _, item := range meta.FileTags {
		for _, k := range legacyKeys[format] {
			if sameLocation(item.Key, k) && !slices.Contains(found, k) {
				found = append(found, k)
			}
		}
	}
	for _, field := range sortedProvenanceFields(meta) {
		src := meta.Provenance[field]
		if src.Legacy && src.Location != "" && !slices.ContainsFunc(found, func(k string) bool { return sameLocation(k, src.Location) }) {
			found = append(found, src.Location)
		}
	}
	if len(found) == 0 {
		return nil
	}
	return []Violation{newViolation(RuleLegacyTags, SeverityWarn, "legacy zentag tags present: "+strings.Join(found, ", ")).
		withHint("zentag transform keeps existing tags: it rewrites a legacy item whose value conflicts with the RULES location and leaves the rest; remove them manually if you want them gone")}
}

// CheckCoverCount warns about more than one embedded cover image (RULES §4: covr is not multiple).
func CheckCoverCount(meta *metadata.Metadata) []Violation {
	if meta.CoverCount <= 1 {
		return nil
	}
	v := newViolation(RuleCoverCount, SeverityWarn, fmt.Sprintf("%d embedded cover images, RULES expects one", meta.CoverCount)).
		withField(metadata.FieldCover).
		withHint("zentag transform writes one covr image")
	if f := formatOf(meta); f == "MP3" || f == "FLAC" {
		// Multi-file pictures are kept unless embed_cover_multifile replaces them.
		v = v.withFixable(false).withHint("zentag transform keeps existing embedded pictures; embed_cover_multifile replaces them with one, or remove them manually")
	}
	return []Violation{v}
}
