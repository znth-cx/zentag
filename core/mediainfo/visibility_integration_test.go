//go:build integration

package mediainfo_test

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/tagread"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// written is what a third-party writer put at each key-table location; every value is distinct so a key mix-up shows.
type written map[string]string

// TestVisibilityKeyTable tags each format at every key-table location by a non-zentag writer
// (mutagen for M4B, mid3v2 for MP3, ffmpeg for FLAC), then MediaInfo must show each value at the table's key, and core/tagread
// must read it back from the same location.
func TestVisibilityKeyTable(t *testing.T) {
	bins := testutil.RequireTools(t, tools.FFmpeg, tools.MediaInfo)
	py, err := tools.MutagenPython()
	if err != nil {
		t.Skipf("mutagen: %v", err)
	}
	dir := t.TempDir()
	ff := func(args ...string) {
		t.Helper()
		out, err := exec.Command(bins[tools.FFmpeg], append([]string{"-hide_banner", "-loglevel", "error", "-y"}, args...)...).CombinedOutput()
		require.NoError(t, err, string(out))
	}
	tone := []string{"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=44100:duration=2"}
	cover := filepath.Join(dir, "cover.jpg")
	ff("-f", "lavfi", "-i", "testsrc=size=64x64:rate=1:duration=1", "-frames:v", "1", cover)
	mi := mediainfo.New(bins[tools.MediaInfo])
	ctx := context.Background()

	t.Run("M4B/mutagen", func(t *testing.T) {
		p := filepath.Join(dir, "book.m4b")
		ff(append(tone, "-c:a", "aac", "-b:a", "64k", "-metadata:s:a:0", "language=fra", "-map_metadata", "-1", "-f", "mp4", p)...)
		w := written{
			"©ART": "M4B Author", "aART": "M4B Album Artist", "©nam": "M4B Title", "©alb": "M4B Album", "©day": "2019",
			"©wrt": "M4B Narrator", "desc": "M4B synopsis", "©gen": "M4B Genre",
			"----:com.apple.iTunes:SERIES": "M4B Series", "----:com.apple.iTunes:SERIES-PART": "3",
			"----:com.apple.iTunes:ISBN": "9780306406157", "----:com.apple.iTunes:ASIN": "B00M4BASIN",
			"----:com.apple.iTunes:PUBLISHER": "M4B Publisher", "----:com.apple.iTunes:YEAR": "2018",
			"----:com.apple.iTunes:SUBTITLE": "M4B Subtitle", "----:com.apple.iTunes:ZENTAG": "dev",
		}
		script := `
import sys
from mutagen.mp4 import MP4, MP4Cover, MP4FreeForm
f = MP4(sys.argv[1])
args = sys.argv[3:]
for k, v in zip(args[0::2], args[1::2]):
    f[k] = [MP4FreeForm(v.encode())] if k.startswith('----') else [v]
f['covr'] = [MP4Cover(open(sys.argv[2], 'rb').read(), MP4Cover.FORMAT_JPEG)]
f.save()
`
		args := []string{"-I", "-c", script, p, cover}
		for k, v := range w {
			args = append(args, k, v)
		}
		out, err := exec.Command(py, args...).CombinedOutput()
		require.NoError(t, err, string(out))
		w["mdhd"] = "fra"
		assertKeys(t, ctx, mi, p, "M4B", w, map[string]string{"mdhd": "fr"})
	})

	t.Run("MP3/mid3v2", func(t *testing.T) {
		mid3v2 := filepath.Join(filepath.Dir(py), "mid3v2")
		if runtime.GOOS == "windows" {
			mid3v2 += ".exe"
		}
		if _, err := os.Stat(mid3v2); err != nil {
			t.Skipf("mid3v2 next to %s: %v", py, err)
		}
		p := filepath.Join(dir, "track.mp3")
		ff(append(tone, "-c:a", "libmp3lame", "-b:a", "64k", "-map_metadata", "-1", "-write_xing", "0", p)...)
		w := written{
			"TIT2": "MP3 Title", "TPE1": "MP3 Author", "TDRC": "2017", "TLAN": "deu", "TCOM": "MP3 Narrator",
			"TXXX:SERIES": "MP3 Series", "TXXX:SERIES-PART": "4", "TXXX:ISBN": "9780306406157", "TXXX:ASIN": "B00MP3ASIN",
			"TALB": "MP3 Album", "TPUB": "MP3 Publisher", "TXXX:YEAR": "2016", "COMM": "MP3 synopsis", "TCON": "MP3 Genre",
			"TIT3": "MP3 Subtitle", "TXXX:NARRATOR": "MP3 Extra Narrator", "TPE2": "MP3 Album Artist", "TXXX:ZENTAG": "dev",
		}
		// mid3v2 splits --picture on ':', so the cover is passed relative to dir (no drive letter)
		args := []string{"--picture", filepath.Base(cover)}
		for k, v := range w {
			switch {
			case strings.HasPrefix(k, "TXXX:"):
				args = append(args, "--TXXX", strings.TrimPrefix(k, "TXXX:")+":"+v)
			case k == "COMM":
				args = append(args, "--comment", ":"+v+":deu")
			default:
				args = append(args, "--"+k, v)
			}
		}
		cmd := exec.Command(mid3v2, append(args, p)...)
		cmd.Dir = dir
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, string(out))
		assertKeys(t, ctx, mi, p, "MP3", w, map[string]string{"TLAN": "de"})
	})

	t.Run("FLAC/ffmpeg", func(t *testing.T) {
		p := filepath.Join(dir, "track.flac")
		w := written{
			"AUTHOR": "FLAC Author", "TITLE": "FLAC Title", "YEAR": "2015", "NARRATOR": "FLAC Narrator", "SERIES": "FLAC Series",
			"SERIES-PART": "5", "LANGUAGE": "spa", "ISBN": "9780306406157", "ASIN": "B0FLACASIN", "ARTIST": "FLAC Artist",
			"SUBTITLE": "FLAC Subtitle", "PUBLISHER": "FLAC Publisher", "COMPOSER": "FLAC Composer", "DESCRIPTION": "FLAC synopsis",
			"GENRE": "FLAC Genre", "ALBUM": "FLAC Album", "ZENTAG": "dev",
		}
		args := append(append([]string{}, tone...), "-i", cover, "-map", "0:a", "-map", "1", "-c:a", "flac", "-c:v", "copy",
			"-disposition:v", "attached_pic", "-map_metadata", "-1")
		for k, v := range w {
			args = append(args, "-metadata", k+"="+v)
		}
		ff(append(args, p)...)
		assertKeys(t, ctx, mi, p, "FLAC", w, map[string]string{"LANGUAGE": "es"})
	})
}

// assertKeys checks every written location against MediaInfo (key table) and core/tagread (same location, same value).
// display maps locations whose MediaInfo value is a display form (Audio.Language shows 639-1).
func assertKeys(t *testing.T, ctx context.Context, mi *mediainfo.Wrapper, path, format string, w written, display map[string]string) {
	t.Helper()
	vis, err := mi.Visibility(ctx, path, format)
	require.NoError(t, err)
	t.Logf("%s MediaInfo %s", format, vis.Version)
	for loc, val := range w {
		row, ok := mediainfo.RowFor(format, loc)
		if !assert.True(t, ok, "%s %s is a key-table location", format, loc) {
			continue
		}
		s, _ := vis.Location(loc)
		want := val
		if d, ok := display[loc]; ok {
			want = d
		}
		assert.True(t, s.Visible, "%s %s visible at %v (got key %s)", format, loc, row.Keys, s.Key)
		assert.Equal(t, want, s.Value, "%s %s value at %s", format, loc, s.Key)
		assert.Equal(t, row.Keys[0], s.Key, "%s %s is shown at the calibrated key", format, loc)
	}
	if assert.True(t, vis.CoverJudged, "MediaInfo %s >= 25.07", vis.Version) {
		assert.True(t, vis.Cover, "%s cover visible (General.Cover = Yes)", format)
	}

	f, err := tagread.Read(ctx, path, tagread.Options{})
	require.NoError(t, err)
	for _, row := range mediainfo.KeyTable(format) {
		if !row.Required || row.Field == metadata.FieldCover {
			continue
		}
		val, ok := w[row.Location]
		if !ok {
			continue
		}
		src := f.Provenance[row.Field]
		assert.Equal(t, row.Location, src.Location, "%s %s read from its RULES location", format, row.Field)
		assert.Equal(t, []string{val}, src.Raw, "%s %s raw value", format, row.Field)
	}
	assert.Len(t, f.Covers, 1, "%s embedded cover read", format)
	assert.Equal(t, "dev", f.ZentagVersion)
}
