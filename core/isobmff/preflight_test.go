package isobmff

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestPreflight(t *testing.T) {
	withChap := func(s fileSpec) fileSpec {
		s.tracks[0].chap = []uint32{2}
		s.tracks = append(s.tracks, chapterTrack(2, "A", "B"))
		return s
	}
	audio := func() fileSpec { return fileSpec{tracks: []trackSpec{audioTrack(1, 8)}} }
	tests := []struct {
		name string
		data []byte
		want []ReasonCode
	}{
		{"clean moov tail", audio().build(), nil},
		{"clean moov head", func() []byte { s := audio(); s.moovFirst = true; return s.build() }(), nil},
		{"clean chapters, moov tail, interleaved", func() []byte { s := withChap(audio()); s.interleave = true; return s.build() }(), nil},
		{"chapters after the audio in the same mdat, moov head", func() []byte {
			s := withChap(audio())
			s.moovFirst = true
			return s.build()
		}(), []ReasonCode{ReasonChaptersInAudio}},
		{"clean chapters in their own mdat, moov head", func() []byte {
			s := withChap(audio())
			s.moovFirst, s.textMdat = true, true
			return s.build()
		}(), nil},
		{"interleaved chapters, moov head", func() []byte {
			s := withChap(audio())
			s.moovFirst, s.interleave = true, true
			return s.build()
		}(), []ReasonCode{ReasonChaptersInAudio}},
		{"fragmented", fragmentedFile("moof"), []ReasonCode{ReasonFragmented}},
		{"two audio tracks", fileSpec{tracks: []trackSpec{audioTrack(1, 4), audioTrack(2, 4)}}.build(), []ReasonCode{ReasonMultipleAudio}},
		{"video track", fileSpec{tracks: []trackSpec{audioTrack(1, 4),
			{id: 2, handler: "vide", entry: "jpeg", samples: samplesOf(1, 50, 9), timescale: 1000, delta: 40}}}.build(),
			[]ReasonCode{ReasonVideoTrack}},
		{"orphan text track", fileSpec{tracks: []trackSpec{audioTrack(1, 4), chapterTrack(2, "A")}}.build(), []ReasonCode{ReasonOrphanText}},
		{"subtitle track", fileSpec{tracks: []trackSpec{audioTrack(1, 4),
			{id: 2, handler: "sbtl", entry: "tx3g", samples: [][]byte{chapterSample([]byte("s"), false)}, timescale: 1000, delta: 1000, flags: 2}}}.build(),
			[]ReasonCode{ReasonOrphanText}},
		{"dangling chap and orphan", func() []byte {
			s := withChap(audio())
			s.tracks[0].chap = []uint32{99}
			return s.build()
		}(), []ReasonCode{ReasonBrokenChapterRef, ReasonOrphanText}},
		{"chap to track 0", func() []byte {
			s := withChap(audio())
			s.tracks[0].chap = []uint32{2, 0}
			return s.build()
		}(), []ReasonCode{ReasonBrokenChapterRef}},
		{"chap to audio", func() []byte {
			s := fileSpec{tracks: []trackSpec{audioTrack(1, 4)}}
			s.tracks[0].chap = []uint32{1}
			return s.build()
		}(), []ReasonCode{ReasonBrokenChapterRef}},
		{"mdat size 0", fileSpec{tracks: []trackSpec{audioTrack(1, 4)}, mdatZero: true}.build(), []ReasonCode{ReasonMdatToEOF}},
		{"no ftyp", fileSpec{tracks: []trackSpec{audioTrack(1, 4)}, noFtyp: true}.build(), []ReasonCode{ReasonNoFtyp}},
		{"no audio", fileSpec{tracks: []trackSpec{{id: 1, handler: "vide", entry: "mp4v", samples: samplesOf(2, 9, 1), timescale: 1000, delta: 100}}}.build(),
			[]ReasonCode{ReasonNoAudio, ReasonVideoTrack}},
		{"zero timescale", fileSpec{tracks: []trackSpec{{id: 1, handler: "soun", entry: "mp4a", samples: samplesOf(2, 9, 1), delta: 100}}}.build(),
			[]ReasonCode{ReasonInvalidProperties}},
		{"mdta", fileSpec{tracks: []trackSpec{audioTrack(1, 4)}, udta: [][]byte{fullBox("meta", 0, 0,
			fullBox("hdlr", 0, 0, u32(0), []byte("mdta"), zeros(12)), box("ilst"))}}.build(), []ReasonCode{ReasonMdtaMetadata}},
		{"qt brand with udta text atoms", fileSpec{brand: "qt  ", tracks: []trackSpec{audioTrack(1, 4)},
			udta: [][]byte{box("\xa9nam", u16(5), u16(0), []byte("Title"))}}.build(), []ReasonCode{ReasonQuickTimeMeta}},
		{"qt brand with iTunes meta", fileSpec{brand: "qt  ", tracks: []trackSpec{audioTrack(1, 4)},
			udta: [][]byte{itunesMeta(textItem("\xa9nam", "T"))}}.build(), nil},
		{"structural error", cat(audio().build(), []byte{1, 2, 3}), []ReasonCode{ReasonStructure}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := parseBytes(tt.data)
			got := f.Preflight()
			assert.Equal(t, tt.want, codes(got), "%v", got)
			for _, r := range got {
				assert.NotEmpty(t, r.Detail)
				assert.Contains(t, r.String(), string(r.Code))
			}
		})
	}
}

func TestPreflight_StcoOverflowOnlyAtHead(t *testing.T) {
	// The same 4 GiB layout with moov at the tail is not at risk: growing moov moves no chunk.
	f := &File{Top: []*Box{{Type: "ftyp"}, {Type: "mdat", Offset: 32}, {Type: "moov", Offset: 4293000000}},
		Tracks: []*Track{{Handler: "soun", ChunkTable: "stco", ChunkOffsets: []uint64{40, 4292000000}}}}
	_, risky := f.stcoOverflow(DefaultGrowth)
	assert.False(t, risky)
	f.Top[2].Offset = 0
	last, risky := f.stcoOverflow(DefaultGrowth)
	assert.True(t, risky)
	assert.Equal(t, int64(4292000000), last)
	f.Tracks[0].ChunkTable = "co64"
	_, risky = f.stcoOverflow(DefaultGrowth)
	assert.False(t, risky, "co64 has room")
}

func TestPreflight_DolbyAndDRM(t *testing.T) {
	s := fileSpec{tracks: []trackSpec{audioTrack(1, 4)}}
	s.tracks[0].entry = "ec-3"
	f := parseBytes(s.build())
	require.Len(t, f.Tracks, 1)
	assert.True(t, f.Tracks[0].Dolby())
	assert.Empty(t, f.Preflight(), "E-AC-3 needs no remux by itself")
	s.tracks[0].entry = "drms"
	f = parseBytes(s.build())
	assert.True(t, f.DRM())
}
