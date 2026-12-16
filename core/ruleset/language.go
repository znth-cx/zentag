package ruleset

import (
	"fmt"
	"strings"

	"github.com/znth-cx/zentag/core/lang"
	"github.com/znth-cx/zentag/core/metadata"
)

// CheckLanguage checks RULES.md §3/§4: Language must resolve to an ISO 639-3 code; when the reader supplied the raw stored
// value, it must be a code (not a name) and not "und" at the RULES location (mdhd/TLAN: ISO 639-2/T, FLAC: 639-3).
// Empty Language is CheckRequiredTags's violation, not repeated here.
func CheckLanguage(meta *metadata.Metadata) []Violation {
	var violations []Violation
	if meta.Language != "" {
		if _, ok := lang.Normalize(meta.Language); !ok && !lang.ValidNameOrCode(meta.Language) {
			violations = append(violations, newViolation(RuleLanguage, SeverityTrumpable, fmt.Sprintf("invalid language code: %q", meta.Language)).
				withField(metadata.FieldLanguage).
				withHint("use an ISO 639-3 code, e.g. eng"))
		}
	}
	return append(violations, checkRawLanguage(meta)...)
}

// checkRawLanguage validates the language exactly as stored in the file (Provenance raw value).
func checkRawLanguage(meta *metadata.Metadata) []Violation {
	src, ok := meta.Provenance[metadata.FieldLanguage]
	if !ok || len(src.Raw) == 0 {
		return nil
	}
	raw := strings.TrimSpace(src.Raw[0])
	where := src.Location
	if where == "" {
		where = "language tag"
	}
	if strings.EqualFold(raw, lang.Undetermined) {
		return []Violation{newViolation(RuleLanguage, SeverityTrumpable, fmt.Sprintf("%s language is \"und\" (undetermined)", where)).
			withField(metadata.FieldLanguage).
			withHint("set the book's language; zentag transform writes it to " + languageLocation(formatOf(meta)))}
	}
	code, ok := lang.Normalize(raw)
	if !ok {
		return []Violation{newViolation(RuleLanguage, SeverityTrumpable, fmt.Sprintf("%s value %q is not a language code", where, raw)).
			withField(metadata.FieldLanguage)}
	}
	if len(raw) != 3 || raw != strings.ToLower(raw) {
		return []Violation{newViolation(RuleLanguage, SeverityTrumpable, fmt.Sprintf("%s value %q is not a lowercase 3-letter ISO 639 code", where, raw)).
			withField(metadata.FieldLanguage).
			withHint(fmt.Sprintf("write %q", expectedLanguageCode(formatOf(meta), code)))}
	}
	if want := expectedLanguageCode(formatOf(meta), code); want != "" && raw != want {
		return []Violation{newViolation(RuleLanguage, SeverityWarn, fmt.Sprintf("%s value %q is valid but the canonical code is %q", where, raw, want)).
			withField(metadata.FieldLanguage)}
	}
	return nil
}

// expectedLanguageCode is the stored code per format: mdhd/TLAN get 639-2/T (macrolanguage fallback), FLAC gets 639-3.
func expectedLanguageCode(format, part3 string) string {
	switch format {
	case "M4B":
		return lang.ForMDHD(part3)
	case "MP3":
		return lang.ForTLAN(part3)
	case "FLAC":
		return lang.ForVorbis(part3)
	}
	return ""
}

// languageLocation names where RULES §4 wants the language per format.
func languageLocation(format string) string {
	if loc := RequiredLocation(format, metadata.FieldLanguage); loc != "" {
		return loc
	}
	return "the language tag"
}
