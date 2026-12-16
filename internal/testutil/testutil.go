// Package testutil is shared test support for the integration/fixtures layers:
// tool skip helpers, the zentag CLI runner, the e2e corpus, read-only fixture
// copies, report parsing and golden comparison, and output verifications done
// independently of zentag's own code.
package testutil

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// RepoRoot returns the zentag module root or fails the test.
func RepoRoot(t testing.TB) string {
	t.Helper()
	r, err := tools.RepoRoot()
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// RequireTools skips the test unless every named tool resolves (env override,
// sibling location, PATH), and returns their paths by name.
func RequireTools(t testing.TB, names ...string) map[string]string {
	t.Helper()
	out := make(map[string]string, len(names))
	var missing []string
	for _, n := range names {
		p, err := tools.Find(n)
		if err != nil {
			missing = append(missing, err.Error())
			continue
		}
		out[n] = p
	}
	if len(missing) > 0 {
		t.Skipf("required tools missing: %s", strings.Join(missing, "; "))
	}
	return out
}

// OptionalTool returns the tool path, or "" (with a log line) when absent.
func OptionalTool(t testing.TB, name string) string {
	t.Helper()
	p, err := tools.Find(name)
	if err != nil {
		t.Logf("optional cross-reader %s not available: %v", name, err)
		return ""
	}
	return p
}

// FixturesDir is the read-only external fixture corpus: env ZENTAG_FIXTURES,
// default <repo parent>/TAGLIB_TESTING/fixtures/gen. Skips when missing.
func FixturesDir(t testing.TB) string {
	t.Helper()
	dir := os.Getenv("ZENTAG_FIXTURES")
	if dir == "" {
		parent, err := tools.RepoParent()
		if err != nil {
			t.Skipf("fixtures: %v", err)
		}
		dir = filepath.Join(parent, "TAGLIB_TESTING", "fixtures", "gen")
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		t.Skipf("fixtures dir %s not present (set ZENTAG_FIXTURES)", dir)
	}
	return dir
}

// CopyFixture copies fixture name from FixturesDir into t.TempDir()/destRel
// (destRel may contain directories, e.g. a correctly named item directory) and
// returns the copy's path. Fixtures are read-only: tests only touch copies.
func CopyFixture(t testing.TB, name, destRel string) string {
	t.Helper()
	src := filepath.Join(FixturesDir(t), name)
	if _, err := os.Stat(src); err != nil {
		t.Skipf("fixture %s not present: %v", name, err)
	}
	if destRel == "" {
		destRel = name
	}
	dst := filepath.Join(t.TempDir(), filepath.FromSlash(destRel))
	if err := CopyFile(src, dst); err != nil {
		t.Fatal(err)
	}
	return dst
}

// CopyFile copies src to dst, creating parent directories.
func CopyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	defer in.Close()
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	out, err := os.Create(dst)
	if err != nil {
		return fmt.Errorf("copy %s: %w", src, err)
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return fmt.Errorf("copy %s -> %s: %w", src, dst, err)
	}
	return out.Close()
}

// CopyTree copies the directory tree src into dst.
func CopyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			return os.MkdirAll(target, 0o755)
		}
		return CopyFile(p, target)
	})
}

// TreeHash maps every file under root (slash-relative) to its SHA-256, used to
// prove sources were not modified.
func TreeHash(t testing.TB, root string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		sum, err := FileSHA256(p)
		if err != nil {
			return err
		}
		rel, _ := filepath.Rel(root, p)
		out[filepath.ToSlash(rel)] = sum
		return nil
	})
	if err != nil {
		t.Fatalf("hash tree %s: %v", root, err)
	}
	return out
}

// FileSHA256 hashes one file.
func FileSHA256(p string) (string, error) {
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return "", err
	}
	return hex.EncodeToString(h.Sum(nil)), nil
}

// ListTree returns the slash-relative paths of every file and directory under root, sorted.
func ListTree(t testing.TB, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if p == root {
			return nil
		}
		rel, _ := filepath.Rel(root, p)
		rel = filepath.ToSlash(rel)
		if d.IsDir() {
			rel += "/"
		}
		out = append(out, rel)
		return nil
	})
	if err != nil {
		t.Fatalf("list %s: %v", root, err)
	}
	sort.Strings(out)
	return out
}

// RequireFreeSpace skips unless the volume holding dir has at least need bytes free.
func RequireFreeSpace(t testing.TB, dir string, need uint64) {
	t.Helper()
	free, err := FreeBytes(dir)
	if err != nil {
		t.Skipf("cannot determine free space in %s: %v", dir, err)
	}
	if free < need {
		t.Skipf("needs %.1f GB free in %s, have %.1f GB", float64(need)/1e9, dir, float64(free)/1e9)
	}
}
