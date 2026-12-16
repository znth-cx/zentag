// Command gen builds the e2e corpus into os.TempDir()/zentag-e2e
// (override with -out or ZENTAG_E2E_CORPUS). The e2e tests call the same code
// (internal/testutil/corpus) at test time, so running this by hand is only for
// warming the cache or inspecting the files:
//
//	go run ./testdata/e2e/gen            # E1–E24 except the large items
//	go run ./testdata/e2e/gen -large     # also E9 (30 h) and E10 (> 4 GiB, if present)
//	go run ./testdata/e2e/gen -only E1,E13 -force
package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"

	"github.com/znth-cx/zentag/internal/testutil/corpus"
)

func main() {
	out := flag.String("out", corpus.DefaultRoot(), "corpus root directory")
	large := flag.Bool("large", false, "also build the large -tags fixtures items (E9, E10)")
	only := flag.String("only", "", "comma-separated item ids to build (default all)")
	jobs := flag.Int("jobs", 4, "parallel ffmpeg jobs (each uses -threads 2)")
	force := flag.Bool("force", false, "rebuild items even when cached")
	asJSON := flag.Bool("json", false, "print the item manifests as JSON")
	pruneOld := flag.Bool("prune", false, "delete cached directories of these items built under other keys")
	flag.Parse()

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt)
	defer stop()

	var ids []string
	if *only != "" {
		ids = strings.Split(*only, ",")
	}
	res, err := corpus.Ensure(ctx, corpus.Options{Root: *out, Large: *large, Only: ids, Jobs: *jobs, Force: *force, Prune: *pruneOld, Log: os.Stderr})
	if err != nil {
		fmt.Fprintln(os.Stderr, "gen:", err)
		os.Exit(1)
	}
	if *asJSON {
		data, _ := json.MarshalIndent(res.Items, "", "  ")
		fmt.Println(string(data))
		return
	}
	keys := make([]string, 0, len(res.Items))
	for k := range res.Items {
		keys = append(keys, k)
	}
	sort.Slice(keys, func(i, j int) bool { return idNum(keys[i]) < idNum(keys[j]) })
	var total int64
	fmt.Printf("%-4s %-9s %10s  %s\n", "id", "kind", "bytes", "status / tools")
	for _, k := range keys {
		it := res.Items[k]
		size := dirSize(it.InputRoot())
		total += size
		status := strings.Join(it.Tools, ",")
		if it.Skip != "" {
			status = "SKIP: " + it.Skip
		}
		fmt.Printf("%-4s %-9s %10d  %s\n", it.ID, it.Kind, size, status)
	}
	fmt.Printf("generated %d, reused %d, %d bytes of inputs, in %s under %s\n",
		res.Generated, res.Reused, total, res.Elapsed.Round(1e7), res.Root)
}

func idNum(id string) int {
	var n int
	fmt.Sscanf(strings.TrimPrefix(id, "E"), "%d", &n)
	return n
}

func dirSize(root string) int64 {
	var n int64
	_ = filepath.WalkDir(root, func(_ string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			if fi, err := d.Info(); err == nil {
				n += fi.Size()
			}
		}
		return nil
	})
	return n
}
