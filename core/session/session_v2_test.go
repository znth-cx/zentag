package session

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// writeItem creates a directory item with two media files, a Disc subdirectory track and a non-media file.
func writeItem(t *testing.T) string {
	t.Helper()
	item := filepath.Join(t.TempDir(), "Book")
	require.NoError(t, os.MkdirAll(filepath.Join(item, "Disc 1"), 0o755))
	for name, body := range map[string]string{
		"01.mp3":        "aaa",
		"02.MP3":        "bbbb",
		"Disc 1/03.mp3": "cc",
		"notes.txt":     "not media",
		"cover.jpg":     "img",
	} {
		require.NoError(t, os.WriteFile(filepath.Join(item, filepath.FromSlash(name)), []byte(body), 0o644))
	}
	return item
}

func TestFingerprints_DirectoryMediaOnlySorted(t *testing.T) {
	item := writeItem(t)
	fps, err := Fingerprints(item)
	require.NoError(t, err)
	require.Len(t, fps, 3, "txt and jpg are not media")
	assert.Equal(t, filepath.Join(item, "01.mp3"), fps[0].Path)
	assert.Equal(t, int64(3), fps[0].Size)
	assert.Equal(t, filepath.Join(item, "02.MP3"), fps[1].Path, "extension match is case-insensitive")
	assert.Equal(t, filepath.Join(item, "Disc 1", "03.mp3"), fps[2].Path, "one level of disc subdirectories")
	assert.False(t, fps[0].ModTime.IsZero())
}

func TestFingerprints_SingleFileAndMissing(t *testing.T) {
	f := filepath.Join(t.TempDir(), "book.m4b")
	require.NoError(t, os.WriteFile(f, []byte("x"), 0o644))
	fps, err := Fingerprints(f)
	require.NoError(t, err)
	require.Len(t, fps, 1)
	assert.Equal(t, f, fps[0].Path)

	_, err = Fingerprints(filepath.Join(t.TempDir(), "missing"))
	assert.Error(t, err)
}

func TestSave_WritesVersion2WithSources(t *testing.T) {
	dir := t.TempDir()
	item := writeItem(t)
	require.NoError(t, Save(context.Background(), dir, item, sampleMeta()))

	p, err := Path(dir, item)
	require.NoError(t, err)
	data, err := os.ReadFile(p)
	require.NoError(t, err)
	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(data, &raw))
	assert.JSONEq(t, "2", string(raw["version"]))
	assert.Contains(t, raw, "sources")
	assert.NotContains(t, raw, "staging_dir", "omitted when no write is in progress")

	st, found, err := LoadState(context.Background(), dir, item)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 2, st.Version)
	assert.Len(t, st.Sources, 3)
	stale, why := st.Stale(item)
	assert.False(t, stale, why)
}

func TestStale_DetectsEveryKindOfChange(t *testing.T) {
	cases := map[string]func(t *testing.T, item string){
		"modified": func(t *testing.T, item string) {
			p := filepath.Join(item, "01.mp3")
			later := time.Now().Add(time.Hour)
			require.NoError(t, os.Chtimes(p, later, later))
		},
		"resized": func(t *testing.T, item string) {
			require.NoError(t, os.WriteFile(filepath.Join(item, "02.MP3"), []byte("longer body"), 0o644))
		},
		"removed": func(t *testing.T, item string) {
			require.NoError(t, os.Remove(filepath.Join(item, "Disc 1", "03.mp3")))
		},
		"added": func(t *testing.T, item string) {
			require.NoError(t, os.WriteFile(filepath.Join(item, "04.flac"), []byte("new"), 0o644))
		},
		"item gone": func(t *testing.T, item string) {
			require.NoError(t, os.RemoveAll(item))
		},
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			item := writeItem(t)
			require.NoError(t, Save(context.Background(), dir, item, sampleMeta()))
			mutate(t, item)
			st, found, err := LoadState(context.Background(), dir, item)
			require.NoError(t, err)
			require.True(t, found)
			stale, why := st.Stale(item)
			assert.True(t, stale)
			assert.NotEmpty(t, why)
		})
	}
}

func TestLoad_V1SessionStillLoadsAndIsNeverStale(t *testing.T) {
	dir := t.TempDir()
	item := writeItem(t)
	p, err := Path(dir, item)
	require.NoError(t, err)
	// exactly the v1 envelope: no version, no sources
	v1 := `{"path":"` + filepath.ToSlash(item) + `","saved_at":"2026-01-02T03:04:05Z","metadata":{"Title":"Old Book","Author":["A"],"Year":2001,"Tracks":[{"Path":"x.mp3","PartNumber":1,"Container":"","Codec":"MP3","Bitrate":64,"Chapters":null}]}}`
	require.NoError(t, os.WriteFile(p, []byte(v1), 0o644))

	st, found, err := LoadState(context.Background(), dir, item)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 1, st.Version)
	assert.Nil(t, st.Sources)
	assert.Equal(t, "Old Book", st.Metadata.Title)
	stale, _ := st.Stale(item)
	assert.False(t, stale, "v1 has no fingerprints to compare")

	m, found, err := Load(context.Background(), dir, item)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, 2001, m.Year)
}

func TestLoad_FutureVersionErrors(t *testing.T) {
	dir := t.TempDir()
	item := "/books/future"
	p, err := Path(dir, item)
	require.NoError(t, err)
	require.NoError(t, os.WriteFile(p, []byte(`{"version":99,"metadata":{"Title":"x"}}`), 0o644))
	_, found, err := LoadState(context.Background(), dir, item)
	assert.Error(t, err)
	assert.False(t, found)
}

func TestSetStaging_RecordsKeepsAndClears(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	item := writeItem(t)
	staging := filepath.Join(t.TempDir(), ".zentag-staging-abc")

	// no session yet: clearing is a no-op, setting creates one
	require.NoError(t, SetStaging(ctx, dir, item, sampleMeta(), ""))
	_, found, err := LoadState(ctx, dir, item)
	require.NoError(t, err)
	assert.False(t, found)

	require.NoError(t, SetStaging(ctx, dir, item, sampleMeta(), staging))
	st, found, err := LoadState(ctx, dir, item)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, staging, st.StagingDir)

	// a plain Save (e.g. the TUI saving edits) must not forget the write in progress
	m := sampleMeta()
	m.Title = "Edited"
	require.NoError(t, Save(ctx, dir, item, m))
	st, _, err = LoadState(ctx, dir, item)
	require.NoError(t, err)
	assert.Equal(t, staging, st.StagingDir)
	assert.Equal(t, "Edited", st.Metadata.Title)

	require.NoError(t, SetStaging(ctx, dir, item, nil, ""))
	st, _, err = LoadState(ctx, dir, item)
	require.NoError(t, err)
	assert.Empty(t, st.StagingDir)
	assert.Equal(t, "Edited", st.Metadata.Title, "nil metadata keeps the saved one")
}

func TestSaveState_NoMetadataErrors(t *testing.T) {
	assert.Error(t, SaveState(context.Background(), t.TempDir(), "/x", &State{}))
	assert.Error(t, SaveState(context.Background(), t.TempDir(), "/x", nil))
}

func TestDiffFingerprints_Equal(t *testing.T) {
	ts := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	a := []Fingerprint{{Path: "/a", Size: 1, ModTime: ts}}
	stale, _ := diffFingerprints(a, []Fingerprint{{Path: "/a", Size: 1, ModTime: ts.In(time.FixedZone("x", 3600))}})
	assert.False(t, stale, "same instant in another zone is equal")
}
