package main

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/znth-cx/zentag/core/metadata"
)

// Staging: every write lands in output_dir/.zentag-staging-<random>/<DirName>/ and is renamed into place only after
// verification, so an interrupted or failed run never leaves a partial item where the user (or a torrent client) looks.
const (
	stagingPrefix = ".zentag-staging-"
	trashPrefix   = ".zentag-trash-"
	// freeSpaceMargin covers the cover, tag growth and filesystem slack on top of the 10 %.
	freeSpaceMargin = 64 << 20
)

// freeBytes and stagingNow are seams so tests can fake a full disk and a fixed clock.
var (
	freeBytes  = diskFreeBytes
	stagingNow = time.Now
)

var (
	// errTargetExists: the item directory is already in output_dir and --overwrite was not given.
	errTargetExists = errors.New("output directory already exists (pass --overwrite to replace it)")
	// errNoSpace: output_dir's volume has less than requiredFreeBytes free (TagLib reports success on a full disk, so the space is checked up front).
	errNoSpace = errors.New("not enough free space")
)

// requiredFreeBytes is the staging floor: total input size × 1.1 + 64 MiB.
func requiredFreeBytes(inputBytes int64) uint64 {
	if inputBytes < 0 {
		inputBytes = 0
	}
	return uint64(inputBytes) + uint64(inputBytes)/10 + freeSpaceMargin
}

// inputBytes sums the sizes of meta's source files.
func inputBytes(meta *metadata.Metadata) (int64, error) {
	var total int64
	for _, tr := range meta.Tracks {
		fi, err := os.Stat(tr.Path)
		if err != nil {
			return 0, fmt.Errorf("stat source %q: %w", tr.Path, err)
		}
		total += fi.Size()
	}
	return total, nil
}

// checkFreeSpace fails with errNoSpace when dir's volume has less than need bytes free. dir may not exist yet, so the
// nearest existing ancestor is measured. A volume that cannot be measured only warns: the post-write verify still catches a short write.
func checkFreeSpace(ctx context.Context, dir string, need uint64) error {
	probe := dir
	for {
		if _, err := os.Stat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			break
		}
		probe = parent
	}
	have, err := freeBytes(probe)
	if err != nil {
		logger.WarnContext(ctx, "transform: cannot measure free space, skipping the check", "dir", probe, "error", err)
		return nil
	}
	if have < need {
		return fmt.Errorf("%w in %s: need %s, have %s", errNoSpace, probe, formatBytes(need), formatBytes(have))
	}
	logger.DebugContext(ctx, "transform: free space ok", "dir", probe, "need", need, "have", have)
	return nil
}

// staging is one item's staging area inside output_dir.
type staging struct {
	OutputDir string // output_dir
	Root      string // output_dir/.zentag-staging-<random>; recorded in the session
	Item      string // Root/<DirName>; the engines write here
	Target    string // output_dir/<DirName>
	Trash     string // set by commit when --overwrite moved an old item away
}

// newStaging creates output_dir/.zentag-staging-<random>/<dirName>/.
func newStaging(outputDir, dirName string) (*staging, error) {
	if err := os.MkdirAll(outputDir, 0o755); err != nil {
		return nil, fmt.Errorf("create output dir %q: %w", outputDir, err)
	}
	root, err := os.MkdirTemp(outputDir, stagingPrefix+"*")
	if err != nil {
		return nil, fmt.Errorf("create staging dir in %q: %w", outputDir, err)
	}
	s := &staging{OutputDir: outputDir, Root: root, Item: filepath.Join(root, dirName), Target: filepath.Join(outputDir, dirName)}
	if err := os.Mkdir(s.Item, 0o755); err != nil {
		os.RemoveAll(root)
		return nil, fmt.Errorf("create staging item dir %q: %w", s.Item, err)
	}
	return s, nil
}

// checkTarget refuses an existing item directory unless overwrite is set; it runs before any write so a refusal costs nothing.
func checkTarget(target string, overwrite bool) error {
	_, err := os.Lstat(target)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil
	case err != nil:
		return fmt.Errorf("stat %q: %w", target, err)
	case !overwrite:
		return fmt.Errorf("%w: %s", errTargetExists, target)
	}
	return nil
}

// commit moves the verified staging item into place. With overwrite, an existing target first moves to
// output_dir/.zentag-trash-<ts>/<DirName>, and moves back if the final rename fails. The staging root is removed on success.
func (s *staging) commit(ctx context.Context, overwrite bool) error {
	if err := checkTarget(s.Target, overwrite); err != nil {
		return err
	}
	if _, err := os.Lstat(s.Target); err == nil {
		trashRoot, err := os.MkdirTemp(s.OutputDir, trashPrefix+stagingNow().UTC().Format("20060102T150405Z")+"-*")
		if err != nil {
			return fmt.Errorf("create trash dir in %q: %w", s.OutputDir, err)
		}
		trash := filepath.Join(trashRoot, filepath.Base(s.Target))
		if err := os.Rename(s.Target, trash); err != nil {
			os.Remove(trashRoot)
			return fmt.Errorf("move old %q to %q: %w", s.Target, trash, err)
		}
		s.Trash = trash
		logger.InfoContext(ctx, "transform: moved the existing item aside (--overwrite)", "from", s.Target, "to", trash)
	}
	if err := os.Rename(s.Item, s.Target); err != nil {
		if s.Trash != "" {
			if back := os.Rename(s.Trash, s.Target); back != nil {
				logger.ErrorContext(ctx, "transform: could not restore the old item after a failed rename", "trash", s.Trash, "error", back)
			} else {
				os.Remove(filepath.Dir(s.Trash))
				s.Trash = ""
			}
		}
		return fmt.Errorf("rename %q to %q: %w", s.Item, s.Target, err)
	}
	if err := os.RemoveAll(s.Root); err != nil {
		logger.WarnContext(ctx, "transform: could not remove the empty staging dir", "dir", s.Root, "error", err)
	}
	return nil
}

// abort removes the staging root (keep=false) or leaves it for inspection (--keep-failed).
func (s *staging) abort(ctx context.Context, keep bool) {
	if keep {
		logger.WarnContext(ctx, "transform: keeping the failed output for inspection (--keep-failed)", "dir", s.Item)
		return
	}
	if err := os.RemoveAll(s.Root); err != nil {
		logger.WarnContext(ctx, "transform: could not remove the staging dir", "dir", s.Root, "error", err)
	}
}

// removeStaleStaging deletes a staging root a previous, interrupted run recorded in the session. It only ever touches a
// ".zentag-staging-*" directory directly inside outputDir, so a corrupt or hand-edited session cannot delete anything else.
func removeStaleStaging(ctx context.Context, outputDir, root string) {
	if root == "" {
		return
	}
	if filepath.Clean(filepath.Dir(root)) != filepath.Clean(outputDir) || !strings.HasPrefix(filepath.Base(root), stagingPrefix) {
		logger.WarnContext(ctx, "transform: ignoring a recorded staging dir outside output_dir", "dir", root, "output_dir", outputDir)
		return
	}
	if _, err := os.Lstat(root); err != nil {
		return
	}
	if err := os.RemoveAll(root); err != nil {
		logger.WarnContext(ctx, "transform: could not remove a stale staging dir", "dir", root, "error", err)
		return
	}
	logger.InfoContext(ctx, "transform: removed the staging dir of an interrupted run", "dir", root)
}

// stageFuncs are the steps stagedWrite drives; tests pass fakes, transform passes the engines.
type stageFuncs struct {
	// record stores the staging root in the session ("" clears it); errors only warn.
	record func(root string) error
	// write produces every planned file inside itemDir.
	write func(ctx context.Context, itemDir string) error
	// verify checks itemDir before the rename; nil skips.
	verify func(ctx context.Context, itemDir string) error
	// verifyFailure classifies a write error as a verification failure (the engines verify each file), whose staging copy
	// --keep-failed keeps like a verify error; nil means every write error is a plain failure.
	verifyFailure func(error) bool
}

// stagedWrite runs staging end to end: refuse an existing target, check free space, stage, write, verify, rename, clean up.
// It returns the final item directory and, after an --overwrite, where the old one went.
func stagedWrite(ctx context.Context, outputDir, dirName string, inputSize int64, overwrite, keepFailed bool, fn stageFuncs) (target, trash string, err error) {
	if err := checkTarget(filepath.Join(outputDir, dirName), overwrite); err != nil {
		return "", "", err
	}
	if err := checkFreeSpace(ctx, outputDir, requiredFreeBytes(inputSize)); err != nil {
		return "", "", err
	}
	st, err := newStaging(outputDir, dirName)
	if err != nil {
		return "", "", err
	}
	record := func(root string) {
		if fn.record == nil {
			return
		}
		if err := fn.record(root); err != nil {
			logger.WarnContext(ctx, "transform: could not record the staging dir in the session", "dir", root, "error", err)
		}
	}
	record(st.Root)

	if err := fn.write(ctx, st.Item); err != nil {
		keep := keepFailed && ctx.Err() == nil && fn.verifyFailure != nil && fn.verifyFailure(err)
		st.abort(ctx, keep)
		record("")
		if cerr := ctx.Err(); cerr != nil && !errors.Is(err, cerr) {
			return "", "", fmt.Errorf("%w (%w)", cerr, err) // an interrupted tool run is an interrupt, not a verification failure
		}
		return "", "", err
	}
	if fn.verify != nil {
		if err := fn.verify(ctx, st.Item); err != nil {
			st.abort(ctx, keepFailed)
			record("") // a kept copy is the user's now; a later run must not delete it
			return "", "", fmt.Errorf("verify %s: %w", dirName, err)
		}
	}
	if err := ctx.Err(); err != nil {
		st.abort(ctx, false)
		record("")
		return "", "", err
	}
	if err := st.commit(ctx, overwrite); err != nil {
		st.abort(ctx, false)
		record("")
		return "", "", err
	}
	record("")
	return st.Target, st.Trash, nil
}

// formatBytes renders n in binary units for the free-space message.
func formatBytes(n uint64) string {
	const unit = 1024
	if n < unit {
		return fmt.Sprintf("%d B", n)
	}
	div, exp := uint64(unit), 0
	for m := n / unit; m >= unit; m /= unit {
		div *= unit
		exp++
	}
	return fmt.Sprintf("%.1f %ciB", float64(n)/float64(div), "KMGTPE"[exp])
}
