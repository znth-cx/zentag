// Package tools resolves the external programs the e2e corpus and tests use:
// an env var with the tool's name in capitals wins, then known sibling
// locations, then PATH.
package tools

import (
	"bufio"
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// Names of the tools this package knows about.
const (
	FFmpeg         = "ffmpeg"
	FFprobe        = "ffprobe"
	MediaInfo      = "mediainfo"
	Python         = "python"
	MutagenInspect = "mutagen-inspect"
	AtomicParsley  = "atomicparsley"
	Tone           = "tone"
	Exhale         = "exhale"
	MP4Box         = "mp4box"
	MP4Dump        = "mp4dump"
	Go             = "go"
)

// spec: env override, candidate paths relative to the repo's parent dir, PATH names.
type spec struct {
	env      string
	siblings []string
	path     []string
}

var specs = map[string]spec{
	FFmpeg:    {env: "FFMPEG", path: []string{"ffmpeg"}},
	FFprobe:   {env: "FFPROBE", path: []string{"ffprobe"}},
	MediaInfo: {env: "MEDIAINFO", path: []string{"mediainfo"}},
	Python: {env: "PYTHON", siblings: []string{
		"toolchains/venv/Scripts/python", "toolchains/venv/bin/python",
		"TAGLIB_TESTING/tools/venv/Scripts/python", "TAGLIB_TESTING/tools/venv/bin/python",
	}, path: []string{"python3", "python"}},
	MutagenInspect: {env: "MUTAGEN_INSPECT", siblings: []string{
		"toolchains/venv/Scripts/mutagen-inspect", "toolchains/venv/bin/mutagen-inspect",
		"TAGLIB_TESTING/tools/venv/Scripts/mutagen-inspect", "TAGLIB_TESTING/tools/venv/bin/mutagen-inspect",
	}, path: []string{"mutagen-inspect"}},
	AtomicParsley: {env: "ATOMICPARSLEY", siblings: []string{"TAGLIB_TESTING/tools/atomicparsley/AtomicParsley"}, path: []string{"AtomicParsley", "atomicparsley"}},
	Tone:          {env: "TONE", siblings: []string{"toolchains/tone/tone"}, path: []string{"tone"}},
	Exhale:        {env: "EXHALE", siblings: []string{"TAGLIB_TESTING/tools/exhale/build/src/app/exhale", "toolchains/exhale/exhale"}, path: []string{"exhale"}},
	MP4Box:        {env: "MP4BOX", siblings: []string{"TAGLIB_TESTING/tools/gpac/MP4Box", "TAGLIB_TESTING/tools/gpac/mp4box"}, path: []string{"MP4Box"}},
	MP4Dump:       {env: "MP4DUMP", siblings: []string{"TAGLIB_TESTING/tools/bento4/*/bin/mp4dump"}, path: []string{"mp4dump"}},
	Go:            {env: "GO", path: []string{"go"}},
}

var (
	cacheMu sync.Mutex
	cache   = map[string]result{}
)

type result struct {
	path string
	err  error
}

// ErrNotFound is returned (wrapped) when a tool is absent everywhere.
var ErrNotFound = errors.New("tool not found")

// Find resolves name (one of the constants above) to an executable path.
// Results are cached for the process lifetime.
func Find(name string) (string, error) {
	cacheMu.Lock()
	defer cacheMu.Unlock()
	if r, ok := cache[name]; ok {
		return r.path, r.err
	}
	p, err := find(name)
	cache[name] = result{p, err}
	return p, err
}

func find(name string) (string, error) {
	sp, ok := specs[name]
	if !ok {
		sp = spec{env: strings.ToUpper(strings.ReplaceAll(name, "-", "_")), path: []string{name}}
	}
	if v := os.Getenv(sp.env); v != "" {
		if p, err := exec.LookPath(v); err == nil {
			return p, nil
		}
		return "", fmt.Errorf("%s: env %s=%q is not an executable: %w", name, sp.env, v, ErrNotFound)
	}
	if parent, err := RepoParent(); err == nil {
		for _, rel := range sp.siblings {
			pattern := filepath.Join(parent, filepath.FromSlash(rel)) + exeSuffix()
			matches, _ := filepath.Glob(pattern)
			for _, m := range matches {
				if fi, err := os.Stat(m); err == nil && !fi.IsDir() {
					return m, nil
				}
			}
		}
	}
	for _, n := range sp.path {
		if p, err := exec.LookPath(n); err == nil {
			return p, nil
		}
	}
	return "", fmt.Errorf("%s: not set via %s, not in known sibling locations, not on PATH: %w", name, sp.env, ErrNotFound)
}

func exeSuffix() string {
	if runtime.GOOS == "windows" {
		return ".exe"
	}
	return ""
}

var (
	rootOnce sync.Once
	rootDir  string
	rootErr  error
)

// RepoRoot returns the zentag module root: env ZENTAG_REPO, else the nearest
// go.mod above the working directory that declares the zentag module, else
// the source tree this file was compiled from.
func RepoRoot() (string, error) {
	rootOnce.Do(func() {
		if v := os.Getenv("ZENTAG_REPO"); v != "" {
			rootDir, rootErr = filepath.Abs(v)
			return
		}
		starts := []string{}
		if wd, err := os.Getwd(); err == nil {
			starts = append(starts, wd)
		}
		if _, file, _, ok := runtime.Caller(0); ok {
			starts = append(starts, filepath.Dir(file))
		}
		for _, s := range starts {
			if r, ok := findModuleRoot(s); ok {
				rootDir = r
				return
			}
		}
		rootErr = errors.New("tools: cannot locate the zentag repo root (set ZENTAG_REPO)")
	})
	return rootDir, rootErr
}

// RepoParent returns the directory holding the repo and its siblings
// (toolchains, test corpora).
func RepoParent() (string, error) {
	r, err := RepoRoot()
	if err != nil {
		return "", err
	}
	return filepath.Dir(r), nil
}

// LargeDirEnv overrides where the large fixtures (Z4…Z9, manifest.json) live.
const LargeDirEnv = "ZENTAG_LARGE_DIR"

// LargeDir is $ZENTAG_LARGE_DIR, or ../TAGLIB_TESTING/cache/large next to the repo.
func LargeDir() (string, error) {
	if d := os.Getenv(LargeDirEnv); d != "" {
		return d, nil
	}
	parent, err := RepoParent()
	if err != nil {
		return "", err
	}
	return filepath.Join(parent, "TAGLIB_TESTING", "cache", "large"), nil
}

func findModuleRoot(dir string) (string, bool) {
	for {
		data, err := os.ReadFile(filepath.Join(dir, "go.mod"))
		if err == nil && bytes.Contains(data, []byte("module github.com/znth-cx/zentag")) {
			return dir, true
		}
		up := filepath.Dir(dir)
		if up == dir {
			return "", false
		}
		dir = up
	}
}

// Version returns the first line of `<tool> <args>` output (e.g. "-version"),
// used to key the corpus cache and to record tool versions in reports.
func Version(name string, args ...string) (string, error) {
	p, err := Find(name)
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, p, args...).CombinedOutput()
	if err != nil && len(out) == 0 {
		return "", fmt.Errorf("%s %v: %w", name, args, err)
	}
	sc := bufio.NewScanner(bytes.NewReader(out))
	for sc.Scan() {
		if line := strings.TrimSpace(sc.Text()); line != "" {
			return line, nil
		}
	}
	return "", fmt.Errorf("%s %v: empty version output", name, args)
}

var (
	mutagenOnce sync.Once
	mutagenPy   string
	mutagenErr  error
)

// MutagenPython returns the first Python interpreter that can import mutagen:
// $PYTHON, then the sibling venvs, then PATH (a host-wide PYTHON pointing at a
// bare interpreter must not hide the venv). It is always run with -I (isolated mode).
func MutagenPython() (string, error) {
	mutagenOnce.Do(func() {
		var cands []string
		if v := os.Getenv("PYTHON"); v != "" {
			if p, err := exec.LookPath(v); err == nil {
				cands = append(cands, p)
			}
		}
		if parent, err := RepoParent(); err == nil {
			for _, rel := range specs[Python].siblings {
				p := filepath.Join(parent, filepath.FromSlash(rel)) + exeSuffix()
				if fi, err := os.Stat(p); err == nil && !fi.IsDir() {
					cands = append(cands, p)
				}
			}
		}
		for _, n := range specs[Python].path {
			if p, err := exec.LookPath(n); err == nil {
				cands = append(cands, p)
			}
		}
		var tried []string
		for _, py := range cands {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			out, err := exec.CommandContext(ctx, py, "-I", "-c", "import mutagen; print(mutagen.version_string)").CombinedOutput()
			cancel()
			if err == nil {
				mutagenPy = py
				return
			}
			tried = append(tried, fmt.Sprintf("%s (%v: %s)", py, err, lastLine(out)))
		}
		mutagenErr = fmt.Errorf("no python with mutagen; tried %s: %w", strings.Join(tried, "; "), ErrNotFound)
	})
	return mutagenPy, mutagenErr
}

func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	return strings.TrimSpace(lines[len(lines)-1])
}
