//go:build integration

package files

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

func realWrappers(t *testing.T) (*ffmpeg.Wrapper, *mediainfo.Wrapper, func(args ...string)) {
	t.Helper()
	bins := testutil.RequireTools(t, tools.FFmpeg, tools.FFprobe, tools.MediaInfo)
	ff := func(args ...string) {
		t.Helper()
		out, err := exec.Command(bins[tools.FFmpeg], append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	return ffmpeg.New(bins[tools.FFmpeg], bins[tools.FFprobe]), mediainfo.New(bins[tools.MediaInfo]), ff
}

// QT and Nero chapters are read separately through TagLib (RULES §9), and fields at their RULES location get a visibility verdict.
func TestGatherReal_M4BChaptersAndVisibility(t *testing.T) {
	fw, mi, _ := realWrappers(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "book.m4b")
	require.NoError(t, testutil.CopyFile(filepath.Join(testutil.RepoRoot(t), "internal", "taglib", "testdata", "zt-aac.m4b"), p))

	meta, err := Gather(context.Background(), fw, mi, p, nil)
	require.NoError(t, err)
	require.Len(t, meta.Tracks, 1)
	tr := meta.Tracks[0]
	assert.Equal(t, []metadata.ChapterSource{metadata.ChapterSourceQT, metadata.ChapterSourceNero}, tr.ChapterKinds)
	assert.Equal(t, metadata.ChapterSourceQT, tr.ChapterSource)
	require.Len(t, tr.Chapters, 3)
	assert.Len(t, tr.NeroChapters, 3)
	assert.Equal(t, 2*time.Second, tr.Chapters[1].Start)
	assert.InDelta(t, 6000, tr.DurationMs, 100)
	assert.Positive(t, tr.AudioBytes)

	src := meta.Provenance[metadata.FieldTitle]
	assert.Equal(t, "©nam", src.Location)
	require.NotNil(t, src.Visible)
	assert.True(t, *src.Visible, "MediaInfo shows ©nam as General.Title")
	assert.NotNil(t, meta.FileTags)
}

// MP3 chapters (ID3 CHAP frames) come from ffprobe; TagLib only says they are there.
func TestGatherReal_MP3ChapterFramesViaFFprobe(t *testing.T) {
	fw, mi, ff := realWrappers(t)
	dir := t.TempDir()
	meta := filepath.Join(dir, "meta.txt")
	require.NoError(t, os.WriteFile(meta, []byte(";FFMETADATA1\ntitle=Chaptered\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1000\ntitle=One\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=1000\nEND=2000\ntitle=Two\n"), 0o644))
	p := filepath.Join(dir, "track.mp3")
	ff("-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=2", "-i", meta, "-map", "0:a", "-map_metadata", "1",
		"-map_chapters", "1", "-c:a", "libmp3lame", "-b:a", "64k", "-id3v2_version", "4", p)

	got, err := Gather(context.Background(), fw, mi, p, nil)
	require.NoError(t, err)
	tr := got.Tracks[0]
	assert.Equal(t, metadata.ChapterSourceFile, tr.ChapterSource)
	require.Len(t, tr.Chapters, 2)
	assert.Equal(t, "Two", tr.Chapters[1].Title)
	assert.Equal(t, "Chaptered", got.Title)
	assert.Equal(t, "TIT2", got.Provenance[metadata.FieldTitle].Location)
}

// --deep decodes the FLAC and compares it with the STREAMINFO MD5; an altered signature is a mismatch.
func TestGatherReal_FLACDeepMD5(t *testing.T) {
	fw, mi, ff := realWrappers(t)
	dir := t.TempDir()
	p := filepath.Join(dir, "track.flac")
	ff("-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=2", "-c:a", "flac", "-sample_fmt", "s16", p)
	ctx := context.Background()

	meta, err := GatherWith(ctx, fw, mi, p, Options{Deep: true})
	require.NoError(t, err)
	tr := meta.Tracks[0]
	assert.Len(t, tr.FLACMD5, 32)
	assert.NotEqual(t, zeroMD5, tr.FLACMD5)
	require.NotNil(t, tr.FLACMD5Match)
	assert.True(t, *tr.FLACMD5Match)

	plain, err := GatherWith(ctx, fw, mi, p, Options{})
	require.NoError(t, err)
	assert.Nil(t, plain.Tracks[0].FLACMD5Match, "without --deep no audio is decoded")

	// STREAMINFO MD5: "fLaC", the 4-byte block header, then 18 bytes before the 16-byte signature
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	data[26] ^= 0xff
	require.NoError(t, os.WriteFile(p, data, 0o644))
	meta, err = GatherWith(ctx, fw, mi, p, Options{Deep: true})
	require.NoError(t, err)
	require.NotNil(t, meta.Tracks[0].FLACMD5Match)
	assert.False(t, *meta.Tracks[0].FLACMD5Match)
}
