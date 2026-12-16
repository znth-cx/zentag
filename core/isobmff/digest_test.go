package isobmff

import (
	"bytes"
	"crypto/sha256"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func concat(ss [][]byte) []byte {
	var out []byte
	for _, s := range ss {
		out = append(out, s...)
	}
	return out
}

// fragSamples are the samples every fragmented test file carries, split over two fragments.
var fragSamples = samplesOf(9, 30, 5)

// fragmentedFile builds a fragmented file: empty moov with mvex/trex, then two moof+mdat pairs.
// mode: "moof" (default-base-is-moof + data_offset), "implicit" (no base flags, data_offset from the moof),
// "explicit" (base-data-offset), "continue" (explicit base, second trun without data_offset), "trex"
// (constant sizes from trex, no per-sample sizes).
func fragmentedFile(mode string) []byte {
	samples := fragSamples
	if mode == "trex" {
		samples = make([][]byte, 9)
		for i := range samples {
			samples[i] = bytes.Repeat([]byte{byte(i + 1)}, 32)
		}
	}
	ftyp := box("ftyp", []byte("iso6"), u32(0), []byte("iso6"))
	trak := box("trak",
		fullBox("tkhd", 0, 3, zeros(8), u32(1), zeros(4), u32(0), zeros(60)),
		box("mdia",
			fullBox("mdhd", 0, 0, zeros(8), u32(44100), u32(0), u16(packLang("eng")), u16(0)),
			fullBox("hdlr", 0, 0, u32(0), []byte("soun"), zeros(12), []byte("\x00")),
			box("minf", box("stbl",
				fullBox("stsd", 0, 0, u32(1), audioEntry("mp4a")),
				fullBox("stts", 0, 0, u32(0)), fullBox("stsc", 0, 0, u32(0)),
				fullBox("stsz", 0, 0, u32(0), u32(0)), fullBox("stco", 0, 0, u32(0))))))
	trex := fullBox("trex", 0, 0, u32(1), u32(1), u32(1024), u32(32), u32(0))
	moov := box("moov", fullBox("mvhd", 0, 0, zeros(8), u32(1000), u32(0), zeros(76), u32(2)), trak, box("mvex", trex))
	out := cat(ftyp, moov)
	for seq, part := range [][][]byte{samples[:4], samples[4:]} {
		moofAt := len(out)
		build := func(dataStart int) []byte {
			var tfhd, trun []byte
			var sizes [][]byte
			for _, s := range part {
				sizes = append(sizes, u32(uint32(len(s))))
			}
			switch mode {
			case "moof":
				tfhd = fullBox("tfhd", 0, tfhdDefaultBaseIsMoof, u32(1))
				trun = fullBox("trun", 0, trunDataOffset|trunSampleSize, u32(uint32(len(part))), u32(uint32(dataStart-moofAt)), cat(sizes...))
			case "implicit":
				tfhd = fullBox("tfhd", 0, 0, u32(1))
				trun = fullBox("trun", 0, trunDataOffset|trunSampleSize, u32(uint32(len(part))), u32(uint32(dataStart-moofAt)), cat(sizes...))
			case "explicit":
				tfhd = fullBox("tfhd", 0, tfhdBaseDataOffset, u32(1), u64(uint64(dataStart)))
				trun = fullBox("trun", 0, trunDataOffset|trunSampleSize, u32(uint32(len(part))), u32(0), cat(sizes...))
			case "continue":
				tfhd = fullBox("tfhd", 0, tfhdBaseDataOffset, u32(1), u64(uint64(dataStart)))
				trun = cat(fullBox("trun", 0, trunSampleSize, u32(2), cat(sizes[:2]...)),
					fullBox("trun", 0, trunSampleSize, u32(uint32(len(part)-2)), cat(sizes[2:]...)))
			case "trex":
				tfhd = fullBox("tfhd", 0, tfhdDefaultBaseIsMoof, u32(1))
				trun = fullBox("trun", 0, trunDataOffset, u32(uint32(len(part))), u32(uint32(dataStart-moofAt)))
			default:
				panic("unknown mode " + mode)
			}
			return box("moof", fullBox("mfhd", 0, 0, u32(uint32(seq+1))), box("traf", tfhd, trun))
		}
		m := build(0)
		m = build(moofAt + len(m) + 8)
		out = cat(out, m, box("mdat", concat(part)))
	}
	return cat(out, box("mfra", fullBox("mfro", 0, 0, u32(16))))
}

func TestAudioSampleDigest(t *testing.T) {
	a := audioTrack(1, 11)
	a.chap = []uint32{2}
	want := sha256.Sum256(concat(a.samples))
	for _, s := range []fileSpec{
		{tracks: []trackSpec{a, chapterTrack(2, "A", "B")}},
		{tracks: []trackSpec{a, chapterTrack(2, "A", "B")}, interleave: true, moovFirst: true},
		{tracks: []trackSpec{chapterTrack(2, "A", "B"), a}, interleave: true},
		{tracks: []trackSpec{a}, mdatLarge: true},
	} {
		p := writeTemp(t, "a.m4b", s.build())
		f, err := Walk(p)
		require.NoError(t, err)
		sum, n, err := AudioSampleDigest(p, f.FirstAudio())
		require.NoError(t, err)
		assert.Equal(t, int64(11), n)
		assert.Equal(t, want, sum)
	}
	co := a
	co.co64 = true
	p := writeTemp(t, "co64.m4b", fileSpec{tracks: []trackSpec{co}}.build())
	sum, _, err := AudioSampleDigest(p, 0)
	require.NoError(t, err)
	assert.Equal(t, want, sum)
}

func TestAudioSampleDigest_Fragmented(t *testing.T) {
	for _, mode := range []string{"moof", "implicit", "explicit", "continue", "trex"} {
		t.Run(mode, func(t *testing.T) {
			data := fragmentedFile(mode)
			p := writeTemp(t, "frag.m4a", data)
			f, err := Walk(p)
			require.NoError(t, err)
			require.Empty(t, f.Errors)
			assert.True(t, f.HasMoof)
			assert.True(t, f.HasMfra)
			assert.True(t, f.HasMvex)
			assert.True(t, f.Fragmented())
			require.Len(t, f.Tracks, 1)
			assert.Equal(t, int64(9), f.Tracks[0].FragmentSamples())
			samples := fragSamples
			if mode == "trex" {
				samples = nil
				for i := 0; i < 9; i++ {
					samples = append(samples, bytes.Repeat([]byte{byte(i + 1)}, 32))
				}
			}
			sum, n, err := AudioSampleDigest(p, 0)
			require.NoError(t, err)
			assert.Equal(t, int64(9), n)
			assert.Equal(t, sha256.Sum256(concat(samples)), sum)
			assert.Equal(t, []ReasonCode{ReasonFragmented}, codes(f.Preflight()))
		})
	}
}

func TestAudioSampleDigest_Errors(t *testing.T) {
	p := writeTemp(t, "a.m4b", fileSpec{tracks: []trackSpec{audioTrack(1, 4)}}.build())
	_, _, err := AudioSampleDigest(p, 3)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "no track 3")
	_, _, err = AudioSampleDigest(p+".missing", 0)
	require.Error(t, err)

	// Chunk offsets beyond the end of the file.
	s := fileSpec{tracks: []trackSpec{audioTrack(1, 4)}}
	s.tracks[0].offsetDelta = 1 << 30
	p = writeTemp(t, "b.m4b", s.build())
	_, _, err = AudioSampleDigest(p, 0)
	require.Error(t, err)
	assert.Contains(t, err.Error(), "outside the file")

	// stsc that covers fewer samples than stsz declares.
	data := fileSpec{tracks: []trackSpec{audioTrack(1, 8)}}.build()
	i := bytes.Index(data, []byte("stsz"))
	copy(data[i+12:], u32(9))
	f := parseBytes(data)
	_, _, err = f.Tracks[0].digest(bytes.NewReader(data), int64(len(data)))
	require.Error(t, err)
	assert.Contains(t, codes2(f.Integrity()), ProblemSampleTable)
}

func TestIntegrity(t *testing.T) {
	good := basicSpec()
	assert.Empty(t, parseBytes(good.build()).Integrity())

	t.Run("chapter tkhd longer than the movie", func(t *testing.T) {
		s := basicSpec()
		s.tracks[1].duration = 999999
		assert.Equal(t, []ProblemCode{ProblemChapterDuration}, codes2(parseBytes(s.build()).Integrity()))
	})
	t.Run("two chapter tracks", func(t *testing.T) {
		s := basicSpec()
		s.tracks[0].chap = []uint32{2, 3}
		s.tracks = append(s.tracks, chapterTrack(3, "A", "B"))
		assert.Equal(t, []ProblemCode{ProblemChapterTracks}, codes2(parseBytes(s.build()).Integrity()))
	})
	t.Run("dangling chap", func(t *testing.T) {
		s := basicSpec()
		s.tracks[0].chap = []uint32{2, 7}
		assert.Equal(t, []ProblemCode{ProblemChapterRef}, codes2(parseBytes(s.build()).Integrity()))
	})
	t.Run("Nero count differs from QT", func(t *testing.T) {
		s := basicSpec()
		s.udta[1] = chplBox(1, "Intro")
		assert.Equal(t, []ProblemCode{ProblemChplCount}, codes2(parseBytes(s.build()).Integrity()))
	})
	t.Run("cover with two data children", func(t *testing.T) {
		s := basicSpec()
		s.udta[0] = itunesMeta(box("covr", dataAtom(13, []byte{1}), dataAtom(14, []byte{2})))
		assert.Equal(t, []ProblemCode{ProblemCover}, codes2(parseBytes(s.build()).Integrity()))
	})
	t.Run("cover of type 0", func(t *testing.T) {
		s := basicSpec()
		s.udta[0] = itunesMeta(box("covr", dataAtom(0, []byte{1})))
		ps := parseBytes(s.build()).Integrity()
		require.Len(t, ps, 1)
		assert.Equal(t, ProblemCover, ps[0].Code)
		assert.Contains(t, ps[0].String(), "type 0")
	})
	t.Run("no moov", func(t *testing.T) {
		ps := parseBytes(box("ftyp", []byte("M4B "), u32(0))).Integrity()
		assert.Equal(t, []ProblemCode{ProblemNoMoov}, codes2(ps))
	})
	t.Run("walk error", func(t *testing.T) {
		ps := parseBytes(cat(good.build(), []byte{9})).Integrity()
		assert.Equal(t, []ProblemCode{ProblemWalk}, codes2(ps))
	})
}
