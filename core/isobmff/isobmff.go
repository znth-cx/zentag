// Package isobmff is a read-only ISO-BMFF / QuickTime atom walker used to decide whether TagLib may edit an
// MP4 in place (Preflight), to check a written file (Integrity) and to hash audio samples (AudioSampleDigest).
//
// It reads the box headers of the whole file, the payload of moov/moof/meta-style containers, and the QuickTime chapter text samples, but never the
// payload of an mdat, so a 4 GiB file walks in milliseconds. Box layouts follow ISO/IEC 14496-12:2020.
package isobmff

import "fmt"

// Box is one atom of the tree. Type holds the four raw bytes (for example "\xa9nam"), and Path joins the types
// from the root ("/moov/trak/mdia/mdhd").
type Box struct {
	Type      string
	Path      string
	Offset    int64
	Size      int64
	Header    int64  // header bytes: 8, 16 with largesize, +16 for uuid
	SizeField uint32 // the raw 32-bit size field: 0 means "to the end of the parent", 1 means largesize
	FullBox   bool   // meta only: true when the box carries the ISO full-box version/flags word
	Depth     int
	Parent    *Box
	Children  []*Box
}

// End is the offset just past the box.
func (b *Box) End() int64 { return b.Offset + b.Size }

// PayloadOffset is the offset of the first byte after the header.
func (b *Box) PayloadOffset() int64 { return b.Offset + b.Header }

// Ftyp is the decoded file type box.
type Ftyp struct {
	Major      string
	Minor      uint32
	Compatible []string
}

// Mvhd is the decoded movie header (v0 or v1).
type Mvhd struct {
	Version     uint8
	Timescale   uint32
	Duration    uint64
	NextTrackID uint32
}

// Tkhd is the decoded track header. Flags bit 0x1 is "enabled"; a QT chapter track is normally disabled.
type Tkhd struct {
	Version  uint8
	Flags    uint32
	TrackID  uint32
	Duration uint64
}

// Enabled reports the track_enabled flag (ISO 14496-12 8.3.2.3).
func (t *Tkhd) Enabled() bool { return t.Flags&1 != 0 }

// Mdhd is the decoded media header. Language is "" when the packed value is a Macintosh language code
// (< 0x400).
type Mdhd struct {
	Version    uint8
	Timescale  uint32
	Duration   uint64
	LangRaw    uint16
	Language   string
	LangOffset int64 // absolute file offset of the 16-bit language field
}

// SttsEntry is one time-to-sample run.
type SttsEntry struct{ Count, Delta uint32 }

// StscEntry is one sample-to-chunk run.
type StscEntry struct{ FirstChunk, SamplesPerChunk, DescIndex uint32 }

// Ref is one track reference (a child of tref), for example chap -> [2].
type Ref struct {
	Type string
	IDs  []uint32
	Tref int // index of the tref box it came from, for tracks with several
}

// Chunk is the byte extent of one stco/co64 chunk.
type Chunk struct {
	Offset      int64
	Size        int64
	FirstSample int64
	InMdat      bool // lies entirely inside the payload of a top-level mdat
}

// TextSample is one decoded QuickTime chapter (text/sbtl) sample.
type TextSample struct {
	Title    string // decoded title (UTF-8, or UTF-16 when the text starts with a BOM)
	Raw      []byte // the title bytes as stored, BOM included
	Len      uint16 // the 16-bit length prefix
	Enc      string // "utf-8" or "utf-16"
	Trailer  []byte // bytes after the text (normally an encd atom)
	HasEncd  bool
	Encd     uint32 // encd payload; 0x100 means UTF-8
	HasStart bool
	Start    uint64 // in media timescale units
	StartMs  float64
}

// Run is one trun of a movie fragment, resolved to absolute file offsets.
type Run struct {
	Offset    int64
	Count     int64
	ConstSize uint32   // every sample's size when Sizes is nil
	Sizes     []uint32 // per-sample sizes when the trun carries them
	Bytes     int64
}

// Track is one moov/trak with its decoded headers and sample tables.
type Track struct {
	Index        int // position among moov/trak boxes
	Box          *Box
	Tkhd         *Tkhd
	Mdhd         *Mdhd
	Handler      string // hdlr handler_type of mdia/hdlr ("soun", "text", "vide", ...); "" when absent
	HandlerName  string
	HasHandler   bool
	SampleEntry  string // first stsd entry 4cc ("mp4a", "ec-3", "text", ...)
	SampleRate   uint32 // audio sample entries only (integer part of the 16.16 field)
	Channels     uint16
	Stts         []SttsEntry
	Stsc         []StscEntry
	SampleCount  uint32
	HasSizes     bool   // an stsz or stz2 was found
	SizeTable    string // "stsz" or "stz2"
	ChunkTable   string // "stco" or "co64"; "" when absent
	ChunkOffsets []uint64
	Refs         []Ref // every child of every tref box, in file order
	Trefs        int   // number of tref boxes
	Chunks       []Chunk
	HasChunks    bool  // stco/co64, stsz/stz2 and stsc were all present
	Covered      int64 // samples covered by the chunk table
	Chapters     []TextSample
	Runs         []Run // samples added by movie fragments, in file order
	sizes        sampleSizes
}

// TrackID returns the tkhd track_ID, or 0 when there is no tkhd.
func (t *Track) TrackID() uint32 {
	if t.Tkhd == nil {
		return 0
	}
	return t.Tkhd.TrackID
}

// Language returns the mdhd language code, or "" when unknown.
func (t *Track) Language() string {
	if t.Mdhd == nil {
		return ""
	}
	return t.Mdhd.Language
}

// IsAudio reports a sound track.
func (t *Track) IsAudio() bool { return t.Handler == "soun" }

// IsText reports a QuickTime text or subtitle track (the kinds used for chapters).
func (t *Track) IsText() bool { return t.Handler == "text" || t.Handler == "sbtl" }

// ChapterIDs returns the track ids of every tref/chap reference.
func (t *Track) ChapterIDs() []uint32 {
	var ids []uint32
	for _, r := range t.Refs {
		if r.Type == "chap" {
			ids = append(ids, r.IDs...)
		}
	}
	return ids
}

// Dolby reports Dolby sample entries, which must not go through an ffmpeg remux (trac #9996).
func (t *Track) Dolby() bool {
	switch t.SampleEntry {
	case "ec-3", "ac-3", "mlpa", "ac-4":
		return true
	}
	return false
}

// Encrypted reports DRM-protected sample entries (FairPlay drms, Audible aavd, CENC enca/encv), which zentag rejects.
func (t *Track) Encrypted() bool {
	switch t.SampleEntry {
	case "drms", "drmi", "aavd", "enca", "encv":
		return true
	}
	return false
}

// Data is one data child of an ilst item.
type Data struct {
	Type        uint32 // well-known type: 1 UTF-8, 2 UTF-16, 13 JPEG, 14 PNG, 21 BE signed int, 0 implicit
	TypeVersion uint8
	Locale      uint32
	HasLocale   bool
	Payload     []byte
	SHA256      [32]byte
}

// Item is one ilst child.
type Item struct {
	Name        string // raw 4 bytes; for an mdta ilst this is the 1-based key index
	Box         *Box
	ILST        string // path of the containing ilst
	SHA256      [32]byte
	Mean        string
	HasMean     bool
	FreeName    string
	FreeNameRaw []byte
	HasFreeName bool
	Data        []Data
	Raw         bool     // no child atoms could be parsed
	Other       []string // child types other than data/mean/name
}

// Key returns "----:mean:name" for freeform items ("None" for a missing part) and the atom name otherwise.
func (it *Item) Key() string {
	if it.Name != "----" {
		return it.Name
	}
	mean, name := "None", "None"
	if it.HasMean {
		mean = it.Mean
	}
	if it.HasFreeName {
		name = it.FreeName
	}
	return "----:" + mean + ":" + name
}

// Meta is one meta box with its handler.
type Meta struct {
	Box        *Box
	Handler    string // hdlr handler_type of the meta's hdlr child ("mdir", "mdta", ...); "" when absent
	HasHandler bool
	HasKeys    bool
	HasIlst    bool
}

// Key is one entry of a keys (mdta) table.
type Key struct {
	Namespace string
	Name      string
}

// Keys is one keys box.
type Keys struct {
	Path string
	Keys []Key
}

// NeroChapter is one chpl entry.
type NeroChapter struct {
	Start100ns uint64
	StartMs    float64
	Title      []byte
}

// Chpl is one Nero chapter list. Count is the declared count; Chapters may hold fewer when truncated.
type Chpl struct {
	Path     string
	Version  uint8
	Count    int
	Chapters []NeroChapter
}

// WalkError is one structural problem found while walking.
type WalkError struct {
	Msg   string
	At    int64 // offset of the offending box, chunk or table
	Path  string
	Type  string
	Size  int64
	Track int64 // chunk errors: the tkhd track id, -1 when the trak has no tkhd
}

func (e WalkError) String() string {
	if e.Path != "" {
		return fmt.Sprintf("%s at %d (%s)", e.Msg, e.At, e.Path)
	}
	return fmt.Sprintf("%s at %d", e.Msg, e.At)
}

// File is the decoded structure of one MP4 file.
type File struct {
	Path   string
	Size   int64
	Top    []*Box // top-level boxes in file order
	Boxes  []*Box // every box in walk (pre-)order
	Ftyp   *Ftyp
	Mvhd   *Mvhd
	Mdats  []*Box // top-level mdat boxes
	Tracks []*Track
	Metas  []*Meta
	Items  []*Item // children of every ilst, in file order
	Keys   []Keys
	Chpl   []Chpl
	ILSTs  int

	HasMoof bool
	HasMfra bool
	HasMvex bool
	HasSidx bool

	Errors []WalkError
}

// Fragmented reports movie fragments (moof or mfra present).
func (f *File) Fragmented() bool { return f.HasMoof || f.HasMfra }

// Moov returns the first top-level moov, or nil.
func (f *File) Moov() *Box {
	for _, b := range f.Top {
		if b.Type == "moov" {
			return b
		}
	}
	return nil
}

// FirstAudio returns the index in Tracks of the first sound track, or -1. RULES' language and the audio
// digest both refer to this track.
func (f *File) FirstAudio() int {
	for i, t := range f.Tracks {
		if t.IsAudio() {
			return i
		}
	}
	return -1
}

// TrackByID returns the track with the given tkhd id, or nil.
func (f *File) TrackByID(id uint32) *Track {
	for _, t := range f.Tracks {
		if t.Tkhd != nil && t.Tkhd.TrackID == id {
			return t
		}
	}
	return nil
}

// ChapterTracks returns the distinct text/sbtl tracks referenced by a tref/chap of any track, in Tracks order.
func (f *File) ChapterTracks() []*Track {
	ref := map[uint32]bool{}
	for _, t := range f.Tracks {
		for _, id := range t.ChapterIDs() {
			ref[id] = true
		}
	}
	var out []*Track
	for _, t := range f.Tracks {
		if t.IsText() && t.Tkhd != nil && ref[t.Tkhd.TrackID] {
			out = append(out, t)
		}
	}
	return out
}

// MoovILST is the path of the movie-level iTunes item list, the only one players and MediaInfo read.
const MoovILST = "/moov/udta/meta/ilst"

// MoovItems returns the items of the movie-level ilst (Items also holds trak-level and other ilsts).
func (f *File) MoovItems() []*Item {
	var out []*Item
	for _, it := range f.Items {
		if it.ILST == MoovILST {
			out = append(out, it)
		}
	}
	return out
}

// ItemsNamed returns the movie-level items with the given atom name (raw 4 bytes, e.g. "\xa9nam") or
// freeform key ("----:com.apple.iTunes:SERIES").
func (f *File) ItemsNamed(name string) []*Item {
	var out []*Item
	for _, it := range f.MoovItems() {
		if it.Name == name || it.Key() == name {
			out = append(out, it)
		}
	}
	return out
}

// DRM reports any encrypted sample entry.
func (f *File) DRM() bool {
	for _, t := range f.Tracks {
		if t.Encrypted() {
			return true
		}
	}
	return false
}
