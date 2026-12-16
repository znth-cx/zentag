//go:build integration

package taglib_test

import (
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/internal/taglib"
)

// pcmMD5 decodes the first audio stream with ffmpeg and returns its MD5.
func pcmMD5(t testing.TB, path string) string {
	t.Helper()
	ffmpeg := os.Getenv("FFMPEG")
	if ffmpeg == "" {
		ffmpeg = "ffmpeg"
	}
	if _, err := exec.LookPath(ffmpeg); err != nil {
		t.Skipf("ffmpeg not found: %v", err)
	}
	out, err := exec.Command(ffmpeg, "-v", "error", "-i", path, "-map", "0:a:0", "-f", "md5", "-").Output()
	require.NoError(t, err, "decode %s", path)
	return strings.TrimSpace(string(out))
}

// TestDecodedAudioUnchanged: a full zentag-style write (items, cover, language, both chapter
// kinds, strip) leaves the decoded audio identical on every layout.
func TestDecodedAudioUnchanged(t *testing.T) {
	t.Parallel()
	chs := []taglib.Chapter{{"A", 0}, {"B", time.Second}}
	for _, name := range []string{"zt-aac.m4b", "zt-faststart.m4b", "zt-eac3.m4b", "zt.mp3", "zt.flac"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := fixture(t, name)
			before := pcmMD5(t, path)
			for range 2 {
				edit(t, path, func(f *taglib.File) {
					switch f.Kind() {
					case taglib.KindMP4:
						require.NoError(t, f.MP4ReplaceItems(rulesM4BItems(t)))
						require.NoError(t, f.MP4SetMediaLanguage("eng"))
						require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, chs))
						require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, chs))
					case taglib.KindMPEG:
						require.NoError(t, f.ID3v2ReplaceFrames(rulesMP3Frames()))
						require.NoError(t, f.MPEGStrip(taglib.TagID3v1|taglib.TagAPE))
					case taglib.KindFLAC:
						require.NoError(t, f.XiphReplaceFields(map[string][]string{"TITLE": {"T"}}))
						require.NoError(t, f.FLACRemovePictures())
					}
				})
			}
			assert.Equal(t, before, pcmMD5(t, path))
		})
	}
}
