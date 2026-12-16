// Package session persists working Metadata to enable resuming interrupted transforms.
//
// Schema v2 adds "version", source fingerprints (path, size, mtime of every media file of the item) and the staging
// directory of a write in progress. v1 files (no "version" key) still load; they carry no fingerprints, so they are never stale.
package session

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/znth-cx/zentag/core/metadata"
)

// Version is the schema version Save writes.
const Version = 2

// file is the on-disk envelope with Metadata and provenance (slugified filename is lossy).
type file struct {
	Version  int                `json:"version,omitempty"` // absent = v1
	Path     string             `json:"path"`
	SavedAt  time.Time          `json:"saved_at"`
	Metadata *metadata.Metadata `json:"metadata"`
	// Sources fingerprints every media file of the item at save time; a mismatch means the item changed.
	Sources []Fingerprint `json:"sources,omitempty"`
	// StagingDir is the staging root of a write in progress; a later run removes it if it is still there.
	StagingDir string `json:"staging_dir,omitempty"`
}

// Fingerprint identifies one media file's content cheaply: same path, size and mtime means unchanged.
type Fingerprint struct {
	Path    string    `json:"path"` // absolute
	Size    int64     `json:"size"`
	ModTime time.Time `json:"mtime"`
}

// State is a loaded session.
type State struct {
	Version    int // 1 for files without a version key
	SavedAt    time.Time
	Metadata   *metadata.Metadata
	Sources    []Fingerprint // nil for v1
	StagingDir string
}

// mediaExts are the audio inputs transform accepts; fingerprints cover exactly these.
var mediaExts = []string{".m4b", ".m4a", ".mp4", ".mp3", ".flac"}

// Path returns the session-file path for itemPath, resolving to absolute first.
func Path(sessionDir, itemPath string) (string, error) {
	abs, err := filepath.Abs(itemPath)
	if err != nil {
		return "", fmt.Errorf("session: resolve %q: %w", itemPath, err)
	}
	return filepath.Join(sessionDir, fileName(abs)), nil
}

func fileName(abs string) string {
	var b strings.Builder
	b.Grow(len(abs) + len(".json"))
	for _, r := range abs {
		switch {
		case r >= 'A' && r <= 'Z', r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-', r == '_', r == '.':
			b.WriteRune(r)
		default:
			b.WriteByte('_')
		}
	}
	slug := b.String()
	const maxSlug = 200 // leave headroom under the common 255-byte limit
	if len(slug) > maxSlug {
		// hash full path so truncated slugs sharing a prefix stay unique
		sum := sha256.Sum256([]byte(abs))
		slug = slug[:maxSlug-9] + "_" + hex.EncodeToString(sum[:4])
	}
	return slug + ".json"
}

// Fingerprints stats every media file of itemPath: the file itself, or a directory's direct media children plus those one
// level down ("Disc N/"), sorted by path. Directories with no media yield an empty, non-nil slice.
func Fingerprints(itemPath string) ([]Fingerprint, error) {
	abs, err := filepath.Abs(itemPath)
	if err != nil {
		return nil, fmt.Errorf("session: resolve %q: %w", itemPath, err)
	}
	info, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("session: fingerprint %q: %w", itemPath, err)
	}
	if !info.IsDir() {
		return []Fingerprint{fingerprint(abs, info)}, nil
	}

	out := []Fingerprint{}
	var walk func(dir string, depth int) error
	walk = func(dir string, depth int) error {
		entries, err := os.ReadDir(dir)
		if err != nil {
			return fmt.Errorf("session: fingerprint %q: %w", dir, err)
		}
		for _, e := range entries {
			p := filepath.Join(dir, e.Name())
			if e.IsDir() {
				if depth == 0 {
					if err := walk(p, 1); err != nil {
						return err
					}
				}
				continue
			}
			if !slices.Contains(mediaExts, strings.ToLower(filepath.Ext(e.Name()))) {
				continue
			}
			fi, err := e.Info()
			if err != nil {
				return fmt.Errorf("session: fingerprint %q: %w", p, err)
			}
			out = append(out, fingerprint(p, fi))
		}
		return nil
	}
	if err := walk(abs, 0); err != nil {
		return nil, err
	}
	slices.SortFunc(out, func(a, b Fingerprint) int { return strings.Compare(a.Path, b.Path) })
	return out, nil
}

func fingerprint(path string, fi os.FileInfo) Fingerprint {
	return Fingerprint{Path: path, Size: fi.Size(), ModTime: fi.ModTime().UTC()}
}

// Stale reports whether itemPath's media files differ from the recorded fingerprints, with a reason for the warning.
// A v1 session (no fingerprints) is never stale: there is nothing to compare.
func (s *State) Stale(itemPath string) (bool, string) {
	if s == nil || s.Sources == nil {
		return false, ""
	}
	cur, err := Fingerprints(itemPath)
	if err != nil {
		return true, err.Error()
	}
	return diffFingerprints(s.Sources, cur)
}

// diffFingerprints names the first difference between recorded and current fingerprints.
func diffFingerprints(recorded, current []Fingerprint) (bool, string) {
	byPath := make(map[string]Fingerprint, len(current))
	for _, f := range current {
		byPath[f.Path] = f
	}
	for _, r := range recorded {
		c, ok := byPath[r.Path]
		switch {
		case !ok:
			return true, fmt.Sprintf("%s is gone", r.Path)
		case c.Size != r.Size:
			return true, fmt.Sprintf("%s changed size (%d -> %d bytes)", r.Path, r.Size, c.Size)
		case !c.ModTime.Equal(r.ModTime):
			return true, fmt.Sprintf("%s was modified (%s -> %s)", r.Path, r.ModTime.Format(time.RFC3339), c.ModTime.Format(time.RFC3339))
		}
		delete(byPath, r.Path)
	}
	for _, c := range current {
		if _, extra := byPath[c.Path]; extra {
			return true, fmt.Sprintf("%s is new", c.Path)
		}
	}
	return false, ""
}

// Save writes metadata to itemPath's session file, creating sessionDir if needed. It fingerprints the item's media files
// and keeps any staging directory already recorded, so a write in progress stays recoverable.
func Save(ctx context.Context, sessionDir, itemPath string, m *metadata.Metadata) error {
	prev, _, err := LoadState(ctx, sessionDir, itemPath)
	if err != nil {
		slog.DebugContext(ctx, "session: previous session unreadable, overwriting", "item", itemPath, "error", err)
		prev = nil
	}
	st := &State{Metadata: m}
	if prev != nil {
		st.StagingDir = prev.StagingDir
	}
	if st.Sources, err = Fingerprints(itemPath); err != nil {
		// an unreadable item cannot be fingerprinted; save without, so the edit is not lost (it then loads like v1)
		slog.WarnContext(ctx, "session: could not fingerprint item, saving without fingerprints", "item", itemPath, "error", err)
		st.Sources = nil
	}
	return SaveState(ctx, sessionDir, itemPath, st)
}

// SaveState writes st as a v2 session file atomically. st.Version and st.SavedAt are ignored (always Version and now).
func SaveState(ctx context.Context, sessionDir, itemPath string, st *State) error {
	if st == nil || st.Metadata == nil {
		return fmt.Errorf("session: save %q: no metadata", itemPath)
	}
	p, err := Path(sessionDir, itemPath)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(sessionDir, 0o755); err != nil {
		return fmt.Errorf("session: create %q: %w", sessionDir, err)
	}

	data, err := json.MarshalIndent(file{
		Version:    Version,
		Path:       itemPath,
		SavedAt:    time.Now(),
		Metadata:   st.Metadata,
		Sources:    st.Sources,
		StagingDir: st.StagingDir,
	}, "", "  ")
	if err != nil {
		return fmt.Errorf("session: marshal %q: %w", itemPath, err)
	}
	// atomic: temp file in same dir, then rename over target
	tmp, err := os.CreateTemp(sessionDir, ".zentag-*.tmp")
	if err != nil {
		return fmt.Errorf("session: temp for %q: %w", p, err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return fmt.Errorf("session: write %q: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("session: close %q: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("session: rename %q: %w", p, err)
	}
	slog.DebugContext(ctx, "session: saved", "item", itemPath, "file", p, "sources", len(st.Sources), "staging", st.StagingDir)
	return nil
}

// SetStaging records (or, with "", clears) the staging directory of itemPath's write in progress. Without a session
// there is nothing to resume, so a clear is a no-op and a set saves m as a new session.
func SetStaging(ctx context.Context, sessionDir, itemPath string, m *metadata.Metadata, stagingDir string) error {
	st, found, err := LoadState(ctx, sessionDir, itemPath)
	if err != nil || !found {
		if stagingDir == "" {
			return nil
		}
		fps, fpErr := Fingerprints(itemPath)
		if fpErr != nil {
			fps = nil
		}
		return SaveState(ctx, sessionDir, itemPath, &State{Metadata: m, Sources: fps, StagingDir: stagingDir})
	}
	if st.StagingDir == stagingDir {
		return nil
	}
	st.StagingDir = stagingDir
	if m != nil {
		st.Metadata = m
	}
	return SaveState(ctx, sessionDir, itemPath, st)
}

// LoadState reads itemPath's saved session, returning (nil, false, nil) if not found.
func LoadState(ctx context.Context, sessionDir, itemPath string) (*State, bool, error) {
	p, err := Path(sessionDir, itemPath)
	if err != nil {
		return nil, false, err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, false, nil
		}
		return nil, false, fmt.Errorf("session: read %q: %w", p, err)
	}

	var f file
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, false, fmt.Errorf("session: parse %q: %w", p, err)
	}
	if f.Metadata == nil {
		return nil, false, fmt.Errorf("session: %q has no metadata", p)
	}
	if f.Version > Version {
		return nil, false, fmt.Errorf("session: %q has version %d, this zentag reads up to %d", p, f.Version, Version)
	}
	st := &State{Version: max(f.Version, 1), SavedAt: f.SavedAt, Metadata: f.Metadata, StagingDir: f.StagingDir}
	if f.Version >= 2 {
		st.Sources = f.Sources
		if st.Sources == nil {
			st.Sources = []Fingerprint{} // v2 with an empty item still compares
		}
	}
	slog.DebugContext(ctx, "session: loaded", "item", itemPath, "file", p, "version", st.Version, "saved_at", f.SavedAt)
	return st, true, nil
}

// Load reads itemPath's saved session metadata, returning (nil, false, nil) if not found.
func Load(ctx context.Context, sessionDir, itemPath string) (m *metadata.Metadata, found bool, err error) {
	st, found, err := LoadState(ctx, sessionDir, itemPath)
	if err != nil || !found {
		return nil, found, err
	}
	return st.Metadata, true, nil
}

// Clean removes itemPath's session file. Missing files are not an error.
func Clean(ctx context.Context, sessionDir, itemPath string) error {
	p, err := Path(sessionDir, itemPath)
	if err != nil {
		return err
	}
	if err := os.Remove(p); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("session: remove %q: %w", p, err)
	}
	slog.DebugContext(ctx, "session: cleaned", "item", itemPath, "file", p)
	return nil
}
