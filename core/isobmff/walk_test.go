package isobmff

import (
	"bytes"
	"crypto/sha256"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func basicSpec() fileSpec {
	a := audioTrack(1, 10)
	a.chap = []uint32{2}
	return fileSpec{
		tracks: []trackSpec{a, chapterTrack(2, "Intro", "Chapter 2")},
		udta: [][]byte{
			itunesMeta(
				textItem("\xa9nam", "Title"),
				box("covr", dataAtom(13, []byte{0xFF, 0xD8, 0xFF, 0xE0})),
				freeform("com.apple.iTunes", "SERIES", "Series A"),
			),
			chplBox(1, "Intro", "Chapter 2"),
		},
	}
}

func TestWalk_Basic(t *testing.T) {
	data := basicSpec().build()
	p := writeTemp(t, "basic.m4b", data)
	f, err := Walk(p)
	require.NoError(t, err)
	assert.Empty(t, f.Errors)
	assert.Equal(t, p, f.Path)
	assert.Equal(t, int64(len(data)), f.Size)

	var top []string
	for _, b := range f.Top {
		top = append(top, b.Type)
	}
	assert.Equal(t, []string{"ftyp", "mdat", "moov"}, top)
	require.NotNil(t, f.Ftyp)
	assert.Equal(t, "M4B ", f.Ftyp.Major)
	assert.Equal(t, []string{"M4B ", "isom"}, f.Ftyp.Compatible)
	require.NotNil(t, f.Mvhd)
	assert.Equal(t, uint32(1000), f.Mvhd.Timescale)
	assert.Equal(t, uint32(3), f.Mvhd.NextTrackID)
	require.Len(t, f.Mdats, 1)

	require.Len(t, f.Tracks, 2)
	a := f.Tracks[0]
	assert.Equal(t, 0, f.FirstAudio())
	assert.Equal(t, "soun", a.Handler)
	assert.Equal(t, "mp4a", a.SampleEntry)
	assert.Equal(t, uint32(44100), a.SampleRate)
	assert.Equal(t, uint16(2), a.Channels)
	assert.Equal(t, "eng", a.Language())
	assert.Equal(t, uint32(1), a.TrackID())
	assert.True(t, a.Tkhd.Enabled())
	assert.Equal(t, []uint32{2}, a.ChapterIDs())
	assert.Equal(t, uint32(10), a.SampleCount)
	assert.Equal(t, "stco", a.ChunkTable)
	assert.Len(t, a.Chunks, 3)
	assert.Equal(t, int64(10), a.Covered)
	for _, c := range a.Chunks {
		assert.True(t, c.InMdat)
	}
	assert.Equal(t, []SttsEntry{{10, 1024}}, a.Stts)
	assert.False(t, a.Dolby())
	assert.False(t, f.DRM())

	ch := f.Tracks[1]
	assert.False(t, ch.Tkhd.Enabled())
	assert.Equal(t, []*Track{ch}, f.ChapterTracks())
	require.Len(t, ch.Chapters, 2)
	assert.Equal(t, "Intro", ch.Chapters[0].Title)
	assert.Equal(t, "utf-8", ch.Chapters[0].Enc)
	assert.True(t, ch.Chapters[0].HasEncd)
	assert.Equal(t, uint32(0x100), ch.Chapters[0].Encd)
	assert.Equal(t, 1000.0, ch.Chapters[1].StartMs)

	require.Len(t, f.Metas, 1)
	assert.Equal(t, "mdir", f.Metas[0].Handler)
	assert.True(t, f.Metas[0].Box.FullBox)
	assert.False(t, f.Metas[0].HasKeys)
	assert.Equal(t, 1, f.ILSTs)
	require.Len(t, f.Items, 3)
	nam := f.ItemsNamed("\xa9nam")
	require.Len(t, nam, 1)
	assert.Equal(t, uint32(1), nam[0].Data[0].Type)
	assert.Equal(t, "Title", string(nam[0].Data[0].Payload))
	cov := f.ItemsNamed("covr")
	require.Len(t, cov, 1)
	assert.Equal(t, uint32(13), cov[0].Data[0].Type)
	assert.Equal(t, sha256.Sum256([]byte{0xFF, 0xD8, 0xFF, 0xE0}), cov[0].Data[0].SHA256)
	ser := f.ItemsNamed("----:com.apple.iTunes:SERIES")
	require.Len(t, ser, 1)
	assert.Equal(t, "Series A", string(ser[0].Data[0].Payload))

	require.Len(t, f.Chpl, 1)
	assert.Equal(t, uint8(1), f.Chpl[0].Version)
	assert.Equal(t, 2, f.Chpl[0].Count)
	assert.Equal(t, "Chapter 2", string(f.Chpl[0].Chapters[1].Title))
	assert.Equal(t, 1000.0, f.Chpl[0].Chapters[1].StartMs)
	assert.False(t, f.Fragmented())
	assert.Empty(t, f.Preflight())
	assert.Empty(t, f.Integrity())
}

func TestWalk_HeaderVariants(t *testing.T) {
	t.Run("largesize mdat", func(t *testing.T) {
		s := basicSpec()
		s.mdatLarge = true
		f := parseBytes(s.build())
		assert.Empty(t, f.Errors)
		require.Len(t, f.Mdats, 1)
		assert.Equal(t, uint32(1), f.Mdats[0].SizeField)
		assert.Equal(t, int64(16), f.Mdats[0].Header)
		assert.True(t, f.Tracks[0].Chunks[0].InMdat)
	})
	t.Run("mdat size 0", func(t *testing.T) {
		s := fileSpec{tracks: []trackSpec{audioTrack(1, 10)}, mdatZero: true}
		data := s.build()
		f := parseBytes(data)
		assert.Empty(t, f.Errors)
		require.Len(t, f.Mdats, 1)
		assert.Equal(t, uint32(0), f.Mdats[0].SizeField)
		assert.Equal(t, int64(len(data)), f.Mdats[0].End())
		assert.Equal(t, []ReasonCode{ReasonMdatToEOF}, codes(f.Preflight()))
	})
	t.Run("co64 and v1 headers", func(t *testing.T) {
		s := basicSpec()
		s.mvhdV1 = true
		s.tracks[0].co64 = true
		s.tracks[0].v1 = true
		f := parseBytes(s.build())
		assert.Empty(t, f.Errors)
		assert.Equal(t, uint8(1), f.Mvhd.Version)
		assert.Equal(t, uint32(3), f.Mvhd.NextTrackID)
		a := f.Tracks[0]
		assert.Equal(t, "co64", a.ChunkTable)
		assert.Equal(t, uint8(1), a.Tkhd.Version)
		assert.Equal(t, uint8(1), a.Mdhd.Version)
		assert.Equal(t, "eng", a.Language())
		assert.Equal(t, uint64(10*1024), a.Mdhd.Duration)
		for _, c := range a.Chunks {
			assert.True(t, c.InMdat)
		}
	})
	t.Run("uuid header", func(t *testing.T) {
		s := basicSpec()
		s.extraTop = [][]byte{box("uuid", bytes.Repeat([]byte{0xAB}, 16), []byte("payload"))}
		f := parseBytes(s.build())
		assert.Empty(t, f.Errors)
		last := f.Top[len(f.Top)-1]
		assert.Equal(t, "uuid", last.Type)
		assert.Equal(t, int64(24), last.Header)
	})
	t.Run("quicktime meta without full box", func(t *testing.T) {
		s := basicSpec()
		s.udta = [][]byte{box("meta", fullBox("hdlr", 0, 0, u32(0), []byte("mdir"), zeros(12)), box("ilst", textItem("\xa9nam", "T")))}
		f := parseBytes(s.build())
		assert.Empty(t, f.Errors)
		require.Len(t, f.Metas, 1)
		assert.False(t, f.Metas[0].Box.FullBox)
		assert.Equal(t, "mdir", f.Metas[0].Handler)
		require.Len(t, f.Items, 1)
		assert.Empty(t, f.Preflight(), "an M4B brand with a QuickTime-style meta is not a trigger")
		s.brand = "qt  "
		f = parseBytes(s.build())
		assert.Equal(t, []ReasonCode{ReasonQuickTimeMeta}, codes(f.Preflight()))
	})
}

func TestWalk_SampleSizeTables(t *testing.T) {
	for _, field := range []int{4, 8, 16} {
		s := fileSpec{tracks: []trackSpec{{id: 1, handler: "soun", entry: "mp4a", samples: samplesOf(7, 3, 1), perChunk: 2,
			timescale: 44100, delta: 1024, lang: "eng", stz2: field}}}
		data := s.build()
		f := parseBytes(data)
		require.Empty(t, f.Errors, "stz2 %d", field)
		a := f.Tracks[0]
		assert.Equal(t, "stz2", a.SizeTable)
		assert.Equal(t, int64(7), a.Covered)
		var want []byte
		for _, x := range s.tracks[0].samples {
			want = append(want, x...)
		}
		sum, n, err := a.digest(bytes.NewReader(data), int64(len(data)))
		require.NoError(t, err)
		assert.Equal(t, int64(7), n)
		assert.Equal(t, sha256.Sum256(want), sum, "stz2 %d", field)
	}
}

func TestWalk_QTChapterEncodings(t *testing.T) {
	be := append([]byte{0xFE, 0xFF}, 0x00, 'K', 0x00, 0xE4)
	le := append([]byte{0xFF, 0xFE}, 'K', 0x00, 0xE4, 0x00)
	odd := append([]byte{0xFE, 0xFF}, 0x00, 'K', 0x00)
	ct := trackSpec{id: 2, handler: "text", entry: "text", timescale: 600, delta: 300, flags: 2,
		samples: [][]byte{chapterSample(be, false), chapterSample(le, false), chapterSample(odd, false), chapterSample([]byte("plain"), true)}}
	a := audioTrack(1, 4)
	a.chap = []uint32{2}
	f := parseBytes(fileSpec{tracks: []trackSpec{a, ct}}.build())
	require.Empty(t, f.Errors)
	ch := f.Tracks[1].Chapters
	require.Len(t, ch, 4)
	assert.Equal(t, "Kä", ch[0].Title)
	assert.Equal(t, "utf-16", ch[0].Enc)
	assert.False(t, ch[0].HasEncd)
	assert.Equal(t, "Kä", ch[1].Title)
	assert.Equal(t, "K�", ch[2].Title)
	assert.Equal(t, "plain", ch[3].Title)
	assert.True(t, ch[3].HasEncd)
	assert.Equal(t, uint64(900), ch[3].Start)
	assert.Equal(t, 1500.0, ch[3].StartMs)
}

func TestWalk_MdtaKeys(t *testing.T) {
	keys := fullBox("keys", 0, 0, u32(2), box("mdta", []byte("artist")), box("mdta", []byte("SERIES")))
	ilst := box("ilst", box("\x00\x00\x00\x01", dataAtom(1, []byte("A"))), box("\x00\x00\x00\x02", dataAtom(1, []byte("S"))))
	meta := fullBox("meta", 0, 0, fullBox("hdlr", 0, 0, u32(0), []byte("mdta"), zeros(12)), keys, ilst)
	s := fileSpec{tracks: []trackSpec{audioTrack(1, 4)}, udta: [][]byte{meta}}
	f := parseBytes(s.build())
	require.Empty(t, f.Errors)
	require.Len(t, f.Keys, 1)
	assert.Equal(t, []Key{{"mdta", "artist"}, {"mdta", "SERIES"}}, f.Keys[0].Keys)
	require.Len(t, f.Metas, 1)
	assert.Equal(t, "mdta", f.Metas[0].Handler)
	assert.True(t, f.Metas[0].HasKeys)
	require.Len(t, f.Items, 2)
	assert.Equal(t, "\x00\x00\x00\x02", f.Items[1].Name)
	assert.Equal(t, []ReasonCode{ReasonMdtaMetadata}, codes(f.Preflight()))
}

func TestWalk_ItemDetails(t *testing.T) {
	raw := box("\xa9cmt", []byte("not an atom")) // children cannot be parsed
	noName := box("----", fullBox("mean", 0, 0, []byte("org.ffmpeg")), dataAtom(1, []byte("v")))
	other := box("\xa9too", box("itif", u32(1)), dataAtom(1, []byte("x")))
	multi := box("\xa9ART", dataAtom(1, []byte("A")), dataAtom(1, []byte("B")))
	f := parseBytes(fileSpec{tracks: []trackSpec{audioTrack(1, 4)}, udta: [][]byte{itunesMeta(raw, noName, other, multi)}}.build())
	require.Len(t, f.Items, 4)
	assert.True(t, f.Items[0].Raw)
	assert.Equal(t, "----:org.ffmpeg:None", f.Items[1].Key())
	assert.Equal(t, []string{"itif"}, f.Items[2].Other)
	assert.Len(t, f.Items[3].Data, 2)
}

func TestWalk_Errors(t *testing.T) {
	t.Run("child larger than parent", func(t *testing.T) {
		data := cat(box("ftyp", []byte("M4B "), u32(0)), box("moov", cat(u32(100), []byte("trak"))))
		f := parseBytes(data)
		require.Len(t, f.Errors, 1)
		assert.Equal(t, "atom size out of parent bounds", f.Errors[0].Msg)
		assert.Equal(t, "/moov", f.Errors[0].Path)
		assert.Equal(t, "trak", f.Errors[0].Type)
	})
	t.Run("trailing bytes", func(t *testing.T) {
		f := parseBytes(cat(box("ftyp", []byte("M4B "), u32(0)), []byte{1, 2, 3}))
		require.Len(t, f.Errors, 1)
		assert.Equal(t, "trailing 3 bytes", f.Errors[0].Msg)
	})
	t.Run("stco count larger than table", func(t *testing.T) {
		s := basicSpec()
		data := s.build()
		i := bytes.Index(data, []byte("stco"))
		copy(data[i+8:], u32(1000))
		f := parseBytes(data)
		require.NotEmpty(t, f.Errors)
		assert.Equal(t, "stco count 1000 > available 3", f.Errors[0].Msg)
	})
	t.Run("chunk outside mdat", func(t *testing.T) {
		s := basicSpec()
		s.tracks[0].offsetDelta = 1 << 20
		f := parseBytes(s.build())
		require.NotEmpty(t, f.Errors)
		assert.Equal(t, "chunk outside mdat", f.Errors[0].Msg)
		assert.Equal(t, int64(1), f.Errors[0].Track)
		assert.Contains(t, codes2(f.Integrity()), ProblemChunkOutside)
	})
	t.Run("chpl truncated", func(t *testing.T) {
		s := basicSpec()
		s.udta = [][]byte{fullBox("chpl", 1, 0, u32(0), u8(3), u64(0), u8(1), []byte("A"))}
		f := parseBytes(s.build())
		require.Len(t, f.Errors, 1)
		assert.Equal(t, "chpl truncated", f.Errors[0].Msg)
		assert.Equal(t, 3, f.Chpl[0].Count)
		assert.Len(t, f.Chpl[0].Chapters, 1)
	})
	t.Run("walk guard on deep nesting", func(t *testing.T) {
		b := box("free")
		for i := 0; i < 70; i++ {
			b = box("udta", b)
		}
		f := parseBytes(b)
		require.Len(t, f.Errors, 1)
		assert.Equal(t, "walk guard", f.Errors[0].Msg)
	})
	t.Run("empty and tiny files", func(t *testing.T) {
		for _, d := range [][]byte{nil, {0}, []byte("ftyp"), cat(u32(1), []byte("mdat"), u32(0))} {
			f := parseBytes(d)
			assert.Empty(t, f.Tracks)
		}
	})
	t.Run("missing file", func(t *testing.T) {
		_, err := Walk("does-not-exist.m4b")
		require.Error(t, err)
		assert.Contains(t, err.Error(), "does-not-exist.m4b")
	})
}

// countingReader records every read so tests can prove the walker never reads the audio payload.
type countingReader struct {
	r     *bytes.Reader
	mu    sync.Mutex
	reads [][2]int64
}

func (c *countingReader) ReadAt(p []byte, off int64) (int, error) {
	c.mu.Lock()
	c.reads = append(c.reads, [2]int64{off, off + int64(len(p))})
	c.mu.Unlock()
	return c.r.ReadAt(p, off)
}

func TestWalk_DoesNotReadMdat(t *testing.T) {
	a := audioTrack(1, 2000)
	a.chap = []uint32{2}
	ct := chapterTrack(2, "One", "Two")
	data := fileSpec{tracks: []trackSpec{a, ct}, udta: [][]byte{itunesMeta(textItem("\xa9nam", "T"))}}.build()
	cr := &countingReader{r: bytes.NewReader(data)}
	f := Parse(cr, int64(len(data)))
	require.Empty(t, f.Errors)
	audio := map[[2]int64]bool{}
	for _, c := range f.Tracks[0].Chunks {
		audio[[2]int64{c.Offset, c.Offset + c.Size}] = true
	}
	var total int64
	for _, r := range cr.reads {
		total += r[1] - r[0]
		for c := range audio {
			if r[0] < c[1] && c[0] < r[1] && r[1]-r[0] > 16 {
				t.Errorf("read [%d, %d) overlaps audio chunk [%d, %d)", r[0], r[1], c[0], c[1])
			}
		}
	}
	assert.Less(t, total, int64(len(data))/2, "the walker read %d of %d bytes", total, len(data))
}

// TestWalk_Z5Layout walks a 4 GiB moov-head layout (no disk needed) and checks it is fast and flagged stco_overflow.
func TestWalk_Z5Layout(t *testing.T) {
	const size = 4293935742 // the size of a real just-under-4-GiB audiobook layout
	// 4095 chunks of 1 MiB at the head layout, last chunk offset ~2^32 - 2 MiB.
	n := 4095
	var stco [][]byte
	moovLen := 0
	head := func(base int) []byte {
		stco = stco[:0]
		for i := 0; i < n; i++ {
			stco = append(stco, u32(uint32(base+i*(1<<20))))
		}
		tr := box("trak",
			fullBox("tkhd", 0, 3, zeros(8), u32(1), zeros(4), u32(22364160), zeros(60)),
			box("mdia",
				fullBox("mdhd", 0, 0, zeros(8), u32(48000), u32(uint32(22364160)*48), u16(packLang("eng")), u16(0)),
				fullBox("hdlr", 0, 0, u32(0), []byte("soun"), zeros(12), []byte("\x00")),
				box("minf", box("stbl",
					fullBox("stsd", 0, 0, u32(1), audioEntry("ipcm")),
					fullBox("stts", 0, 0, u32(1), u32(uint32(n)*262144), u32(1)),
					fullBox("stsc", 0, 0, u32(1), u32(1), u32(262144), u32(1)),
					fullBox("stsz", 0, 0, u32(4), u32(uint32(n)*262144)),
					fullBox("stco", 0, 0, u32(uint32(n)), cat(stco...))))))
		ftyp := box("ftyp", []byte("M4B "), u32(0), []byte("M4B "))
		moov := box("moov", fullBox("mvhd", 0, 0, zeros(8), u32(1000), u32(22364160), zeros(76), u32(2)), tr)
		moovLen = len(ftyp) + len(moov)
		mdatSize := size - moovLen
		return cat(ftyp, moov, u32(uint32(mdatSize)), []byte("mdat"))
	}
	head(0)
	h := head(moovLen + 8)
	start := time.Now()
	f := Parse(sparse{head: h, size: size}, size)
	el := time.Since(start)
	require.Empty(t, f.Errors)
	assert.Less(t, el, 2*time.Second)
	assert.Equal(t, int64(n)*262144, f.Tracks[0].Covered)
	r := f.Preflight()
	assert.Equal(t, []ReasonCode{ReasonStcoOverflow}, codes(r))
	assert.True(t, strings.Contains(r[0].Detail, "2^32"))
	assert.Empty(t, f.PreflightGrowth(1<<10), "a 1 KiB growth still fits")
	assert.Empty(t, f.Integrity())
}

func codes(rs []Reason) []ReasonCode {
	var out []ReasonCode
	for _, r := range rs {
		out = append(out, r.Code)
	}
	return out
}

func codes2(ps []Problem) []ProblemCode {
	var out []ProblemCode
	for _, p := range ps {
		out = append(out, p.Code)
	}
	return out
}
