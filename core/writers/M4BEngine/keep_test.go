package M4BEngine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/taglib"
)

// junkItems tags src with a junk comment, an unknown freeform, a conflicting legacy AUTHOR freeform and a nameless
// freeform TagLib keeps unparsed; it returns the items as MP4Items reads them.
func junkItems(t *testing.T, src string) map[string]taglib.MP4Item {
	t.Helper()
	f, err := taglib.Open(src, taglib.OpenOptions{})
	require.NoError(t, err)
	require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{
		{Key: "©cmt", Type: taglib.MP4TypeText, Values: []string{"Ripped by X"}},
		{Key: "----:com.example:KEEP", Type: taglib.MP4TypeText, Values: []string{"kept"}},
		{Key: "----:com.apple.iTunes:AUTHOR", Type: taglib.MP4TypeText, Values: []string{"Someone Else"}},
		{Key: "----:com.zentag:X", Type: taglib.MP4TypeText, Values: []string{"x"}},
	}))
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
	b, err := os.ReadFile(src)
	require.NoError(t, err)
	i := bytes.Index(b, []byte("name\x00\x00\x00\x00X"))
	require.Positive(t, i)
	copy(b[i:], "nmae")
	require.NoError(t, os.WriteFile(src, b, 0o644))
	return readItems(t, src)
}

func readItems(t *testing.T, path string) map[string]taglib.MP4Item {
	t.Helper()
	f, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	defer f.Close()
	items, err := f.MP4Items()
	require.NoError(t, err)
	out := map[string]taglib.MP4Item{}
	for _, it := range items {
		out[it.Key] = it
	}
	return out
}

func unparsedOf(t *testing.T, items map[string]taglib.MP4Item) taglib.MP4Item {
	t.Helper()
	for _, it := range items {
		if it.Unparsed {
			return it
		}
	}
	t.Fatal("no unparsed item")
	return taglib.MP4Item{}
}

// assertKept checks the merge round trip: the unknown freeform and the unparsed item byte-identical, the
// junk comment kept, the conflicting legacy freeform rewritten at its own key.
func assertKept(t *testing.T, before, after map[string]taglib.MP4Item) {
	t.Helper()
	assert.Equal(t, before["----:com.example:KEEP"], after["----:com.example:KEEP"], "unknown freeform kept")
	assert.Equal(t, before["©cmt"], after["©cmt"], "junk comment kept")
	raw := unparsedOf(t, before)
	assert.Equal(t, raw.Raw, after[raw.Key].Raw, "unparsed item byte-identical")
	assert.Equal(t, []string{"Jane Doe"}, after["----:com.apple.iTunes:AUTHOR"].Values, "conflicting legacy AUTHOR rewritten")
	assert.Equal(t, []string{"Jane Doe"}, after["©ART"].Values)
}

// TestWrite_KeepsExistingItemsInPlace: the TagLib path keeps the items through the session's own handle.
func TestWrite_KeepsExistingItemsInPlace(t *testing.T) {
	src := fixture(t, "zt-aac.m4b")
	before := junkItems(t, src)
	req := request(t, meta(t, src))
	res, err := (&Engine{Options: writers.Options{Version: "t"}}).Write(context.Background(), req)
	require.NoError(t, err)
	fr := res.Files[0]
	assert.Empty(t, fr.Recipe)
	assert.Empty(t, errorCodes(fr.Problems))
	assertKept(t, before, readItems(t, fr.Path))
	s := tagwrite.Summarize(fr.Tags)
	assert.Equal(t, []string{"----:com.apple.iTunes:AUTHOR"}, s.RewrittenKeys)
	assert.Contains(t, fr.Notes, writers.TagNote(fr.Tags))
}

// TestWrite_RemuxCarriesExistingItems: R-N drops every item, so they come from the source, byte for byte.
func TestWrite_RemuxCarriesExistingItems(t *testing.T) {
	withReasons(t, func(f *isobmff.File) { f.HasMoof = true })
	src := fixture(t, "zt-eac3.m4b")
	before := junkItems(t, src)
	m := meta(t, src)
	m.Tracks[0].Chapters = nil
	req := request(t, m)
	pristine := filepath.Join("..", "..", "..", "internal", "taglib", "testdata", "zt-eac3.m4b")
	ff := &fakeFFmpeg{act: func(args []string) error { return writers.CopyFile(pristine, args[len(args)-1]) }}
	res, err := (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}, Options: writers.Options{ForceRemux: true}}).Write(context.Background(), req)
	require.NoError(t, err)
	fr := res.Files[0]
	assert.Equal(t, string(ffmpeg.RecipeNormalise), fr.Recipe)
	assert.Empty(t, errorCodes(fr.Problems))
	assertKept(t, before, readItems(t, fr.Path))
}

// TestExistingItems_MdtaIlstYieldsNone: an ilst under an mdta meta holds ffmpeg's index-named items; they
// are not carried into the normalised file's iTunes ilst.
func TestExistingItems_MdtaIlstYieldsNone(t *testing.T) {
	src := fixture(t, "zt-mdta.m4a")
	f, err := taglib.Open(src, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	defer f.Close()
	raw, err := f.MP4Items()
	require.NoError(t, err)
	require.NotEmpty(t, raw, "TagLib reports the mdta children as unparsed items")
	items, atoms, err := existingItems(nil, "", src)
	require.NoError(t, err)
	assert.Empty(t, items)
	assert.Empty(t, atoms)
}
