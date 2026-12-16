package MP3Engine

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/cover"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/writers"
	et "github.com/znth-cx/zentag/core/writers/internal/enginetest"
	"github.com/znth-cx/zentag/internal/taglib"
)

func frames(t *testing.T, path string) map[string][]string {
	t.Helper()
	f, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	defer f.Close()
	fr, err := f.ID3v2Frames()
	require.NoError(t, err)
	out := map[string][]string{}
	for _, x := range fr {
		k := x.ID
		if x.ID == "TXXX" {
			k += ":" + x.Description
		}
		out[k] = x.Text
	}
	return out
}

// TestWrite_CleanSlateID3v24 runs the MP3 pipeline on the committed fixture (ID3v2.3 junk + APEv2 + ID3v1): ID3v1/APE go, v2.4 out.
func TestWrite_CleanSlateID3v24(t *testing.T) {
	a := et.Fixture(t, "zt.mp3", "01.mp3")
	b := et.Fixture(t, "zt.mp3", "02.mp3")
	srcBytes, err := os.ReadFile(a)
	require.NoError(t, err)
	m := et.Book(t, a, b)
	req := et.Request(t, m, ".mp3", true)
	res, err := (&Engine{Options: writers.Options{Version: "t"}}).Write(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, res.Files, 2)
	for _, f := range res.Files {
		assert.Empty(t, et.ErrorCodes(f.Problems))
	}
	got := frames(t, res.Files[1].Path)
	assert.Equal(t, []string{"The Book"}, got["TIT2"])
	assert.Equal(t, []string{"2/2"}, got["TRCK"], "track n/total")
	assert.Equal(t, []string{"t"}, got["TXXX:ZENTAG"])
	assert.Equal(t, []string{"A Subtitle"}, got["TIT3"])
	assert.NotContains(t, got, "APIC")
	out, err := os.ReadFile(res.Files[0].Path)
	require.NoError(t, err)
	assert.Equal(t, byte(4), out[3], "ID3v2.4")
	assert.False(t, bytes.Contains(out, []byte("APETAGEX")))
	assert.Equal(t, srcBytes, must(os.ReadFile(a)), "source untouched")

	require.Equal(t, filepath.Join(req.StagingDir, "cover.jpg"), res.CoverPath)
	assert.True(t, cover.IsJPEG(must(os.ReadFile(res.CoverPath))), "loose cover.jpg is a JPEG")
	assert.ElementsMatch(t, append([]string{res.CoverPath}, res.Files[0].Path, res.Files[1].Path), res.Paths())
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

func TestWrite_EmbedCoverMultifile(t *testing.T) {
	a := et.Fixture(t, "zt.mp3", "")
	m := et.Book(t, a)
	res, err := (&Engine{Options: writers.Options{EmbedCoverMultifile: true}}).Write(context.Background(), et.Request(t, m, ".mp3", true))
	require.NoError(t, err, "embed_cover_multifile: one APIC, still ID3v2.4 only")
	img, err := taglib.ReadImage(res.Files[0].Path)
	require.NoError(t, err)
	assert.Equal(t, et.CoverJPEG(t), img)
}

func TestWrite_FailureRemovesEverything(t *testing.T) {
	a := et.Fixture(t, "zt.mp3", "")
	m := et.Book(t, a, filepath.Join(filepath.Dir(a), "missing.mp3"))
	req := et.Request(t, m, ".mp3", true)
	_, err := (&Engine{}).Write(context.Background(), req)
	require.Error(t, err)
	entries, err := os.ReadDir(req.StagingDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "no partial item remains (RemoveOutputs semantics)")
}

func TestWrite_NotAnMP3(t *testing.T) {
	a := filepath.Join(t.TempDir(), "01.mp3")
	require.NoError(t, os.WriteFile(a, bytes.Repeat([]byte("not audio "), 100), 0o644))
	req := et.Request(t, et.Book(t, a), ".mp3", false)
	_, err := (&Engine{}).Write(context.Background(), req)
	assert.Error(t, err)
	assert.NoFileExists(t, req.OutputPath(req.Plan.Files[0]))
}

func TestWrite_DiscDirs(t *testing.T) {
	a := et.Fixture(t, "zt.mp3", "a.mp3")
	b := et.Fixture(t, "zt.mp3", "b.mp3")
	m := et.Book(t, a, b)
	m.Discs, m.DiscLayout = 2, metadata.DiscLayoutDirs
	m.Tracks[0].Disc, m.Tracks[1].Disc = 1, 2
	m.Tracks[1].PartNumber = 1
	req := et.Request(t, m, ".mp3", true, "Disc 1", "Disc 2")
	res, err := (&Engine{}).Write(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(req.StagingDir, "Disc 2", "2. Part.mp3"), res.Files[1].Path)
	got := frames(t, res.Files[1].Path)
	assert.Equal(t, []string{"1/1"}, got["TRCK"])
	assert.Equal(t, []string{"2/2"}, got["TPOS"])
}

// withJunk adds a picture, a custom TXXX and a legacy TXXX:AUTHOR to a fixture copy.
func withJunk(t *testing.T, path string) []byte {
	t.Helper()
	f, err := taglib.Open(path, taglib.OpenOptions{})
	require.NoError(t, err)
	old, err := f.ID3v2Frames()
	require.NoError(t, err)
	keep := make([]int, len(old))
	for i := range old {
		keep[i] = i
	}
	require.NoError(t, f.ID3v2UpdateFrames([]taglib.ID3Frame{
		{ID: "TXXX", Description: "Custom", Text: []string{"keep me"}},
		{ID: "TXXX", Description: "AUTHOR", Text: []string{"Someone Else"}},
	}, keep))
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
	jpg := must(os.ReadFile(filepath.Join("..", "..", "..", "internal", "taglib", "testdata", "zt-cover.jpg")))
	require.NoError(t, taglib.WriteImageOptions(path, jpg, 0, "Front Cover", "", "image/jpeg"))
	return jpg
}

// TestWrite_KeepsExistingFrames: frames zentag does not write stay (APIC included), a conflicting legacy TXXX is
// rewritten at its own key, ID3v1/APE still go.
func TestWrite_KeepsExistingFrames(t *testing.T) {
	a := et.Fixture(t, "zt.mp3", "")
	jpg := withJunk(t, a)
	res, err := (&Engine{Options: writers.Options{Version: "t"}}).Write(context.Background(), et.Request(t, et.Book(t, a), ".mp3", true))
	require.NoError(t, err)
	fr := res.Files[0]
	assert.Empty(t, et.ErrorCodes(fr.Problems))
	got := frames(t, fr.Path)
	assert.Equal(t, []string{"keep me"}, got["TXXX:Custom"])
	assert.Equal(t, []string{"Jane Doe"}, got["TXXX:AUTHOR"])
	assert.Equal(t, jpg, must(taglib.ReadImage(fr.Path)), "existing APIC kept")
	out := must(os.ReadFile(fr.Path))
	assert.False(t, bytes.Contains(out, []byte("APETAGEX")), "APE stripped")
	assert.NotEqual(t, "TAG", string(out[len(out)-128:len(out)-125]), "ID3v1 stripped")
	assert.Contains(t, fr.Notes, writers.TagNote(fr.Tags))
}

// TestWrite_EmbedReplacesExistingAPIC: embed_cover_multifile replaces an existing picture with zentag's one.
func TestWrite_EmbedReplacesExistingAPIC(t *testing.T) {
	a := et.Fixture(t, "zt.mp3", "")
	withJunk(t, a)
	res, err := (&Engine{Options: writers.Options{EmbedCoverMultifile: true}}).Write(context.Background(), et.Request(t, et.Book(t, a), ".mp3", true))
	require.NoError(t, err)
	assert.Equal(t, et.CoverJPEG(t), must(taglib.ReadImage(res.Files[0].Path)))
	assert.Len(t, must(taglib.ReadProperties(res.Files[0].Path)).Images, 1)
}
