package taglib_test

import (
	"bytes"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/internal/taglib"
)

// unparsedFixture writes an M4B with a regular item, an odd-typed one and a nameless freeform, which TagLib
// keeps as an unparsed raw atom.
func unparsedFixture(t *testing.T) string {
	t.Helper()
	path := fixture(t, "zt-aac.m4b")
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{
			{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"T"}},
			{Key: "©too", Type: taglib.MP4TypeText, Values: []string{"  Encoder  "}}, // sanitised on this first write
			{Key: "tmpo", Type: taglib.MP4TypeInt, Values: []string{"120"}},
			{Key: "----:com.zentag:X", Type: taglib.MP4TypeText, Values: []string{"x"}},
		}))
	})
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	i := bytes.Index(b, []byte("name\x00\x00\x00\x00X"))
	require.Positive(t, i)
	copy(b[i:], "nmae")
	require.NoError(t, os.WriteFile(path, b, 0o644))
	return path
}

// TestMP4ItemAtomsCarry: every item, unparsed ones included, carried to another file as raw atoms reads back
// identical (kept items survive a remux).
func TestMP4ItemAtomsCarry(t *testing.T) {
	t.Parallel()
	src := unparsedFixture(t)
	f := open(t, src, true)
	items := must(f.MP4Items())
	atoms := must(f.MP4ItemAtoms())
	require.NoError(t, f.Close())
	var carry []taglib.MP4Item
	unparsed := 0
	for _, it := range items {
		if it.Unparsed {
			unparsed++
		}
		a, ok := atoms[it.Key]
		require.True(t, ok, "atom for %q", it.Key)
		require.Equal(t, len(a), int(uint32(a[0])<<24|uint32(a[1])<<16|uint32(a[2])<<8|uint32(a[3])), "whole atom %q", it.Key)
		carry = append(carry, taglib.MP4Item{Key: it.Key, Raw: a})
	}
	require.Equal(t, 1, unparsed, "the nameless freeform is unparsed")

	dst := fixture(t, "zt-aac.m4b")
	edit(t, dst, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems(append(carry, taglib.MP4Item{Key: "©ART", Type: taglib.MP4TypeText, Values: []string{"A"}})))
	})
	got := itemMap(must(open(t, dst, true).MP4Items()))
	for _, w := range items {
		g, ok := got[w.Key]
		require.True(t, ok, w.Key)
		assert.Equal(t, w, g, w.Key)
	}
	assert.Equal(t, []string{"A"}, got["©ART"].Values)
	assert.Len(t, got, len(items)+1)
}

// TestMP4ReplaceItemsKeepsRawInPlace: re-sending an unparsed item's own atom on the same file keeps it byte-exact.
func TestMP4ReplaceItemsKeepsRawInPlace(t *testing.T) {
	t.Parallel()
	path := unparsedFixture(t)
	f := open(t, path, false)
	items := must(f.MP4Items())
	atoms := must(f.MP4ItemAtoms())
	var raw taglib.MP4Item
	for _, it := range items {
		if it.Unparsed {
			raw = it
		}
	}
	require.NotNil(t, raw.Raw)
	require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{
		{Key: raw.Key, Raw: atoms[raw.Key]},
		{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"New"}},
	}))
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
	got := itemMap(must(open(t, path, true).MP4Items()))
	assert.Equal(t, raw.Raw, got[raw.Key].Raw, "unparsed atom byte-exact")
	assert.Equal(t, []string{"New"}, got["©nam"].Values)
	assert.NotContains(t, got, "©too")
	assert.Len(t, got, 2)
}

// TestID3v2UpdateFramesKeep: frames named by position stay as they were (APIC included), the rest is replaced.
func TestID3v2UpdateFramesKeep(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt.mp3")
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.ID3v2ReplaceFrames([]taglib.ID3Frame{
			{ID: "TIT2", Text: []string{"Old"}},
			{ID: "TXXX", Description: "Custom", Text: []string{"keep me  "}},
			{ID: "TENC", Text: []string{"Ripper"}},
		}))
	})
	jpg, err := os.ReadFile("testdata/zt-cover.jpg")
	require.NoError(t, err)
	require.NoError(t, taglib.WriteImageOptions(path, jpg, 0, "Front Cover", "", "image/jpeg"))

	f := open(t, path, false)
	before := must(f.ID3v2Frames())
	var keep []int
	var kept []taglib.ID3Frame
	for i, fr := range before {
		if fr.ID == "APIC" || fr.ID == "TXXX" || fr.ID == "TENC" {
			keep = append(keep, i)
			kept = append(kept, fr)
		}
	}
	require.Len(t, kept, 3)
	require.ErrorIs(t, f.ID3v2UpdateFrames(nil, []int{-1}), taglib.ErrInvalidValue)
	require.ErrorIs(t, f.ID3v2UpdateFrames(nil, []int{len(before)}), taglib.ErrInvalidValue)
	require.NoError(t, f.ID3v2UpdateFrames([]taglib.ID3Frame{{ID: "TIT2", Text: []string{"New"}, Encoding: taglib.ID3UTF8}}, keep))
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())

	got := must(open(t, path, true).ID3v2Frames())
	require.Len(t, got, 4)
	byID := map[string]taglib.ID3Frame{}
	for _, fr := range got {
		byID[fr.ID] = fr
	}
	assert.Equal(t, []string{"New"}, byID["TIT2"].Text)
	for _, k := range kept {
		assert.Equal(t, k, byID[k.ID], k.ID)
	}
}

// TestXiphUpdateFieldsVerbatim: verbatim values are not sanitised; a key may not be in both maps.
func TestXiphUpdateFieldsVerbatim(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt.flac")
	f := open(t, path, false)
	require.ErrorIs(t, f.XiphUpdateFields(map[string][]string{"A": {"x"}}, map[string][]string{"a": {"y"}}), taglib.ErrInvalidValue)
	require.NoError(t, f.XiphUpdateFields(map[string][]string{"TITLE": {"  T  "}}, map[string][]string{"COMMENT": {" spaced\r\n", ""}}))
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
	got := must(open(t, path, true).XiphFields())
	assert.Equal(t, map[string][]string{"TITLE": {"T"}, "COMMENT": {" spaced\r\n"}}, got, "TagLib never stores an empty value")
}
