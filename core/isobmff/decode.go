package isobmff

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// maxTextSample caps how many bytes of one chapter text sample are read.
const maxTextSample = 1 << 20

// maxTextSamples caps the samples decoded per text track; real chapter tracks hold at most a few thousand,
// and a corrupt constant-size stsz could otherwise claim 2^32.
const maxTextSamples = 1 << 16

// decode fills the File from the walked tree.
func (w *walker) decode() {
	f := w.f
	for _, b := range f.Boxes {
		switch b.Type {
		case "ftyp":
			w.decodeFtyp(b)
		case "moof":
			f.HasMoof = true
		case "mfra":
			f.HasMfra = true
		case "mvex":
			f.HasMvex = true
		case "sidx":
			f.HasSidx = true
		}
	}
	for _, top := range f.Top {
		if top.Type == "mdat" {
			f.Mdats = append(f.Mdats, top)
		}
	}
	for _, top := range f.Top {
		if top.Type != "moov" {
			continue
		}
		w.windowFor(top)
		if f.Mvhd == nil {
			for _, c := range top.Children {
				if c.Type == "mvhd" {
					w.decodeMvhd(c)
					break
				}
			}
		}
		for _, c := range top.Children {
			if c.Type == "trak" {
				w.decodeTrack(c)
			}
		}
	}
	for _, t := range f.Tracks {
		w.chunkExtents(t)
	}
	w.decodeTextTracks()
	w.decodeFragments()
	for _, top := range f.Top {
		w.windowFor(top)
		visit := func(b *Box) {
			switch b.Type {
			case "ilst":
				w.decodeIlst(b)
			case "meta":
				w.decodeMeta(b)
			case "chpl":
				w.decodeChpl(b)
			case "keys":
				w.decodeKeys(b)
			}
		}
		visit(top)
		preorder(top, visit)
	}
}

func (w *walker) decodeFtyp(b *Box) {
	p := w.body(b)
	if len(p) < 8 {
		return
	}
	ft := &Ftyp{Major: string(p[:4]), Minor: be32(p[4:])}
	for i := 8; i < len(p)-3; i += 4 {
		ft.Compatible = append(ft.Compatible, string(p[i:i+4]))
	}
	w.f.Ftyp = ft
}

func (w *walker) decodeMvhd(b *Box) {
	p := w.body(b)
	if len(p) < 1 {
		w.errorf(b.Offset, b.Path, "mvhd truncated")
		return
	}
	m := &Mvhd{Version: p[0]}
	var ok1, ok2, ok3 bool
	if m.Version == 1 {
		m.Timescale, ok1 = u32at(p, 20)
		m.Duration, ok2 = u64at(p, 24)
		m.NextTrackID, ok3 = u32at(p, 108)
	} else {
		m.Timescale, ok1 = u32at(p, 12)
		var d uint32
		d, ok2 = u32at(p, 16)
		m.Duration = uint64(d)
		m.NextTrackID, ok3 = u32at(p, 96)
	}
	if !ok1 || !ok2 || !ok3 {
		w.errorf(b.Offset, b.Path, "mvhd truncated")
	}
	w.f.Mvhd = m
}

// decodeTrack decodes one /moov/trak; when a box repeats, the later one wins.
func (w *walker) decodeTrack(trak *Box) {
	t := &Track{Index: len(w.f.Tracks), Box: trak}
	w.f.Tracks = append(w.f.Tracks, t)
	preorder(trak, func(a *Box) {
		switch {
		case a.Path == "/moov/trak/tkhd":
			w.decodeTkhd(t, a)
		case a.Path == "/moov/trak/mdia/mdhd":
			w.decodeMdhd(t, a)
		case a.Path == "/moov/trak/mdia/hdlr":
			p := w.body(a)
			t.HasHandler = true
			t.Handler = string(sub(p, 8, 12))
			t.HandlerName = decodeUTF8(bytes.TrimRight(sub(p, 24, len(p)), "\x00"))
		case a.Path == "/moov/trak/tref":
			t.Trefs++
			preorder(a, func(c *Box) {
				p := w.body(c)
				r := Ref{Type: c.Type, Tref: t.Trefs - 1}
				for i := 0; i+4 <= len(p); i += 4 {
					r.IDs = append(r.IDs, be32(p[i:]))
				}
				t.Refs = append(t.Refs, r)
			})
		case (a.Type == "stco" || a.Type == "co64") && strings.HasSuffix(a.Path, "/stbl/"+a.Type):
			w.decodeChunkOffsets(t, a)
		case a.Type == "stsz" && strings.HasSuffix(a.Path, "/stbl/stsz"):
			w.decodeStsz(t, a)
		case a.Type == "stz2" && strings.HasSuffix(a.Path, "/stbl/stz2"):
			w.decodeStz2(t, a)
		case a.Type == "stsc" && strings.HasSuffix(a.Path, "/stbl/stsc"):
			p := w.body(a)
			n := w.tableCount(a, p, 12)
			t.Stsc = make([]StscEntry, 0, n)
			for i := 0; i < n; i++ {
				q := p[8+12*i:]
				t.Stsc = append(t.Stsc, StscEntry{be32(q), be32(q[4:]), be32(q[8:])})
			}
		case a.Type == "stts" && strings.HasSuffix(a.Path, "/stbl/stts"):
			p := w.body(a)
			n := w.tableCount(a, p, 8)
			t.Stts = make([]SttsEntry, 0, n)
			for i := 0; i < n; i++ {
				q := p[8+8*i:]
				t.Stts = append(t.Stts, SttsEntry{be32(q), be32(q[4:])})
			}
		case a.Type == "stsd" && strings.HasSuffix(a.Path, "/stbl/stsd"):
			p := w.body(a)
			if len(p) >= 16 {
				t.SampleEntry = string(p[12:16])
				w.decodeAudioEntry(t, p[8:])
			}
		}
	})
}

// tableCount reads the entry count of a full-box table and clamps it to the entries actually present.
func (w *walker) tableCount(a *Box, p []byte, width int) int {
	n, ok := u32at(p, 4)
	if !ok {
		w.errorf(a.Offset, a.Path, "%s truncated", a.Type)
		return 0
	}
	avail := (len(p) - 8) / width
	if int64(n) > int64(avail) {
		w.errorf(a.Offset, a.Path, "%s count %d > available %d", a.Type, n, avail)
		return avail
	}
	return int(n)
}

func (w *walker) decodeTkhd(t *Track, a *Box) {
	p := w.body(a)
	if len(p) < 4 {
		w.errorf(a.Offset, a.Path, "tkhd truncated")
		return
	}
	h := &Tkhd{Version: p[0], Flags: uint32(p[1])<<16 | uint32(p[2])<<8 | uint32(p[3])}
	var ok1, ok2 bool
	if h.Version == 1 {
		h.TrackID, ok1 = u32at(p, 20)
		h.Duration, ok2 = u64at(p, 28)
	} else {
		h.TrackID, ok1 = u32at(p, 12)
		var d uint32
		d, ok2 = u32at(p, 20)
		h.Duration = uint64(d)
	}
	if !ok1 || !ok2 {
		w.errorf(a.Offset, a.Path, "tkhd truncated")
	}
	t.Tkhd = h
}

func (w *walker) decodeMdhd(t *Track, a *Box) {
	p := w.body(a)
	if len(p) < 1 {
		w.errorf(a.Offset, a.Path, "mdhd truncated")
		return
	}
	m := &Mdhd{Version: p[0]}
	lang := 20
	var ok1, ok2 bool
	if m.Version == 1 {
		m.Timescale, ok1 = u32at(p, 20)
		m.Duration, ok2 = u64at(p, 24)
		lang = 32
	} else {
		m.Timescale, ok1 = u32at(p, 12)
		var d uint32
		d, ok2 = u32at(p, 16)
		m.Duration = uint64(d)
	}
	if !ok1 || !ok2 || lang+2 > len(p) {
		w.errorf(a.Offset, a.Path, "mdhd truncated")
	}
	if lang+2 <= len(p) {
		m.LangRaw = be16(p[lang:])
	}
	m.LangOffset = a.Offset + a.Header + int64(lang)
	m.Language = decodeLanguage(m.LangRaw)
	t.Mdhd = m
}

// decodeLanguage unpacks the ISO 639-2/T code from the 15-bit packed mdhd field (ISO 14496-12 8.4.2.3).
func decodeLanguage(v uint16) string {
	if v < 0x400 {
		return ""
	}
	var b [3]byte
	for i, s := range []uint{10, 5, 0} {
		b[i] = byte((v>>s)&0x1F) + 0x60
	}
	return string(b[:])
}

// decodeAudioEntry reads channel count and sample rate from an AudioSampleEntry (ISO 14496-12 12.2.3).
func (w *walker) decodeAudioEntry(t *Track, entry []byte) {
	// size(4) type(4) reserved(6) data_reference_index(2) reserved(8) channelcount(2) samplesize(2)
	// pre_defined(2) reserved(2) samplerate(4, 16.16)
	if len(entry) < 36 {
		return
	}
	t.Channels = be16(entry[24:])
	t.SampleRate = be32(entry[32:]) >> 16
}

func (w *walker) decodeChunkOffsets(t *Track, a *Box) {
	p := w.body(a)
	width := 4
	if a.Type == "co64" {
		width = 8
	}
	n := w.tableCount(a, p, width)
	t.ChunkTable = a.Type
	t.ChunkOffsets = make([]uint64, n)
	for i := 0; i < n; i++ {
		if width == 4 {
			t.ChunkOffsets[i] = uint64(be32(p[8+4*i:]))
		} else {
			t.ChunkOffsets[i] = be64(p[8+8*i:])
		}
	}
}

func (w *walker) decodeStsz(t *Track, a *Box) {
	p := w.body(a)
	ss, ok1 := u32at(p, 4)
	n, ok2 := u32at(p, 8)
	if !ok1 || !ok2 {
		w.errorf(a.Offset, a.Path, "stsz truncated")
		return
	}
	t.HasSizes, t.SizeTable, t.SampleCount = true, "stsz", n
	t.sizes = sampleSizes{constant: ss, count: int64(n)}
	if ss == 0 {
		avail := (len(p) - 12) / 4
		if int64(n) > int64(avail) {
			w.errorf(a.Offset, a.Path, "stsz count %d > available %d", n, avail)
			t.sizes.count = int64(avail)
		}
		t.sizes.table = p[12 : 12+4*t.sizes.count]
		t.sizes.width = 32
	}
}

// decodeStz2 reads the compact sample size box (ISO 14496-12 8.7.3.3).
func (w *walker) decodeStz2(t *Track, a *Box) {
	p := w.body(a)
	if len(p) < 12 {
		w.errorf(a.Offset, a.Path, "stz2 truncated")
		return
	}
	field := int(p[7])
	n := be32(p[8:])
	if field != 4 && field != 8 && field != 16 {
		w.errorf(a.Offset, a.Path, "stz2 field size %d", field)
		return
	}
	avail := int64(len(p)-12) * 8 / int64(field)
	cnt := int64(n)
	if cnt > avail {
		w.errorf(a.Offset, a.Path, "stz2 count %d > available %d", n, avail)
		cnt = avail
	}
	t.HasSizes, t.SizeTable, t.SampleCount = true, "stz2", n
	t.sizes = sampleSizes{count: cnt, table: p[12:], width: field}
}

// chunkExtents resolves every chunk's byte range through stsc and the sample sizes and flags chunks that
// lie outside every top-level mdat.
func (w *walker) chunkExtents(t *Track) {
	if t.ChunkTable == "" || !t.HasSizes || t.Stsc == nil {
		return
	}
	t.HasChunks = true
	t.Chunks = make([]Chunk, 0, len(t.ChunkOffsets))
	look := newStscLookup(t.Stsc)
	var si int64
	for ci, off := range t.ChunkOffsets {
		spc := int64(look.perChunk(uint32(ci + 1)))
		sz := t.sizes.rangeSum(si, si+spc)
		c := Chunk{Offset: int64(off), Size: sz, FirstSample: si}
		si += spc
		for _, m := range w.f.Mdats {
			if m.Offset+m.Header <= c.Offset && c.Offset+sz <= m.Offset+m.Size {
				c.InMdat = true
				break
			}
		}
		if !c.InMdat {
			w.f.Errors = append(w.f.Errors, WalkError{Msg: "chunk outside mdat", At: c.Offset, Size: sz, Track: trackRef(t)})
		}
		t.Chunks = append(t.Chunks, c)
	}
	t.Covered = si
}

// stscLookup answers "samples per chunk for chunk n" (the last table entry whose first_chunk is <= n),
// in O(1) amortised time when the table is sorted, which every valid file's is.
type stscLookup struct {
	tab    []StscEntry
	sorted bool
	pos    int
}

func newStscLookup(tab []StscEntry) *stscLookup {
	l := &stscLookup{tab: tab, sorted: true}
	for i := 1; i < len(tab); i++ {
		if tab[i].FirstChunk < tab[i-1].FirstChunk {
			l.sorted = false
			break
		}
	}
	return l
}

// perChunk must be called with non-decreasing n when the table is sorted.
func (l *stscLookup) perChunk(n uint32) uint32 {
	if !l.sorted {
		var spc uint32
		for _, e := range l.tab {
			if e.FirstChunk <= n {
				spc = e.SamplesPerChunk
			}
		}
		return spc
	}
	for l.pos < len(l.tab) && l.tab[l.pos].FirstChunk <= n {
		l.pos++
	}
	if l.pos == 0 {
		return 0
	}
	return l.tab[l.pos-1].SamplesPerChunk
}

// decodeTextTracks decodes the samples of every text/sbtl track as QuickTime chapter titles.
func (w *walker) decodeTextTracks() {
	for _, t := range w.f.Tracks {
		if !t.IsText() {
			continue
		}
		look := newStscLookup(t.Stsc)
		var si int64
		var samples []TextSample
	chunks:
		for ci, off := range t.ChunkOffsets {
			spc := int64(look.perChunk(uint32(ci + 1)))
			pos := int64(off)
			for k := int64(0); k < spc; k++ {
				if si >= t.sizes.count {
					break
				}
				if len(samples) == maxTextSamples {
					w.errorf(t.Box.Offset, t.Box.Path, "more than %d text samples", maxTextSamples)
					break chunks
				}
				size := t.sizes.at(si)
				n := int64(size)
				if n > maxTextSample {
					n = maxTextSample
				}
				raw := w.src.read(pos, n)
				pos += int64(size)
				si++
				samples = append(samples, decodeTextSample(raw))
			}
		}
		ts := uint32(1) // a missing or zero timescale counts as 1
		if t.Mdhd != nil && t.Mdhd.Timescale != 0 {
			ts = t.Mdhd.Timescale
		}
		var tm uint64
		i := 0
	stts:
		for _, e := range t.Stts {
			for c := uint32(0); c < e.Count; c++ {
				if i >= len(samples) {
					break stts
				}
				samples[i].HasStart = true
				samples[i].Start = tm
				samples[i].StartMs = float64(tm) * 1000.0 / float64(ts)
				tm += uint64(e.Delta)
				i++
			}
		}
		t.Chapters = samples
	}
}

// decodeTextSample splits a text sample into its 16-bit length, text and trailer (normally an encd atom).
func decodeTextSample(raw []byte) TextSample {
	var s TextSample
	if len(raw) >= 2 {
		s.Len = be16(raw)
	}
	txt := sub(raw, 2, 2+int(s.Len))
	s.Raw = txt
	if len(txt) >= 2 && (txt[0] == 0xFE && txt[1] == 0xFF || txt[0] == 0xFF && txt[1] == 0xFE) {
		s.Title = decodeUTF16(txt[2:], txt[0] == 0xFE)
		s.Enc = "utf-16"
	} else {
		s.Title = decodeUTF8(txt)
		s.Enc = "utf-8"
	}
	if 2+int(s.Len) < len(raw) {
		s.Trailer = raw[2+int(s.Len):]
	}
	// The trailer holds atoms; QuickTime's encd carries the text encoding (0x100 = UTF-8).
	for p := 0; p+8 <= len(s.Trailer); {
		sz := int(be32(s.Trailer[p:]))
		if string(s.Trailer[p+4:p+8]) == "encd" && p+12 <= len(s.Trailer) {
			s.HasEncd = true
			s.Encd = be32(s.Trailer[p+8:])
		}
		if sz < 8 {
			break
		}
		p += sz
	}
	return s
}

// decodeUTF16 decodes UTF-16 text after its BOM, replacing a dangling byte or lone surrogate with U+FFFD.
func decodeUTF16(b []byte, bigEndian bool) string {
	u := make([]uint16, 0, len(b)/2)
	for i := 0; i+1 < len(b); i += 2 {
		if bigEndian {
			u = append(u, uint16(b[i])<<8|uint16(b[i+1]))
		} else {
			u = append(u, uint16(b[i+1])<<8|uint16(b[i]))
		}
	}
	s := string(utf16.Decode(u))
	if len(b)%2 == 1 {
		s += "�"
	}
	return s
}

// decodeMeta records a meta box and its handler.
func (w *walker) decodeMeta(b *Box) {
	m := &Meta{Box: b}
	for _, c := range b.Children {
		switch c.Type {
		case "hdlr":
			if !m.HasHandler {
				m.HasHandler = true
				m.Handler = string(sub(w.body(c), 8, 12))
			}
		case "keys":
			m.HasKeys = true
		case "ilst":
			m.HasIlst = true
		}
	}
	w.f.Metas = append(w.f.Metas, m)
}

// decodeIlst decodes the children of one ilst.
func (w *walker) decodeIlst(il *Box) {
	w.f.ILSTs++
	for _, k := range il.Children {
		payload := w.body(k)
		it := &Item{Name: k.Type, Box: k, ILST: il.Path, SHA256: sha256.Sum256(payload)}
		if len(k.Children) == 0 && k.Size > 8 {
			it.Raw = true
		}
		for _, s := range k.Children {
			p := w.body(s)
			switch s.Type {
			case "mean":
				it.HasMean = true
				it.Mean = decodeUTF8(sub(p, 4, len(p)))
			case "name":
				it.HasFreeName = true
				it.FreeNameRaw = sub(p, 4, len(p))
				it.FreeName = decodeUTF8(it.FreeNameRaw)
			case "data":
				d := Data{}
				if len(p) > 0 {
					d.TypeVersion = p[0]
				}
				for _, c := range sub(p, 1, 4) {
					d.Type = d.Type<<8 | uint32(c)
				}
				if len(p) >= 8 {
					d.Locale, d.HasLocale = be32(p[4:]), true
				}
				d.Payload = sub(p, 8, len(p))
				d.SHA256 = sha256.Sum256(d.Payload)
				it.Data = append(it.Data, d)
			default:
				it.Other = append(it.Other, s.Type)
			}
		}
		w.f.Items = append(w.f.Items, it)
	}
}

// decodeChpl decodes a Nero chapter list (v0, or v1 with 4 reserved bytes).
func (w *walker) decodeChpl(a *Box) {
	b := w.body(a)
	c := Chpl{Path: a.Path}
	if len(b) > 0 {
		c.Version = b[0]
	}
	p := 4
	if c.Version == 1 {
		p += 4
	}
	if p < len(b) {
		c.Count = int(b[p])
	}
	p++
	for i := 0; i < c.Count; i++ {
		if p+9 > len(b) {
			w.errorf(a.Offset, a.Path, "chpl truncated")
			break
		}
		st := be64(b[p:])
		ln := int(b[p+8])
		c.Chapters = append(c.Chapters, NeroChapter{Start100ns: st, StartMs: float64(st) / 10000.0, Title: sub(b, p+9, p+9+ln)})
		p += 9 + ln
	}
	w.f.Chpl = append(w.f.Chpl, c)
}

// decodeKeys decodes an mdta keys table.
func (w *walker) decodeKeys(a *Box) {
	b := w.body(a)
	k := Keys{Path: a.Path}
	n, _ := u32at(b, 4)
	p := 8
	for i := uint32(0); i < n; i++ {
		sz, ok := u32at(b, p)
		if !ok || sz < 8 || p+8 > len(b) {
			w.errorf(a.Offset, a.Path, "keys truncated")
			break
		}
		k.Keys = append(k.Keys, Key{Namespace: string(b[p+4 : p+8]),
			Name: decodeUTF8(sub(b, p+8, p+int(sz)))})
		p += int(sz)
	}
	w.f.Keys = append(w.f.Keys, k)
}

// sampleSizes answers per-sample sizes without materialising a list: a constant table (PCM) is arithmetic.
type sampleSizes struct {
	constant uint32
	count    int64
	table    []byte
	width    int // bits per entry for table: 32 (stsz), 16, 8 or 4 (stz2)
}

func (s *sampleSizes) at(i int64) uint32 {
	if i < 0 || i >= s.count {
		return 0
	}
	if s.constant != 0 || s.table == nil {
		return s.constant
	}
	switch s.width {
	case 32:
		return be32(s.table[4*i:])
	case 16:
		return uint32(be16(s.table[2*i:]))
	case 8:
		return uint32(s.table[i])
	case 4:
		v := s.table[i/2]
		if i%2 == 0 {
			return uint32(v >> 4)
		}
		return uint32(v & 0x0F)
	}
	return 0
}

func (s *sampleSizes) rangeSum(a, b int64) int64 {
	if a < 0 {
		a = 0
	}
	if b > s.count {
		b = s.count
	}
	if b <= a {
		return 0
	}
	if s.constant != 0 || s.table == nil {
		return int64(s.constant) * (b - a)
	}
	var sum int64
	for i := a; i < b; i++ {
		sum += int64(s.at(i))
	}
	return sum
}

// trackRef is the track id reported with a chunk error: the tkhd id, or -1 without a tkhd.
func trackRef(t *Track) int64 {
	if t.Tkhd == nil {
		return -1
	}
	return int64(t.Tkhd.TrackID)
}

// decodeUTF8 decodes like Python's bytes.decode("utf-8", "replace"): each maximal ill-formed subpart becomes
// one U+FFFD, the practice Unicode recommends (Unicode 15, section 3.9, Table 3-7).
func decodeUTF8(b []byte) string {
	if utf8.Valid(b) {
		return string(b)
	}
	var sb strings.Builder
	for i := 0; i < len(b); {
		c := b[i]
		if c < 0x80 {
			sb.WriteByte(c)
			i++
			continue
		}
		need, lo, hi := 0, byte(0x80), byte(0xBF)
		switch {
		case c >= 0xC2 && c <= 0xDF:
			need = 1
		case c == 0xE0:
			need, lo = 2, 0xA0
		case c == 0xED:
			need, hi = 2, 0x9F
		case c >= 0xE1 && c <= 0xEF:
			need = 2
		case c == 0xF0:
			need, lo = 3, 0x90
		case c == 0xF4:
			need, hi = 3, 0x8F
		case c >= 0xF1 && c <= 0xF3:
			need = 3
		default:
			sb.WriteRune(utf8.RuneError)
			i++
			continue
		}
		j, ok := i+1, true
		for k := 0; k < need; k++ {
			if j >= len(b) || b[j] < lo || b[j] > hi {
				ok = false
				break
			}
			lo, hi = 0x80, 0xBF
			j++
		}
		if ok {
			sb.Write(b[i:j])
		} else {
			sb.WriteRune(utf8.RuneError)
		}
		i = j
	}
	return sb.String()
}
