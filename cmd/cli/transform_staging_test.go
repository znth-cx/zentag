package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/session"
	"github.com/znth-cx/zentag/internal/logging"
)

// fakeFreeBytes pins the free-space probe for the test.
func fakeFreeBytes(t *testing.T, n uint64, err error) {
	t.Helper()
	old := freeBytes
	freeBytes = func(string) (uint64, error) { return n, err }
	t.Cleanup(func() { freeBytes = old })
}

// writeFiles is a fake engine: it writes the named files into itemDir.
func writeFiles(names ...string) func(context.Context, string) error {
	return func(_ context.Context, itemDir string) error {
		for _, n := range names {
			p := filepath.Join(itemDir, filepath.FromSlash(n))
			if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(p, []byte("data:"+n), 0o644); err != nil {
				return err
			}
		}
		return nil
	}
}

// entries lists dir's names.
func entries(t *testing.T, dir string) []string {
	t.Helper()
	es, err := os.ReadDir(dir)
	require.NoError(t, err)
	var out []string
	for _, e := range es {
		out = append(out, e.Name())
	}
	return out
}

func TestRequiredFreeBytes(t *testing.T) {
	assert.Equal(t, uint64(64<<20), requiredFreeBytes(0))
	assert.Equal(t, uint64(1100+64<<20), requiredFreeBytes(1000))
	assert.Equal(t, uint64(64<<20), requiredFreeBytes(-5), "negative sizes clamp to 0")
}

func TestFormatBytes(t *testing.T) {
	assert.Equal(t, "512 B", formatBytes(512))
	assert.Equal(t, "64.0 MiB", formatBytes(64<<20))
	assert.Equal(t, "1.5 GiB", formatBytes(3<<29))
}

func TestCheckFreeSpace(t *testing.T) {
	logger = logging.New(false)
	dir := filepath.Join(t.TempDir(), "not", "yet") // measured at the nearest existing ancestor

	fakeFreeBytes(t, 100, nil)
	err := checkFreeSpace(context.Background(), dir, 101)
	require.ErrorIs(t, err, errNoSpace)
	assert.Contains(t, err.Error(), "need 101 B, have 100 B")

	assert.NoError(t, checkFreeSpace(context.Background(), dir, 100))

	fakeFreeBytes(t, 0, errors.New("statfs unsupported"))
	assert.NoError(t, checkFreeSpace(context.Background(), dir, 1<<40), "unmeasurable volume only warns")
}

func TestInputBytes(t *testing.T) {
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.mp3"), filepath.Join(dir, "b.mp3")
	require.NoError(t, os.WriteFile(a, make([]byte, 10), 0o644))
	require.NoError(t, os.WriteFile(b, make([]byte, 32), 0o644))
	n, err := inputBytes(&metadata.Metadata{Tracks: []metadata.Track{{Path: a}, {Path: b}}})
	require.NoError(t, err)
	assert.Equal(t, int64(42), n)

	_, err = inputBytes(&metadata.Metadata{Tracks: []metadata.Track{{Path: filepath.Join(dir, "gone.mp3")}}})
	assert.Error(t, err)
}

func TestStagedWrite_HappyPathRenamesIntoPlace(t *testing.T) {
	logger = logging.New(false)
	fakeFreeBytes(t, 1<<40, nil)
	out := filepath.Join(t.TempDir(), "out")
	var recorded []string
	var stagingSeen string

	target, trash, err := stagedWrite(context.Background(), out, "Book Dir", 1000, false, false, stageFuncs{
		record: func(root string) error { recorded = append(recorded, root); return nil },
		write: func(ctx context.Context, itemDir string) error {
			stagingSeen = itemDir
			assert.Equal(t, "Book Dir", filepath.Base(itemDir))
			assert.True(t, strings.HasPrefix(filepath.Base(filepath.Dir(itemDir)), stagingPrefix), "engines write inside .zentag-staging-*")
			assert.NoDirExists(t, filepath.Join(out, "Book Dir"), "nothing visible while writing")
			return writeFiles("Disc 1/01.flac", "cover.jpg")(ctx, itemDir)
		},
		verify: func(_ context.Context, itemDir string) error {
			assert.FileExists(t, filepath.Join(itemDir, "cover.jpg"))
			return nil
		},
	})
	require.NoError(t, err)
	assert.Empty(t, trash)
	assert.Equal(t, filepath.Join(out, "Book Dir"), target)
	assert.FileExists(t, filepath.Join(target, "Disc 1", "01.flac"))
	assert.Equal(t, []string{"Book Dir"}, entries(t, out), "staging root removed")
	require.Len(t, recorded, 2)
	assert.Equal(t, filepath.Dir(stagingSeen), recorded[0], "staging root recorded before writing")
	assert.Empty(t, recorded[1], "record cleared after the rename")
}

func TestStagedWrite_WriteFailureLeavesNothing(t *testing.T) {
	logger = logging.New(false)
	fakeFreeBytes(t, 1<<40, nil)
	out := t.TempDir()
	var cleared bool

	_, _, err := stagedWrite(context.Background(), out, "Book", 0, false, true, stageFuncs{
		record: func(root string) error { cleared = root == ""; return nil },
		write: func(ctx context.Context, itemDir string) error {
			require.NoError(t, writeFiles("01.mp3")(ctx, itemDir)) // partial output
			return errors.New("engine exploded")
		},
	})
	require.EqualError(t, err, "engine exploded")
	assert.Empty(t, entries(t, out), "partial output and staging root removed even with --keep-failed (only verify failures are kept)")
	assert.True(t, cleared)
}

func TestStagedWrite_VerifyFailureKeepsOnlyWithKeepFailed(t *testing.T) {
	logger = logging.New(false)
	fakeFreeBytes(t, 1<<40, nil)
	for _, keep := range []bool{false, true} {
		out := t.TempDir()
		_, _, err := stagedWrite(context.Background(), out, "Book", 0, false, keep, stageFuncs{
			write:  writeFiles("Book.m4b"),
			verify: func(context.Context, string) error { return errors.New("audio bytes differ") },
		})
		require.Error(t, err)
		assert.Contains(t, err.Error(), "audio bytes differ")
		assert.NoDirExists(t, filepath.Join(out, "Book"), "never renamed into place")
		if keep {
			es := entries(t, out)
			require.Len(t, es, 1)
			assert.True(t, strings.HasPrefix(es[0], stagingPrefix))
			assert.FileExists(t, filepath.Join(out, es[0], "Book", "Book.m4b"))
		} else {
			assert.Empty(t, entries(t, out))
		}
	}
}

func TestStagedWrite_ExistingTargetRefusedBeforeWriting(t *testing.T) {
	logger = logging.New(false)
	fakeFreeBytes(t, 1<<40, nil)
	out := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(out, "Book"), 0o755))
	wrote := false

	_, _, err := stagedWrite(context.Background(), out, "Book", 0, false, false, stageFuncs{
		write: func(context.Context, string) error { wrote = true; return nil },
	})
	require.ErrorIs(t, err, errTargetExists)
	assert.Contains(t, err.Error(), "--overwrite")
	assert.False(t, wrote)
	assert.Equal(t, []string{"Book"}, entries(t, out))
}

func TestStagedWrite_OverwriteMovesOldToTrash(t *testing.T) {
	logger = logging.New(false)
	fakeFreeBytes(t, 1<<40, nil)
	oldNow := stagingNow
	stagingNow = func() time.Time { return time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC) }
	t.Cleanup(func() { stagingNow = oldNow })
	out := t.TempDir()
	require.NoError(t, os.MkdirAll(filepath.Join(out, "Book"), 0o755))
	require.NoError(t, os.WriteFile(filepath.Join(out, "Book", "old.m4b"), []byte("old"), 0o644))

	target, trash, err := stagedWrite(context.Background(), out, "Book", 0, true, false, stageFuncs{write: writeFiles("new.m4b")})
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(target, "new.m4b"))
	assert.NoFileExists(t, filepath.Join(target, "old.m4b"))
	assert.FileExists(t, filepath.Join(trash, "old.m4b"))
	assert.Equal(t, "Book", filepath.Base(trash))
	assert.True(t, strings.HasPrefix(filepath.Base(filepath.Dir(trash)), trashPrefix+"20261126T120000Z-"))
	assert.Len(t, entries(t, out), 2, "item + trash, no staging")
}

func TestStagedWrite_NoSpaceRefusesBeforeStaging(t *testing.T) {
	logger = logging.New(false)
	fakeFreeBytes(t, 10, nil)
	out := t.TempDir()
	_, _, err := stagedWrite(context.Background(), out, "Book", 1<<30, false, false, stageFuncs{
		write: func(context.Context, string) error { t.Fatal("must not write"); return nil },
	})
	require.ErrorIs(t, err, errNoSpace)
	assert.Empty(t, entries(t, out))
}

func TestStagedWrite_CancelledAfterWriteDoesNotCommit(t *testing.T) {
	logger = logging.New(false)
	fakeFreeBytes(t, 1<<40, nil)
	out := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	_, _, err := stagedWrite(ctx, out, "Book", 0, false, false, stageFuncs{
		write: func(ctx context.Context, itemDir string) error {
			cancel() // SIGINT lands between the last engine write and the rename
			return writeFiles("Book.m4b")(ctx, itemDir)
		},
	})
	require.ErrorIs(t, err, context.Canceled)
	assert.Empty(t, entries(t, out), "interrupt leaves no partial output")
}

func TestRemoveStaleStaging_OnlyInsideOutputDir(t *testing.T) {
	logger = logging.New(false)
	out := t.TempDir()
	stale := filepath.Join(out, stagingPrefix+"abc")
	require.NoError(t, os.MkdirAll(filepath.Join(stale, "Book"), 0o755))
	outside := filepath.Join(t.TempDir(), stagingPrefix+"zzz")
	require.NoError(t, os.MkdirAll(outside, 0o755))
	notStaging := filepath.Join(out, "Real Item")
	require.NoError(t, os.MkdirAll(notStaging, 0o755))

	removeStaleStaging(context.Background(), out, stale)
	assert.NoDirExists(t, stale)
	removeStaleStaging(context.Background(), out, outside)
	assert.DirExists(t, outside, "a session must never delete outside output_dir")
	removeStaleStaging(context.Background(), out, notStaging)
	assert.DirExists(t, notStaging, "only .zentag-staging-* directories")
	removeStaleStaging(context.Background(), out, "")
	removeStaleStaging(context.Background(), out, filepath.Join(out, stagingPrefix+"gone")) // missing: no-op
}

// TestStagedWrite_InterruptedRunIsResumable simulates a hard kill mid-write: the staging root stays on disk and in the
// session; the next run's cleanup removes it and the session still resumes.
func TestStagedWrite_InterruptedRunIsResumable(t *testing.T) {
	logger = logging.New(false)
	fakeFreeBytes(t, 1<<40, nil)
	ctx := context.Background()
	out, sessions := t.TempDir(), t.TempDir()
	item := filepath.Join(t.TempDir(), "book.m4b")
	require.NoError(t, os.WriteFile(item, []byte("src"), 0o644))
	meta := &metadata.Metadata{Title: "Kept Edits", Tracks: []metadata.Track{{Path: item}}}
	require.NoError(t, session.Save(ctx, sessions, item, meta))

	errKilled := errors.New("killed")
	_, _, err := stagedWrite(ctx, out, "Book", 3, false, false, stageFuncs{
		record: func(root string) error {
			if root == "" {
				return nil // a killed process never clears the record
			}
			return session.SetStaging(ctx, sessions, item, meta, root)
		},
		write: func(ctx context.Context, itemDir string) error {
			require.NoError(t, writeFiles("Book.m4b")(ctx, itemDir))
			return &killedErr{root: filepath.Dir(itemDir), err: errKilled}
		},
	})
	require.ErrorIs(t, err, errKilled)
	// abort removed it in-process; a real kill would not, so put it back to model the crash
	ke := &killedErr{}
	require.ErrorAs(t, err, &ke)
	require.NoError(t, os.MkdirAll(filepath.Join(ke.root, "Book"), 0o755))

	st, found, err := session.LoadState(ctx, sessions, item)
	require.NoError(t, err)
	require.True(t, found)
	assert.Equal(t, ke.root, st.StagingDir)
	assert.Equal(t, "Kept Edits", st.Metadata.Title)

	removeStaleStaging(ctx, out, st.StagingDir)
	assert.Empty(t, entries(t, out), "the next run removes the stale staging dir")
}

type killedErr struct {
	root string
	err  error
}

func (k *killedErr) Error() string { return k.err.Error() }
func (k *killedErr) Unwrap() error { return k.err }
