// Package media holds small, independent readers (and the few in-place
// patchers the corpus generator needs) for MP4, MP3 and FLAC. The e2e tests use
// them to verify zentag output without going through zentag's own code, so they
// deliberately share nothing with core/.
package media

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

// Box is one ISO BMFF box. Type is the 4cc with each byte mapped to a rune
// (so 0xA9 'nam' reads as "©nam").
type Box struct {
	Type     string
	Offset   int64 // file offset of the box header
	Size     int64 // whole box, header included
	Header   int64 // 8, or 16 for largesize
	Parent   *Box
	Children []*Box
	payload  []byte // only for boxes inside moov/moof (read into memory)
}

// Payload returns the box body (after the header) for in-memory boxes.
func (b *Box) Payload() []byte { return b.payload }

// Path returns the slash path from the top level, e.g. "/moov/trak/mdia".
func (b *Box) Path() string {
	var parts []string
	for x := b; x != nil; x = x.Parent {
		parts = append([]string{x.Type}, parts...)
	}
	return "/" + strings.Join(parts, "/")
}

// Child returns the first direct child of type t, or nil.
func (b *Box) Child(t string) *Box {
	if b == nil {
		return nil
	}
	for _, c := range b.Children {
		if c.Type == t {
			return c
		}
	}
	return nil
}

// Find follows a path of child types, e.g. b.Find("mdia", "minf", "stbl").
func (b *Box) Find(types ...string) *Box {
	x := b
	for _, t := range types {
		x = x.Child(t)
		if x == nil {
			return nil
		}
	}
	return x
}

// MP4Item is one ilst entry. Name is the 4cc, or "----:<mean>:<name>" for freeform. Body is the whole atom body
// (every child, header bytes included), for byte-exact comparisons of kept items.
type MP4Item struct {
	Name string
	Data []MP4Data
	Body []byte
}

// MP4Data is one `data` child: well-known type (1 UTF-8, 13 JPEG, 14 PNG, 21 int, 0 implicit) and its value.
type MP4Data struct {
	Type  uint32
	Value []byte
}

// MP4Chapter is a chapter from chpl or the QT text track.
type MP4Chapter struct {
	Title   string
	StartMs float64
}

// Track is the subset of a trak the verification needs.
type Track struct {
	Box          *Box
	ID           uint32
	Flags        uint32
	TkhdDuration uint64 // movie timescale
	Handler      string
	Timescale    uint32
	MdhdDuration uint64
	Language     string // ISO 639-2/T from mdhd, "und" or "" when unset
	SampleEntry  string
	ChapRefs     []uint32 // tref/chap ids
	SampleSizes  []uint32
	ChunkOffsets []uint64
	ChunkTable   string      // stco or co64
	Stsc         [][3]uint32 // first_chunk, samples_per_chunk, desc_index
	Stts         [][2]uint32 // count, delta
}

// MP4File is a parsed MP4: top-level boxes, moov contents, ilst items, chapters.
type MP4File struct {
	Path           string
	Size           int64
	Top            []*Box
	MovieTimescale uint32
	MovieDuration  uint64
	Tracks         []*Track
	Items          []MP4Item
	Chpl           []MP4Chapter
	HasChpl        bool
	Fragmented     bool
	HasKeys        bool
	MetaHandlers   []string // hdlr handler type of every meta box
	Problems       []string // structural problems found while walking
}

var containerTypes = map[string]bool{
	"moov": true, "trak": true, "mdia": true, "minf": true, "stbl": true, "udta": true,
	"edts": true, "dinf": true, "moof": true, "traf": true, "mvex": true, "tref": true,
	"ilst": true, "meta": true, "mfra": true,
}

// fourcc maps raw type bytes to runes (Latin-1), so © survives.
func fourcc(b []byte) string {
	r := make([]rune, len(b))
	for i, c := range b {
		r[i] = rune(c)
	}
	return string(r)
}

// ReadMP4 walks path. Top-level boxes are read by seeking (mdat is never
// loaded); moov and moof are read into memory and parsed.
func ReadMP4(path string) (*MP4File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("read mp4 %s: %w", path, err)
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("read mp4 %s: %w", path, err)
	}
	m := &MP4File{Path: path, Size: fi.Size()}
	var off int64
	hdr := make([]byte, 16)
	for off < m.Size {
		if m.Size-off < 8 {
			m.Problems = append(m.Problems, fmt.Sprintf("trailing %d bytes at %d", m.Size-off, off))
			break
		}
		if _, err := f.ReadAt(hdr[:8], off); err != nil {
			return nil, fmt.Errorf("read mp4 %s at %d: %w", path, off, err)
		}
		size := int64(binary.BigEndian.Uint32(hdr[:4]))
		typ := fourcc(hdr[4:8])
		header := int64(8)
		switch size {
		case 1:
			if _, err := f.ReadAt(hdr[8:16], off+8); err != nil {
				return nil, fmt.Errorf("read mp4 %s largesize at %d: %w", path, off, err)
			}
			size = int64(binary.BigEndian.Uint64(hdr[8:16]))
			header = 16
		case 0:
			size = m.Size - off
		}
		if size < header || off+size > m.Size {
			m.Problems = append(m.Problems, fmt.Sprintf("box %q at %d has bad size %d (file %d)", typ, off, size, m.Size))
			break
		}
		b := &Box{Type: typ, Offset: off, Size: size, Header: header}
		m.Top = append(m.Top, b)
		if typ == "moov" || typ == "moof" {
			buf := make([]byte, size-header)
			if _, err := f.ReadAt(buf, off+header); err != nil {
				return nil, fmt.Errorf("read mp4 %s %s: %w", path, typ, err)
			}
			b.payload = buf
			m.parseChildren(b, buf, off+header)
		}
		if typ == "moof" {
			m.Fragmented = true
		}
		off += size
	}
	if moov := m.Box("moov"); moov != nil {
		if moov.Find("mvex") != nil {
			m.Fragmented = true
		}
		m.parseMoov(moov)
	} else {
		m.Problems = append(m.Problems, "no moov box")
	}
	return m, nil
}

// Box returns the first top-level box of type t.
func (m *MP4File) Box(t string) *Box {
	for _, b := range m.Top {
		if b.Type == t {
			return b
		}
	}
	return nil
}

// TopTypes lists the top-level box types in file order.
func (m *MP4File) TopTypes() []string {
	out := make([]string, len(m.Top))
	for i, b := range m.Top {
		out[i] = b.Type
	}
	return out
}

// Walk visits every in-memory box depth-first.
func (m *MP4File) Walk(fn func(*Box)) {
	var rec func(*Box)
	rec = func(b *Box) {
		fn(b)
		for _, c := range b.Children {
			rec(c)
		}
	}
	for _, b := range m.Top {
		rec(b)
	}
}

func (m *MP4File) parseChildren(parent *Box, buf []byte, base int64) {
	start := 0
	// ISO meta is a FullBox (4 bytes version/flags before the children);
	// QuickTime meta is not, so its first child type sits at [4:8].
	if parent.Type == "meta" && !(len(buf) >= 8 && fourcc(buf[4:8]) == "hdlr") {
		start = 4
	}
	for p := start; p < len(buf); {
		if len(buf)-p < 8 {
			if strings.Trim(string(buf[p:]), "\x00") != "" {
				m.Problems = append(m.Problems, fmt.Sprintf("%s: %d trailing bytes", parent.Path(), len(buf)-p))
			}
			return
		}
		size := int64(binary.BigEndian.Uint32(buf[p : p+4]))
		typ := fourcc(buf[p+4 : p+8])
		header := int64(8)
		if size == 1 {
			if len(buf)-p < 16 {
				m.Problems = append(m.Problems, fmt.Sprintf("%s/%s: truncated largesize", parent.Path(), typ))
				return
			}
			size = int64(binary.BigEndian.Uint64(buf[p+8 : p+16]))
			header = 16
		} else if size == 0 {
			size = int64(len(buf) - p)
		}
		if size < header || int64(p)+size > int64(len(buf)) {
			m.Problems = append(m.Problems, fmt.Sprintf("%s/%s at %d: bad size %d", parent.Path(), typ, base+int64(p), size))
			return
		}
		b := &Box{Type: typ, Offset: base + int64(p), Size: size, Header: header, Parent: parent,
			payload: buf[p+int(header) : p+int(size)]}
		parent.Children = append(parent.Children, b)
		descend := containerTypes[typ] || (parent.Type == "ilst")
		if parent.Type == "tref" {
			descend = false
		}
		if descend {
			m.parseChildren(b, b.payload, b.Offset+header)
		}
		p += int(size)
	}
}

func (m *MP4File) parseMoov(moov *Box) {
	if mvhd := moov.Child("mvhd"); mvhd != nil {
		p := mvhd.payload
		if len(p) >= 20 && p[0] == 1 && len(p) >= 32 {
			m.MovieTimescale = binary.BigEndian.Uint32(p[20:24])
			m.MovieDuration = binary.BigEndian.Uint64(p[24:32])
		} else if len(p) >= 20 {
			m.MovieTimescale = binary.BigEndian.Uint32(p[12:16])
			m.MovieDuration = uint64(binary.BigEndian.Uint32(p[16:20]))
		}
	}
	m.Walk(func(b *Box) {
		switch b.Type {
		case "keys":
			m.HasKeys = true
		case "meta":
			if h := b.Child("hdlr"); h != nil && len(h.payload) >= 12 {
				m.MetaHandlers = append(m.MetaHandlers, fourcc(h.payload[8:12]))
			}
		case "chpl":
			m.HasChpl = true
			m.Chpl = parseChpl(b.payload)
		}
	})
	for _, c := range moov.Children {
		if c.Type == "trak" {
			m.Tracks = append(m.Tracks, parseTrak(c))
		}
	}
	if ilst := moov.Find("udta", "meta", "ilst"); ilst != nil {
		m.Items = parseIlst(ilst)
	}
}

func parseChpl(p []byte) []MP4Chapter {
	if len(p) < 5 {
		return nil
	}
	pos := 4
	if p[0] == 1 {
		pos += 4 // version 1 carries 4 reserved bytes
	}
	if pos >= len(p) {
		return nil
	}
	n := int(p[pos])
	pos++
	var out []MP4Chapter
	for i := 0; i < n && pos+9 <= len(p); i++ {
		start := binary.BigEndian.Uint64(p[pos : pos+8])
		l := int(p[pos+8])
		pos += 9
		if pos+l > len(p) {
			break
		}
		out = append(out, MP4Chapter{Title: string(p[pos : pos+l]), StartMs: float64(start) / 10000})
		pos += l
	}
	return out
}

func parseTrak(trak *Box) *Track {
	t := &Track{Box: trak}
	if tk := trak.Child("tkhd"); tk != nil && len(tk.payload) >= 24 {
		p := tk.payload
		t.Flags = uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])
		if p[0] == 1 && len(p) >= 36 {
			t.ID = binary.BigEndian.Uint32(p[20:24])
			t.TkhdDuration = binary.BigEndian.Uint64(p[28:36])
		} else {
			t.ID = binary.BigEndian.Uint32(p[12:16])
			t.TkhdDuration = uint64(binary.BigEndian.Uint32(p[20:24]))
		}
	}
	if tref := trak.Child("tref"); tref != nil {
		for p := tref.payload; len(p) >= 8; {
			size := int(binary.BigEndian.Uint32(p[:4]))
			if size < 8 || size > len(p) {
				break
			}
			if fourcc(p[4:8]) == "chap" {
				for q := 8; q+4 <= size; q += 4 {
					t.ChapRefs = append(t.ChapRefs, binary.BigEndian.Uint32(p[q:q+4]))
				}
			}
			p = p[size:]
		}
	}
	mdia := trak.Child("mdia")
	if md := mdia.Child("mdhd"); md != nil && len(md.payload) >= 24 {
		p := md.payload
		var lang uint16
		if p[0] == 1 && len(p) >= 36 {
			t.Timescale = binary.BigEndian.Uint32(p[20:24])
			t.MdhdDuration = binary.BigEndian.Uint64(p[24:32])
			lang = binary.BigEndian.Uint16(p[32:34])
		} else {
			t.Timescale = binary.BigEndian.Uint32(p[12:16])
			t.MdhdDuration = uint64(binary.BigEndian.Uint32(p[16:20]))
			lang = binary.BigEndian.Uint16(p[20:22])
		}
		t.Language = decodeLang(lang)
	}
	if h := mdia.Child("hdlr"); h != nil && len(h.payload) >= 12 {
		t.Handler = fourcc(h.payload[8:12])
	}
	stbl := mdia.Find("minf", "stbl")
	if stbl == nil {
		return t
	}
	if sd := stbl.Child("stsd"); sd != nil && len(sd.payload) >= 16 {
		t.SampleEntry = fourcc(sd.payload[12:16])
	}
	if sz := stbl.Child("stsz"); sz != nil && len(sz.payload) >= 12 {
		p := sz.payload
		fixed := binary.BigEndian.Uint32(p[4:8])
		n := int(binary.BigEndian.Uint32(p[8:12]))
		t.SampleSizes = make([]uint32, 0, n)
		for i := 0; i < n; i++ {
			if fixed != 0 {
				t.SampleSizes = append(t.SampleSizes, fixed)
			} else if 12+4*i+4 <= len(p) {
				t.SampleSizes = append(t.SampleSizes, binary.BigEndian.Uint32(p[12+4*i:]))
			}
		}
	}
	if co := stbl.Child("stco"); co != nil && len(co.payload) >= 8 {
		t.ChunkTable = "stco"
		n := int(binary.BigEndian.Uint32(co.payload[4:8]))
		for i := 0; i < n && 8+4*i+4 <= len(co.payload); i++ {
			t.ChunkOffsets = append(t.ChunkOffsets, uint64(binary.BigEndian.Uint32(co.payload[8+4*i:])))
		}
	} else if co := stbl.Child("co64"); co != nil && len(co.payload) >= 8 {
		t.ChunkTable = "co64"
		n := int(binary.BigEndian.Uint32(co.payload[4:8]))
		for i := 0; i < n && 8+8*i+8 <= len(co.payload); i++ {
			t.ChunkOffsets = append(t.ChunkOffsets, binary.BigEndian.Uint64(co.payload[8+8*i:]))
		}
	}
	if sc := stbl.Child("stsc"); sc != nil && len(sc.payload) >= 8 {
		n := int(binary.BigEndian.Uint32(sc.payload[4:8]))
		for i := 0; i < n && 8+12*i+12 <= len(sc.payload); i++ {
			q := sc.payload[8+12*i:]
			t.Stsc = append(t.Stsc, [3]uint32{binary.BigEndian.Uint32(q), binary.BigEndian.Uint32(q[4:]), binary.BigEndian.Uint32(q[8:])})
		}
	}
	if st := stbl.Child("stts"); st != nil && len(st.payload) >= 8 {
		n := int(binary.BigEndian.Uint32(st.payload[4:8]))
		for i := 0; i < n && 8+8*i+8 <= len(st.payload); i++ {
			q := st.payload[8+8*i:]
			t.Stts = append(t.Stts, [2]uint32{binary.BigEndian.Uint32(q), binary.BigEndian.Uint32(q[4:])})
		}
	}
	return t
}

// decodeLang unpacks the ISO 639-2/T packed mdhd language (0 means unset).
func decodeLang(v uint16) string {
	if v == 0 || v == 0x7fff {
		return ""
	}
	return string([]byte{byte(v>>10&0x1f) + 0x60, byte(v>>5&0x1f) + 0x60, byte(v&0x1f) + 0x60})
}

func parseIlst(ilst *Box) []MP4Item {
	var items []MP4Item
	for _, it := range ilst.Children {
		item := MP4Item{Name: it.Type, Body: it.payload}
		var mean, name string
		for _, c := range it.Children {
			switch c.Type {
			case "mean":
				if len(c.payload) >= 4 {
					mean = string(c.payload[4:])
				}
			case "name":
				if len(c.payload) >= 4 {
					name = string(c.payload[4:])
				}
			case "data":
				if len(c.payload) >= 8 {
					item.Data = append(item.Data, MP4Data{
						Type:  binary.BigEndian.Uint32(c.payload[0:4]) & 0xffffff,
						Value: c.payload[8:],
					})
				}
			}
		}
		if it.Type == "----" {
			item.Name = "----:" + mean + ":" + name
		}
		items = append(items, item)
	}
	return items
}

// Item returns the ilst item with this name (exact match), or nil.
func (m *MP4File) Item(name string) *MP4Item {
	for i := range m.Items {
		if m.Items[i].Name == name {
			return &m.Items[i]
		}
	}
	return nil
}

// Text returns the item's data children as strings.
func (it *MP4Item) Text() []string {
	if it == nil {
		return nil
	}
	out := make([]string, len(it.Data))
	for i, d := range it.Data {
		out[i] = string(d.Value)
	}
	return out
}

// AudioTrack returns the first track whose handler is soun.
func (m *MP4File) AudioTrack() *Track {
	for _, t := range m.Tracks {
		if t.Handler == "soun" {
			return t
		}
	}
	return nil
}

// TrackByID returns the track with this tkhd id.
func (m *MP4File) TrackByID(id uint32) *Track {
	for _, t := range m.Tracks {
		if t.ID == id {
			return t
		}
	}
	return nil
}

// SampleOffsets expands stsc/stco/stsz into (offset, size) per sample.
func (t *Track) SampleOffsets() ([][2]uint64, error) {
	if len(t.Stsc) == 0 && len(t.SampleSizes) > 0 {
		return nil, errors.New("track has samples but no stsc")
	}
	out := make([][2]uint64, 0, len(t.SampleSizes))
	si := 0
	for ci, off := range t.ChunkOffsets {
		chunk := uint32(ci + 1)
		per := uint32(0)
		for _, e := range t.Stsc {
			if e[0] <= chunk {
				per = e[1]
			} else {
				break
			}
		}
		for k := uint32(0); k < per && si < len(t.SampleSizes); k++ {
			sz := uint64(t.SampleSizes[si])
			out = append(out, [2]uint64{off, sz})
			off += sz
			si++
		}
	}
	if si != len(t.SampleSizes) {
		return out, fmt.Errorf("chunk tables cover %d of %d samples", si, len(t.SampleSizes))
	}
	return out, nil
}

// SampleHash streams every sample of t (by stsz/stsc/stco) and returns the
// SHA-256 over their concatenated bytes. Offsets differ between layouts; the
// bytes must not.
func (m *MP4File) SampleHash(t *Track) (string, error) {
	samples, err := t.SampleOffsets()
	if err != nil {
		return "", err
	}
	f, err := os.Open(m.Path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	buf := make([]byte, 0, 64<<10)
	for _, s := range samples {
		if s[0]+s[1] > uint64(m.Size) {
			return "", fmt.Errorf("sample at %d+%d past EOF %d", s[0], s[1], m.Size)
		}
		if cap(buf) < int(s[1]) {
			buf = make([]byte, s[1])
		}
		b := buf[:s[1]]
		if _, err := f.ReadAt(b, int64(s[0])); err != nil {
			return "", err
		}
		h.Write(b)
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// InMdat reports whether [off, off+n) lies inside some top-level mdat payload.
func (m *MP4File) InMdat(off, n uint64) bool {
	for _, b := range m.Top {
		if b.Type != "mdat" {
			continue
		}
		start := uint64(b.Offset + b.Header)
		end := uint64(b.Offset + b.Size)
		if off >= start && off+n <= end {
			return true
		}
	}
	return false
}

// QTChapters reads the chapter text track referenced by the first audio
// track's tref/chap: titles (u16 length + text) and start times.
func (m *MP4File) QTChapters() ([]MP4Chapter, *Track, error) {
	a := m.AudioTrack()
	if a == nil || len(a.ChapRefs) == 0 {
		return nil, nil, nil
	}
	ct := m.TrackByID(a.ChapRefs[0])
	if ct == nil {
		return nil, nil, fmt.Errorf("tref/chap points at missing track id %d", a.ChapRefs[0])
	}
	samples, err := ct.SampleOffsets()
	if err != nil {
		return nil, ct, err
	}
	f, err := os.Open(m.Path)
	if err != nil {
		return nil, ct, err
	}
	defer f.Close()
	var starts []uint64
	var t uint64
	for _, e := range ct.Stts {
		for i := uint32(0); i < e[0]; i++ {
			starts = append(starts, t)
			t += uint64(e[1])
		}
	}
	var out []MP4Chapter
	for i, s := range samples {
		b := make([]byte, s[1])
		if _, err := f.ReadAt(b, int64(s[0])); err != nil && !errors.Is(err, io.EOF) {
			return nil, ct, err
		}
		title := ""
		if len(b) >= 2 {
			l := int(binary.BigEndian.Uint16(b[:2]))
			if 2+l <= len(b) {
				title = string(b[2 : 2+l])
			}
		}
		ms := 0.0
		if i < len(starts) && ct.Timescale > 0 {
			ms = float64(starts[i]) * 1000 / float64(ct.Timescale)
		}
		out = append(out, MP4Chapter{Title: title, StartMs: ms})
	}
	return out, ct, nil
}

// RetypeBoxes renames every box matching pred to newType in place (same
// size, so nothing moves). The corpus uses it to turn chpl/tref/trak into
// free, leaving one chapter format.
func RetypeBoxes(path string, pred func(m *MP4File, b *Box) bool, newType string) (int, error) {
	if len(newType) != 4 {
		return 0, fmt.Errorf("retype: %q is not a 4cc", newType)
	}
	m, err := ReadMP4(path)
	if err != nil {
		return 0, err
	}
	var hits []*Box
	m.Walk(func(b *Box) {
		if pred(m, b) {
			hits = append(hits, b)
		}
	})
	if len(hits) == 0 {
		return 0, nil
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return 0, err
	}
	defer f.Close()
	for _, b := range hits {
		if _, err := f.WriteAt([]byte(newType), b.Offset+4); err != nil {
			return 0, fmt.Errorf("retype %s at %d: %w", b.Path(), b.Offset, err)
		}
	}
	return len(hits), f.Sync()
}

// TrackOf returns the Track whose trak box contains b (nil if none).
func (m *MP4File) TrackOf(b *Box) *Track {
	for x := b; x != nil; x = x.Parent {
		if x.Type == "trak" {
			for _, t := range m.Tracks {
				if t.Box == x {
					return t
				}
			}
		}
	}
	return nil
}

// FindBoxes returns every in-memory box of type t.
func (m *MP4File) FindBoxes(t string) []*Box {
	var out []*Box
	m.Walk(func(b *Box) {
		if b.Type == t {
			out = append(out, b)
		}
	})
	return out
}

// SetMdhdLanguage rewrites the packed ISO 639-2/T language of the first soun
// track's mdhd in place (2 bytes). exhale writes "und"; the corpus needs "eng".
func SetMdhdLanguage(path, lang string) error {
	if len(lang) != 3 {
		return fmt.Errorf("set mdhd language: %q is not a 3-letter code", lang)
	}
	m, err := ReadMP4(path)
	if err != nil {
		return err
	}
	a := m.AudioTrack()
	if a == nil {
		return fmt.Errorf("set mdhd language %s: no soun track", path)
	}
	md := a.Box.Find("mdia", "mdhd")
	if md == nil {
		return fmt.Errorf("set mdhd language %s: no mdhd", path)
	}
	pos := md.Offset + md.Header + 20
	if len(md.payload) > 0 && md.payload[0] == 1 {
		pos = md.Offset + md.Header + 32
	}
	v := uint16(lang[0]-0x60)<<10 | uint16(lang[1]-0x60)<<5 | uint16(lang[2]-0x60)
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		return err
	}
	defer f.Close()
	var b [2]byte
	binary.BigEndian.PutUint16(b[:], v)
	if _, err := f.WriteAt(b[:], pos); err != nil {
		return fmt.Errorf("set mdhd language %s: %w", path, err)
	}
	return f.Sync()
}

// WriteSamples streams every sample of t, in order, to w.
func (m *MP4File) WriteSamples(t *Track, w io.Writer) error {
	samples, err := t.SampleOffsets()
	if err != nil {
		return err
	}
	f, err := os.Open(m.Path)
	if err != nil {
		return err
	}
	defer f.Close()
	buf := make([]byte, 0, 64<<10)
	for _, s := range samples {
		if s[0]+s[1] > uint64(m.Size) {
			return fmt.Errorf("sample at %d+%d past EOF %d", s[0], s[1], m.Size)
		}
		if cap(buf) < int(s[1]) {
			buf = make([]byte, s[1])
		}
		b := buf[:s[1]]
		if _, err := f.ReadAt(b, int64(s[0])); err != nil {
			return err
		}
		if _, err := w.Write(b); err != nil {
			return err
		}
	}
	return nil
}
