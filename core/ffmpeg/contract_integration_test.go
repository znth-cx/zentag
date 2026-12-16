//go:build integration

package ffmpeg

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// TestMP4Contract_RegressionRuns runs the two recipes and three known-bad argvs on this host's ffmpeg: R-C and R-N
// must meet the output contract and keep the audio samples, bad 1–3 must be rejected by CheckMP4Argv and caught by CheckOutput.
func TestMP4Contract_RegressionRuns(t *testing.T) {
	ff := testutil.RequireTools(t, tools.FFmpeg)[tools.FFmpeg]
	ctx := context.Background()
	w := New(ff, "")
	dir := t.TempDir()
	p := func(n string) string { return filepath.Join(dir, n) }
	raw := func(args ...string) {
		t.Helper()
		out, err := exec.Command(ff, append([]string{"-nostdin", "-v", "error", "-y"}, args...)...).CombinedOutput()
		require.NoError(t, err, "ffmpeg %s: %s", strings.Join(args, " "), out)
	}
	raw("-f", "lavfi", "-i", "anoisesrc=d=3:c=pink:a=0.05:r=44100:seed=7", "-ac", "1", "-c:a", "aac", "-b:a", "32k",
		"-fflags", "+bitexact", "-flags:a", "+bitexact", "-metadata", "title=Source", "-f", "ipod", p("base.m4a"))
	walk := func(name string) *isobmff.File {
		t.Helper()
		f, err := isobmff.Walk(p(name))
		require.NoError(t, err)
		return f
	}
	base := walk("base.m4a")
	want, n, err := base.SampleDigest(base.FirstAudio())
	require.NoError(t, err)
	sameAudio := func(f *isobmff.File) {
		t.Helper()
		got, m, err := f.SampleDigest(f.FirstAudio())
		require.NoError(t, err)
		assert.Equal(t, n, m, "sample count")
		assert.Equal(t, want, got, "audio samples identical")
	}
	chapters := []metadata.Chapter{{Title: "One", Start: 0, End: time.Second}, {Title: "Zwei ä", Start: time.Second, End: 3 * time.Second}}

	t.Run("R-C clean", func(t *testing.T) {
		require.NoError(t, w.ChapterRemux(ctx, p("base.m4a"), p("rc.m4b"), chapters, "eng", "mp4a"))
		f := walk("rc.m4b")
		assert.Empty(t, CheckOutput(f, Contract{Recipe: RecipeChapters, Chapters: []string{"One", "Zwei ä"}, Language: "eng"}))
		assert.Empty(t, f.Integrity())
		assert.Empty(t, f.Preflight(), "R-C output needs no normalisation (moov at the tail)")
		sameAudio(f)
	})
	t.Run("R-N clean", func(t *testing.T) {
		require.NoError(t, w.Normalise(ctx, p("rc.m4b"), p("rn.m4b"), "mp4a"))
		f := walk("rn.m4b")
		assert.Empty(t, CheckOutput(f, Contract{Recipe: RecipeNormalise}))
		assert.Empty(t, f.Preflight())
		sameAudio(f)
	})
	t.Run("bad 1 use_metadata_tags", func(t *testing.T) {
		args := []string{"-i", p("base.m4a"), "-map", "0:a:0", "-c", "copy", "-movflags", "+use_metadata_tags", "-metadata", "series=X", "-f", "mp4", p("bad1.m4b")}
		assert.ErrorIs(t, CheckMP4Argv(args), ErrForbiddenArgv)
		raw(args...)
		got := items(CheckOutput(walk("bad1.m4b"), Contract{Recipe: RecipeNormalise}))
		assert.Contains(t, got, "keys")
		assert.Contains(t, got, "meta_handler")
		assert.Contains(t, got, "ilst")
	})
	t.Run("bad 2 global -metadata", func(t *testing.T) {
		args := []string{"-i", p("base.m4a"), "-map", "0:a:0", "-c", "copy", "-metadata", "series=X", "-metadata", "isbn=Y", "-f", "ipod", p("bad2.m4b")}
		assert.ErrorIs(t, CheckMP4Argv(args), ErrForbiddenArgv)
		raw(args...)
		f := walk("bad2.m4b")
		assert.Empty(t, f.ItemsNamed("----:com.apple.iTunes:series"), "non-iTunes keys are silently dropped")
		assert.Empty(t, f.ItemsNamed("----:com.apple.iTunes:isbn"))
		assert.Contains(t, items(CheckOutput(f, Contract{Recipe: RecipeNormalise})), "ilst", "source ©nam carried over by the implicit -map_metadata 0")
	})
	t.Run("bad 3 no -map_chapters -1", func(t *testing.T) {
		args := []string{"-i", p("rc.m4b"), "-map", "0:a:0", "-map_metadata", "-1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", p("bad3.m4b")}
		assert.ErrorIs(t, CheckMP4Argv(args), ErrForbiddenArgv)
		raw(args...)
		f := walk("bad3.m4b")
		got := items(CheckOutput(f, Contract{Recipe: RecipeNormalise}))
		assert.Contains(t, got, "tref", "tref/chap -> 0 next to a Nero-only chpl")
		assert.Contains(t, got, "chpl")
		assert.Equal(t, []uint32{0}, f.Tracks[f.FirstAudio()].ChapterIDs())
	})
}

// TestMP4Contract_DolbyFindings records the ffmpeg facts behind ChapterRemuxArgs refusing Dolby, and checks R-N on
// E-AC-3 (allowed only with --force-remux) keeps the audio and the dec3 box.
func TestMP4Contract_DolbyFindings(t *testing.T) {
	ff := testutil.RequireTools(t, tools.FFmpeg)[tools.FFmpeg]
	dir := t.TempDir()
	p := func(n string) string { return filepath.Join(dir, n) }
	raw := func(args ...string) ([]byte, error) {
		return exec.Command(ff, append([]string{"-nostdin", "-v", "error", "-y"}, args...)...).CombinedOutput()
	}
	out, err := raw("-f", "lavfi", "-i", "anoisesrc=d=3:c=pink:a=0.1:r=48000:seed=9", "-ac", "6", "-c:a", "eac3", "-b:a", "192k",
		"-fflags", "+bitexact", "-flags:a", "+bitexact", "-f", "mp4", p("base.m4b"))
	require.NoError(t, err, "%s", out)
	require.NoError(t, os.WriteFile(p("ch.txt"), []byte(chapterMetadataContent([]metadata.Chapter{
		{Title: "One", Start: 0, End: time.Second}, {Title: "Two", Start: time.Second, End: 3 * time.Second}})), 0o644))

	_, err = raw("-i", p("base.m4b"), "-i", p("ch.txt"), "-map", "0:a:0", "-map_metadata", "1", "-map_chapters", "1",
		"-c", "copy", "-fflags", "+bitexact", "-f", "ipod", p("ipod.m4b"))
	if err == nil {
		t.Logf("this ffmpeg's ipod muxer accepts E-AC-3 (9.0.2 refused it)")
	}
	out, err = raw("-i", p("base.m4b"), "-i", p("ch.txt"), "-map", "0:a:0", "-map_metadata", "1", "-map_chapters", "1",
		"-c", "copy", "-fflags", "+bitexact", "-f", "mp4", p("mp4.m4b"))
	require.NoError(t, err, "%s", out)
	f, err := isobmff.Walk(p("mp4.m4b"))
	require.NoError(t, err)
	if v := CheckOutput(f, Contract{Recipe: RecipeChapters, Chapters: []string{"One", "Two"}}); len(v) == 0 {
		t.Logf("this ffmpeg writes a valid QT chapter track for E-AC-3; ChapterRemuxArgs still refuses Dolby")
	} else {
		t.Logf("R-C on E-AC-3 with -f mp4 breaks the contract, as on 9.0.2: %v", v)
	}

	w := New(ff, "")
	require.NoError(t, w.Normalise(context.Background(), p("base.m4b"), p("rn.m4b"), "ec-3"))
	g, err := isobmff.Walk(p("rn.m4b"))
	require.NoError(t, err)
	assert.Empty(t, CheckOutput(g, Contract{Recipe: RecipeNormalise}))
	a, na, err := isobmff.AudioSampleDigest(p("base.m4b"), 0)
	require.NoError(t, err)
	b, nb, err := g.SampleDigest(g.FirstAudio())
	require.NoError(t, err)
	assert.Equal(t, na, nb)
	assert.Equal(t, a, b)
}

func items(vs []Violation) []string {
	var out []string
	for _, v := range vs {
		out = append(out, v.Item)
	}
	return out
}
