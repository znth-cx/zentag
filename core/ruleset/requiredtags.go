package ruleset

import (
	"fmt"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
)

// CheckRequiredTags checks RULES.md §4: each missing required field is its own Trumpable violation.
// A value present only at a non-RULES location is tag_location's finding (CheckTagLocation), not this one.
func CheckRequiredTags(meta *metadata.Metadata) []Violation {
	var violations []Violation
	missing := func(field string) {
		violations = append(violations, newViolation(RuleRequiredTags, SeverityTrumpable, "missing required tag: "+field).withField(field))
	}

	if len(meta.Author) == 0 || meta.Author[0] == "" {
		missing(metadata.FieldAuthor)
	}
	if meta.Title == "" {
		missing(metadata.FieldTitle)
	}
	if meta.Year == 0 {
		missing(metadata.FieldYear)
	}
	if len(meta.Narrator) == 0 || meta.Narrator[0] == "" {
		missing(metadata.FieldNarrator)
	}
	// an "und" mdhd/TLAN is reported by CheckLanguage with a precise message
	if meta.Language == "" && !rawIsUndetermined(meta) {
		missing(metadata.FieldLanguage)
	}
	for _, s := range meta.Series {
		if s.Part == "" {
			v := newViolation(RuleRequiredTags, SeverityTrumpable, fmt.Sprintf("series part missing for series %q", s.Name)).
				withField(metadata.FieldSeriesPart)
			if p := metadata.TonePart(meta.FileTags); p != "" {
				v = v.withHint(fmt.Sprintf("tone's PART tag holds %q: transform offers it in the editor, or pass --tone-part", p))
			}
			violations = append(violations, v)
		}
		if s.Name == "" && s.Part != "" {
			violations = append(violations, newViolation(RuleRequiredTags, SeverityTrumpable, fmt.Sprintf("series name missing for series part %q", s.Part)).
				withField(metadata.FieldSeries))
		}
	}

	return violations
}

// rawIsUndetermined reports a language read from the file as "und", which counts as missing.
func rawIsUndetermined(meta *metadata.Metadata) bool {
	src, ok := meta.Provenance[metadata.FieldLanguage]
	return ok && len(src.Raw) > 0 && strings.EqualFold(strings.TrimSpace(src.Raw[0]), "und")
}

// formatOf returns the item's RULES §4 tag format: "M4B", "MP3" or "FLAC" ("" if unknown). Container is "" for MP3/FLAC, so Codec decides there.
func formatOf(meta *metadata.Metadata) string {
	if meta == nil || len(meta.Tracks) == 0 {
		return ""
	}
	tr := meta.Tracks[0]
	switch {
	case strings.EqualFold(tr.Container, "M4B"):
		return "M4B"
	case strings.EqualFold(tr.Container, "MP3") || strings.EqualFold(tr.Codec, "MP3"):
		return "MP3"
	case strings.EqualFold(tr.Container, "FLAC") || strings.EqualFold(tr.Codec, "FLAC"):
		return "FLAC"
	}
	return ""
}
