//go:build fixtures

package taglib_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/internal/taglib"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// taglibTesting is the TagLib test corpus checked out beside the repo, seen from this package.
var taglibTesting = filepath.Join("..", "..", "..", "TAGLIB_TESTING")

// TestLargeZ6ReadOnly: the 4.5 GiB Z6 (co64, moov tail past 2^32, mdat largesize) opens
// read-only and reads correctly. Read-only is enforced twice: a read-only mount and a read-only handle.
func TestLargeZ6ReadOnly(t *testing.T) {
	large := filepath.Join(taglibTesting, "cache", "large")
	if d := os.Getenv(tools.LargeDirEnv); d != "" {
		large = d
	}
	path := filepath.Join(large, "Z6.m4b")
	st, err := os.Stat(path)
	if err != nil {
		t.Skipf("Z6 fixture absent (%v)", err)
	}
	var manifest map[string]struct {
		Size       int64  `json:"size"`
		Table      string `json:"table"`
		DurationMs int64  `json:"durationMs"`
	}
	b, err := os.ReadFile(filepath.Join(large, "manifest.json"))
	require.NoError(t, err)
	require.NoError(t, json.Unmarshal(b, &manifest))
	want := manifest["Z6"]
	require.Equal(t, want.Size, st.Size())
	before := st.ModTime()

	f, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	defer f.Close()
	p, err := f.Properties()
	require.NoError(t, err)
	assert.InDelta(t, time.Duration(want.DurationMs*int64(time.Millisecond)).Seconds(), p.Length.Seconds(), 1)
	assert.NotZero(t, p.SampleRate)
	assert.NotZero(t, p.Channels)
	_, err = f.MP4Items()
	require.NoError(t, err)
	_, err = f.MP4MediaLanguage()
	require.NoError(t, err)
	s, err := f.MP4Structure()
	require.NoError(t, err)
	require.NotEmpty(t, s.Tracks)
	assert.Equal(t, want.Table, s.Tracks[0].ChunkTable)
	assert.Equal(t, "soun", s.Tracks[0].Handler)
	require.ErrorIs(t, f.Save(), taglib.ErrReadOnly)
	require.NoError(t, f.Close())

	st, err = os.Stat(path)
	require.NoError(t, err)
	assert.Equal(t, before, st.ModTime(), "Z6 untouched")
}

func second[T any](_ T, err error) error { return err }

// TestTaglibTestingCorpusReads: every generated corpus fixture opens read-only, and reading its
// items, chapters, language and structure returns or errors without crashing.
// TODO: compare against core/isobmff instead of only TagLib read-back.
func TestTaglibTestingCorpusReads(t *testing.T) {
	paths, err := filepath.Glob(filepath.Join(taglibTesting, "fixtures", "gen", "*.m4b"))
	require.NoError(t, err)
	if len(paths) == 0 {
		t.Skip("no ../TAGLIB_TESTING/fixtures/gen corpus")
	}
	for _, path := range paths {
		t.Run(filepath.Base(path), func(t *testing.T) {
			t.Parallel()
			f, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
			if err != nil {
				t.Logf("open: %v", err) // corrupt fixtures are expected to fail cleanly
				return
			}
			defer f.Close()
			errs := []error{
				second(f.Properties()), second(f.MP4Items()), second(f.MP4Chapters(taglib.ChapterQT)),
				second(f.MP4Chapters(taglib.ChapterNero)), second(f.MP4MediaLanguage()), second(f.MP4Structure()),
			}
			for _, err := range errs {
				assert.NotErrorIs(t, err, taglib.ErrWasm)
			}
		})
	}
}
