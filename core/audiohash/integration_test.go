//go:build integration

package audiohash

import (
	"crypto/sha256"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func ffmpegBin(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("FFMPEG"); p != "" {
		return p
	}
	p, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg not found")
	}
	return p
}

// TestMP3Payload_FFmpegStrip checks the payload against an ffmpeg stream copy with every tag dropped.
func TestMP3Payload_FFmpegStrip(t *testing.T) {
	ff := ffmpegBin(t)
	src := filepath.Join("testdata", "tone-tagged.mp3")
	out := filepath.Join(t.TempDir(), "stripped.mp3")
	cmd := exec.Command(ff, "-v", "error", "-i", src, "-map", "0:a", "-c", "copy", "-map_metadata", "-1",
		"-id3v2_version", "0", "-write_xing", "0", "-fflags", "+bitexact", "-f", "mp3", out)
	b, err := cmd.CombinedOutput()
	require.NoError(t, err, string(b))
	raw, err := os.ReadFile(out)
	require.NoError(t, err)
	sum, _, err := MP3Payload(src)
	require.NoError(t, err)
	assert.Equal(t, sha256.Sum256(raw), sum)
}

// TestFLACStreamMD5_FFmpegDecode checks STREAMINFO MD5 against ffmpeg's MD5 of the decoded 16-bit PCM.
func TestFLACStreamMD5_FFmpegDecode(t *testing.T) {
	ff := ffmpegBin(t)
	for _, name := range []string{"tone.flac", "tone-tagged.flac"} {
		p := filepath.Join("testdata", name)
		b, err := exec.Command(ff, "-v", "error", "-i", p, "-map", "0:a", "-c:a", "pcm_s16le", "-f", "md5", "-").Output()
		require.NoError(t, err)
		got, err := FLACStreamMD5(p)
		require.NoError(t, err)
		assert.Equal(t, strings.TrimPrefix(strings.TrimSpace(string(b)), "MD5="), hex.EncodeToString(got[:]), name)
	}
}
