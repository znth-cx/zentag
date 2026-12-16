// Package tagread reads an audio file's own tags through internal/taglib (raw MP4 items, ID3v2 frames, Vorbis fields) and maps them to
// metadata fields with per-field provenance: which atom/frame supplied each value, its raw stored form, and whether it is a legacy
// zentag v0.3 location. MediaInfo stays the visibility judge and the codec source; see core/mediainfo.
package tagread

import (
	"context"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf16"
	"unicode/utf8"

	"github.com/znth-cx/zentag/core/lang"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/internal/taglib"
)

// ErrUnsupported is returned for files TagLib opens as a format zentag does not tag (not MP4, MPEG or FLAC).
var ErrUnsupported = errors.New("tagread: unsupported file type")

// freeform is the MP4 iTunes freeform item prefix.
const freeform = "----:com.apple.iTunes:"

// Cover is one embedded image.
type Cover struct {
	Data []byte
	MIME string
}

// File is what one audio file's tags say, with provenance per field.
type File struct {
	Path   string
	Format string // RULES tag format: "M4B" (any MP4), "MP3" or "FLAC"

	Author, Narrator, Publisher, Genre []string
	Title, Subtitle, Description       string
	Year                               int
	Series                             []metadata.SeriesEntry
	// Language is the canonical ISO 639-3 code; "" when missing or "und". The stored form is in Provenance.
	Language   string
	ISBN, ASIN string
	// ZentagVersion is the ZENTAG tag ("" when absent): which zentag version wrote the file.
	ZentagVersion string

	// Provenance maps metadata.Field* keys to where each value was found.
	Provenance map[string]metadata.FieldSource
	// Items lists every text item, keyed as FieldSource.Location ("©too", "TXXX:comment", "ENCODER").
	Items []metadata.TagItem
	// Covers lists the embedded images: covr data children (M4B), APIC frames (MP3), PICTURE blocks (FLAC).
	Covers []Cover

	// QTChapters and NeroChapters are the M4B chapter lists, read separately (RULES §9 requires QuickTime); nil = absent.
	QTChapters, NeroChapters []metadata.Chapter
	// HasChapterFrames is set when an MP3 carries ID3 CHAP frames or a FLAC has CHAPTERxxx fields (ffprobe reads those).
	HasChapterFrames bool

	// Disc/DiscTotal and Track/TrackTotal are the numbering tags (disk/trkn, TPOS/TRCK, DISCNUMBER/TRACKNUMBER); 0 = absent.
	Disc, DiscTotal, Track, TrackTotal int

	// Properties are TagLib's audio properties (Length can be off for odd MP4 layouts; MediaInfo's duration is preferred).
	Properties taglib.Properties
	// FLACMD5 is the STREAMINFO MD5 as lowercase hex (32 zeros = unset), FLAC only.
	FLACMD5 string
}

// Options tunes Read.
type Options struct {
	// Greedy adds transform's best-effort fallbacks that check must not use, such as Audible's CDEK atom as the ASIN.
	Greedy bool
}

// openFile is the TagLib seam; tests swap it.
var openFile = func(path string) (tagFile, error) {
	return taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
}

// readImage reads the index-th embedded picture (FLAC PICTURE blocks); a seam for tests.
var readImage = taglib.ReadImageOptions

// tagFile is the subset of *taglib.File the reader uses.
type tagFile interface {
	Kind() taglib.Kind
	Close() error
	Properties() (taglib.Properties, error)
	MP4Items() ([]taglib.MP4Item, error)
	MP4MediaLanguage() (string, error)
	MP4Chapters(kind taglib.ChapterKind) ([]taglib.Chapter, error)
	ID3v2Frames() ([]taglib.ID3Frame, error)
	XiphFields() (map[string][]string, error)
	FLACMD5() ([16]byte, error)
}

// Read opens path read-only through TagLib and maps its tags. Only moov/tag blocks are read, never the audio payload.
func Read(ctx context.Context, path string, opts Options) (*File, error) {
	slog.DebugContext(ctx, "tagread: reading", "path", path)
	tf, err := openFile(path)
	if err != nil {
		return nil, fmt.Errorf("tagread %q: %w", path, err)
	}
	defer tf.Close()

	f := &File{Path: path, Provenance: map[string]metadata.FieldSource{}}
	if f.Properties, err = tf.Properties(); err != nil {
		return nil, fmt.Errorf("tagread %q: properties: %w", path, err)
	}
	var tags rawTags
	switch tf.Kind() {
	case taglib.KindMP4:
		f.Format = "M4B"
		tags, err = readMP4(f, tf)
	case taglib.KindMPEG:
		f.Format = "MP3"
		if f.Properties.SampleRate == 0 {
			// TagLib opens any file as MPEG when the extension says so, even with no MPEG frame in it
			return nil, fmt.Errorf("tagread %q: %w: no MPEG audio frames", path, taglib.ErrInvalidFile)
		}
		tags, err = readMPEG(f, tf)
	case taglib.KindFLAC:
		f.Format = "FLAC"
		tags, err = readFLAC(f, tf)
	default:
		return nil, fmt.Errorf("tagread %q: %w (%s)", path, ErrUnsupported, tf.Kind())
	}
	if err != nil {
		return nil, fmt.Errorf("tagread %q: %w", path, err)
	}
	f.mapFields(tags, opts)
	if len(f.Provenance) == 0 {
		f.Provenance = nil
	}
	slog.DebugContext(ctx, "tagread: read", "path", path, "format", f.Format, "items", len(f.Items), "covers", len(f.Covers))
	return f, nil
}

// rawTags is the format-neutral item list: location -> stored values (one per data child / NUL value / repeated field), in file order.
type rawTags struct {
	keys   []string
	values map[string][]string
}

func (r *rawTags) add(key string, vals ...string) {
	if r.values == nil {
		r.values = map[string][]string{}
	}
	if _, ok := r.values[key]; !ok {
		r.keys = append(r.keys, key)
	}
	r.values[key] = append(r.values[key], vals...)
}

// get finds a location case-insensitively (freeform and TXXX names vary in case between writers; Vorbis names are case-insensitive).
func (r *rawTags) get(loc string) (string, []string, bool) {
	if v, ok := r.values[loc]; ok {
		return loc, v, true
	}
	for _, k := range r.keys {
		if strings.EqualFold(k, loc) {
			return k, r.values[k], true
		}
	}
	return "", nil, false
}

func readMP4(f *File, tf tagFile) (rawTags, error) {
	var tags rawTags
	items, err := tf.MP4Items()
	if err != nil {
		return tags, fmt.Errorf("mp4 items: %w", err)
	}
	var unparsed []taglib.MP4Item
	for _, it := range items {
		switch {
		case it.Unparsed:
			// An ilst child TagLib cannot parse (foreign-typed ©day, UTF-16 ©ART, nameless freeform) is still a value at that
			// location; keep it so provenance and the MediaInfo visibility judgement see it. Parsed items of the same key win.
			vals := rawAtomText(it.Raw)
			if len(vals) == 0 {
				continue
			}
			unparsed = append(unparsed, taglib.MP4Item{Key: it.Key, Values: vals})
		case it.Type == taglib.MP4TypeCover:
			for _, c := range it.Covers {
				f.Covers = append(f.Covers, Cover{Data: c.Data, MIME: coverMIME(c)})
			}
		case it.Key == "disk" || it.Key == "trkn":
			n, total := intPair(it.Values)
			if it.Key == "disk" {
				f.Disc, f.DiscTotal = n, total
			} else {
				f.Track, f.TrackTotal = n, total
			}
		case it.Type == taglib.MP4TypeText:
			tags.add(it.Key, it.Values...)
			for _, v := range it.Values {
				f.Items = append(f.Items, metadata.TagItem{Key: it.Key, Value: v})
			}
		}
	}
	for _, it := range unparsed {
		if _, _, ok := tags.get(it.Key); ok {
			continue
		}
		tags.add(it.Key, it.Values...)
		for _, v := range it.Values {
			f.Items = append(f.Items, metadata.TagItem{Key: it.Key, Value: v})
		}
	}
	mdhd, err := tf.MP4MediaLanguage()
	if err != nil {
		return tags, fmt.Errorf("mp4 media language: %w", err)
	}
	if mdhd = strings.TrimSpace(mdhd); mdhd != "" {
		tags.add("mdhd", mdhd)
	}
	if f.QTChapters, err = chapters(tf, taglib.ChapterQT, f.Properties.Length); err != nil {
		return tags, err
	}
	if f.NeroChapters, err = chapters(tf, taglib.ChapterNero, f.Properties.Length); err != nil {
		return tags, err
	}
	return tags, nil
}

// rawAtomText decodes the text of an unparsed ilst atom (whole atom bytes: size, type, children). Each "data" child yields one value:
// type 1 UTF-8, 2 UTF-16BE, 21/22 big-endian integers as decimal, anything else when it is valid UTF-8 (ISO 14496-12 box layout,
// Apple well-known data types).
func rawAtomText(raw []byte) []string {
	if len(raw) < 8 {
		return nil
	}
	var out []string
	for b := raw[8:]; len(b) >= 8; {
		size := int(binary.BigEndian.Uint32(b))
		if size < 8 || size > len(b) {
			break
		}
		if string(b[4:8]) == "data" && size >= 16 {
			typ := binary.BigEndian.Uint32(b[8:12]) & 0xffffff
			payload := b[16:size]
			switch {
			case typ == 1:
				out = append(out, strings.ToValidUTF8(string(payload), "\uFFFD"))
			case typ == 2 && len(payload)%2 == 0:
				u := make([]uint16, len(payload)/2)
				for i := range u {
					u[i] = binary.BigEndian.Uint16(payload[2*i:])
				}
				out = append(out, string(utf16.Decode(u)))
			case (typ == 21 || typ == 22) && len(payload) > 0 && len(payload) <= 8:
				var n uint64
				for _, c := range payload {
					n = n<<8 | uint64(c)
				}
				if typ == 21 {
					shift := 64 - 8*len(payload)
					out = append(out, strconv.FormatInt(int64(n<<shift)>>shift, 10))
				} else {
					out = append(out, strconv.FormatUint(n, 10))
				}
			case utf8.Valid(payload) && len(payload) > 0:
				out = append(out, string(payload))
			}
		}
		b = b[size:]
	}
	return out
}

// chapters reads one MP4 chapter list with End filled from the next start (the last ends at length, when known); nil when absent.
func chapters(tf tagFile, kind taglib.ChapterKind, length time.Duration) ([]metadata.Chapter, error) {
	chs, err := tf.MP4Chapters(kind)
	if err != nil {
		return nil, fmt.Errorf("mp4 %s chapters: %w", kind, err)
	}
	if len(chs) == 0 {
		return nil, nil
	}
	out := make([]metadata.Chapter, len(chs))
	for i, c := range chs {
		out[i] = metadata.Chapter{Title: c.Title, Start: c.Start}
		if i+1 < len(chs) {
			out[i].End = chs[i+1].Start
		} else if length > c.Start {
			out[i].End = length
		}
	}
	return out, nil
}

// coverMIME names a covr image by its data type, sniffing the bytes for untyped (0) or odd types.
func coverMIME(c taglib.MP4Cover) string {
	switch c.Format {
	case taglib.CoverJPEG:
		return "image/jpeg"
	case taglib.CoverPNG:
		return "image/png"
	}
	return http.DetectContentType(c.Data)
}

func readMPEG(f *File, tf tagFile) (rawTags, error) {
	var tags rawTags
	frames, err := tf.ID3v2Frames()
	if err != nil {
		return tags, fmt.Errorf("id3v2 frames: %w", err)
	}
	for _, fr := range frames {
		switch {
		case fr.ID == "APIC":
			if data := apicData(fr.Raw); data != nil {
				f.Covers = append(f.Covers, Cover{Data: data, MIME: http.DetectContentType(data)})
			}
		case fr.ID == "CHAP" || fr.ID == "CTOC":
			f.HasChapterFrames = true
		case fr.ID == "TRCK" || fr.ID == "TPOS":
			var n, total int
			if len(fr.Text) > 0 {
				n, total = slashPair(fr.Text[0])
			}
			if fr.ID == "TPOS" {
				f.Disc, f.DiscTotal = n, total
			} else {
				f.Track, f.TrackTotal = n, total
			}
		case fr.ID == "TXXX" || fr.ID == "COMM" || (strings.HasPrefix(fr.ID, "T") && fr.Raw == nil):
			key := fr.ID
			if fr.ID == "TXXX" {
				key = "TXXX:" + fr.Description
			}
			if fr.ID == "COMM" && fr.Description != "" {
				// a described COMM ("ID3v1 Comment", "iTunNORM") is not the description; keep it scannable under its own key
				key = "COMM:" + fr.Description
			}
			tags.add(key, fr.Text...)
			for _, v := range fr.Text {
				f.Items = append(f.Items, metadata.TagItem{Key: key, Value: v})
			}
		case strings.HasPrefix(fr.ID, "W"):
			// URL frames: only scanned for advertisements (TagLib's summary is the URL)
			for _, v := range fr.Text {
				f.Items = append(f.Items, metadata.TagItem{Key: fr.ID, Value: v})
			}
		}
	}
	return tags, nil
}

// apicData extracts the picture bytes from a rendered APIC frame (ID3v2.4 §4.14: encoding, MIME\0, type, description\0, data).
func apicData(raw []byte) []byte {
	const header = 10
	if len(raw) <= header {
		return nil
	}
	b := raw[header:]
	if len(b) < 2 {
		return nil
	}
	enc := b[0]
	i := 1
	for i < len(b) && b[i] != 0 { // MIME is Latin-1
		i++
	}
	i += 2 // NUL + picture type
	if i > len(b) {
		return nil
	}
	if enc == 1 || enc == 2 { // UTF-16 description ends with a 2-byte NUL on an even boundary
		for i+1 < len(b) && (b[i] != 0 || b[i+1] != 0) {
			i += 2
		}
		i += 2
	} else {
		for i < len(b) && b[i] != 0 {
			i++
		}
		i++
	}
	if i >= len(b) {
		return nil
	}
	return b[i:]
}

func readFLAC(f *File, tf tagFile) (rawTags, error) {
	var tags rawTags
	fields, err := tf.XiphFields()
	if err != nil {
		return tags, fmt.Errorf("xiph fields: %w", err)
	}
	for _, k := range sortedKeys(fields) {
		vals := fields[k]
		switch {
		case k == "METADATA_BLOCK_PICTURE" || k == "COVERART":
			continue
		case strings.HasPrefix(k, "CHAPTER"):
			f.HasChapterFrames = true
		case k == "TRACKNUMBER" && len(vals) > 0:
			f.Track, f.TrackTotal = slashPair(vals[0])
		case k == "DISCNUMBER" && len(vals) > 0:
			f.Disc, f.DiscTotal = slashPair(vals[0])
		case k == "TRACKTOTAL" && len(vals) > 0:
			f.TrackTotal, _ = slashPair(vals[0])
		case k == "DISCTOTAL" && len(vals) > 0:
			f.DiscTotal, _ = slashPair(vals[0])
		}
		tags.add(k, vals...)
		for _, v := range vals {
			f.Items = append(f.Items, metadata.TagItem{Key: k, Value: v})
		}
	}
	if len(f.Properties.Images) > 0 {
		// PICTURE blocks are not Vorbis fields; the File API has no reader for them, so use go-taglib's image helper
		for i := range f.Properties.Images {
			data, err := readImage(f.Path, i)
			if err != nil || len(data) == 0 {
				continue
			}
			f.Covers = append(f.Covers, Cover{Data: data, MIME: http.DetectContentType(data)})
		}
	}
	md5, err := tf.FLACMD5()
	if err != nil {
		return tags, fmt.Errorf("flac md5: %w", err)
	}
	f.FLACMD5 = hex.EncodeToString(md5[:])
	return tags, nil
}

// source is one candidate tag location of a field, in precedence order (the RULES location first).
type source struct {
	loc    string
	legacy bool // zentag v0.3 location: read as a last resort, reported as legacy_tags
	greedy bool // transform-only fallback
}

// fieldSources lists, per format, where each field may be found. The first entry is RULES §4's location (or the written optional
// location); later ones are non-RULES locations other tools use, which check reports as tag_location.
var fieldSources = map[string]map[string][]source{
	"M4B": {
		metadata.FieldAuthor:      {{loc: "©ART"}, {loc: "aART"}, {loc: freeform + "AUTHOR", legacy: true}},
		metadata.FieldTitle:       {{loc: "©nam"}, {loc: "©alb"}},
		metadata.FieldYear:        {{loc: "©day"}, {loc: freeform + "YEAR"}},
		metadata.FieldNarrator:    {{loc: "©wrt"}, {loc: "©nrt"}, {loc: freeform + "NARRATOR", legacy: true}},
		metadata.FieldSeries:      {{loc: freeform + "SERIES"}},
		metadata.FieldSeriesPart:  {{loc: freeform + "SERIES-PART"}},
		metadata.FieldLanguage:    {{loc: "mdhd"}, {loc: freeform + "LANGUAGE", legacy: true}},
		metadata.FieldISBN:        {{loc: freeform + "ISBN"}},
		metadata.FieldASIN:        {{loc: freeform + "ASIN"}, {loc: freeform + "AUDIBLE_ASIN", greedy: true}, {loc: "CDEK", greedy: true}},
		metadata.FieldPublisher:   {{loc: freeform + "PUBLISHER"}, {loc: "©pub"}},
		metadata.FieldDescription: {{loc: "desc"}, {loc: "ldes"}, {loc: "©des"}, {loc: "©cmt"}},
		metadata.FieldGenre:       {{loc: "©gen"}},
		metadata.FieldSubtitle:    {{loc: freeform + "SUBTITLE"}},
	},
	"MP3": {
		metadata.FieldAuthor:      {{loc: "TPE1"}, {loc: "TPE2"}, {loc: "TXXX:AUTHOR", legacy: true}},
		metadata.FieldTitle:       {{loc: "TIT2"}, {loc: "TALB"}},
		metadata.FieldYear:        {{loc: "TDRC"}, {loc: "TYER"}, {loc: "TXXX:YEAR"}},
		metadata.FieldNarrator:    {{loc: "TCOM"}, {loc: "TXXX:NARRATOR"}},
		metadata.FieldSeries:      {{loc: "TXXX:SERIES"}},
		metadata.FieldSeriesPart:  {{loc: "TXXX:SERIES-PART"}},
		metadata.FieldLanguage:    {{loc: "TLAN"}, {loc: "TXXX:LANGUAGE", legacy: true}},
		metadata.FieldISBN:        {{loc: "TXXX:ISBN"}},
		metadata.FieldASIN:        {{loc: "TXXX:ASIN"}, {loc: "TXXX:AUDIBLE_ASIN", greedy: true}},
		metadata.FieldPublisher:   {{loc: "TPUB"}, {loc: "TXXX:PUBLISHER", legacy: true}},
		metadata.FieldDescription: {{loc: "COMM"}, {loc: "TXXX:DESCRIPTION"}},
		metadata.FieldGenre:       {{loc: "TCON"}},
		metadata.FieldSubtitle:    {{loc: "TIT3"}},
	},
	"FLAC": {
		metadata.FieldAuthor:      {{loc: "AUTHOR"}, {loc: "ARTIST"}},
		metadata.FieldTitle:       {{loc: "TITLE"}, {loc: "ALBUM"}},
		metadata.FieldYear:        {{loc: "YEAR"}, {loc: "DATE"}},
		metadata.FieldNarrator:    {{loc: "NARRATOR"}, {loc: "COMPOSER"}, {loc: "PERFORMER"}},
		metadata.FieldSeries:      {{loc: "SERIES"}},
		metadata.FieldSeriesPart:  {{loc: "SERIES-PART"}},
		metadata.FieldLanguage:    {{loc: "LANGUAGE"}},
		metadata.FieldISBN:        {{loc: "ISBN"}},
		metadata.FieldASIN:        {{loc: "ASIN"}, {loc: "AUDIBLE_ASIN", greedy: true}},
		metadata.FieldPublisher:   {{loc: "PUBLISHER"}, {loc: "ORGANIZATION"}, {loc: "LABEL"}},
		metadata.FieldDescription: {{loc: "DESCRIPTION"}, {loc: "COMMENT"}},
		metadata.FieldGenre:       {{loc: "GENRE"}},
		metadata.FieldSubtitle:    {{loc: "SUBTITLE"}},
	},
}

// zentagKeys are the ZENTAG version tag locations.
var zentagKeys = map[string]string{"M4B": freeform + "ZENTAG", "MP3": "TXXX:ZENTAG", "FLAC": "ZENTAG"}

// SourcesFor returns the candidate locations of field in format, RULES location first (for reports and tests).
func SourcesFor(format, field string) []string {
	var out []string
	for _, s := range fieldSources[format][field] {
		out = append(out, s.loc)
	}
	return out
}

// lookup returns the first location of field holding a non-blank value.
func (r *rawTags) lookup(format, field string, opts Options) ([]string, metadata.FieldSource, bool) {
	for _, s := range fieldSources[format][field] {
		if s.greedy && !opts.Greedy {
			continue
		}
		key, vals, ok := r.get(s.loc)
		if !ok {
			continue
		}
		var nonBlank []string
		for _, v := range vals {
			if strings.TrimSpace(v) != "" {
				nonBlank = append(nonBlank, v)
			}
		}
		if len(nonBlank) == 0 {
			continue
		}
		return nonBlank, metadata.FieldSource{Location: key, Legacy: s.legacy, Raw: nonBlank}, true
	}
	return nil, metadata.FieldSource{}, false
}

// multiValue are RULES §4 "Multiple: Yes" fields; their stored strings use the ';' / '\;' / '\\' grammar.
var multiValue = map[string]bool{
	metadata.FieldAuthor: true, metadata.FieldNarrator: true, metadata.FieldPublisher: true, metadata.FieldGenre: true,
	metadata.FieldSeries: true, metadata.FieldSeriesPart: true,
}

// mapFields fills the metadata fields from tags.
func (f *File) mapFields(tags rawTags, opts Options) {
	str := func(field string) string {
		vals, src, ok := tags.lookup(f.Format, field, opts)
		if !ok {
			return ""
		}
		f.Provenance[field] = src
		return strings.TrimSpace(vals[0])
	}
	list := func(field string) []string {
		vals, src, ok := tags.lookup(f.Format, field, opts)
		if !ok {
			return nil
		}
		f.Provenance[field] = src
		var out []string
		for _, v := range vals {
			for _, s := range metadata.SplitTags(v) {
				if s = strings.TrimSpace(s); s != "" {
					out = append(out, s)
				}
			}
		}
		return out
	}

	f.Author = list(metadata.FieldAuthor)
	f.Narrator = list(metadata.FieldNarrator)
	f.Publisher = list(metadata.FieldPublisher)
	f.Genre = list(metadata.FieldGenre)
	f.Title = str(metadata.FieldTitle)
	f.Subtitle = str(metadata.FieldSubtitle)
	f.Description = str(metadata.FieldDescription)
	f.ISBN = str(metadata.FieldISBN)
	f.ASIN = str(metadata.FieldASIN)
	if y := str(metadata.FieldYear); y != "" {
		f.Year = mediainfo.ParseYear(y)
	}
	f.mapLanguage(tags, opts)

	names := list(metadata.FieldSeries)
	parts := list(metadata.FieldSeriesPart)
	for i, name := range names {
		part := ""
		if i < len(parts) {
			part = parts[i]
		}
		f.Series = append(f.Series, metadata.SeriesEntry{Name: name, Part: part})
	}
	for i := len(names); i < len(parts); i++ {
		// a part without a name: required_tags reports it
		f.Series = append(f.Series, metadata.SeriesEntry{Part: parts[i]})
	}
	if _, vals, ok := tags.get(zentagKeys[f.Format]); ok && len(vals) > 0 {
		f.ZentagVersion = strings.TrimSpace(vals[0])
	}
}

// mapLanguage resolves the language: an "und" or empty mdhd counts as missing, so a legacy freeform is tried next; the
// provenance keeps the stored form, so check can still say "mdhd is und" when nothing else exists.
func (f *File) mapLanguage(tags rawTags, opts Options) {
	var undSource *metadata.FieldSource
	for _, s := range fieldSources[f.Format][metadata.FieldLanguage] {
		key, vals, ok := tags.get(s.loc)
		if !ok || len(vals) == 0 || strings.TrimSpace(vals[0]) == "" {
			continue
		}
		raw := strings.TrimSpace(vals[0])
		src := metadata.FieldSource{Location: key, Legacy: s.legacy, Raw: vals}
		if strings.EqualFold(raw, lang.Undetermined) {
			if undSource == nil {
				undSource = &src
			}
			continue
		}
		f.Provenance[metadata.FieldLanguage] = src
		if code, ok := lang.Normalize(raw); ok {
			f.Language = code
		} else {
			f.Language = raw // CheckLanguage reports it as invalid
		}
		return
	}
	if undSource != nil {
		f.Provenance[metadata.FieldLanguage] = *undSource
	}
}

// intPair reads trkn/disk values [n, total].
func intPair(vals []string) (int, int) {
	var n, total int
	if len(vals) > 0 {
		fmt.Sscan(vals[0], &n)
	}
	if len(vals) > 1 {
		fmt.Sscan(vals[1], &total)
	}
	return n, total
}

// slashPair reads "n/total" (TRCK, TPOS, TRACKNUMBER).
func slashPair(s string) (int, int) {
	a, b, _ := strings.Cut(strings.TrimSpace(s), "/")
	var n, total int
	fmt.Sscan(strings.TrimSpace(a), &n)
	fmt.Sscan(strings.TrimSpace(b), &total)
	return n, total
}

func sortedKeys(m map[string][]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys) // Vorbis field order is not preserved by the map; keep Items stable
	return keys
}
