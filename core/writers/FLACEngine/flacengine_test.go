package FLACEngine

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/audiohash"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/writers"
	et "github.com/znth-cx/zentag/core/writers/internal/enginetest"
	"github.com/znth-cx/zentag/internal/taglib"
)

func fields(t *testing.T, path string) map[string][]string {
	t.Helper()
	f, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	defer f.Close()
	m, err := f.XiphFields()
	require.NoError(t, err)
	return m
}

// zeroMD5 clears the STREAMINFO MD5 of a copy (FLAC format: fLaC, block header, MD5 at STREAMINFO bytes 18..33).
func zeroMD5(t *testing.T, path string) {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	require.Equal(t, "fLaC", string(b[:4]))
	copy(b[8+18:8+34], make([]byte, 16))
	require.NoError(t, os.WriteFile(path, b, 0o644))
}

// TestWrite_KeepsTagsAudioAndMD5 runs the FLAC pipeline on the committed fixture (junk comments, seektable, padding,
// picture): the existing fields zentag does not write and the picture stay.
func TestWrite_KeepsTagsAudioAndMD5(t *testing.T) {
	a := et.Fixture(t, "zt.flac", "")
	f, err := taglib.Open(a, taglib.OpenOptions{})
	require.NoError(t, err)
	require.NoError(t, f.XiphUpdateFields(nil, map[string][]string{"TITLE": {"Junk Title"}, "ENCODER": {" Lavf "}, "PERFORMER": {"Someone"}}))
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
	srcFields := fields(t, a)
	srcImg, err := taglib.ReadImage(a)
	require.NoError(t, err)
	require.NotEmpty(t, srcImg)
	m := et.Book(t, a)
	req := et.Request(t, m, ".flac", true)
	res, err := (&Engine{Options: writers.Options{Version: "t"}}).Write(context.Background(), req)
	require.NoError(t, err)
	fr := res.Files[0]
	assert.Empty(t, et.ErrorCodes(fr.Problems))
	assert.False(t, fr.Reencoded)
	got := fields(t, fr.Path)
	assert.Equal(t, []string{"Jane Doe"}, got["AUTHOR"])
	assert.Equal(t, []string{"eng"}, got["LANGUAGE"], "639-3")
	assert.Equal(t, []string{"1"}, got["TRACKNUMBER"])
	assert.Equal(t, []string{"1"}, got["TRACKTOTAL"])
	assert.NotContains(t, got, "ARTIST\x00junk")
	require.Contains(t, srcFields, "ENCODER")
	assert.Equal(t, []string{" Lavf "}, got["ENCODER"], "a field zentag does not write is kept verbatim")
	assert.Equal(t, []string{"John Smith"}, got["PERFORMER"], "another narrator location with a different value is rewritten")
	assert.Len(t, fr.Tags, len(srcFields), "one merge decision per existing field")
	s, err := audiohash.FLACStreamMD5(a)
	require.NoError(t, err)
	o, err := audiohash.FLACStreamMD5(fr.Path)
	require.NoError(t, err)
	assert.Equal(t, s, o)
	img, err := taglib.ReadImage(fr.Path)
	require.NoError(t, err)
	assert.Equal(t, srcImg, img, "existing PICTURE kept")
	assert.FileExists(t, res.CoverPath)
}

func TestWrite_EmbedCoverMultifile(t *testing.T) {
	a := et.Fixture(t, "zt.flac", "")
	res, err := (&Engine{Options: writers.Options{EmbedCoverMultifile: true}}).Write(context.Background(), et.Request(t, et.Book(t, a), ".flac", true))
	require.NoError(t, err)
	img, err := taglib.ReadImage(res.Files[0].Path)
	require.NoError(t, err)
	assert.Equal(t, et.CoverJPEG(t), img)
}

func TestWrite_UnsetMD5(t *testing.T) {
	a := et.Fixture(t, "zt.flac", "")
	zeroMD5(t, a)
	m := et.Book(t, a)

	res, err := (&Engine{}).Write(context.Background(), et.Request(t, m, ".flac", false))
	require.NoError(t, err, "without --fix-flac-md5 the file is written as is")
	assert.Equal(t, []string{UnsetMD5Note}, res.Files[0].Notes)

	_, err = (&Engine{Options: writers.Options{FixFLACMD5: true}}).Write(context.Background(), et.Request(t, m, ".flac", false))
	assert.ErrorContains(t, err, "needs ffmpeg")

	// A fake re-encode that copies the source keeps the zero MD5: verification must catch it.
	ff := &et.FakeFFmpeg{Act: func(args []string) ([]byte, error) {
		if args[len(args)-1] == "-" {
			return []byte("MD5=0123456789abcdef0123456789abcdef"), nil
		}
		return nil, writers.CopyFile(args[5], args[len(args)-1])
	}}
	req := et.Request(t, m, ".flac", false)
	_, err = (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}, Options: writers.Options{FixFLACMD5: true}}).Write(context.Background(), req)
	var ve *writers.VerifyError
	require.ErrorAs(t, err, &ve)
	assert.Contains(t, et.ErrorCodes(ve.Problems), "md5_mismatch")
	assert.Equal(t, ffmpeg.FLACReencodeArgs(a, req.OutputPath(req.Plan.Files[0])), ff.Calls[0])
	assert.Contains(t, strings.Join(ff.Calls[1], " "), "pcm_s16le", "PCM compared at the source bit depth")
	assert.NoFileExists(t, req.OutputPath(req.Plan.Files[0]))
}

func TestWrite_DiscDirsAndFailure(t *testing.T) {
	a := et.Fixture(t, "zt.flac", "a.flac")
	m := et.Book(t, a, a, filepath.Join(filepath.Dir(a), "missing.flac"))
	m.Discs, m.DiscLayout = 2, metadata.DiscLayoutDirs
	m.Tracks[0].Disc, m.Tracks[1].Disc, m.Tracks[2].Disc = 1, 1, 2
	req := et.Request(t, m, ".flac", true, "Disc 1", "Disc 1", "Disc 2")
	_, err := (&Engine{}).Write(context.Background(), req)
	require.Error(t, err)
	assert.NoFileExists(t, req.OutputPath(req.Plan.Files[0]), "earlier tracks removed")

	m.Tracks[2].Path = a
	res, err := (&Engine{}).Write(context.Background(), req)
	require.NoError(t, err)
	got := fields(t, res.Files[1].Path)
	assert.Equal(t, []string{"2"}, got["TRACKNUMBER"])
	assert.Equal(t, []string{"2"}, got["TRACKTOTAL"], "numbered within the disc")
	assert.Equal(t, []string{"1"}, got["DISCNUMBER"])
	assert.Equal(t, []string{"2"}, got["DISCTOTAL"])
}
