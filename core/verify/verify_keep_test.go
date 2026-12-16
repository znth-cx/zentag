package verify

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/internal/taglib"
)

// TestM4B_KeptItems: kept input items must read back identical, and nothing else may appear.
func TestM4B_KeptItems(t *testing.T) {
	src, work := fixture(t, "zt-aac.m4b")
	in := tagwrite.Input{Meta: book(), Version: "test"}
	written, err := tagwrite.M4BItems(in, nil, 0)
	require.NoError(t, err)
	var m tagwrite.M4BMerge
	edit(t, work, func(f *taglib.File) {
		items, err := f.MP4Items()
		require.NoError(t, err)
		atoms, err := f.MP4ItemAtoms()
		require.NoError(t, err)
		m = tagwrite.MergeM4B(in, written, items, atoms)
		require.NoError(t, f.MP4ReplaceItems(m.Items()))
		require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, nil))
		require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, nil))
	})
	require.NotEmpty(t, m.Kept, "the fixture's ©cmt/©too are kept")
	exp := M4BExpect{Sources: []string{src}, Items: m.Written, Kept: m.Kept}
	assert.Empty(t, readBackCodes(M4B(context.Background(), work, exp, Options{})))

	changed := exp
	changed.Kept = append([]taglib.MP4Item{}, exp.Kept...)
	changed.Kept[0].Values = []string{"something else"}
	changed.Kept = append(changed.Kept, taglib.MP4Item{Key: "©xyz", Type: taglib.MP4TypeText, Values: []string{"gone"}})
	assert.ElementsMatch(t, []string{"item_kept_changed", "item_kept_missing"}, readBackCodes(M4B(context.Background(), work, changed, Options{})))

	none := exp
	none.Kept = nil
	got := readBackCodes(M4B(context.Background(), work, none, Options{}))
	assert.Contains(t, got, "item_unexpected", "a kept item is only allowed when expected")
}

// readBackCodes keeps the step 3 error codes.
func readBackCodes(ps []Problem) []string {
	var out []string
	for _, p := range Errors(ps) {
		if p.Step == StepReadBack {
			out = append(out, p.Code)
		}
	}
	return out
}

// TestMP3_KeptFrames: kept frames by position read back identical, including a raw APIC.
func TestMP3_KeptFrames(t *testing.T) {
	src, work := fixture(t, "zt.mp3")
	in := tagwrite.Input{Meta: book(), Version: "test"}
	written, err := tagwrite.MP3Frames(in)
	require.NoError(t, err)
	var m tagwrite.MP3Merge
	edit(t, work, func(f *taglib.File) {
		frames, err := f.ID3v2Frames()
		require.NoError(t, err)
		m = tagwrite.MergeMP3(in, written, frames, false)
		require.NoError(t, f.ID3v2UpdateFrames(m.Written, m.Keep))
		require.NoError(t, f.MPEGStrip(taglib.TagID3v1|taglib.TagAPE))
	})
	exp := MP3Expect{Source: src, Frames: m.Written, Kept: m.Kept}
	assert.Empty(t, errorCodes(MP3(context.Background(), work, exp, Options{})))

	require.NotEmpty(t, m.Kept, "zt.mp3 has junk frames zentag does not write")
	{
		changed := exp
		changed.Kept = append([]taglib.ID3Frame{}, exp.Kept...)
		changed.Kept[0].Text = []string{"other"}
		got := errorCodes(MP3(context.Background(), work, changed, Options{}))
		assert.Contains(t, got, "frame_kept_changed")
		assert.Contains(t, got, "frame_unexpected")
	}
}

// TestSameFrame ignores the frame header, which the ID3v2.4 save re-encodes.
func TestSameFrame(t *testing.T) {
	a := taglib.ID3Frame{ID: "APIC", Text: []string{"x"}, Raw: []byte("APIC\x00\x00\x01\x00\x00\x00body")}
	b := taglib.ID3Frame{ID: "APIC", Text: []string{"x"}, Raw: []byte("APIC\x00\x00\x00\x7f\x40\x00body")}
	assert.True(t, SameFrame(a, b))
	b.Raw = []byte("APIC\x00\x00\x00\x7f\x40\x00bodx")
	assert.False(t, SameFrame(a, b))
	assert.False(t, SameFrame(taglib.ID3Frame{ID: "TIT2", Text: []string{"a"}}, taglib.ID3Frame{ID: "TIT2", Text: []string{"a"}, Encoding: taglib.ID3UTF16}))
}

// TestFLAC_KeptFieldsAndPictures: kept fields verbatim, kept PICTURE blocks byte-identical.
func TestFLAC_KeptFieldsAndPictures(t *testing.T) {
	src, work := fixture(t, "zt.flac")
	pics, err := FLACPictures(src)
	require.NoError(t, err)
	require.Len(t, pics, 1, "zt.flac carries a picture")
	in := tagwrite.Input{Meta: book(), Version: "test"}
	written, err := tagwrite.FLACFields(in)
	require.NoError(t, err)
	var m tagwrite.FLACMerge
	edit(t, work, func(f *taglib.File) {
		fields, err := f.XiphFields()
		require.NoError(t, err)
		fields["ENCODER"] = []string{" kept as is "}
		m = tagwrite.MergeFLAC(in, written, fields)
		require.NoError(t, f.XiphUpdateFields(m.Written, m.Kept))
	})
	require.Contains(t, m.Kept, "ENCODER")
	exp := FLACExpect{Source: src, Fields: m.Written, Kept: m.Kept, KeptPictures: pics, BitDepth: 16}
	assert.Empty(t, errorCodes(FLAC(context.Background(), work, exp, Options{})))

	noPics := exp
	noPics.KeptPictures = nil
	assert.Contains(t, errorCodes(FLAC(context.Background(), work, noPics, Options{})), "picture_count")
	other := exp
	other.KeptPictures = [][]byte{[]byte("not the image")}
	assert.Contains(t, errorCodes(FLAC(context.Background(), work, other, Options{})), "picture_kept_changed")
	changed := exp
	changed.Kept = map[string][]string{"ENCODER": {"kept as is"}}
	got := errorCodes(FLAC(context.Background(), work, changed, Options{}))
	assert.Contains(t, got, "field_kept_changed")
}
