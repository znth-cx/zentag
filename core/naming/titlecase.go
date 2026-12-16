// Package naming builds RULES.md §3 directory and track file names
// from a metadata.Metadata object. Pure string-builder, no filesystem
// access; callers own creating directories and renaming files.
package naming

import (
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/cases"
	"golang.org/x/text/language"
)

// apaMinorWords are RULES.md §3's APA title-case minor words: articles, conjunctions, prepositions of 3 letters or fewer, lowercased unless first/last or after colon.
var apaMinorWords = map[string]bool{
	"a": true, "an": true, "the": true,
	"and": true, "but": true, "or": true, "nor": true, "for": true, "if": true, "so": true, "yet": true,
	"as": true, "at": true, "by": true, "in": true, "of": true, "off": true,
	"on": true, "per": true, "to": true, "up": true, "via": true,
}

// phraseBreakers end a phrase: APA capitalises the next word (colon, em dash, en dash, end punctuation).
const phraseBreakers = ":—–?!"

// openers are leading quotes/brackets stripped before casing a word; a word opening a bracket starts a phrase.
const openers = "\"'“‘„‚«‹([{¿¡"

// closers are trailing punctuation stripped before casing a word.
const closers = "\"'”’»›)]}.,;:!?…—–"

// romanNumeral matches a well-formed Roman numeral (upper case); I..MMMM.
var romanNumeral = regexp.MustCompile(`^M{0,4}(CM|CD|D?C{0,3})(XC|XL|L?X{0,3})(IX|IV|V?I{0,3})$`)

// TitleCase renders title in APA title case (RULES.md §3). It only raises the first letter of major words and lowers
// minor words: all-caps words of 2+ letters (NASA, FBI), mixed-case words (iPhone, McCarthy) and Roman numerals (II, XIV) are kept;
// both parts of hyphenated major words are capitalised (Self-Made); the word after ":", "—", "–", "?", "!" or an opening bracket starts a phrase.
// The first and last tokens are always capitalised (a trailing "(1 of 5)" keeps its "of": its last token has no letters). lang (ISO 639-1/3 or BCP 47) only selects the case mapping (Turkish dotted İ, Dutch IJ).
// An all-caps title (every word with 2+ letters upper case) is treated as shouting and lowered first.
func TitleCase(title, lang string) string {
	tag, err := language.Parse(lang)
	if err != nil {
		tag = language.Und
	}
	tc := titleCaser{
		title: cases.Title(tag, cases.NoLower),
		lower: cases.Lower(tag),
		upper: cases.Upper(tag),
		en:    isEnglish(tag),
	}

	words := strings.Fields(title)
	if len(words) == 0 {
		return title
	}
	if isShouting(words) {
		for i, w := range words {
			words[i] = tc.lower.String(w)
		}
	}

	startPhrase := true
	for i, w := range words {
		words[i], startPhrase = tc.word(w, startPhrase, i == len(words)-1)
	}
	return strings.Join(words, " ")
}

type titleCaser struct {
	title, lower, upper cases.Caser
	en                  bool
}

// word cases one whitespace-separated token and reports whether the next token starts a phrase.
func (tc titleCaser) word(tok string, start, last bool) (string, bool) {
	lead, core, trail := splitPunct(tok)
	if core == "" {
		// bare punctuation token ("—", "–", "&", "-"): a dash or end mark starts the next phrase
		return tok, start || strings.ContainsAny(tok, phraseBreakers)
	}
	if lead != "" && strings.ContainsAny(lead, "([{") {
		start = true
	}

	// em/en dashes inside a token ("Kings—the") split it into phrases
	var b strings.Builder
	b.WriteString(lead)
	segStart := start
	for len(core) > 0 {
		i := strings.IndexAny(core, "—–")
		seg := core
		if i >= 0 {
			seg = core[:i]
		}
		b.WriteString(tc.hyphenated(seg, segStart, last && i < 0))
		if i < 0 {
			break
		}
		_, n := utf8.DecodeRuneInString(core[i:])
		b.WriteString(core[i : i+n])
		core = core[i+n:]
		segStart = true
	}
	b.WriteString(trail)

	next := strings.ContainsAny(trail, phraseBreakers)
	return b.String(), next
}

// hyphenated cases each part of a hyphenated word: a compound is a major word, so its first part is capitalised and
// later parts are too unless minor (Up-to-Date, Self-Made).
func (tc titleCaser) hyphenated(seg string, start, last bool) string {
	if seg == "" {
		return seg
	}
	parts := strings.Split(seg, "-")
	if len(parts) == 1 {
		return tc.part(seg, start, last)
	}
	for i, p := range parts {
		parts[i] = tc.part(p, i == 0, last && i == len(parts)-1)
	}
	return strings.Join(parts, "-")
}

// part applies the APA rule to one bare word (no surrounding punctuation, no hyphen).
func (tc titleCaser) part(w string, start, last bool) string {
	if w == "" {
		return w
	}
	first, _ := utf8.DecodeRuneInString(w)
	if !unicode.IsLetter(first) {
		return w // numbers and ordinals (1984, 1st) are left alone
	}
	if tc.en && w == "i" {
		return "I"
	}
	if isRomanNumeral(w) {
		return strings.ToUpper(w)
	}
	lowerW := tc.lower.String(w)
	if apaMinorWords[lowerW] && !start && !last {
		return lowerW
	}
	if isAllCaps(w) || isMixedCase(w) {
		return w
	}
	return tc.title.String(w)
}

// splitPunct separates leading openers and trailing closers from a token's core.
func splitPunct(tok string) (lead, core, trail string) {
	core = strings.TrimLeft(tok, openers)
	lead = tok[:len(tok)-len(core)]
	trimmed := strings.TrimRight(core, closers)
	trail = core[len(trimmed):]
	// keep a trailing possessive/elision apostrophe-s inside the word ("Ender's" has none to strip; "boys'" keeps its quote in trail)
	return lead, trimmed, trail
}

// isRomanNumeral accepts an upper-case numeral of any length (II, XIV, MCM) or a lower-case one built only from i/v/x of length 2+ (ii, xiv),
// so ordinary words like "mix", "di" or "civil" are not upper-cased.
func isRomanNumeral(w string) bool {
	if w == strings.ToUpper(w) {
		return len(w) >= 2 && romanNumeral.MatchString(w) || w == "I" || w == "V" || w == "X"
	}
	if w != strings.ToLower(w) || len(w) < 2 || strings.Trim(w, "ivx") != "" {
		return false
	}
	return romanNumeral.MatchString(strings.ToUpper(w))
}

// isAllCaps reports at least two letters, all upper case (NASA, FBI).
func isAllCaps(w string) bool {
	letters := 0
	for _, r := range w {
		if unicode.IsLetter(r) {
			if !unicode.IsUpper(r) {
				return false
			}
			letters++
		}
	}
	return letters >= 2
}

// isMixedCase reports an upper-case letter after the first rune (iPhone, McCarthy, eBay).
func isMixedCase(w string) bool {
	for i, r := range w {
		if i > 0 && unicode.IsUpper(r) {
			return true
		}
	}
	return false
}

// isShouting reports an all-caps title: at least two words, every word with 2+ letters is upper case and none is lower case.
func isShouting(words []string) bool {
	caps := 0
	for _, w := range words {
		_, core, _ := splitPunct(w)
		letters := 0
		for _, r := range core {
			if unicode.IsLetter(r) {
				letters++
				if unicode.IsLower(r) {
					return false
				}
			}
		}
		if letters >= 2 {
			caps++
		}
	}
	return caps >= 2
}

// isEnglish reports an English (or undetermined) language tag, where a lone "i" is the pronoun "I".
func isEnglish(tag language.Tag) bool {
	base, _ := tag.Base()
	return tag == language.Und || base.String() == "en"
}
