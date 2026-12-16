// Package tagwrite turns Metadata into the tag items each format's field table lists, and merges them with the items
// already in the file (merge.go): existing items are kept and only conflicts are rewritten. The tables are data
// (M4BTable, MP3Table, FLACTable); the builders and the merge are pure functions, so every row and rule is unit-tested without TagLib. The writers hand the results to
// internal/taglib, and core/verify compares the read-back against the same results.
package tagwrite

import (
	"fmt"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/znth-cx/zentag/core/isbn"
	"github.com/znth-cx/zentag/core/lang"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/internal/version"
)

// Format is one output tag format.
type Format string

const (
	M4B  Format = "m4b"
	MP3  Format = "mp3"
	FLAC Format = "flac"
)

// Field names beyond metadata.Field*: values the tables write that are not RULES §4 metadata fields.
const (
	FieldTrack  = "track"  // n/total
	FieldDisc   = "disc"   // n/total
	FieldZentag = "zentag" // internal/version.Version
)

// Requirement is the "Required" column of a field table.
type Requirement string

const (
	Required   Requirement = "yes"
	IfSeries   Requirement = "if series"
	ISBNOrASIN Requirement = "ISBN or ASIN"
	Optional   Requirement = "no"
	Always     Requirement = "always (zentag)"
)

// Row is one field table row: which Metadata field is written where.
type Row struct {
	Field    string // metadata.Field* or Field*
	Location string // atom ("©ART", "----:com.apple.iTunes:SERIES", "disk"), frame ("TPE1", "TXXX:SERIES", "COMM") or Vorbis field ("AUTHOR")
	Required Requirement
}

// freeform is the iTunes freeform key prefix.
const freeform = "----:com.apple.iTunes:"

// M4BTable is the M4B field table. It has no SUBTITLE freeform: RULES lists none for M4B. The cover
// (covr), mdhd language and chapters are written by the M4B engine from Cover, Language and Chapters; they are
// listed in M4BSpecial.
var M4BTable = []Row{
	{metadata.FieldAuthor, "©ART", Required},
	{metadata.FieldAuthor, "aART", Optional},
	{metadata.FieldTitle, "©nam", Required},
	{metadata.FieldTitle, "©alb", Optional},
	{metadata.FieldYear, "©day", Required},
	{metadata.FieldYear, freeform + "YEAR", Optional},
	{metadata.FieldNarrator, "©wrt", Required},
	{metadata.FieldNarrator, "©nrt", Optional},
	{metadata.FieldSeries, freeform + "SERIES", IfSeries},
	{metadata.FieldSeriesPart, freeform + "SERIES-PART", IfSeries},
	{metadata.FieldISBN, freeform + "ISBN", ISBNOrASIN},
	{metadata.FieldASIN, freeform + "ASIN", ISBNOrASIN},
	{metadata.FieldPublisher, freeform + "PUBLISHER", Optional},
	{metadata.FieldDescription, "desc", Optional},
	{metadata.FieldGenre, "©gen", Optional},
	{FieldDisc, "disk", Optional},
	{FieldZentag, freeform + "ZENTAG", Always},
}

// M4BSpecial are the M4B rows that are not ilst text items.
var M4BSpecial = []Row{
	{metadata.FieldCover, "covr", Required},
	{metadata.FieldLanguage, "mdhd", Required},
	{"chapters", "QT text track + tref/chap; chpl (<= 255)", Optional},
}

// MP3Table is the MP3 field table (ID3v2.4, UTF-8). TXXX frames are written "TXXX:<description>".
var MP3Table = []Row{
	{metadata.FieldTitle, "TIT2", Required},
	{metadata.FieldAuthor, "TPE1", Required},
	{metadata.FieldYear, "TDRC", Required},
	{metadata.FieldLanguage, "TLAN", Required},
	{metadata.FieldNarrator, "TCOM", Required},
	{metadata.FieldSeries, "TXXX:SERIES", IfSeries},
	{metadata.FieldSeriesPart, "TXXX:SERIES-PART", IfSeries},
	{metadata.FieldISBN, "TXXX:ISBN", ISBNOrASIN},
	{metadata.FieldASIN, "TXXX:ASIN", ISBNOrASIN},
	{metadata.FieldTitle, "TALB", Optional},
	{metadata.FieldPublisher, "TPUB", Optional},
	{metadata.FieldYear, "TXXX:YEAR", Optional},
	{metadata.FieldDescription, "COMM", Optional},
	{metadata.FieldGenre, "TCON", Optional},
	{metadata.FieldSubtitle, "TIT3", Optional},
	{metadata.FieldNarrator, "TXXX:NARRATOR", Optional},
	{metadata.FieldAuthor, "TPE2", Optional},
	{FieldTrack, "TRCK", Optional},
	{FieldDisc, "TPOS", Optional},
	{FieldZentag, "TXXX:ZENTAG", Always},
}

// FLACTable is the FLAC field table (Vorbis comments, upper-case keys). TRACKNUMBER/TRACKTOTAL and DISCNUMBER/DISCTOTAL are
// split from the n/total values; STREAMINFO MD5 is not a comment and is checked by core/verify.
var FLACTable = []Row{
	{metadata.FieldAuthor, "AUTHOR", Required},
	{metadata.FieldTitle, "TITLE", Required},
	{metadata.FieldYear, "YEAR", Required},
	{metadata.FieldNarrator, "NARRATOR", Required},
	{metadata.FieldSeries, "SERIES", IfSeries},
	{metadata.FieldSeriesPart, "SERIES-PART", IfSeries},
	{metadata.FieldLanguage, "LANGUAGE", Required},
	{metadata.FieldISBN, "ISBN", ISBNOrASIN},
	{metadata.FieldASIN, "ASIN", ISBNOrASIN},
	{metadata.FieldAuthor, "ARTIST", Optional},
	{metadata.FieldSubtitle, "SUBTITLE", Optional},
	{metadata.FieldPublisher, "PUBLISHER", Optional},
	{metadata.FieldNarrator, "COMPOSER", Optional},
	{metadata.FieldDescription, "DESCRIPTION", Optional},
	{metadata.FieldGenre, "GENRE", Optional},
	{metadata.FieldTitle, "ALBUM", Optional},
	{metadata.FieldYear, "DATE", Optional},
	{FieldTrack, "TRACKNUMBER", Optional},
	{FieldTrack, "TRACKTOTAL", Optional},
	{FieldDisc, "DISCNUMBER", Optional},
	{FieldDisc, "DISCTOTAL", Optional},
	{FieldZentag, "ZENTAG", Always},
}

// Table returns the field table of a format.
func Table(f Format) []Row {
	switch f {
	case M4B:
		return M4BTable
	case MP3:
		return MP3Table
	case FLAC:
		return FLACTable
	}
	return nil
}

// Input selects what to tag: one track of an item.
type Input struct {
	Meta    *metadata.Metadata
	Track   int      // index into Meta.Tracks
	Version string   // ZENTAG value; "" = internal/version.Version
	Extra   []string // extra_tags for this format, "key=value"
}

// Clean applies the string hygiene internal/taglib applies before a write, so the values built here equal what
// the read-back returns: invalid UTF-8 → U+FFFD (TagLib drops a whole string on one bad byte), no NUL,
// CRLF/CR → LF, NFC, trimmed.
func Clean(s string) string {
	s = strings.ToValidUTF8(s, "�")
	s = strings.ReplaceAll(s, "\x00", "")
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	return strings.TrimSpace(norm.NFC.String(s))
}

// join cleans each value, drops empty ones and joins them per RULES §4 into one string (one data child: MediaInfo
// shows several as " / ").
func join(vs []string) string {
	out := make([]string, 0, len(vs))
	for _, v := range vs {
		if v = Clean(v); v != "" {
			out = append(out, v)
		}
	}
	return metadata.JoinTags(out)
}

// Values maps every Field* the tables use to the string written for one track of meta in format f ("" = not
// written). Language is format-specific: mdhd/TLAN get ISO 639-2/T, FLAC the 639-3 code.
func Values(f Format, in Input) map[string]string {
	m := in.Meta
	v := map[string]string{
		metadata.FieldAuthor:      join(m.Author),
		metadata.FieldTitle:       Clean(m.Title),
		metadata.FieldNarrator:    join(m.Narrator),
		metadata.FieldPublisher:   join(m.Publisher),
		metadata.FieldGenre:       join(m.Genre),
		metadata.FieldDescription: Clean(m.Description),
		metadata.FieldSubtitle:    Clean(m.Subtitle),
		metadata.FieldASIN:        strings.ToUpper(Clean(m.ASIN)),
		metadata.FieldISBN:        isbnValue(m.ISBN),
		metadata.FieldLanguage:    languageValue(f, m.Language),
		FieldZentag:               in.Version,
	}
	if v[FieldZentag] == "" {
		v[FieldZentag] = version.Version
	}
	if m.Year > 0 && m.Year <= metadata.MaxYear {
		v[metadata.FieldYear] = fmt.Sprintf("%04d", m.Year)
	}
	names, parts := metadata.SeriesNamesParts(m.Series)
	if hasAny(names) {
		v[metadata.FieldSeries] = metadata.JoinTags(cleanAll(names))
		if hasAny(parts) {
			v[metadata.FieldSeriesPart] = metadata.JoinTags(cleanAll(parts))
		}
	}
	v[FieldTrack], v[FieldDisc] = numbering(f, m, in.Track)
	return v
}

func cleanAll(vs []string) []string {
	out := make([]string, len(vs))
	for i, s := range vs {
		out[i] = Clean(s)
	}
	return out
}

func hasAny(vs []string) bool {
	for _, s := range vs {
		if Clean(s) != "" {
			return true
		}
	}
	return false
}

// isbnValue normalises an ISBN: ISBN-10 becomes ISBN-13, hyphens and spaces go. An invalid ISBN is written cleaned but
// unconverted, so check reports it instead of zentag hiding it.
func isbnValue(s string) string {
	if s = Clean(s); s == "" {
		return ""
	}
	if n, err := isbn.To13(s); err == nil {
		return n
	}
	return strings.NewReplacer("-", "", " ", "").Replace(s)
}

// languageValue is the language code for format f; "" when the language is missing, undetermined or invalid.
func languageValue(f Format, code string) string {
	if _, ok := lang.Normalize(code); !ok {
		return ""
	}
	switch f {
	case FLAC:
		return lang.ForVorbis(code)
	case MP3:
		return lang.ForTLAN(code)
	}
	return lang.ForMDHD(code)
}

// numbering returns the track and disc "n/total" values. M4B gets no trkn and a disk only for a "Disc N.m4b"
// file; MP3/FLAC number tracks within their disc and get a disc number only for disc releases.
func numbering(f Format, m *metadata.Metadata, i int) (track, disc string) {
	if i < 0 || i >= len(m.Tracks) {
		return "", ""
	}
	tr := m.Tracks[i]
	discTotal := m.Discs
	for _, t := range m.Tracks {
		discTotal = max(discTotal, t.Disc)
	}
	if tr.Disc > 0 {
		disc = fmt.Sprintf("%d/%d", tr.Disc, discTotal)
	}
	if f == M4B {
		if len(m.Tracks) < 2 {
			disc = ""
		}
		return "", disc
	}
	n, total := 0, 0
	for j, t := range m.Tracks {
		if t.Disc != tr.Disc {
			continue
		}
		total++
		if j == i {
			n = total
		}
	}
	if tr.PartNumber > 0 {
		n = tr.PartNumber
	}
	return fmt.Sprintf("%d/%d", n, max(total, n)), disc
}

// splitPair splits "n/total" for the FLAC number/total fields and the MP4 disk pair.
func splitPair(s string) (n, total string) {
	n, total, _ = strings.Cut(s, "/")
	return n, total
}

// pairValue returns the FLACTable value for a split numbering field.
func pairValue(loc, v string) string {
	n, total := splitPair(v)
	if strings.HasSuffix(loc, "TOTAL") {
		return total
	}
	return n
}

// ExtraTags is the extra_tags config: power users' "key=value" items per format, default empty.
type ExtraTags struct {
	M4B  []string `json:"m4b,omitempty" mapstructure:"m4b"`
	MP3  []string `json:"mp3,omitempty" mapstructure:"mp3"`
	FLAC []string `json:"flac,omitempty" mapstructure:"flac"`
}

// For returns the entries for one format.
func (e ExtraTags) For(f Format) []string {
	switch f {
	case M4B:
		return e.M4B
	case MP3:
		return e.MP3
	case FLAC:
		return e.FLAC
	}
	return nil
}

// KV is one parsed extra tag.
type KV struct{ Key, Value string }

// ParseExtra parses "key=value" entries. Keys use the Row.Location spelling of the format (an M4B atom or
// "----:mean:name", an ID3 frame id or "TXXX:<desc>", a Vorbis field name). An entry may not replace a table row.
func ParseExtra(f Format, entries []string) ([]KV, error) {
	taken := map[string]bool{}
	for _, r := range Table(f) {
		taken[normKey(f, r.Location)] = true
	}
	if f == M4B {
		taken["covr"] = true
	}
	var out []KV
	for _, e := range entries {
		k, v, ok := strings.Cut(e, "=")
		k, v = strings.TrimSpace(k), Clean(v)
		if !ok || k == "" {
			return nil, fmt.Errorf("tagwrite: extra tag %q is not key=value", e)
		}
		if err := validExtraKey(f, k); err != nil {
			return nil, err
		}
		nk := normKey(f, k)
		if taken[nk] {
			return nil, fmt.Errorf("tagwrite: extra tag %q would replace a RULES field", k)
		}
		taken[nk] = true
		if v != "" {
			out = append(out, KV{k, v})
		}
	}
	return out, nil
}

// normKey folds the case-insensitive parts of a key: Vorbis names, TXXX descriptions, freeform names.
func normKey(f Format, k string) string {
	switch {
	case f == FLAC:
		return strings.ToUpper(k)
	case f == MP3 && strings.HasPrefix(k, "TXXX:"):
		return "TXXX:" + strings.ToUpper(k[5:])
	case f == M4B && strings.HasPrefix(k, "----:"):
		return strings.ToUpper(k)
	}
	return k
}

func validExtraKey(f Format, k string) error {
	switch f {
	case M4B:
		if strings.HasPrefix(k, "----:") {
			if p := strings.Split(k, ":"); len(p) == 3 && p[1] != "" && p[2] != "" {
				return nil
			}
		} else if utf8.RuneCountInString(k) == 4 && k != "covr" && k != "trkn" && k != "disk" {
			return nil
		}
	case MP3:
		if d, ok := strings.CutPrefix(k, "TXXX:"); ok && d != "" {
			return nil
		}
		if len(k) == 4 && k[0] == 'T' && k != "TXXX" && strings.Trim(k, "ABCDEFGHIJKLMNOPQRSTUVWXYZ0123456789") == "" {
			return nil
		}
	case FLAC:
		ok := k != ""
		for i := range len(k) {
			if c := k[i]; c < 0x20 || c > 0x7D || c == '=' {
				ok = false
			}
		}
		if ok {
			return nil
		}
	}
	return fmt.Errorf("tagwrite: extra tag key %q is not a valid %s text item", k, f)
}
