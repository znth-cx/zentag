//go:build integration

package isobmff

import (
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestFFmpegLayouts walks real ffmpeg output for the R-N/R-C recipes and the layouts preflight must catch,
// and checks the sample digest survives every remux and equals ffmpeg's own stream-copy hash.
func TestFFmpegLayouts(t *testing.T) {
	ff := os.Getenv("FFMPEG")
	if ff == "" {
		var err error
		if ff, err = exec.LookPath("ffmpeg"); err != nil {
			t.Skip("ffmpeg not found")
		}
	}
	dir := t.TempDir()
	p := func(n string) string { return filepath.Join(dir, n) }
	run := func(args ...string) {
		t.Helper()
		out, err := exec.Command(ff, append([]string{"-v", "error", "-y"}, args...)...).CombinedOutput()
		require.NoError(t, err, "ffmpeg %s: %s", strings.Join(args, " "), out)
	}
	chapters := ";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1000\ntitle=One\n" +
		"[CHAPTER]\nTIMEBASE=1/1000\nSTART=1000\nEND=3000\ntitle=Zwei ä\n"
	require.NoError(t, os.WriteFile(p("ch.txt"), []byte(chapters), 0o644))
	run("-f", "lavfi", "-i", "anoisesrc=d=3:c=pink:a=0.05:r=44100:seed=7", "-ac", "1", "-c:a", "aac", "-b:a", "32k",
		"-fflags", "+bitexact", "-flags:a", "+bitexact", "-f", "ipod", p("base.m4a"))
	rc := []string{"-i", p("base.m4a"), "-i", p("ch.txt"), "-map", "0:a:0", "-map_metadata", "1", "-map_chapters", "1",
		"-metadata:s:a:0", "language=eng", "-c", "copy", "-fflags", "+bitexact"}
	run(append(rc, "-f", "ipod", p("rc.m4b"))...)
	run(append(rc, "-movflags", "+faststart", "-f", "ipod", p("rchead.m4b"))...)
	run("-i", p("rc.m4b"), "-map", "0:a:0", "-map_metadata", "-1", "-map_chapters", "-1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", p("rn.m4b"))
	run("-i", p("rc.m4b"), "-map", "0:a:0", "-map_metadata", "-1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", p("bad3.m4b"))
	run("-i", p("base.m4a"), "-map", "0:a:0", "-c", "copy", "-movflags", "frag_keyframe+empty_moov+default_base_moof", "-f", "mp4", p("frag.m4a"))
	run("-i", p("base.m4a"), "-map", "0:a:0", "-c", "copy", "-movflags", "+use_metadata_tags", "-metadata", "series=X", "-f", "mp4", p("mdta.m4a"))
	run("-i", p("base.m4a"), "-map", "0:a:0", "-c", "copy", "-metadata", "title=T", "-f", "mov", p("mov.m4b"))

	walk := func(name string) *File {
		t.Helper()
		f, err := Walk(p(name))
		require.NoError(t, err)
		require.Empty(t, f.Errors, name)
		return f
	}
	base := walk("base.m4a")
	want, n, err := base.SampleDigest(base.FirstAudio())
	require.NoError(t, err)
	assert.Greater(t, n, int64(100))
	out, err := exec.Command(ff, "-v", "error", "-i", p("base.m4a"), "-map", "0:a:0", "-c", "copy", "-f", "hash", "-hash", "sha256", "-").Output()
	require.NoError(t, err)
	assert.Equal(t, strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(string(out)), "SHA256=")), hex.EncodeToString(want[:]))

	cases := []struct {
		name    string
		reasons []ReasonCode
		check   func(t *testing.T, f *File)
	}{
		{"base.m4a", nil, nil},
		{"rc.m4b", nil, func(t *testing.T, f *File) {
			// The R-C output contract (see ffmpeg.Contract).
			assert.Empty(t, f.Keys)
			for _, m := range f.Metas {
				assert.Equal(t, "mdir", m.Handler)
			}
			assert.Empty(t, f.MoovItems())
			ch := f.ChapterTracks()
			require.Len(t, ch, 1)
			assert.False(t, ch[0].Tkhd.Enabled())
			a := f.Tracks[f.FirstAudio()]
			assert.Equal(t, []uint32{ch[0].TrackID()}, a.ChapterIDs())
			assert.Equal(t, "eng", a.Language())
			require.Len(t, f.Chpl, 1)
			assert.Equal(t, 2, f.Chpl[0].Count)
			require.Len(t, ch[0].Chapters, 2)
			assert.Equal(t, "One", ch[0].Chapters[0].Title)
			assert.Equal(t, "Zwei ä", ch[0].Chapters[1].Title)
			assert.Equal(t, 1000.0, ch[0].Chapters[1].StartMs)
			assert.Empty(t, f.Integrity())
		}},
		{"rchead.m4b", []ReasonCode{ReasonChaptersInAudio}, nil},
		{"rn.m4b", nil, func(t *testing.T, f *File) {
			require.Len(t, f.Tracks, 1)
			assert.Empty(t, f.Tracks[0].Refs)
			assert.Empty(t, f.Chpl)
			assert.Empty(t, f.Keys)
		}},
		{"bad3.m4b", []ReasonCode{ReasonBrokenChapterRef}, func(t *testing.T, f *File) {
			assert.Equal(t, []uint32{0}, f.Tracks[0].ChapterIDs(), "5.5 bad 3: tref/chap points at track id 0")
			assert.Contains(t, codes2(f.Integrity()), ProblemChapterRef)
		}},
		{"frag.m4a", []ReasonCode{ReasonFragmented}, nil},
		{"mdta.m4a", []ReasonCode{ReasonMdtaMetadata}, func(t *testing.T, f *File) {
			require.Len(t, f.Keys, 1)
			assert.Equal(t, "mdta", f.Metas[0].Handler)
		}},
		{"mov.m4b", []ReasonCode{ReasonQuickTimeMeta}, nil},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := walk(tc.name)
			assert.Equal(t, tc.reasons, codes(f.Preflight()), "%v", f.Preflight())
			if tc.check != nil {
				tc.check(t, f)
			}
			sum, m, err := f.SampleDigest(f.FirstAudio())
			require.NoError(t, err)
			assert.Equal(t, n, m)
			assert.Equal(t, want, sum, "audio samples identical after the remux")
		})
	}
}
