package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func box(typ string, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	out := make([]byte, 8, 8+len(body))
	binary.BigEndian.PutUint32(out, uint32(8+len(body)))
	out = append(out[:4], []byte(latin1(typ))...)
	return append(out, body...)
}

func latin1(s string) string {
	var b []byte
	for _, r := range s {
		b = append(b, byte(r))
	}
	return string(b)
}

func u32(vs ...uint32) []byte {
	out := make([]byte, 4*len(vs))
	for i, v := range vs {
		binary.BigEndian.PutUint32(out[4*i:], v)
	}
	return out
}

func u16(v uint16) []byte { return []byte{byte(v >> 8), byte(v)} }

// tinyMP4 builds ftyp + mdat(3 samples) + moov with one soun trak, a QT
// chapter text trak, chpl and an ilst; moov at the tail like ffmpeg -f ipod.
func tinyMP4(t *testing.T) (string, []byte) {
	t.Helper()
	ftyp := box("ftyp", []byte("M4A "), u32(0), []byte("M4A isom"))
	samples := []byte("AAAABBBBBBCC")          // sizes 4, 6, 2
	chap := append(u16(5), []byte("Intro")...) // QT text sample
	mdat := box("mdat", samples, chap)
	mdatPayload := uint32(len(ftyp) + 8)
	chapOff := mdatPayload + uint32(len(samples))
	lang := uint16('e'-0x60)<<10 | uint16('n'-0x60)<<5 | uint16('g'-0x60)
	stbl := func(entry string, sizes []uint32, chunk uint32) []byte {
		stsz := append(u32(0, 0, uint32(len(sizes))), u32(sizes...)...)
		return box("stbl",
			box("stsd", u32(0, 1), box(entry, make([]byte, 8))),
			box("stts", u32(0, 1, uint32(len(sizes)), 1024)),
			box("stsc", u32(0, 1, 1, uint32(len(sizes)), 1)),
			box("stsz", stsz),
			box("stco", u32(0, 1, chunk)))
	}
	trak := func(id uint32, handler, entry string, sizes []uint32, chunk uint32, extra ...[]byte) []byte {
		tkhd := append(u32(3, 0, 0, id, 0, 3072), make([]byte, 60)...)
		mdhd := append(u32(0, 0, 0, 44100, 3072), append(u16(lang), u16(0)...)...)
		parts := [][]byte{box("tkhd", tkhd)}
		parts = append(parts, extra...)
		parts = append(parts, box("mdia", box("mdhd", mdhd), box("hdlr", u32(0, 0), []byte(handler), make([]byte, 13)),
			box("minf", stbl(entry, sizes, chunk))))
		return box("trak", parts...)
	}
	mvhd := append(u32(0, 0, 0, 1000, 70), make([]byte, 80)...)
	chpl := append(append(u32(0x01000000, 0), 1), append(append(make([]byte, 8), 5), []byte("Intro")...)...)
	ilst := box("ilst",
		box("©nam", box("data", u32(1, 0), []byte("The Test Book"))),
		box("----", box("mean", u32(0), []byte("com.apple.iTunes")), box("name", u32(0), []byte("ISBN")), box("data", u32(1, 0), []byte("9780306406157"))))
	moov := box("moov", box("mvhd", mvhd),
		trak(1, "soun", "mp4a", []uint32{4, 6, 2}, mdatPayload, box("tref", box("chap", u32(2)))),
		trak(2, "text", "text", []uint32{uint32(len(chap))}, chapOff),
		box("udta", box("chpl", chpl), box("meta", u32(0), box("hdlr", u32(0, 0), []byte("mdir"), make([]byte, 13)), ilst)))
	data := bytes.Join([][]byte{ftyp, mdat, moov}, nil)
	p := filepath.Join(t.TempDir(), "tiny.m4b")
	require.NoError(t, os.WriteFile(p, data, 0o644))
	return p, samples
}

func TestReadMP4(t *testing.T) {
	p, samples := tinyMP4(t)
	m, err := ReadMP4(p)
	require.NoError(t, err)
	assert.Empty(t, m.Problems)
	assert.Equal(t, []string{"ftyp", "mdat", "moov"}, m.TopTypes())
	assert.EqualValues(t, 1000, m.MovieTimescale)
	require.Len(t, m.Tracks, 2)
	a := m.AudioTrack()
	assert.Equal(t, "eng", a.Language)
	assert.Equal(t, "mp4a", a.SampleEntry)
	assert.Equal(t, []uint32{2}, a.ChapRefs)
	assert.Equal(t, []string{"The Test Book"}, m.Item("©nam").Text())
	assert.Equal(t, []string{"9780306406157"}, m.Item("----:com.apple.iTunes:ISBN").Text())
	assert.Equal(t, []string{"mdir"}, m.MetaHandlers)
	assert.Equal(t, []MP4Chapter{{Title: "Intro", StartMs: 0}}, m.Chpl)
	qt, ct, err := m.QTChapters()
	require.NoError(t, err)
	assert.EqualValues(t, 2, ct.ID)
	assert.Equal(t, []MP4Chapter{{Title: "Intro", StartMs: 0}}, qt)

	sum := sha256.Sum256(samples)
	h, err := m.SampleHash(a)
	require.NoError(t, err)
	assert.Equal(t, hex.EncodeToString(sum[:]), h)
	offs, err := a.SampleOffsets()
	require.NoError(t, err)
	for _, s := range offs {
		assert.True(t, m.InMdat(s[0], s[1]))
	}
	assert.False(t, m.InMdat(0, 4), "ftyp is not mdat")
}

func TestRetypeAndSetLanguage(t *testing.T) {
	p, _ := tinyMP4(t)
	n, err := RetypeBoxes(p, func(m *MP4File, b *Box) bool {
		if b.Type == "tref" || b.Type == "chpl" {
			return true
		}
		tr := m.TrackOf(b)
		return b.Type == "trak" && tr != nil && tr.Handler == "text"
	}, "free")
	require.NoError(t, err)
	assert.Equal(t, 3, n)
	require.NoError(t, SetMdhdLanguage(p, "deu"))
	m, err := ReadMP4(p)
	require.NoError(t, err)
	require.Len(t, m.Tracks, 1)
	assert.False(t, m.HasChpl)
	assert.Empty(t, m.AudioTrack().ChapRefs)
	assert.Equal(t, "deu", m.AudioTrack().Language)
}

func synchsafeBytes(n int) []byte {
	return []byte{byte(n >> 21 & 0x7f), byte(n >> 14 & 0x7f), byte(n >> 7 & 0x7f), byte(n & 0x7f)}
}

func id3Frame(id string, body []byte) []byte {
	return append(append([]byte(id), synchsafeBytes(len(body))...), append([]byte{0, 0}, body...)...)
}

func TestReadMP3(t *testing.T) {
	frames := bytes.Join([][]byte{
		id3Frame("TIT2", []byte("\x03The Test Book")),
		id3Frame("TPE1", []byte("\x03Jane Doe\x00Max")),
		id3Frame("TXXX", []byte("\x03ISBN\x009780306406157")),
		id3Frame("COMM", []byte("\x03eng\x00A synopsis")),
		id3Frame("TCOM", []byte("\x01\xff\xfeJ\x00o\x00\x00\x00")),
	}, nil)
	frames = append(frames, make([]byte, 16)...) // padding
	tag := append(append([]byte("ID3\x04\x00\x00"), synchsafeBytes(len(frames))...), frames...)
	audio := []byte("\xff\xfb\x90\x00XINGframe-bytes")
	ape := append(append([]byte("APETAGEX"), u32le(2000, 32, 0, 0)...), make([]byte, 8)...)
	v1 := append([]byte("TAG"), make([]byte, 125)...)
	p := filepath.Join(t.TempDir(), "a.mp3")
	require.NoError(t, os.WriteFile(p, bytes.Join([][]byte{tag, audio, ape, v1}, nil), 0o644))

	m, err := ReadMP3(p)
	require.NoError(t, err)
	assert.Empty(t, m.Problems)
	assert.Equal(t, 4, m.ID3Version)
	assert.True(t, m.HasID3v1)
	assert.True(t, m.HasAPE)
	assert.Equal(t, []string{"The Test Book"}, m.Frame("TIT2", "")[0].Values)
	assert.Equal(t, []string{"Jane Doe", "Max"}, m.Frame("TPE1", "")[0].Values)
	assert.Equal(t, []string{"9780306406157"}, m.Frame("TXXX", "isbn")[0].Values)
	assert.Equal(t, "eng", m.Frame("COMM", "*")[0].Lang)
	assert.Equal(t, []string{"A synopsis"}, m.Frame("COMM", "")[0].Values)
	assert.Equal(t, []string{"Jo"}, m.Frame("TCOM", "")[0].Values)
	h, err := m.AudioHash()
	require.NoError(t, err)
	sum := sha256.Sum256(audio)
	assert.Equal(t, hex.EncodeToString(sum[:]), h, "hash covers only the frames between the tags")
}

func u32le(vs ...uint32) []byte {
	out := make([]byte, 4*len(vs))
	for i, v := range vs {
		binary.LittleEndian.PutUint32(out[4*i:], v)
	}
	return out
}

func TestFLACReadRewrite(t *testing.T) {
	si := make([]byte, 34)
	binary.BigEndian.PutUint16(si[0:], 4096)
	binary.BigEndian.PutUint16(si[2:], 4096)
	// 44100 Hz, 2 channels, 16 bits, 441000 samples
	v := uint64(44100)<<44 | uint64(1)<<41 | uint64(15)<<36 | 441000
	binary.BigEndian.PutUint64(si[10:], v)
	copy(si[18:], bytes.Repeat([]byte{0xab}, 16))
	vc := VorbisComment("ref", []string{"AUTHOR=Jane Doe", "title=The Test Book"})
	var buf bytes.Buffer
	buf.WriteString("fLaC")
	for i, b := range []FLACBlock{{FLACStreamInfo, si}, {FLACVorbisComment, vc}, {FLACPadding, make([]byte, 10)}} {
		h := byte(b.Type)
		if i == 2 {
			h |= 0x80
		}
		buf.Write([]byte{h, 0, byte(len(b.Data) >> 8), byte(len(b.Data))})
		buf.Write(b.Data)
	}
	frames := []byte("\xff\xf8frames")
	buf.Write(frames)
	p := filepath.Join(t.TempDir(), "a.flac")
	require.NoError(t, os.WriteFile(p, buf.Bytes(), 0o644))

	f, err := ReadFLAC(p)
	require.NoError(t, err)
	assert.Equal(t, 44100, f.SampleRate)
	assert.Equal(t, 2, f.Channels)
	assert.Equal(t, 16, f.BitsPerSamp)
	assert.EqualValues(t, 441000, f.Samples)
	assert.Equal(t, strings.Repeat("ab", 16), f.MD5())
	assert.Equal(t, []string{"The Test Book"}, f.Field("TITLE"))
	assert.Equal(t, map[string]int{"AUTHOR": 1, "TITLE": 1}, f.Keys())
	h1, err := f.AudioHash()
	require.NoError(t, err)

	require.NoError(t, RewriteFLACMetadata(p, func(bl []FLACBlock) []FLACBlock {
		copy(bl[0].Data[18:34], make([]byte, 16))
		return append(bl[:2], FLACBlock{FLACSeekTable, make([]byte, 18)}, FLACBlock{FLACPadding, make([]byte, 100)})
	}))
	f2, err := ReadFLAC(p)
	require.NoError(t, err)
	assert.Equal(t, strings.Repeat("0", 32), f2.MD5())
	assert.Equal(t, 1, f2.Count(FLACSeekTable))
	h2, err := f2.AudioHash()
	require.NoError(t, err)
	assert.Equal(t, h1, h2, "frames untouched by a metadata rewrite")
}
