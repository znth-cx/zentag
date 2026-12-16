package M4BEngine

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/writers"
)

// clean builds a walked file the preflight passes: ftyp, mdat, moov with one AAC soun track.
func clean(entry string) *isobmff.File {
	moov := &isobmff.Box{Type: "moov", Path: "/moov", Offset: 1000, Size: 500}
	f := &isobmff.File{
		Top:   []*isobmff.Box{{Type: "ftyp", Path: "/ftyp"}, {Type: "mdat", Path: "/mdat", Offset: 32, Size: 968, SizeField: 968}, moov},
		Ftyp:  &isobmff.Ftyp{Major: "M4A "},
		Mdats: []*isobmff.Box{{Type: "mdat", Offset: 32, Size: 968, SizeField: 968}},
	}
	f.Tracks = []*isobmff.Track{track(1, "soun", entry)}
	return f
}

func track(id uint32, handler, entry string) *isobmff.Track {
	return &isobmff.Track{Handler: handler, SampleEntry: entry, SampleRate: 44100, Channels: 2,
		Tkhd: &isobmff.Tkhd{TrackID: id, Flags: 1}, Mdhd: &isobmff.Mdhd{Timescale: 44100, Duration: 44100 * 30, Language: "eng"}}
}

// chaptersInAudio is clean(entry) with moov first and a chapter track whose samples sit inside the audio mdat.
func chaptersInAudio(entry string) *isobmff.File {
	f := clean(entry)
	f.Top[1], f.Top[2] = f.Top[2], f.Top[1]
	f.Top[1].Offset = 32
	f.Mdats[0].Offset, f.Mdats[0].Size = 600, 1000
	f.Tracks[0].Chunks = []isobmff.Chunk{{Offset: 700, Size: 100}}
	f.Tracks[0].Refs = []isobmff.Ref{{Type: "chap", IDs: []uint32{2}}}
	txt := track(2, "text", "text")
	txt.Chunks = []isobmff.Chunk{{Offset: 800, Size: 10}}
	f.Tracks = append(f.Tracks, txt)
	return f
}

func codes(rs []isobmff.Reason) []isobmff.ReasonCode {
	var out []isobmff.ReasonCode
	for _, r := range rs {
		out = append(out, r.Code)
	}
	return out
}

// TestAssess_PreflightTriggers is the preflight trigger table: each trigger → normalise (R-N) for AAC, refusal for
// Dolby without --force-remux; chapter-reference triggers are deferred to TagLib's chapter replace.
func TestAssess_PreflightTriggers(t *testing.T) {
	tests := []struct {
		name     string
		mutate   func(f *isobmff.File)
		want     isobmff.ReasonCode
		deferred bool
	}{
		{"fragmented", func(f *isobmff.File) { f.HasMoof = true }, isobmff.ReasonFragmented, false},
		{"mdta", func(f *isobmff.File) {
			f.Metas = []*isobmff.Meta{{Box: &isobmff.Box{Path: "/moov/udta/meta", FullBox: true}, Handler: "mdta", HasKeys: true}}
		}, isobmff.ReasonMdtaMetadata, false},
		{"two soun", func(f *isobmff.File) { f.Tracks = append(f.Tracks, track(2, "soun", "mp4a")) }, isobmff.ReasonMultipleAudio, false},
		{"MJPEG vide", func(f *isobmff.File) { f.Tracks = append([]*isobmff.Track{track(9, "vide", "jpeg")}, f.Tracks...) }, isobmff.ReasonVideoTrack, false},
		{"broken tref/chap", func(f *isobmff.File) { f.Tracks[0].Refs = []isobmff.Ref{{Type: "chap", IDs: []uint32{0}}} }, isobmff.ReasonBrokenChapterRef, true},
		{"orphan text", func(f *isobmff.File) { f.Tracks = append(f.Tracks, track(3, "text", "text")) }, isobmff.ReasonOrphanText, true},
		{"stco overflow", func(f *isobmff.File) {
			f.Top[2].Offset = 16
			f.Tracks[0].ChunkTable = "stco"
			f.Tracks[0].ChunkOffsets = []uint64{1<<32 - 1000}
		}, isobmff.ReasonStcoOverflow, false},
		{"qt brand", func(f *isobmff.File) {
			f.Ftyp.Major = "qt  "
			f.Metas = []*isobmff.Meta{{Box: &isobmff.Box{Path: "/moov/udta/meta"}, Handler: "mdir"}}
		}, isobmff.ReasonQuickTimeMeta, false},
		{"mdat to EOF", func(f *isobmff.File) { f.Mdats[0].SizeField = 0 }, isobmff.ReasonMdatToEOF, false},
		{"no ftyp", func(f *isobmff.File) { f.Top = f.Top[1:] }, isobmff.ReasonNoFtyp, false},
		{"zero duration", func(f *isobmff.File) { f.Tracks[0].Mdhd.Duration = 0 }, isobmff.ReasonInvalidProperties, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, entry := range []string{"mp4a", "ec-3"} {
				f := clean(entry)
				tc.mutate(f)
				a := Assess(f, writers.Options{}, 0)
				if tc.deferred {
					assert.Contains(t, codes(a.Deferred), tc.want, entry)
					assert.NotContains(t, codes(a.Reasons), tc.want, entry)
					assert.NoError(t, a.Refuse, entry)
					continue
				}
				assert.Contains(t, codes(a.Reasons), tc.want, entry)
				assert.True(t, a.Normalise)
				assert.Equal(t, ffmpeg.RecipeNormalise, a.Recipe)
				if entry == "ec-3" {
					assert.ErrorIs(t, a.Refuse, writers.ErrRefused, "Dolby needing R-N is refused")
					forced := Assess(f, writers.Options{ForceRemux: true}, 0)
					assert.NoError(t, forced.Refuse)
					assert.Equal(t, ffmpeg.RecipeNormalise, forced.Recipe)
				} else {
					assert.NoError(t, a.Refuse)
				}
			}
		})
	}
}

func TestAssess_WritersAndRefusals(t *testing.T) {
	a := Assess(clean("mp4a"), writers.Options{}, 0)
	assert.Empty(t, a.Reasons)
	assert.False(t, a.Normalise)
	assert.Equal(t, ffmpeg.Recipe(""), a.Recipe, "clean AAC: byte copy + TagLib")

	ff := writers.Options{ChapterWriter: writers.ChapterWriterFFmpeg}
	assert.Equal(t, ffmpeg.RecipeChapters, Assess(clean("mp4a"), ff, 0).Recipe, "fallback writer: R-C always")
	d := Assess(clean("ec-3"), ff, 0)
	assert.Equal(t, ffmpeg.Recipe(""), d.Recipe, "Dolby always takes the TagLib path")
	assert.True(t, d.Dolby)

	orphan := clean("mp4a")
	orphan.Tracks = append(orphan.Tracks, track(3, "text", "text"))
	assert.Contains(t, codes(Assess(orphan, ff, 0).Reasons), isobmff.ReasonOrphanText, "R-C runs anyway with the ffmpeg writer")

	for _, entry := range []string{"ec-3", "mp4a"} {
		f := chaptersInAudio(entry)
		a := Assess(f, writers.Options{}, 0)
		assert.Equal(t, []isobmff.ReasonCode{isobmff.ReasonChaptersInAudio}, codes(a.Deferred),
			"%s: chapters_in_audio is deferred to TagLib for every codec", entry)
		assert.False(t, a.Normalise, entry)
		assert.NoError(t, a.Refuse, entry)
	}
	assert.Contains(t, codes(Assess(chaptersInAudio("mp4a"), ff, 0).Reasons), isobmff.ReasonChaptersInAudio, "the ffmpeg writer still remuxes AAC")

	drm := clean("drms")
	assert.ErrorIs(t, Assess(drm, writers.Options{ForceRemux: true}, 0).Refuse, writers.ErrRefused)
	assert.ErrorContains(t, Assess(drm, writers.Options{}, 0).Refuse, "DRM-protected audio")

	extra := Assess(clean("mp4a"), writers.Options{}, 0, isobmff.Reason{Code: isobmff.ReasonInvalidProperties})
	assert.True(t, extra.Normalise, "TagLib invalid-properties trigger passed in as extra")
}
