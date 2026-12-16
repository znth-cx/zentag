// Package metadata defines the canonical Metadata struct: one audiobook item, consumed by every downstream package.
//
// JSON: existing fields have no struct tags, so sessions use the Go field names as keys. Every field added
// since session v1 uses the same Go-name key with omitempty, so v1 sessions still load and old readers
// ignore the new keys.
package metadata

import "time"

// MetadataOrigin identifies which source produced a Metadata object during gather/merge.
type MetadataOrigin string

const (
	OriginUserArgs     MetadataOrigin = "user_args"
	OriginAudnexus     MetadataOrigin = "audnexus"
	OriginFileMetadata MetadataOrigin = "file_metadata"
	// OriginSession tags metadata restored from a saved session file; ranks below user args, above audnexus in Merge's precedence.
	OriginSession MetadataOrigin = "session"
)

// ReleaseSource is RULES.md §3's naming "Source" field.
type ReleaseSource string

const (
	ReleaseSourceWEB      ReleaseSource = "WEB"
	ReleaseSourceCD       ReleaseSource = "CD"
	ReleaseSourceVinyl    ReleaseSource = "VINYL"
	ReleaseSourceCassette ReleaseSource = "CASSETTE"
)

// SeriesEntry pairs a series name with a part number; Part is a string since parts can be non-integer (e.g. "1.5").
type SeriesEntry struct {
	Name string
	Part string
}

// Chapter is a single chapter marker within one Track's timeline.
type Chapter struct {
	Title string
	Start time.Duration
	End   time.Duration
}

// ChapterSource says which chapter mechanism a chapter list came from; RULES §9 requires QuickTime chapters in M4B.
type ChapterSource string

const (
	ChapterSourceQT       ChapterSource = "qt"       // QuickTime text track referenced by tref/chap
	ChapterSourceNero     ChapterSource = "nero"     // moov/udta/chpl
	ChapterSourceAudnexus ChapterSource = "audnexus" // fetched from audnexus, not read from the file
	ChapterSourceUser     ChapterSource = "user"     // entered or edited by the user
	ChapterSourceFile     ChapterSource = "file"     // read from the file by a reader that cannot tell QT from Nero (ffprobe), or MP3/FLAC chapters
)

// DiscLayout is one of the accepted disc-release layouts.
type DiscLayout string

const (
	DiscLayoutNone  DiscLayout = ""      // not a disc release
	DiscLayoutDirs  DiscLayout = "dirs"  // multi-file MP3/FLAC in "Disc N/" subdirectories
	DiscLayoutFiles DiscLayout = "files" // one "Disc N.m4b" per disc in the item root
)

// Track is one file's technical facts and chapter timeline. Container/Codec are RULES.md §3 tokens, not raw mediainfo Format strings; see mediainfo.NormalizeAudioFormat.
type Track struct {
	Path       string
	PartNumber int // multi-file items only; parsed from filename; numbering restarts per disc
	Container  string
	Codec      string
	Bitrate    int // kbps, as probed for this track
	Chapters   []Chapter

	// Disc is the 1-based disc number for disc releases; 0 = not a disc release.
	Disc int `json:",omitempty"`
	// DurationMs is the audio duration in milliseconds; 0 = unknown. Weights the average bitrate.
	DurationMs int64 `json:",omitempty"`
	// AudioBytes is the audio stream size in bytes (sample data only, no tags/headers); 0 = unknown.
	AudioBytes int64 `json:",omitempty"`
	// Atmos is MediaInfo's Dolby Atmos finding (E-AC-3 JOC, TrueHD Atmos); nil = not probed (a session saved before it existed).
	Atmos *bool `json:",omitempty"`

	// ChapterSource is where Chapters came from; "" = unknown (a reader that does not report it, or session v1).
	ChapterSource ChapterSource `json:",omitempty"`
	// ChapterKinds lists the chapter mechanisms present in the file (qt, nero); nil = the reader did not report kinds.
	ChapterKinds []ChapterSource `json:",omitempty"`
	// NeroChapters is the M4B chpl list when read separately from the QT list in Chapters; nil = absent or not read.
	NeroChapters []Chapter `json:",omitempty"`

	// FLACMD5 is the STREAMINFO MD5 signature as lowercase hex (32 zeros = unset per the FLAC spec); "" = not read.
	FLACMD5 string `json:",omitempty"`
	// FLACMD5Match is the --deep decode result: true = decoded audio matches FLACMD5, false = mismatch; nil = not verified.
	FLACMD5Match *bool `json:",omitempty"`
}

// MaxYear bounds Year at parse and write sites; keeps int32 tag atoms safe.
const MaxYear = 9999

// Provenance keys: RULES §4 field names (lower case), used as Metadata.Provenance map keys.
const (
	FieldAuthor      = "author"
	FieldTitle       = "title"
	FieldYear        = "year"
	FieldNarrator    = "narrator"
	FieldSeries      = "series"
	FieldSeriesPart  = "series-part"
	FieldLanguage    = "language"
	FieldISBN        = "isbn"
	FieldASIN        = "asin"
	FieldPublisher   = "publisher"
	FieldDescription = "description"
	FieldGenre       = "genre"
	FieldSubtitle    = "subtitle"
	FieldCover       = "cover"
)

// FieldSource records where the tag reader found one field, so check can judge RULES §4 location, visibility and raw escaping.
type FieldSource struct {
	// Location is the tag key that supplied the value: "©ART", "----:com.apple.iTunes:SERIES", "mdhd", "covr" (M4B);
	// "TPE1", "TXXX:SERIES" (MP3); "AUTHOR" (FLAC, upper case); "mediainfo:<key>" for a MediaInfo-only fallback.
	Location string `json:",omitempty"`
	// Legacy is true when the value came from a zentag v0.3 freeform (AUTHOR/NARRATOR/LANGUAGE, TXXX:AUTHOR, ...) or another last-resort fallback.
	Legacy bool `json:",omitempty"`
	// Raw holds the value exactly as stored, RULES escapes undecoded: one entry per MP4 data child, ID3 NUL-separated value or repeated Vorbis field.
	// len(Raw) > 1 is the multi_value_atoms defect; Raw[0] is the raw multi-value string checked by tag_separator_format.
	Raw []string `json:",omitempty"`
	// Visible reports whether MediaInfo shows the field at its RULES §4 key; nil = not judged.
	Visible *bool `json:",omitempty"`
	// Shown is MediaInfo's value when it joined Raw with another item's value ("Raw / other"); then Visible is false.
	Shown string `json:",omitempty"`
}

// TagItem is one raw text tag item found in a file (any key, RULES or not), for scans such as legacy_tags, lossy_transcode and the tone PART hint.
type TagItem struct {
	Key   string // same spelling as FieldSource.Location
	Value string
}

// AudnexusInfo holds audnexus facts used only for advisory checks and suggestions; never written to tags as-is.
type AudnexusInfo struct {
	Chapters         []Chapter `json:",omitempty"` // full chapter list with timing
	ChaptersAccurate bool      `json:",omitempty"` // audnexus isAccurate flag
	RuntimeMs        int64     `json:",omitempty"` // runtimeLengthMs
	BrandIntroMs     int64     `json:",omitempty"` // brandIntroDurationMs
	BrandOutroMs     int64     `json:",omitempty"` // brandOutroDurationMs
	ReleaseYear      int       `json:",omitempty"` // year of releaseDate
	ISBN             string    `json:",omitempty"` // audnexus isbn; may be the print edition's (RULES §2)
	Edition          string    `json:",omitempty"` // suggested Edition from literatureType/formatType, e.g. "Abridged"
}

// Metadata is the canonical model for one audiobook item (single file or multi-file directory).
type Metadata struct {
	OriginalPath   string
	MetadataOrigin MetadataOrigin

	Author      []string // index 0 = primary; artist tag values fold in here at gather time
	Title       string
	Subtitle    string
	Publisher   []string // index 0 = primary
	Year        int      // 0 = unset
	Narrator    []string // index 0 = primary; composer tag values fold in here at gather time
	Description string
	Genre       []string // index 0 = primary
	Series      []SeriesEntry
	Language    string // ISO-639-3 code, e.g. "eng"
	ISBN        string
	ASIN        string

	CoverImage []byte
	CoverMIME  string

	Edition string // e.g. "Abridged", "Full-Cast", "GraphicAudio", "UK"; "" = base edition
	Source  ReleaseSource

	Tracks []Track

	// AudnexusChapterCount: audnexus's chapter count for this ASIN (0 = not looked up, or no data). Set only by the audnexus source; compared by ruleset.CheckAudnexusChapters as an advisory check.
	AudnexusChapterCount int

	// Discs is the total disc count of a disc release; 0 = not a disc release.
	Discs int `json:",omitempty"`
	// DiscLayout is the disc layout the input uses; transform preserves it.
	DiscLayout DiscLayout `json:",omitempty"`

	// Provenance maps a Field* key to where the reader found it; nil = provenance unknown (MediaInfo-only reader, session v1, user args).
	Provenance map[string]FieldSource `json:",omitempty"`
	// FileTags lists every raw text item of the first audio file; nil = not read.
	FileTags []TagItem `json:",omitempty"`
	// CoverCount is the number of embedded cover images found in the first file; 0 = none or not counted.
	CoverCount int `json:",omitempty"`

	// Audnexus holds audnexus-only facts (chapters, runtime, release year); nil = not looked up.
	Audnexus *AudnexusInfo `json:",omitempty"`
}

// AverageBitrate returns the duration-weighted average audio bitrate in kbps: Σ bytes × 8 / Σ duration, rounded.
// Tracks lacking DurationMs/AudioBytes fall back to their probed Bitrate, weighted by duration when known, else equally.
func AverageBitrate(tracks []Track) int {
	if len(tracks) == 0 {
		return 0
	}
	exact := true
	for _, tr := range tracks {
		if tr.DurationMs <= 0 || tr.AudioBytes <= 0 {
			exact = false
			break
		}
	}
	if exact {
		var bits, ms float64
		for _, tr := range tracks {
			bits += float64(tr.AudioBytes) * 8
			ms += float64(tr.DurationMs)
		}
		// bits per ms == kbit per s
		return int(bits/ms + 0.5)
	}

	var weighted, weight float64
	for _, tr := range tracks {
		if tr.Bitrate <= 0 {
			continue
		}
		w := float64(tr.DurationMs)
		if w <= 0 {
			w = 1
		}
		weighted += float64(tr.Bitrate) * w
		weight += w
	}
	if weight == 0 {
		return 0
	}
	return int(weighted/weight + 0.5)
}

// TotalDurationMs sums DurationMs over tracks; 0 if any track's duration is unknown.
func TotalDurationMs(tracks []Track) int64 {
	var total int64
	for _, tr := range tracks {
		if tr.DurationMs <= 0 {
			return 0
		}
		total += tr.DurationMs
	}
	return total
}
