package isobmff

import (
	"bytes"
	"encoding/binary"
	"io"
	"os"
	"path/filepath"
	"testing"
)

// Byte helpers for building boxes in tests.

func u8(v uint8) []byte   { return []byte{v} }
func u16(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }
func u32(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func u64(v uint64) []byte { return binary.BigEndian.AppendUint64(nil, v) }
func zeros(n int) []byte  { return make([]byte, n) }

func cat(parts ...[]byte) []byte { return bytes.Join(parts, nil) }

// box builds a box with a 32-bit size header.
func box(typ string, parts ...[]byte) []byte {
	body := cat(parts...)
	return cat(u32(uint32(8+len(body))), []byte(typ), body)
}

// largeBox builds a box with a 64-bit largesize header.
func largeBox(typ string, parts ...[]byte) []byte {
	body := cat(parts...)
	return cat(u32(1), []byte(typ), u64(uint64(16+len(body))), body)
}

// zeroBox builds a box whose size field is 0 ("to the end of the file").
func zeroBox(typ string, parts ...[]byte) []byte {
	return cat(u32(0), []byte(typ), cat(parts...))
}

// fullBox builds an ISO full box with version and 24-bit flags.
func fullBox(typ string, version uint8, flags uint32, parts ...[]byte) []byte {
	return box(typ, append([]byte{version, byte(flags >> 16), byte(flags >> 8), byte(flags)}, cat(parts...)...))
}

func packLang(code string) uint16 {
	if len(code) != 3 {
		return 0x55C4 // und
	}
	return uint16(code[0]-0x60)<<10 | uint16(code[1]-0x60)<<5 | uint16(code[2]-0x60)
}

// trackSpec describes one trak of a built file.
type trackSpec struct {
	id          uint32
	handler     string // soun, text, vide, sbtl
	entry       string // sample entry 4cc
	samples     [][]byte
	perChunk    int // samples per chunk (default: all in one chunk)
	timescale   uint32
	delta       uint32 // stts delta per sample
	lang        string
	flags       uint32 // tkhd flags (default 3; text tracks 2)
	duration    uint64 // tkhd duration (movie timescale); default derived
	chap        []uint32
	co64        bool
	stz2        int // 0 = stsz; 4, 8 or 16 = stz2 field size
	v1          bool
	offsetDelta int64 // added to every chunk offset (to make chunks point outside the mdat)
}

// fileSpec describes a whole built file.
type fileSpec struct {
	brand      string
	noFtyp     bool
	moovFirst  bool
	interleave bool // interleave chunks of all tracks (as ffmpeg does) instead of track by track
	mvhdV1     bool
	mvhdDur    uint64
	tracks     []trackSpec
	udta       [][]byte // children of moov/udta (meta, chpl, ...)
	mdatLarge  bool
	mdatZero   bool
	textMdat   bool     // put text-track chunks in a second mdat after the audio one
	extraTop   [][]byte // top-level boxes appended at the end
}

// samplesOf returns n samples of distinct deterministic bytes.
func samplesOf(n, size int, seed byte) [][]byte {
	out := make([][]byte, n)
	for i := range out {
		s := make([]byte, size+i%3)
		for j := range s {
			s[j] = seed + byte(i*7+j)
		}
		out[i] = s
	}
	return out
}

// chapterSample encodes a QuickTime text sample: 16-bit length, text, optional encd atom.
func chapterSample(text []byte, encd bool) []byte {
	s := cat(u16(uint16(len(text))), text)
	if encd {
		s = cat(s, box("encd", u32(0x100)))
	}
	return s
}

func chapterTrack(id uint32, titles ...string) trackSpec {
	var ss [][]byte
	for _, t := range titles {
		ss = append(ss, chapterSample([]byte(t), true))
	}
	return trackSpec{id: id, handler: "text", entry: "text", samples: ss, timescale: 1000, delta: 1000, flags: 2}
}

func audioTrack(id uint32, n int) trackSpec {
	return trackSpec{id: id, handler: "soun", entry: "mp4a", samples: samplesOf(n, 40, byte(id)), perChunk: 4,
		timescale: 44100, delta: 1024, lang: "eng"}
}

// chunks splits a track's samples into chunks.
func (t *trackSpec) chunks() [][][]byte {
	per := t.perChunk
	if per <= 0 {
		per = len(t.samples)
	}
	var out [][][]byte
	for i := 0; i < len(t.samples); i += per {
		out = append(out, t.samples[i:min(i+per, len(t.samples))])
	}
	return out
}

func audioEntry(entry string) []byte {
	// reserved(6) dref(2) reserved(8) channels(2) samplesize(2) predefined(2) reserved(2) rate(4)
	return box(entry, zeros(6), u16(1), zeros(8), u16(2), u16(16), zeros(4), u32(44100<<16))
}

func (t *trackSpec) trak(offsets []uint64, movieTS uint32) []byte {
	var dur uint64
	for range t.samples {
		dur += uint64(t.delta)
	}
	flags := t.flags
	if flags == 0 {
		flags = 3
	}
	tkDur := t.duration
	if tkDur == 0 && t.timescale > 0 {
		tkDur = dur * uint64(movieTS) / uint64(t.timescale)
	}
	var tkhd, mdhd []byte
	if t.v1 {
		tkhd = fullBox("tkhd", 1, flags, u64(0), u64(0), u32(t.id), u32(0), u64(tkDur), zeros(60))
		mdhd = fullBox("mdhd", 1, 0, u64(0), u64(0), u32(t.timescale), u64(dur), u16(packLang(t.lang)), u16(0))
	} else {
		tkhd = fullBox("tkhd", 0, flags, u32(0), u32(0), u32(t.id), u32(0), u32(uint32(tkDur)), zeros(60))
		mdhd = fullBox("mdhd", 0, 0, u32(0), u32(0), u32(t.timescale), u32(uint32(dur)), u16(packLang(t.lang)), u16(0))
	}
	hdlr := fullBox("hdlr", 0, 0, u32(0), []byte(t.handler), zeros(12), []byte("Handler\x00"))
	var entry []byte
	if t.handler == "soun" {
		entry = audioEntry(t.entry)
	} else {
		entry = box(t.entry, zeros(6), u16(1), zeros(16))
	}
	stsd := fullBox("stsd", 0, 0, u32(1), entry)
	stts := fullBox("stts", 0, 0, u32(1), u32(uint32(len(t.samples))), u32(t.delta))
	var stsc []byte
	ch := t.chunks()
	{
		var ents [][]byte
		prev := -1
		for i, c := range ch {
			if len(c) != prev {
				ents = append(ents, cat(u32(uint32(i+1)), u32(uint32(len(c))), u32(1)))
				prev = len(c)
			}
		}
		stsc = fullBox("stsc", 0, 0, u32(uint32(len(ents))), cat(ents...))
	}
	var sizes []byte
	switch t.stz2 {
	case 0:
		var tab [][]byte
		for _, s := range t.samples {
			tab = append(tab, u32(uint32(len(s))))
		}
		sizes = fullBox("stsz", 0, 0, u32(0), u32(uint32(len(t.samples))), cat(tab...))
	default:
		var tab []byte
		for i, s := range t.samples {
			switch t.stz2 {
			case 16:
				tab = append(tab, u16(uint16(len(s)))...)
			case 8:
				tab = append(tab, byte(len(s)))
			case 4:
				if i%2 == 0 {
					tab = append(tab, byte(len(s))<<4)
				} else {
					tab[len(tab)-1] |= byte(len(s)) & 0x0F
				}
			}
		}
		sizes = fullBox("stz2", 0, 0, zeros(3), u8(uint8(t.stz2)), u32(uint32(len(t.samples))), tab)
	}
	var co []byte
	if t.co64 {
		var tab [][]byte
		for _, o := range offsets {
			tab = append(tab, u64(uint64(int64(o)+t.offsetDelta)))
		}
		co = fullBox("co64", 0, 0, u32(uint32(len(offsets))), cat(tab...))
	} else {
		var tab [][]byte
		for _, o := range offsets {
			tab = append(tab, u32(uint32(int64(o)+t.offsetDelta)))
		}
		co = fullBox("stco", 0, 0, u32(uint32(len(offsets))), cat(tab...))
	}
	var tref []byte
	if len(t.chap) > 0 {
		var ids [][]byte
		for _, id := range t.chap {
			ids = append(ids, u32(id))
		}
		tref = box("tref", box("chap", ids...))
	}
	stbl := box("stbl", stsd, stts, stsc, sizes, co)
	minf := box("minf", stbl)
	mdia := box("mdia", mdhd, hdlr, minf)
	return box("trak", tkhd, tref, mdia)
}

// build lays the file out (two passes so chunk offsets are right) and returns its bytes.
func (s fileSpec) build() []byte {
	brand := s.brand
	if brand == "" {
		brand = "M4B "
	}
	var ftyp []byte
	if !s.noFtyp {
		ftyp = box("ftyp", []byte(brand), u32(0x200), []byte(brand), []byte("isom"))
	}
	// mdat payload: chunks in order, recording each chunk's offset within the payload.
	type chunkRef struct{ track, chunk int }
	var payload []byte
	rel := make([][]uint64, len(s.tracks))
	var order []chunkRef
	if s.interleave {
		for c := 0; ; c++ {
			found := false
			for ti := range s.tracks {
				if c < len(s.tracks[ti].chunks()) {
					order = append(order, chunkRef{ti, c})
					found = true
				}
			}
			if !found {
				break
			}
		}
	} else {
		for ti := range s.tracks {
			for c := range s.tracks[ti].chunks() {
				order = append(order, chunkRef{ti, c})
			}
		}
	}
	var payload2 []byte
	second := make([]bool, len(s.tracks))
	for _, r := range order {
		if s.textMdat && s.tracks[r.track].handler == "text" {
			second[r.track] = true
			rel[r.track] = append(rel[r.track], uint64(len(payload2)))
			payload2 = append(payload2, cat(s.tracks[r.track].chunks()[r.chunk]...)...)
			continue
		}
		rel[r.track] = append(rel[r.track], uint64(len(payload)))
		payload = append(payload, cat(s.tracks[r.track].chunks()[r.chunk]...)...)
	}
	mdatHdr := 8
	if s.mdatLarge {
		mdatHdr = 16
	}
	moov := func(base uint64) []byte {
		var traks [][]byte
		var maxDur uint64
		for ti := range s.tracks {
			offs := make([]uint64, len(rel[ti]))
			for i, r := range rel[ti] {
				offs[i] = base + r
				if second[ti] {
					offs[i] = base + uint64(len(payload)) + 8 + r
				}
			}
			traks = append(traks, s.tracks[ti].trak(offs, 1000))
		}
		for _, t := range s.tracks {
			if t.timescale > 0 {
				maxDur = max(maxDur, uint64(len(t.samples))*uint64(t.delta)*1000/uint64(t.timescale))
			}
		}
		if s.mvhdDur != 0 {
			maxDur = s.mvhdDur
		}
		var mvhd []byte
		if s.mvhdV1 {
			mvhd = fullBox("mvhd", 1, 0, u64(0), u64(0), u32(1000), u64(maxDur), zeros(76), u32(uint32(len(s.tracks)+1)))
		} else {
			mvhd = fullBox("mvhd", 0, 0, u32(0), u32(0), u32(1000), u32(uint32(maxDur)), zeros(76), u32(uint32(len(s.tracks)+1)))
		}
		var udta []byte
		if len(s.udta) > 0 {
			udta = box("udta", s.udta...)
		}
		return box("moov", mvhd, cat(traks...), udta)
	}
	mdat := func() []byte {
		switch {
		case s.mdatLarge:
			return largeBox("mdat", payload)
		case s.mdatZero:
			return zeroBox("mdat", payload)
		}
		if s.textMdat {
			return cat(box("mdat", payload), box("mdat", payload2))
		}
		return box("mdat", payload)
	}
	extra := cat(s.extraTop...)
	if s.mdatZero {
		// size 0 must be the last box; put moov first.
		m := moov(0)
		base := uint64(len(ftyp) + len(m) + mdatHdr)
		return cat(ftyp, moov(base), mdat())
	}
	if s.moovFirst {
		m := moov(0)
		base := uint64(len(ftyp) + len(m) + mdatHdr)
		return cat(ftyp, moov(base), mdat(), extra)
	}
	base := uint64(len(ftyp) + mdatHdr)
	return cat(ftyp, mdat(), moov(base), extra)
}

// Metadata atom helpers.

func dataAtom(typ uint32, payload []byte) []byte {
	return box("data", u8(0), []byte{byte(typ >> 16), byte(typ >> 8), byte(typ)}, u32(0), payload)
}

func textItem(name, value string) []byte { return box(name, dataAtom(1, []byte(value))) }

func freeform(mean, name, value string) []byte {
	return box("----", fullBox("mean", 0, 0, []byte(mean)), fullBox("name", 0, 0, []byte(name)), dataAtom(1, []byte(value)))
}

func itunesMeta(items ...[]byte) []byte {
	return fullBox("meta", 0, 0, fullBox("hdlr", 0, 0, u32(0), []byte("mdir"), []byte("appl"), zeros(9)), box("ilst", items...))
}

func chplBox(version uint8, titles ...string) []byte {
	var ents [][]byte
	for i, t := range titles {
		ents = append(ents, u64(uint64(i)*10_000_000), u8(uint8(len(t))), []byte(t))
	}
	if version == 1 {
		return fullBox("chpl", 1, 0, u32(0), u8(uint8(len(titles))), cat(ents...))
	}
	return fullBox("chpl", 0, 0, u8(uint8(len(titles))), cat(ents...))
}

// writeTemp writes data to a temp file and returns its path.
func writeTemp(t *testing.T, name string, data []byte) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, data, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

// parseBytes walks an in-memory file.
func parseBytes(b []byte) *File { return Parse(bytes.NewReader(b), int64(len(b))) }

// sparse is a ReaderAt over a head of real bytes followed by zeros up to size, so multi-GiB layouts can be
// walked without disk space.
type sparse struct {
	head []byte
	size int64
}

func (s sparse) ReadAt(p []byte, off int64) (int, error) {
	if off >= s.size {
		return 0, io.EOF
	}
	n := len(p)
	if int64(n) > s.size-off {
		n = int(s.size - off)
	}
	for i := 0; i < n; i++ {
		o := off + int64(i)
		if o < int64(len(s.head)) {
			p[i] = s.head[o]
		} else {
			p[i] = 0
		}
	}
	if n < len(p) {
		return n, io.EOF
	}
	return n, nil
}
