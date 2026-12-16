package files

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/metadata"
)

// touch creates empty files (and their directories) under root.
func touch(t *testing.T, root string, rels ...string) {
	t.Helper()
	for _, r := range rels {
		p := filepath.Join(root, filepath.FromSlash(r))
		require.NoError(t, os.MkdirAll(filepath.Dir(p), 0o755))
		require.NoError(t, os.WriteFile(p, nil, 0o644))
	}
}

func rels(t *testing.T, root string, files []MediaFile) []string {
	t.Helper()
	var out []string
	for _, f := range files {
		r, err := filepath.Rel(root, f.Path)
		require.NoError(t, err)
		out = append(out, filepath.ToSlash(r))
	}
	return out
}

func TestDiscover_SingleFileItemIsItsParent(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "book.mp3")
	l, err := Discover(filepath.Join(root, "book.mp3"), nil)
	require.NoError(t, err)
	assert.True(t, l.SingleFile)
	assert.Equal(t, root, l.Root)
	assert.Len(t, l.Files, 1)
}

// Multi-file MP3/FLAC in "Disc N/" subdirectories, part numbers per disc; misnamed discs are still discovered (disc_naming).
func TestDiscover_DiscDirectories(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "cover.jpg", "Disc 2/01.flac", "Disc 2/02.flac", "Disc 1/01.flac", "Disc 1/02.flac", "CD3/1.flac", "notes/readme.txt")
	l, err := Discover(root, nil)
	require.NoError(t, err)
	assert.Equal(t, metadata.DiscLayoutDirs, l.DiscLayout)
	assert.Equal(t, 3, l.Discs)
	assert.Equal(t, []string{"Disc 1/01.flac", "Disc 1/02.flac", "Disc 2/01.flac", "Disc 2/02.flac", "CD3/1.flac"}, rels(t, root, l.Files))
	assert.Equal(t, []int{1, 1, 2, 2, 3}, []int{l.Files[0].Disc, l.Files[1].Disc, l.Files[2].Disc, l.Files[3].Disc, l.Files[4].Disc})
	assert.Equal(t, 2, l.Files[3].PartNumber, "part numbers restart per disc")
}

// One "Disc N.m4b" per disc in the item root.
func TestDiscover_DiscFiles(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "Disc 10.m4b", "Disc 2.m4b", "Disc 1.m4b")
	l, err := Discover(root, nil)
	require.NoError(t, err)
	assert.Equal(t, metadata.DiscLayoutFiles, l.DiscLayout)
	assert.False(t, l.Split)
	assert.Equal(t, []string{"Disc 1.m4b", "Disc 2.m4b", "Disc 10.m4b"}, rels(t, root, l.Files))
	assert.Equal(t, 10, l.Files[2].Disc)
}

// Several MP4 parts without disc names are a split M4B, in natural order; they need no leading part numbers.
func TestDiscover_SplitM4B(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "Book - Part 10.m4b", "Book - Part 2.m4a", "Book - Part 1.mp4")
	l, err := Discover(root, nil)
	require.NoError(t, err)
	assert.True(t, l.Split)
	assert.Equal(t, []string{"Book - Part 1.mp4", "Book - Part 2.m4a", "Book - Part 10.m4b"}, rels(t, root, l.Files))
	assert.Equal(t, 3, l.Files[2].PartNumber)

	meta := &metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B"}, {Container: "M4B"}}}
	assert.True(t, IsSplitM4B(meta))
	meta.DiscLayout = metadata.DiscLayoutFiles
	assert.False(t, IsSplitM4B(meta))
}

func TestDiscover_FlatMultiFileNeedsPartNumbers(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "02 - b.mp3", "01 - a.mp3", "cover.jpg")
	l, err := Discover(root, nil)
	require.NoError(t, err)
	assert.Equal(t, []string{"01 - a.mp3", "02 - b.mp3"}, rels(t, root, l.Files))

	touch(t, root, "intro.mp3")
	_, err = Discover(root, nil)
	var pe *PartNumberError
	assert.ErrorAs(t, err, &pe)
}

func TestDiscover_NoMedia(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "cover.jpg")
	_, err := Discover(root, nil)
	assert.True(t, errors.Is(err, ErrNoMedia), "%v", err)
}

func TestFingerprints(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "a.m4b")
	require.NoError(t, os.WriteFile(filepath.Join(root, "a.m4b"), []byte("12345"), 0o644))
	l, err := Discover(root, nil)
	require.NoError(t, err)
	fps, err := l.Fingerprints()
	require.NoError(t, err)
	require.Len(t, fps, 1)
	assert.Equal(t, int64(5), fps[0].Size)
	assert.False(t, fps[0].ModTime.IsZero())
}

// With --recursive every directory holding audio directly, or "Disc N" children, is one item; disc directories are not items.
func TestFindItems_Recursive(t *testing.T) {
	root := t.TempDir()
	touch(t, root, "A/book.m4b", "B/Disc 1/01.mp3", "B/Disc 2/01.mp3", "B/cover.jpg", "C/nested/D/1.flac", "empty/readme.txt")
	items, err := FindItems([]string{root}, true)
	require.NoError(t, err)
	var got []string
	for _, it := range items {
		r, _ := filepath.Rel(root, it)
		got = append(got, filepath.ToSlash(r))
	}
	assert.Equal(t, []string{"A", "B", "C/nested/D"}, got)

	items, err = FindItems([]string{filepath.Join(root, "A"), filepath.Join(root, "A", "book.m4b")}, false)
	require.NoError(t, err)
	assert.Len(t, items, 2, "without --recursive each path is one item")

	_, err = FindItems([]string{filepath.Join(root, "empty")}, true)
	assert.ErrorIs(t, err, ErrNoMedia)
}

func TestNaturalLess(t *testing.T) {
	assert.True(t, naturalLess("Part 2", "Part 10"))
	assert.False(t, naturalLess("Part 10", "Part 2"))
	assert.True(t, naturalLess("a", "B"))
	assert.True(t, naturalLess("Part", "Part 1"))
}
