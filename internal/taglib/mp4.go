package taglib

import (
	endian "encoding/binary"
	"fmt"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

// MP4ItemType is TagLib's MP4::Item::Type; values match it.
type MP4ItemType uint8

const (
	MP4TypeVoid     MP4ItemType = 0
	MP4TypeBool     MP4ItemType = 1
	MP4TypeInt      MP4ItemType = 2
	MP4TypeIntPair  MP4ItemType = 3
	MP4TypeByte     MP4ItemType = 4
	MP4TypeUInt     MP4ItemType = 5
	MP4TypeLongLong MP4ItemType = 6
	MP4TypeText     MP4ItemType = 7 // StringList
	MP4TypeBinary   MP4ItemType = 8 // ByteVectorList
	MP4TypeCover    MP4ItemType = 9 // CoverArtList
	MP4TypeStem     MP4ItemType = 10
)

// CoverFormat is the covr data type (ISO/Apple well-known types).
type CoverFormat int

const (
	CoverUnknown CoverFormat = 0
	CoverGIF     CoverFormat = 12
	CoverJPEG    CoverFormat = 13
	CoverPNG     CoverFormat = 14
	CoverBMP     CoverFormat = 27
)

// MP4Cover is one image in a covr item.
type MP4Cover struct {
	Format CoverFormat
	Data   []byte
}

// MP4Item is one ilst item.
//
// Key is the atom name ("©nam", "covr") or "----:<mean>:<name>" for freeforms
// ("----:com.apple.iTunes:SERIES"). TagLib renders an item by its key, so Type must suit the key:
// text for ©-atoms and freeforms, IntPair for trkn/disk, Cover for covr, Binary only for freeforms.
// Values holds text values, or decimal integers for the integer types (Bool is "1"/"0", IntPair is
// [number, total]). DataType is the atom data type when reading; when writing, 0 keeps TagLib's
// default. Unparsed items are ilst children TagLib could not parse (foreign-typed, nameless
// freeforms, NUL names); Raw holds their whole atom.
type MP4Item struct {
	Key      string
	Type     MP4ItemType
	DataType int
	Values   []string
	Data     [][]byte
	Covers   []MP4Cover
	Raw      []byte
	Unparsed bool
}

// ChapterKind selects the MP4 chapter format.
type ChapterKind int

const (
	ChapterQT   ChapterKind = 0 // QuickTime text track referenced by tref/chap (RULES §9)
	ChapterNero ChapterKind = 1 // moov/udta/chpl
)

func (k ChapterKind) String() string {
	if k == ChapterNero {
		return "nero"
	}
	return "qt"
}

// Chapter is one chapter mark; TagLib keeps millisecond precision.
type Chapter struct {
	Title string
	Start time.Duration
}

// maxNeroChapters and maxNeroTitle are chpl's limits: a u8 count and a u8 title length.
const (
	maxNeroChapters = 255
	maxNeroTitle    = 255
)

// MP4Track describes one trak.
type MP4Track struct {
	ID          uint32
	Handler     string   // hdlr handler_type: "soun", "text", "vide", ...
	SampleEntry string   // first stsd entry: "mp4a", "ec-3", "alac", "text", ...
	ChunkTable  string   // "stco", "co64" or "" when absent
	ChapterRefs []uint32 // tref/chap track ids
}

// MP4Structure is what the M4B preflight needs to decide whether TagLib may edit the file.
type MP4Structure struct {
	Fragmented      bool // moof at root or mvex in moov
	HasMdta         bool // a meta with an mdta handler or keys box
	MoovBeforeMdat  bool // faststart layout, so a growing moov shifts chunk offsets
	HasIlst         bool
	HasNeroChapters bool
	Tracks          []MP4Track
}

// MP4Items returns every ilst item, including the ones TagLib could not parse (Unparsed).
func (f *File) MP4Items() ([]MP4Item, error) {
	var items []MP4Item
	err := f.do("mp4 items", func() error {
		if err := f.needKind("mp4 items", KindMP4); err != nil {
			return err
		}
		rs, err := f.buffer("mp4 items", "zt_mp4_items")
		if err != nil {
			return err
		}
		items, err = decodeItems(rs)
		return err
	})
	return items, err
}

// MP4ItemAtoms returns, per item key, the whole ilst atom TagLib's save writes for that item (an
// unparsed item's own bytes, otherwise TagLib's rendering of it). Writing those back as Raw items
// keeps an item byte for byte, also on another file: a remux drops every item.
func (f *File) MP4ItemAtoms() (map[string][]byte, error) {
	out := map[string][]byte{}
	err := f.do("mp4 item atoms", func() error {
		if err := f.needKind("mp4 item atoms", KindMP4); err != nil {
			return err
		}
		rs, err := f.buffer("mp4 item atoms", "zt_mp4_item_atoms")
		if err != nil {
			return err
		}
		items, err := decodeItems(rs)
		if err != nil {
			return err
		}
		for _, it := range items {
			out[it.Key] = it.Raw
		}
		return nil
	})
	return out, err
}

func decodeItems(rs []record) ([]MP4Item, error) {
	items := []MP4Item{}
	for _, r := range rs {
		if r.typ != tItem {
			continue
		}
		fs, err := decodeTLV(r.data)
		if err != nil {
			return nil, err
		}
		var it MP4Item
		for _, x := range fs {
			switch x.typ {
			case tKey:
				it.Key = x.text()
			case tType, tDataType, tInt:
				v, err := x.int()
				if err != nil {
					return nil, err
				}
				switch x.typ {
				case tType:
					it.Type = MP4ItemType(v)
				case tDataType:
					it.DataType = int(v)
				case tInt:
					it.Values = append(it.Values, strconv.FormatInt(v, 10))
				}
			case tText:
				it.Values = append(it.Values, x.text())
			case tBytes:
				it.Data = append(it.Data, x.bytes())
			case tCover:
				c, err := decodeCover(x.data)
				if err != nil {
					return nil, err
				}
				it.Covers = append(it.Covers, c)
			case tRaw:
				it.Raw = x.bytes()
			case tUnparsed:
				it.Unparsed = true
			}
		}
		items = append(items, it)
	}
	return items, nil
}

func decodeCover(b []byte) (MP4Cover, error) {
	rs, err := decodeTLV(b)
	if err != nil {
		return MP4Cover{}, err
	}
	var c MP4Cover
	for _, r := range rs {
		switch r.typ {
		case tDataType:
			v, err := r.int()
			if err != nil {
				return MP4Cover{}, err
			}
			c.Format = CoverFormat(v)
		case tBytes:
			c.Data = r.bytes()
		}
	}
	return c, nil
}

// MP4ReplaceItems replaces the whole ilst item set with items on the next Save. Text is sanitised
// and empty values are dropped, as are text items left with none. An item with Raw set
// is written back as that atom, byte for byte (see MP4ItemAtoms). Nothing changes when any item is
// invalid.
func (f *File) MP4ReplaceItems(items []MP4Item) error {
	return f.do("mp4 replace items", func() error {
		if err := f.needKind("mp4 replace items", KindMP4); err != nil {
			return err
		}
		w, err := encodeItems(items)
		if err != nil {
			return fmt.Errorf("taglib mp4 replace items %q: %w", f.path, err)
		}
		return f.payload("mp4 replace items", "zt_mp4_replace_items", w)
	})
}

func encodeItems(items []MP4Item) (*tlvWriter, error) {
	var w tlvWriter
	seen := map[string]bool{}
	for _, it := range items {
		if it.Raw != nil {
			// A whole ilst child atom, written back byte for byte (kept items carried across a remux).
			if err := checkRawAtom(it); err != nil {
				return nil, err
			}
			if seen[it.Key] {
				return nil, fmt.Errorf("%w: duplicate item %q", ErrInvalidValue, it.Key)
			}
			seen[it.Key] = true
			var x tlvWriter
			x.text(tKey, it.Key)
			x.rec(tRaw, it.Raw)
			w.nested(tItem, &x)
			continue
		}
		if it.Unparsed {
			return nil, fmt.Errorf("%w: unparsed item %q has no atom bytes to write", ErrUnsupported, it.Key)
		}
		if err := validMP4Key(it.Key); err != nil {
			return nil, err
		}
		if err := checkKeyType(it); err != nil {
			return nil, err
		}
		if seen[it.Key] {
			return nil, fmt.Errorf("%w: duplicate item %q", ErrInvalidValue, it.Key)
		}
		seen[it.Key] = true
		var x tlvWriter
		x.text(tKey, it.Key)
		x.int(tType, int64(it.Type))
		if it.DataType != 0 {
			x.int(tDataType, int64(it.DataType))
		}
		switch it.Type {
		case MP4TypeText:
			vs := sanitizeAll(it.Values)
			if len(vs) == 0 {
				continue
			}
			for _, v := range vs {
				x.text(tText, v)
			}
		case MP4TypeBool, MP4TypeInt, MP4TypeByte, MP4TypeUInt, MP4TypeLongLong, MP4TypeIntPair:
			ns, err := itemInts(it)
			if err != nil {
				return nil, err
			}
			for _, n := range ns {
				x.int(tInt, n)
			}
		case MP4TypeBinary:
			if !strings.HasPrefix(it.Key, "----:") {
				return nil, fmt.Errorf("%w: binary item %q must be a freeform", ErrInvalidValue, it.Key)
			}
			if len(it.Data) == 0 {
				continue
			}
			for _, d := range it.Data {
				x.rec(tBytes, d)
			}
		case MP4TypeCover:
			if it.Key != "covr" {
				return nil, fmt.Errorf("%w: cover item must be covr, not %q", ErrInvalidValue, it.Key)
			}
			if len(it.Covers) == 0 {
				continue // no covers means no covr atom
			}
			for _, c := range it.Covers {
				switch c.Format {
				case CoverJPEG, CoverPNG, CoverBMP, CoverGIF:
				default:
					return nil, fmt.Errorf("%w: cover format %d", ErrInvalidValue, c.Format)
				}
				if len(c.Data) == 0 {
					return nil, fmt.Errorf("%w: empty cover image", ErrInvalidValue)
				}
				var cv tlvWriter
				cv.int(tDataType, int64(c.Format))
				cv.rec(tBytes, c.Data)
				x.nested(tCover, &cv)
			}
		default:
			return nil, fmt.Errorf("%w: item %q of type %d cannot be written", ErrUnsupported, it.Key, it.Type)
		}
		w.nested(tItem, &x)
	}
	return &w, nil
}

// checkRawAtom accepts one whole atom (u32 size = len, four-byte name) under a TagLib item key, which may be
// one TagLib made up for an unparsed child ("raw:<hex>", "----:<mean>:", "©day#2").
func checkRawAtom(it MP4Item) error {
	switch {
	case it.Key == "" || strings.ContainsRune(it.Key, 0) || !utf8.ValidString(it.Key):
		return fmt.Errorf("%w: raw item key %q", ErrInvalidValue, it.Key)
	case len(it.Raw) < 8 || uint64(endian.BigEndian.Uint32(it.Raw)) != uint64(len(it.Raw)):
		return fmt.Errorf("%w: raw item %q is not one whole atom", ErrInvalidValue, it.Key)
	}
	return nil
}

// mp4KeyTypes are the atoms TagLib's ItemFactory renders as something other than text; every
// other four-character atom is rendered as text, and freeforms as text or binary.
var mp4KeyTypes = map[string]MP4ItemType{
	"trkn": MP4TypeIntPair, "disk": MP4TypeIntPair, "covr": MP4TypeCover,
	"cpil": MP4TypeBool, "pgap": MP4TypeBool, "pcst": MP4TypeBool, "shwm": MP4TypeBool,
	"tmpo": MP4TypeInt, "©mvi": MP4TypeInt, "©mvc": MP4TypeInt, "hdvd": MP4TypeInt,
	"tvsn": MP4TypeUInt, "tves": MP4TypeUInt, "sfID": MP4TypeUInt, "atID": MP4TypeUInt,
	"geID": MP4TypeUInt, "cmID": MP4TypeUInt, "cnID": MP4TypeLongLong, "plID": MP4TypeLongLong,
	"stik": MP4TypeByte, "rtng": MP4TypeByte, "akID": MP4TypeByte,
}

// checkKeyType rejects an item whose Type TagLib would not render for its key (it would write garbage).
func checkKeyType(it MP4Item) error {
	switch want, known := mp4KeyTypes[it.Key]; {
	case it.Key == "gnre" || it.Key == "stem":
		return fmt.Errorf("%w: item %q cannot be written", ErrUnsupported, it.Key)
	case strings.HasPrefix(it.Key, "----"):
		if it.Type != MP4TypeText && it.Type != MP4TypeBinary {
			return fmt.Errorf("%w: freeform %q must be text or binary", ErrInvalidValue, it.Key)
		}
	case known && it.Type != want, !known && it.Type != MP4TypeText:
		return fmt.Errorf("%w: item %q cannot have type %d", ErrInvalidValue, it.Key, it.Type)
	}
	return nil
}

// validMP4Key accepts a four-character Latin-1 atom name or "----:<mean>:<name>" (TagLib splits
// freeform keys on ':', so neither part may contain one).
func validMP4Key(k string) error {
	if strings.ContainsRune(k, 0) || !utf8.ValidString(k) {
		return fmt.Errorf("%w: item key %q", ErrInvalidValue, k)
	}
	if strings.HasPrefix(k, "----") {
		parts := strings.Split(k, ":")
		if len(parts) != 3 || parts[0] != "----" || parts[1] == "" || parts[2] == "" {
			return fmt.Errorf("%w: freeform key %q must be ----:<mean>:<name>", ErrInvalidValue, k)
		}
		return nil
	}
	n := 0
	for _, r := range k {
		if r > 0xFF {
			return fmt.Errorf("%w: item key %q is not Latin-1", ErrInvalidValue, k)
		}
		n++
	}
	if n != 4 {
		return fmt.Errorf("%w: item key %q must have four characters", ErrInvalidValue, k)
	}
	return nil
}

// itemInts parses an integer item's Values, checking count and range per type.
func itemInts(it MP4Item) ([]int64, error) {
	want := 1
	if it.Type == MP4TypeIntPair {
		want = 2
	}
	if len(it.Values) != want {
		return nil, fmt.Errorf("%w: item %q needs %d value(s), has %d", ErrInvalidValue, it.Key, want, len(it.Values))
	}
	lo, hi := int64(-1<<31), int64(1<<31-1)
	switch it.Type {
	case MP4TypeByte:
		lo, hi = 0, 255
	case MP4TypeUInt:
		lo, hi = 0, 1<<32-1
	case MP4TypeLongLong:
		lo, hi = -1<<63, 1<<63-1
	}
	out := make([]int64, 0, want)
	for _, v := range it.Values {
		v = strings.TrimSpace(v)
		if it.Type == MP4TypeBool {
			b, err := strconv.ParseBool(v)
			if err != nil {
				return nil, fmt.Errorf("%w: item %q value %q is not a bool", ErrInvalidValue, it.Key, v)
			}
			out = append(out, map[bool]int64{false: 0, true: 1}[b])
			continue
		}
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n < lo || n > hi {
			return nil, fmt.Errorf("%w: item %q value %q out of range", ErrInvalidValue, it.Key, v)
		}
		out = append(out, n)
	}
	return out, nil
}

// MP4MediaLanguage returns the mdhd language of the audio track (RULES §4).
func (f *File) MP4MediaLanguage() (string, error) {
	var lang string
	err := f.do("mp4 media language", func() error {
		if err := f.needKind("mp4 media language", KindMP4); err != nil {
			return err
		}
		rs, err := f.buffer("mp4 media language", "zt_mp4_media_language")
		if err != nil {
			return err
		}
		for _, r := range rs {
			if r.typ == tText {
				lang = r.text()
			}
		}
		return nil
	})
	return lang, err
}

// MP4SetMediaLanguage sets the mdhd language on the next Save. It returns ErrRejected when TagLib
// refuses the code instead of dropping it silently; mdhd holds only ISO 639-2/T letters a–z.
func (f *File) MP4SetMediaLanguage(code string) error {
	return f.do("mp4 set media language", func() error {
		if err := f.needKind("mp4 set media language", KindMP4); err != nil {
			return err
		}
		code = strings.ToLower(strings.TrimSpace(code))
		if len(code) != 3 || strings.Trim(code, "abcdefghijklmnopqrstuvwxyz") != "" {
			return fmt.Errorf("taglib mp4 set media language %q: %w: %q is not a three-letter code", f.path, ErrInvalidValue, code)
		}
		return f.status("mp4 set media language", "zt_mp4_set_media_language", wasmString(code))
	})
}

// MP4Chapters reads the QuickTime or Nero chapter list.
func (f *File) MP4Chapters(kind ChapterKind) ([]Chapter, error) {
	var chs []Chapter
	op := "mp4 " + kind.String() + " chapters"
	err := f.do(op, func() error {
		if err := f.needKind(op, KindMP4); err != nil {
			return err
		}
		rs, err := f.buffer(op, "zt_mp4_chapters", wasmInt(kind))
		if err != nil {
			return err
		}
		chs, err = decodeChapters(rs)
		return err
	})
	return chs, err
}

func decodeChapters(rs []record) ([]Chapter, error) {
	chs := []Chapter{}
	for _, r := range rs {
		if r.typ != tChapter {
			continue
		}
		fs, err := decodeTLV(r.data)
		if err != nil {
			return nil, err
		}
		var c Chapter
		for _, x := range fs {
			switch x.typ {
			case tText:
				c.Title = x.text()
			case tInt:
				ms, err := x.int()
				if err != nil {
					return nil, err
				}
				c.Start = time.Duration(ms) * time.Millisecond
			}
		}
		chs = append(chs, c)
	}
	return chs, nil
}

// MP4SetChapters replaces one chapter list on the next Save; an empty list removes it. Chapters are
// checked first: the first starts at 0, starts strictly increase at millisecond precision and stay
// below the duration. Titles are sanitised, and an empty one becomes "Chapter N". Nero lists hold
// at most 255 chapters, and their titles are cut to 255 bytes on a code-point boundary.
func (f *File) MP4SetChapters(kind ChapterKind, chs []Chapter) error {
	op := "mp4 set " + kind.String() + " chapters"
	return f.do(op, func() error {
		if err := f.needKind(op, KindMP4); err != nil {
			return err
		}
		var length time.Duration
		if rs, err := f.buffer(op, "zt_properties"); err == nil {
			if p, err := decodeProperties(rs); err == nil {
				length = p.Length
			}
		}
		w, err := encodeChapters(kind, chs, length)
		if err != nil {
			return fmt.Errorf("taglib %s %q: %w", op, f.path, err)
		}
		return f.payload(op, "zt_mp4_set_chapters", w, wasmInt(kind))
	})
}

// encodeChapters validates chs (length 0 skips the duration check) and encodes them.
func encodeChapters(kind ChapterKind, chs []Chapter, length time.Duration) (*tlvWriter, error) {
	if kind != ChapterQT && kind != ChapterNero {
		return nil, fmt.Errorf("%w: chapter kind %d", ErrInvalidValue, kind)
	}
	if kind == ChapterNero && len(chs) > maxNeroChapters {
		return nil, fmt.Errorf("%w: %d chapters, Nero holds at most %d", ErrInvalidValue, len(chs), maxNeroChapters)
	}
	var w tlvWriter
	prev := int64(-1)
	for i, c := range chs {
		ms := c.Start.Milliseconds()
		switch {
		case i == 0 && ms != 0:
			return nil, fmt.Errorf("%w: first chapter starts at %v, not 0", ErrInvalidValue, c.Start)
		case ms <= prev:
			return nil, fmt.Errorf("%w: chapter %d starts at %v, not after the previous one", ErrInvalidValue, i+1, c.Start)
		case length > 0 && c.Start >= length:
			return nil, fmt.Errorf("%w: chapter %d starts at %v, past the %v duration", ErrInvalidValue, i+1, c.Start, length)
		}
		prev = ms
		title := strings.Join(strings.Fields(sanitize(c.Title)), " ")
		if title == "" {
			title = fmt.Sprintf("Chapter %d", i+1)
		}
		if kind == ChapterNero {
			title = truncateUTF8(title, maxNeroTitle)
		}
		var x tlvWriter
		x.text(tText, title)
		x.int(tInt, ms)
		w.nested(tChapter, &x)
	}
	return &w, nil
}

// MP4Structure reports the atom layout facts the preflight needs.
func (f *File) MP4Structure() (MP4Structure, error) {
	var s MP4Structure
	err := f.do("mp4 structure", func() error {
		if err := f.needKind("mp4 structure", KindMP4); err != nil {
			return err
		}
		rs, err := f.buffer("mp4 structure", "zt_mp4_structure")
		if err != nil {
			return err
		}
		s, err = decodeStructure(rs)
		return err
	})
	return s, err
}

func decodeStructure(rs []record) (MP4Structure, error) {
	var s MP4Structure
	for _, r := range rs {
		if r.typ == tTrack {
			t, err := decodeTrack(r.data)
			if err != nil {
				return MP4Structure{}, err
			}
			s.Tracks = append(s.Tracks, t)
			continue
		}
		var dst *bool
		switch r.typ {
		case tFragmented:
			dst = &s.Fragmented
		case tMdta:
			dst = &s.HasMdta
		case tMoovFirst:
			dst = &s.MoovBeforeMdat
		case tIlst:
			dst = &s.HasIlst
		case tNero:
			dst = &s.HasNeroChapters
		default:
			continue
		}
		v, err := r.int()
		if err != nil {
			return MP4Structure{}, err
		}
		*dst = v != 0
	}
	return s, nil
}

func decodeTrack(b []byte) (MP4Track, error) {
	rs, err := decodeTLV(b)
	if err != nil {
		return MP4Track{}, err
	}
	var t MP4Track
	for _, r := range rs {
		switch r.typ {
		case tTrackID, tChapRef:
			v, err := r.int()
			if err != nil {
				return MP4Track{}, err
			}
			if r.typ == tTrackID {
				t.ID = uint32(v)
			} else {
				t.ChapterRefs = append(t.ChapterRefs, uint32(v))
			}
		case tHandler:
			t.Handler = r.text()
		case tSampleEntry:
			t.SampleEntry = r.text()
		case tChunkTable:
			t.ChunkTable = r.text()
		}
	}
	return t, nil
}
