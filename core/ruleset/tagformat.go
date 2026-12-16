package ruleset

import (
	"fmt"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
)

// MultiValueTags defines which fields are multi-value (RULES §4 "Multiple: Yes") for each container format.
var MultiValueTags = map[string][]string{
	"M4B":  {metadata.FieldAuthor, metadata.FieldNarrator, metadata.FieldGenre, metadata.FieldPublisher, metadata.FieldSeries, metadata.FieldSeriesPart},
	"MP3":  {metadata.FieldAuthor, metadata.FieldNarrator, metadata.FieldGenre, metadata.FieldPublisher, metadata.FieldSeries, metadata.FieldSeriesPart},
	"FLAC": {metadata.FieldAuthor, metadata.FieldNarrator, metadata.FieldGenre, metadata.FieldPublisher, metadata.FieldSeries, metadata.FieldSeriesPart},
}

// CheckTagSeparators validates the RULES §4 multi-field escape grammar (';' separates, '\;' and '\\' escape) on the **raw** stored
// strings from the reader's provenance, since decoded values legitimately contain ';'. Without provenance it checks the
// JoinTags form each field will be written as, which is valid by construction.
func CheckTagSeparators(meta *metadata.Metadata) []Violation {
	if meta == nil || len(meta.Tracks) == 0 {
		return nil
	}

	fields, ok := MultiValueTags[formatOf(meta)]
	if !ok {
		return nil
	}

	var violations []Violation
	for _, field := range fields {
		raw, fromFile := rawMultiValue(meta, field)
		if !fromFile {
			raw = metadata.JoinTags(fieldValues(meta, field))
		}
		violations = append(violations, ValidateRawMultiValue(field, raw)...)
	}
	return violations
}

// rawMultiValue returns the first raw stored value of field from provenance, if the reader supplied one.
func rawMultiValue(meta *metadata.Metadata, field string) (string, bool) {
	src, ok := meta.Provenance[field]
	if !ok || len(src.Raw) == 0 {
		return "", false
	}
	return src.Raw[0], true
}

// fieldValues returns the decoded values of a multi-value field.
func fieldValues(meta *metadata.Metadata, field string) []string {
	switch field {
	case metadata.FieldAuthor:
		return meta.Author
	case metadata.FieldNarrator:
		return meta.Narrator
	case metadata.FieldGenre:
		return meta.Genre
	case metadata.FieldPublisher:
		return meta.Publisher
	case metadata.FieldSeries:
		names, _ := metadata.SeriesNamesParts(meta.Series)
		return names
	case metadata.FieldSeriesPart:
		_, parts := metadata.SeriesNamesParts(meta.Series)
		return parts
	}
	return nil
}

// ValidateRawMultiValue checks one raw multi-value tag string against RULES §4: a '\' must start '\\' or '\;' (trumpable),
// values between separators must be non-empty (trumpable), and should not carry surrounding spaces (warn: "A; B" reads as " B").
func ValidateRawMultiValue(field, raw string) []Violation {
	if raw == "" {
		return nil
	}
	var violations []Violation
	add := func(sev Severity, msg string) {
		violations = append(violations, newViolation(RuleTagSeparatorFormat, sev, fmt.Sprintf("%s: %s", field, msg)).withField(field).
			withHint(`RULES §4: separate values with ";", escape ";" as "\;" and "\" as "\\"`))
	}

	var values []string
	var cur strings.Builder
	for i := 0; i < len(raw); i++ {
		switch raw[i] {
		case '\\':
			if i+1 >= len(raw) {
				add(SeverityTrumpable, "backslash at end of string without escape")
				continue
			}
			next := raw[i+1]
			if next != '\\' && next != ';' {
				add(SeverityTrumpable, fmt.Sprintf("unescaped backslash before '%c' (should be \\\\ or \\;)", next))
			}
			cur.WriteByte(next)
			i++
		case ';':
			values = append(values, cur.String())
			cur.Reset()
		default:
			cur.WriteByte(raw[i])
		}
	}
	values = append(values, cur.String())

	if len(values) > 1 {
		spaced := false
		for _, v := range values {
			if strings.TrimSpace(v) == "" {
				add(SeverityTrumpable, fmt.Sprintf("empty value in %q", raw))
				return violations
			}
			if v != strings.TrimSpace(v) {
				spaced = true
			}
		}
		if spaced {
			add(SeverityWarn, fmt.Sprintf("values in %q have spaces around ';'", raw))
		}
	}
	return violations
}

// parseMultiFieldTag splits a multi-field tag value and unescapes each value per RULES.md §4.
// Examples:
//   - "Author One;Author Two" -> ["Author One", "Author Two"]
//   - "Author\\;With;Semicolon" -> ["Author;With", "Semicolon"]
//   - "Author\\\\Backslash" -> ["Author\\Backslash"]
//   - "Author\\;One;Author\\\\Two" -> ["Author;One", "Author\\Two"]
func parseMultiFieldTag(value string) []string {
	if value == "" {
		return []string{}
	}

	var parts []string
	var current strings.Builder

	i := 0
	for i < len(value) {
		if value[i] == '\\' && i+1 < len(value) {
			nextChar := value[i+1]
			if nextChar == '\\' || nextChar == ';' {
				current.WriteByte(nextChar)
				i += 2
				continue
			}
		}

		if value[i] == ';' {
			parts = append(parts, current.String())
			current.Reset()
			i++
			continue
		}

		current.WriteByte(value[i])
		i++
	}

	parts = append(parts, current.String())
	return parts
}
