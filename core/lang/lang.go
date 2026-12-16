// Package lang wraps github.com/barbashov/iso639-3 for validating and
// looking up ISO 639-3 language codes.
package lang

import (
	"strings"

	iso6393 "github.com/barbashov/iso639-3"
)

// bannedCodes are real ISO 639-3 codes rejected because they trap users.
// "enc" (Cameroonian "En") is indistinguishable from typo'd "en" (English ISO 639-1).
var bannedCodes = map[string]bool{
	"enc": true,
}

// ValidCode reports whether code is a known ISO 639-3 three-letter language code, excluding bannedCodes.
func ValidCode(code string) bool {
	code = strings.ToLower(code)
	if bannedCodes[code] {
		return false
	}
	return iso6393.FromPart3Code(code) != nil
}

// NormalizeToPart3 converts ISO 639-1/639-2 codes to ISO 639-3, returning unchanged if already valid.
// Used for best-effort normalization of existing file tags, not validation (use ValidCode for that).
func NormalizeToPart3(code string) (string, bool) {
	l := iso6393.FromAnyCode(strings.ToLower(code))
	if l == nil {
		return "", false
	}
	return l.Part3, true
}

// englishAlias accepts "en" as English despite RULES.md requiring ISO-639-3. No ambiguity unlike other two-letter codes.
const englishAlias = "en"

// ValidNameOrCode reports whether s is acceptable as Language per RULES.md §4: valid ISO-639-3 code, English name, or "en" alias.
func ValidNameOrCode(s string) bool {
	_, ok := ResolveNameOrCode(s)
	return ok
}

// ResolveNameOrCode returns the ISO-639-3 code s should map to per RULES.md §4: valid 639-3, English name, or "en" alias.
func ResolveNameOrCode(s string) (string, bool) {
	if strings.EqualFold(s, englishAlias) {
		return "eng", true
	}
	if ValidCode(s) {
		return strings.ToLower(s), true
	}
	return CodeForName(s)
}

// CodeForName looks up ISO 639-3 code for English language name ("English" -> "eng"), skipping bannedCodes.
func CodeForName(name string) (string, bool) {
	for _, l := range iso6393.LanguagesPart3 {
		if bannedCodes[l.Part3] {
			continue
		}
		if strings.EqualFold(l.Name, name) {
			return l.Part3, true
		}
	}
	return "", false
}

// Undetermined is ISO 639-2/3 "und"; it counts as missing, never as a language.
const Undetermined = "und"

// Normalize maps any language spelling to its canonical lowercase ISO 639-3 code:
// 639-3, 639-2/B (fre), 639-2/T, 639-1 (fr), English reference names (French, "Malay (macrolanguage)" or "Malay"),
// and BCP-47-style region suffixes (en-US, fr_FR). "und", empty and banned codes ("enc") are not ok.
func Normalize(s string) (string, bool) {
	s = strings.TrimSpace(s)
	if s == "" {
		return "", false
	}
	if code, ok := normalizeCode(s); ok {
		return code, true
	}
	if i := strings.IndexAny(s, "-_"); i > 0 {
		if code, ok := normalizeCode(s[:i]); ok {
			return code, true
		}
	}
	if code, ok := CodeForName(s); ok {
		return code, true
	}
	// "Malay" -> "Malay (macrolanguage)" / "Malay (individual language)": prefer the macrolanguage, then individual
	for _, suffix := range []string{" (macrolanguage)", " (individual language)"} {
		if code, ok := CodeForName(s + suffix); ok {
			return code, true
		}
	}
	return "", false
}

// normalizeCode resolves a bare 2- or 3-letter code via 639-3, then 639-2, then 639-1.
func normalizeCode(code string) (string, bool) {
	code = strings.ToLower(code)
	if code == Undetermined || bannedCodes[code] {
		return "", false
	}
	l := iso6393.FromAnyCode(code)
	if l == nil || l.Part3 == Undetermined || bannedCodes[l.Part3] {
		return "", false
	}
	return l.Part3, true
}

// part2T returns the ISO 639-2/T code for a 639-3 code, falling back to its macrolanguage's 639-2/T (cmn -> zho), else "".
func part2T(part3 string) string {
	l := iso6393.FromPart3Code(part3)
	if l == nil {
		return ""
	}
	if l.Part2T != "" {
		return l.Part2T
	}
	if macro, ok := macroOf[part3]; ok {
		if m := iso6393.FromPart3Code(macro); m != nil && m.Part2T != "" {
			return m.Part2T
		}
	}
	return ""
}

// ForMDHD returns the code to store in an M4B mdhd box for a 639-3 code: ISO 639-2/T when one exists (ISO 14496-12 mdhd language), else the 639-3 code.
// Input is normalized first, so "fre" or "fr" also work; an unresolvable input yields "und".
func ForMDHD(part3 string) string {
	code, ok := Normalize(part3)
	if !ok {
		return Undetermined
	}
	if t := part2T(code); t != "" {
		return t
	}
	return code
}

// ForTLAN returns the ID3v2.4 TLAN value for a 639-3 code (ISO 639-2 per the ID3v2.4 frames spec §4.2.3), with the same fallback as ForMDHD; "" if unresolvable.
func ForTLAN(part3 string) string {
	if _, ok := Normalize(part3); !ok {
		return ""
	}
	return ForMDHD(part3)
}

// ForVorbis returns the FLAC LANGUAGE value: the canonical 639-3 code; "" if unresolvable.
func ForVorbis(part3 string) string {
	code, _ := Normalize(part3)
	return code
}

// FromMediaInfo maps a MediaInfo Audio Language display value back to 639-3: MediaInfo JSON shows mdhd/TLAN as a 639-1 code ("fr"),
// a 3-letter code when no 639-1 exists, or a full English name on some versions; "und" is omitted by MediaInfo, so ""/"und" are not ok.
func FromMediaInfo(display string) (string, bool) {
	return Normalize(display)
}

// IsCanonical reports whether s is already the lowercase 639-3 form Normalize returns.
func IsCanonical(s string) bool {
	code, ok := Normalize(s)
	return ok && code == s
}
