package testutil

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/znth-cx/zentag/internal/testutil/corpus"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

var (
	corpusMu   sync.Mutex
	corpusRuns = map[bool]*corpusRun{}
)

type corpusRun struct {
	res *corpus.Result
	err error
}

// Corpus builds (or reuses from os.TempDir()/zentag-e2e) the e2e corpus once
// per test binary. large adds the -tags fixtures items (E9, E10). It skips when
// ffmpeg is missing; a recipe failure is reported by CorpusItem for that item.
func Corpus(t testing.TB, large bool) *corpus.Result {
	t.Helper()
	RequireTools(t, tools.FFmpeg)
	corpusMu.Lock()
	defer corpusMu.Unlock()
	if r, ok := corpusRuns[large]; ok {
		return r.res
	}
	limit := 30 * time.Minute
	if large {
		limit = 3 * time.Hour // E10's > 4 GiB concat is CPU-bound per packet (~30 min)
	}
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	var log strings.Builder
	opts := corpus.Options{Large: large, Log: &log}
	if large {
		opts.Only = []string{"E9", "E10"}
	}
	res, err := corpus.Ensure(ctx, opts)
	t.Logf("corpus (large=%v) in %s: %d built, %d cached, root %s\n%s", large, res.Elapsed.Round(time.Millisecond),
		res.Generated, res.Reused, res.Root, log.String())
	if err != nil {
		t.Logf("corpus generator errors: %v", err)
	}
	corpusRuns[large] = &corpusRun{res: res, err: err}
	return res
}

// CorpusItem returns item id, skipping when it was not buildable here and
// failing when its recipe errored.
func CorpusItem(t testing.TB, res *corpus.Result, id string) *corpus.Item {
	t.Helper()
	it, ok := res.Items[id]
	if !ok {
		t.Skipf("%s not built in this run", id)
	}
	if it.Err != "" {
		t.Fatalf("%s generator failed: %s", id, it.Err)
	}
	if it.Skip != "" {
		t.Skipf("%s: %s", id, it.Skip)
	}
	return it
}

// CopyItem copies the item's input tree into t.TempDir()/src and returns the
// path that corresponds to it.Input there (the corpus itself stays pristine).
func CopyItem(t testing.TB, it *corpus.Item) (root, input string) {
	t.Helper()
	root = filepath.Join(t.TempDir(), "src")
	if err := CopyTree(it.InputRoot(), root); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(it.Input))); err != nil {
		t.Fatalf("%s: input %s missing in copy: %v", it.ID, it.Input, err)
	}
	return root, filepath.Join(root, filepath.FromSlash(it.Input))
}
