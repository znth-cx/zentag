// Package corpus builds the e2e corpus (E1–E24) from lavfi noise
// with ffmpeg, plus mutagen/AtomicParsley/exhale when present. Output goes to
// os.TempDir()/zentag-e2e/<ID>-<key>/ and is never committed. Each item is
// keyed by a hash of its recipe revision and the tool versions, so a rerun with
// the same tools reuses it, and several worktrees can share the cache: items are
// built in a private temp dir and renamed into place.
package corpus

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// GenRev invalidates every cached item when the shared helpers change.
const GenRev = 1

// Book is the metadata an item represents: what transform should end up writing.
type Book struct {
	Author      []string `json:"author"`
	Title       string   `json:"title"`
	Subtitle    string   `json:"subtitle,omitempty"`
	Year        int      `json:"year"`
	Narrator    []string `json:"narrator"`
	Language    string   `json:"language"` // ISO 639-3
	ISBN        string   `json:"isbn,omitempty"`
	ASIN        string   `json:"asin,omitempty"`
	Series      string   `json:"series,omitempty"`
	SeriesPart  string   `json:"series_part,omitempty"`
	Publisher   []string `json:"publisher,omitempty"`
	Genre       []string `json:"genre,omitempty"`
	Description string   `json:"description,omitempty"`
}

// Chapter is one input chapter, in milliseconds.
type Chapter struct {
	Title   string `json:"title"`
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
}

// File is one generated input file (relative to the item's input root).
type File struct {
	Path   string `json:"path"`
	Size   int64  `json:"size"`
	SHA256 string `json:"sha256"`
}

// Item is one corpus entry as recorded in its manifest.json.
type Item struct {
	ID      string `json:"id"`
	Summary string `json:"summary"`
	Key     string `json:"key"`
	Large   bool   `json:"large,omitempty"`
	// Kind: m4b, m4b-split, m4b-disc, mp3, flac, flac-disc.
	Kind string `json:"kind"`
	// Input is the slash path, relative to InputRoot, that tests pass to
	// transform/check (a directory, or a bare file for E18).
	Input    string    `json:"input"`
	Book     Book      `json:"book"`
	Chapters []Chapter `json:"chapters,omitempty"`
	// Flags are transform flags the test must add: metadata the generator
	// could not embed with the tools present (e.g. no mutagen → --isbn).
	Flags []string `json:"flags,omitempty"`
	// Features records what the generator achieved, for test expectations.
	Features map[string]string `json:"features,omitempty"`
	Tools    []string          `json:"tools,omitempty"`
	Files    []File            `json:"files,omitempty"`
	// Skip is set when the item could not be built here, with the reason.
	Skip      string  `json:"skip,omitempty"`
	Err       string  `json:"-"` // generator failure (never cached)
	BuildSecs float64 `json:"build_secs,omitempty"`

	Dir string `json:"-"` // absolute item directory
}

// InputRoot is the directory holding the item's input tree.
func (it *Item) InputRoot() string { return filepath.Join(it.Dir, "in") }

// InputPath is the absolute path tests pass to transform/check.
func (it *Item) InputPath() string {
	return filepath.Join(it.InputRoot(), filepath.FromSlash(it.Input))
}

// Asset returns a file kept beside (not inside) the input tree, e.g. a cover for --cover.
func (it *Item) Asset(name string) string { return filepath.Join(it.Dir, "assets", name) }

// AssetsToken stands for the item's assets dir in Flags, because the item is
// built in a temp dir and renamed into place afterwards.
const AssetsToken = "{assets}"

// TransformFlags returns Flags with AssetsToken expanded.
func (it *Item) TransformFlags() []string {
	out := make([]string, len(it.Flags))
	for i, f := range it.Flags {
		if strings.HasPrefix(f, AssetsToken+"/") {
			f = it.Asset(strings.TrimPrefix(f, AssetsToken+"/"))
		}
		out[i] = f
	}
	return out
}

// Feature returns Features[k] ("" when unset).
func (it *Item) Feature(k string) string { return it.Features[k] }

// Options control Ensure.
type Options struct {
	Root  string   // default DefaultRoot()
	Large bool     // also build the -tags fixtures items (E9, E10)
	Only  []string // restrict to these ids
	Jobs  int      // parallel ffmpeg jobs, default 4
	Force bool     // rebuild even when cached
	// Prune removes this item's directories under other keys (older recipe
	// revisions or tool sets). Off by default: another worktree may still use them.
	Prune bool
	Log   io.Writer
}

// Result is what Ensure built or reused.
type Result struct {
	Root      string
	Items     map[string]*Item
	Generated int
	Reused    int
	Elapsed   time.Duration
}

// DefaultRoot is os.TempDir()/zentag-e2e, overridable with ZENTAG_E2E_CORPUS.
func DefaultRoot() string {
	if v := os.Getenv("ZENTAG_E2E_CORPUS"); v != "" {
		return v
	}
	return filepath.Join(os.TempDir(), "zentag-e2e")
}

// IDs lists every recipe id in order.
func IDs() []string {
	out := make([]string, len(recipes))
	for i, r := range recipes {
		out[i] = r.id
	}
	return out
}

// Ensure builds (or reuses) the corpus. A missing tool never fails the run: the
// affected item is recorded with Skip set. Only ffmpeg itself is mandatory.
func Ensure(ctx context.Context, opts Options) (*Result, error) {
	start := time.Now()
	if opts.Root == "" {
		opts.Root = DefaultRoot()
	}
	if opts.Jobs <= 0 {
		opts.Jobs = 4
	}
	if opts.Log == nil {
		opts.Log = io.Discard
	}
	if err := os.MkdirAll(opts.Root, 0o755); err != nil {
		return nil, fmt.Errorf("corpus root %s: %w", opts.Root, err)
	}
	env, err := newEnv()
	if err != nil {
		return nil, err
	}
	only := map[string]bool{}
	for _, id := range opts.Only {
		only[strings.ToUpper(id)] = true
	}

	res := &Result{Root: opts.Root, Items: map[string]*Item{}}
	var mu sync.Mutex
	var wg sync.WaitGroup
	sem := make(chan struct{}, opts.Jobs)
	var errs []error
	for _, r := range recipes {
		if len(only) > 0 && !only[r.id] {
			continue
		}
		if r.large && !opts.Large {
			continue
		}
		wg.Add(1)
		go func(r recipe) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()
			it, reused, err := ensureItem(ctx, env, opts, r)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				// Keep going: one broken recipe must not hide the others.
				errs = append(errs, err)
				res.Items[r.id] = &Item{ID: r.id, Summary: r.summary, Large: r.large, Err: err.Error()}
				fmt.Fprintf(opts.Log, "%-4s ERROR %v\n", r.id, err)
				return
			}
			res.Items[r.id] = it
			if reused {
				res.Reused++
			} else {
				res.Generated++
			}
			status := "built"
			if reused {
				status = "cached"
			}
			if it.Skip != "" {
				status = "skip: " + it.Skip
			}
			fmt.Fprintf(opts.Log, "%-4s %-7s %6.1fs  %s\n", r.id, kindOr(it), it.BuildSecs, status)
		}(r)
	}
	wg.Wait()
	res.Elapsed = time.Since(start)
	return res, errors.Join(errs...)
}

func kindOr(it *Item) string {
	if it.Kind == "" {
		return "-"
	}
	return it.Kind
}

// key hashes everything that changes an item's bytes.
func (e *env) key(r recipe) string {
	h := sha256.New()
	fmt.Fprintf(h, "gen=%d\nrecipe=%s rev=%d\n", GenRev, r.id, r.rev)
	if r.keyFn != nil {
		fmt.Fprintf(h, "extra=%s\n", r.keyFn(e))
	}
	for _, k := range sortedKeys(e.fingerprint) {
		fmt.Fprintf(h, "%s=%s\n", k, e.fingerprint[k])
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func ensureItem(ctx context.Context, e *env, opts Options, r recipe) (*Item, bool, error) {
	key := e.key(r)
	final := filepath.Join(opts.Root, r.id+"-"+key)
	if !opts.Force {
		if it, err := Load(final); err == nil {
			if opts.Prune {
				prune(opts.Root, r.id, final)
			}
			return it, true, nil
		}
	}
	tmp, err := os.MkdirTemp(opts.Root, ".tmp-"+r.id+"-")
	if err != nil {
		return nil, false, fmt.Errorf("corpus %s: %w", r.id, err)
	}
	defer os.RemoveAll(tmp)
	for _, d := range []string{"in", "assets", "work"} {
		if err := os.MkdirAll(filepath.Join(tmp, d), 0o755); err != nil {
			return nil, false, fmt.Errorf("corpus %s: %w", r.id, err)
		}
	}
	it := &Item{ID: r.id, Summary: r.summary, Key: key, Large: r.large, Features: map[string]string{}, Dir: tmp}
	g := &gen{ctx: ctx, env: e, it: it, dir: tmp}
	t0 := time.Now()
	if missing := e.missing(r.needs); missing != "" {
		it.Skip = missing
	} else if err := r.build(g); err != nil {
		var sk skipError
		if errors.As(err, &sk) {
			it.Skip = string(sk)
		} else {
			return nil, false, fmt.Errorf("corpus %s: %w", r.id, err)
		}
	}
	it.BuildSecs = time.Since(t0).Round(10 * time.Millisecond).Seconds()
	if err := os.RemoveAll(filepath.Join(tmp, "work")); err != nil {
		return nil, false, fmt.Errorf("corpus %s: %w", r.id, err)
	}
	if it.Skip == "" {
		if it.Files, err = listFiles(it.InputRoot()); err != nil {
			return nil, false, fmt.Errorf("corpus %s: %w", r.id, err)
		}
		it.Tools = g.used()
	}
	data, err := json.MarshalIndent(it, "", "  ")
	if err != nil {
		return nil, false, fmt.Errorf("corpus %s: %w", r.id, err)
	}
	if err := os.WriteFile(filepath.Join(tmp, "manifest.json"), data, 0o644); err != nil {
		return nil, false, fmt.Errorf("corpus %s: %w", r.id, err)
	}
	if opts.Force {
		_ = os.RemoveAll(final)
	}
	if err := os.Rename(tmp, final); err != nil {
		// Another process won the race: use its copy.
		if loaded, lerr := Load(final); lerr == nil {
			return loaded, true, nil
		}
		return nil, false, fmt.Errorf("corpus %s: publish %s: %w", r.id, final, err)
	}
	it.Dir = final
	if opts.Prune {
		prune(opts.Root, r.id, final)
	}
	return it, false, nil
}

// Load reads a finished item directory (manifest.json present, files intact).
func Load(dir string) (*Item, error) {
	data, err := os.ReadFile(filepath.Join(dir, "manifest.json"))
	if err != nil {
		return nil, err
	}
	var it Item
	if err := json.Unmarshal(data, &it); err != nil {
		return nil, fmt.Errorf("corpus manifest %s: %w", dir, err)
	}
	it.Dir = dir
	for _, f := range it.Files {
		fi, err := os.Stat(filepath.Join(it.InputRoot(), filepath.FromSlash(f.Path)))
		if err != nil || fi.Size() != f.Size {
			return nil, fmt.Errorf("corpus %s: %s missing or changed", it.ID, f.Path)
		}
	}
	return &it, nil
}

func listFiles(root string) ([]File, error) {
	var out []File
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		sum, size, err := hashFile(p)
		if err != nil {
			return err
		}
		out = append(out, File{Path: filepath.ToSlash(rel), Size: size, SHA256: sum})
		return nil
	})
	return out, err
}

func hashFile(p string) (string, int64, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", 0, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

// skipError marks a recipe that cannot run here (missing optional tool or input).
type skipError string

func (s skipError) Error() string { return string(s) }

func skipf(format string, args ...any) error { return skipError(fmt.Sprintf(format, args...)) }

// env holds resolved tools and their version fingerprint.
type env struct {
	ffmpeg      string
	mutagenPy   string
	ap          string
	exhale      string
	parent      string
	fingerprint map[string]string
}

func newEnv() (*env, error) {
	e := &env{fingerprint: map[string]string{}}
	var err error
	if e.ffmpeg, err = tools.Find(tools.FFmpeg); err != nil {
		return nil, fmt.Errorf("corpus needs ffmpeg: %w", err)
	}
	v, err := tools.Version(tools.FFmpeg, "-version")
	if err != nil {
		return nil, fmt.Errorf("corpus: %w", err)
	}
	e.fingerprint["ffmpeg"] = v
	if py, err := tools.MutagenPython(); err == nil {
		e.mutagenPy = py
		e.fingerprint["mutagen"] = "yes"
	}
	if p, err := tools.Find(tools.AtomicParsley); err == nil {
		e.ap = p
		e.fingerprint["atomicparsley"] = "yes"
	}
	if p, err := tools.Find(tools.Exhale); err == nil {
		e.exhale = p
		e.fingerprint["exhale"] = "yes"
	}
	e.parent, _ = tools.RepoParent()
	return e, nil
}

// missing returns a skip reason if a hard requirement is absent.
func (e *env) missing(needs []string) string {
	var out []string
	for _, n := range needs {
		switch n {
		case "mutagen":
			if e.mutagenPy == "" {
				out = append(out, "mutagen (set PYTHON to a venv with mutagen)")
			}
		case "exhale":
			if e.exhale == "" {
				out = append(out, "exhale (set EXHALE)")
			}
		case "mutagen|atomicparsley":
			if e.mutagenPy == "" && e.ap == "" {
				out = append(out, "mutagen or AtomicParsley (set PYTHON or ATOMICPARSLEY)")
			}
		}
	}
	if len(out) == 0 {
		return ""
	}
	return "missing " + strings.Join(out, ", ")
}

// prune removes <id>-<otherkey> directories next to keep.
func prune(root, id, keep string) {
	matches, _ := filepath.Glob(filepath.Join(root, id+"-*"))
	for _, m := range matches {
		if m != keep {
			_ = os.RemoveAll(m)
		}
	}
}
