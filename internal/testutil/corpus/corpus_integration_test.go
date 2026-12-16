//go:build integration

package corpus

import (
	"context"
	"fmt"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/internal/testutil/media"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// TestCorpusSelfCheck builds the corpus and asserts that every item really has
// the property its recipe summary says it has, read back with the independent media readers.
// A generator regression would otherwise show up as a confusing e2e failure.
func TestCorpusSelfCheck(t *testing.T) {
	if _, err := tools.Find(tools.FFmpeg); err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	res, err := Ensure(ctx, Options{Log: testLog{t}})
	require.NoError(t, err)
	t.Logf("corpus: %d built, %d cached in %s", res.Generated, res.Reused, res.Elapsed)

	mp4 := func(t *testing.T, it *Item, rel string) *media.MP4File {
		t.Helper()
		m, err := media.ReadMP4(filepath.Join(it.InputRoot(), filepath.FromSlash(rel)))
		require.NoError(t, err)
		assert.Empty(t, m.Problems)
		return m
	}
	checks := map[string]func(t *testing.T, it *Item){
		"E1": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			assert.Equal(t, []string{"ftyp", "free", "mdat", "moov"}, m.TopTypes(), "moov at tail")
			covr := m.Item("covr")
			require.NotNil(t, covr)
			require.Len(t, covr.Data, 1)
			assert.EqualValues(t, 14, covr.Data[0].Type, "PNG cover")
			assert.Greater(t, len(covr.Data[0].Value), 3<<20, "cover over 3 MiB")
			assert.Equal(t, []string{"Ripped by X"}, m.Item("©cmt").Text())
			if it.Feature("junk") == "cmt,too,CDEK" {
				assert.NotNil(t, m.Item("©too"))
				assert.NotNil(t, m.Item("CDEK"))
				assert.Equal(t, []string{"9780306406157"}, m.Item("----:com.apple.iTunes:ISBN").Text())
			}
			qt, _, err := m.QTChapters()
			require.NoError(t, err)
			assert.Len(t, qt, 3)
			assert.Len(t, m.Chpl, 3)
			assert.Equal(t, "eng", m.AudioTrack().Language)
		},
		"E2": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			top := strings.Join(m.TopTypes(), ",")
			assert.Less(t, strings.Index(top, "moov"), strings.Index(top, "mdat"), "moov before mdat: %s", top)
			assert.False(t, m.HasChpl)
			qt, ct, err := m.QTChapters()
			require.NoError(t, err)
			assert.Len(t, qt, 3)
			a := m.AudioTrack()
			// The text samples sit in the same mdat, before/among the audio chunks.
			assert.True(t, m.InMdat(ct.ChunkOffsets[0], 1))
			assert.True(t, m.InMdat(a.ChunkOffsets[0], 1))
		},
		"E3": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4a")
			assert.True(t, m.Fragmented)
			assert.GreaterOrEqual(t, countTop(m, "moof"), 2)
		},
		"E4": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4a")
			assert.True(t, m.HasKeys, "mdta keys")
			assert.Contains(t, m.MetaHandlers, "mdta")
		},
		"E5": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			require.Len(t, m.Tracks, 3)
			assert.Equal(t, "vide", m.Tracks[0].Handler)
			assert.Equal(t, "soun", m.Tracks[1].Handler)
			assert.Equal(t, "soun", m.Tracks[2].Handler)
			assert.Equal(t, "eng", m.Tracks[1].Language)
			assert.Equal(t, "deu", m.Tracks[2].Language)
		},
		"E6": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			assert.Equal(t, "mp4a", m.AudioTrack().SampleEntry)
			assert.Equal(t, "eng", m.AudioTrack().Language)
			if mi, err := tools.Find(tools.MediaInfo); err == nil {
				assert.Contains(t, mediainfo(t, mi, "Audio;%Format%|%CodecID%", m.Path), "USAC")
			}
		},
		"E7": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			a := m.AudioTrack()
			assert.Equal(t, "ec-3", a.SampleEntry)
			assert.Empty(t, a.ChapRefs, "no QT chapter reference")
			assert.Len(t, m.Chpl, 3)
			assert.Equal(t, "moov", m.TopTypes()[len(m.Top)-1])
		},
		"E8": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			assert.True(t, m.Fragmented)
			assert.Equal(t, "ec-3", m.AudioTrack().SampleEntry)
		},
		"E11": func(t *testing.T, it *Item) {
			for i := 1; i <= 3; i++ {
				m := mp4(t, it, it.Input+"/The Test Book - Part "+string(rune('0'+i))+".m4b")
				assert.Len(t, m.Chpl, 2)
			}
			assert.Contains(t, it.Flags, "--merge")
		},
		"E12": func(t *testing.T, it *Item) {
			for _, d := range []string{"Disc 1.m4b", "Disc 2.m4b"} {
				m := mp4(t, it, it.Input+"/"+d)
				assert.NotNil(t, m.Item("disk"), d)
			}
		},
		"E13": func(t *testing.T, it *Item) {
			for i := 1; i <= 3; i++ {
				f, err := media.ReadMP3(filepath.Join(it.InputPath(), fmt.Sprintf("%02d - Track %d.mp3", i, i)))
				require.NoError(t, err)
				assert.Equal(t, 3, f.ID3Version)
				assert.True(t, f.HasID3v1)
				assert.NotEmpty(t, f.Frame("APIC", ""))
				assert.Equal(t, it.Feature("ape") == "yes", f.HasAPE)
				assert.Equal(t, []string{"9780306406157"}, firstValues(f.Frame("TXXX", "ISBN")))
				if it.Feature("ape") == "yes" {
					assert.NotEmpty(t, f.Frame("COMM", "*"), "COMM Ripped by")
				}
			}
		},
		"E14": func(t *testing.T, it *Item) {
			f, err := media.ReadMP3(filepath.Join(it.InputPath(), "01.mp3"))
			require.NoError(t, err)
			assert.Equal(t, 4, f.ID3Version)
			assert.Equal(t, []string{"Chapter One: The Beginning"}, firstValues(f.Frame("TIT2", "")))
			assert.FileExists(t, filepath.Join(it.InputPath(), "cover.jpg"))
		},
		"E15": func(t *testing.T, it *Item) {
			var sizes []int64
			for i := 1; i <= 3; i++ {
				p := filepath.Join(it.InputPath(), "0"+string(rune('0'+i))+" - part.flac")
				f, err := media.ReadFLAC(p)
				require.NoError(t, err)
				assert.Equal(t, 1, f.Count(media.FLACSeekTable))
				assert.Equal(t, 1, f.Count(media.FLACPadding))
				assert.Equal(t, 16, f.BitsPerSamp)
				assert.Equal(t, 44100, f.SampleRate)
				assert.NotEqual(t, strings.Repeat("0", 32), f.MD5())
				assert.Equal(t, []string{"Jane Doe"}, f.Field("AUTHOR"))
				sizes = append(sizes, (f.AudioEnd-f.AudioStart)*1000/int64(f.Samples*1000/uint64(f.SampleRate)))
			}
			assert.NotEqual(t, sizes[0], sizes[1], "bitrates differ")
		},
		"E16": func(t *testing.T, it *Item) {
			f, err := media.ReadFLAC(filepath.Join(it.InputPath(), "01.flac"))
			require.NoError(t, err)
			assert.Equal(t, strings.Repeat("0", 32), f.MD5())
			f2, err := media.ReadFLAC(filepath.Join(it.InputPath(), "02.flac"))
			require.NoError(t, err)
			assert.NotEqual(t, strings.Repeat("0", 32), f2.MD5())
		},
		"E17": func(t *testing.T, it *Item) {
			for _, d := range []string{"Disc 1", "Disc 2"} {
				assert.FileExists(t, filepath.Join(it.InputPath(), d, "01.flac"))
			}
		},
		"E18": func(t *testing.T, it *Item) {
			assert.Equal(t, "loose.mp3", it.Input)
			assert.FileExists(t, it.InputPath())
		},
		"E20": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			assert.Equal(t, []string{`Jane Doe\; Jr;Max Mustermann`}, m.Item("©ART").Text())
			assert.Equal(t, []string{`Back\\Slash Reader`}, m.Item("©wrt").Text())
		},
		"E21": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			assert.Contains(t, strings.Join(m.Item("desc").Text(), ""), "<p>")
		},
		"E22": func(t *testing.T, it *Item) {
			for _, n := range []string{".DS_Store", "Thumbs.db", "release.nfo", "book.cue"} {
				assert.FileExists(t, filepath.Join(it.InputPath(), n))
			}
		},
		"E23": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			assert.Len(t, m.Chpl, 3)
			qt, _, err := m.QTChapters()
			require.NoError(t, err)
			assert.Empty(t, qt)
			for _, tr := range m.Tracks {
				assert.NotEqual(t, "text", tr.Handler)
			}
		},
		"E24": func(t *testing.T, it *Item) {
			m := mp4(t, it, it.Input+"/book.m4b")
			assert.Equal(t, "und", m.AudioTrack().Language)
			assert.Equal(t, []string{"English"}, m.Item("----:com.apple.iTunes:LANGUAGE").Text())
		},
	}
	for _, id := range IDs() {
		it, ok := res.Items[id]
		if !ok {
			continue // large items
		}
		t.Run(id, func(t *testing.T) {
			if it.Err != "" {
				t.Fatalf("generator: %s", it.Err)
			}
			if it.Skip != "" {
				t.Skip(it.Skip)
			}
			for _, f := range it.Files {
				assert.LessOrEqual(t, f.Size, int64(8<<20), "%s stays small", f.Path)
			}
			if c := checks[id]; c != nil {
				c(t, it)
			}
		})
	}
}

// TestCorpusDeterministic rebuilds one item into a second root and compares bytes.
func TestCorpusDeterministic(t *testing.T) {
	if _, err := tools.Find(tools.FFmpeg); err != nil {
		t.Skipf("ffmpeg not available: %v", err)
	}
	ctx := context.Background()
	a, err := Ensure(ctx, Options{Root: t.TempDir(), Only: []string{"E1", "E15"}})
	require.NoError(t, err)
	b, err := Ensure(ctx, Options{Root: t.TempDir(), Only: []string{"E1", "E15"}})
	require.NoError(t, err)
	for _, id := range []string{"E1", "E15"} {
		assert.Equal(t, a.Items[id].Files, b.Items[id].Files, id)
	}
}

func countTop(m *media.MP4File, typ string) int {
	n := 0
	for _, b := range m.Top {
		if b.Type == typ {
			n++
		}
	}
	return n
}

func firstValues(fr []media.ID3Frame) []string {
	if len(fr) == 0 {
		return nil
	}
	return fr[0].Values
}

func mediainfo(t *testing.T, bin, inform, path string) string {
	t.Helper()
	out, err := runOut(bin, "--Inform="+inform, path)
	require.NoError(t, err)
	return out
}

type testLog struct{ t *testing.T }

func (l testLog) Write(p []byte) (int, error) {
	l.t.Log(strings.TrimRight(string(p), "\n"))
	return len(p), nil
}

func runOut(bin string, args ...string) (string, error) {
	out, err := exec.Command(bin, args...).CombinedOutput()
	return string(out), err
}
