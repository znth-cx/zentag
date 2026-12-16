// Package plan computes the output layout of one audiobook item (directory, disc subdirectories, file names, loose cover) from Metadata,
// so transform can validate the planned output before writing and the writers use exactly the names that were validated.
package plan

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"path"
	"slices"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
)

// Layout is the shape of the planned output.
type Layout string

const (
	LayoutSingle    Layout = "single"     // one file inside the item directory, named like the directory
	LayoutMulti     Layout = "multi"      // several files in the item directory, "PartNumber. ChapterName - Title (Year)"
	LayoutDiscDirs  Layout = "disc-dirs"  // multi-file MP3/FLAC in "Disc N/" subdirectories
	LayoutDiscFiles Layout = "disc-files" // one "Disc N.m4b" per disc in the item root
)

// CoverFileName is RULES §8's loose cover for MP3/FLAC items.
const CoverFileName = "cover.jpg"

// File is one planned output file.
type File struct {
	Track   int    // index into Metadata.Tracks
	RelPath string // slash-separated path relative to Plan.Root, with extension
}

// Plan is the complete planned output of one item; every path is relative to output_dir (Root) or to Root (Dirs, Files, CoverFile).
type Plan struct {
	Root      string   // item directory name = torrent title (RULES §3)
	Layout    Layout   // shape of the output
	Dirs      []string // subdirectories of Root to create, in order ("Disc 1", ...); empty unless LayoutDiscDirs
	Files     []File   // one per track, in track order
	CoverFile string   // loose cover path relative to Root ("cover.jpg" for MP3/FLAC); "" when the cover is embedded (M4B)
}

// ErrLayout reports metadata that cannot be laid out (unknown format, inconsistent disc numbers, colliding names).
var ErrLayout = errors.New("plan: invalid layout")

// Extension returns the output file extension for a track's RULES tokens; M4A/MP4 inputs are written as .m4b.
func Extension(tr metadata.Track) (string, error) {
	switch {
	case tr.Container == "M4B":
		return ".m4b", nil
	case tr.Codec == "MP3":
		return ".mp3", nil
	case tr.Codec == "FLAC":
		return ".flac", nil
	default:
		return "", fmt.Errorf("%w: no output extension for container %q codec %q (%s)", ErrLayout, tr.Container, tr.Codec, tr.Path)
	}
}

// Build lays out meta's output per RULES §3/§8. Disc releases keep their input layout; nothing invents discs.
func Build(ctx context.Context, meta *metadata.Metadata) (*Plan, error) {
	if meta == nil || len(meta.Tracks) == 0 {
		return nil, fmt.Errorf("%w: metadata has no tracks", ErrLayout)
	}
	root, err := naming.DirectoryName(ctx, meta)
	if err != nil {
		return nil, fmt.Errorf("plan %q: %w", meta.OriginalPath, err)
	}
	p := &Plan{Root: root, Layout: layoutOf(meta)}

	if err := checkDiscs(meta, p.Layout); err != nil {
		return nil, fmt.Errorf("plan %q: %w", meta.OriginalPath, err)
	}

	seen := make(map[string]int, len(meta.Tracks))
	for i, tr := range meta.Tracks {
		ext, err := Extension(tr)
		if err != nil {
			return nil, fmt.Errorf("plan %q: %w", meta.OriginalPath, err)
		}
		name, err := naming.TrackName(ctx, meta, i)
		if err != nil {
			return nil, fmt.Errorf("plan %q: %w", meta.OriginalPath, err)
		}
		rel := name + ext
		if p.Layout == LayoutDiscDirs {
			dir := naming.DiscName(tr.Disc)
			if !slices.Contains(p.Dirs, dir) {
				p.Dirs = append(p.Dirs, dir)
			}
			rel = path.Join(dir, rel)
		}
		// case-insensitive: Windows/macOS file systems would merge these
		key := strings.ToLower(rel)
		if j, dup := seen[key]; dup {
			return nil, fmt.Errorf("%w: tracks %d and %d both map to %q", ErrLayout, j+1, i+1, rel)
		}
		seen[key] = i
		p.Files = append(p.Files, File{Track: i, RelPath: rel})
	}
	slices.SortFunc(p.Dirs, func(a, b string) int { return discNumber(a) - discNumber(b) })

	if meta.Tracks[0].Container != "M4B" {
		p.CoverFile = CoverFileName
	}
	slog.DebugContext(ctx, "plan: built", "root", p.Root, "layout", p.Layout, "files", len(p.Files))
	return p, nil
}

// layoutOf picks the output shape from the track count and disc facts.
func layoutOf(meta *metadata.Metadata) Layout {
	if naming.IsDiscRelease(meta) && len(meta.Tracks) > 1 {
		if meta.DiscLayout == metadata.DiscLayoutFiles || (meta.DiscLayout == metadata.DiscLayoutNone && meta.Tracks[0].Container == "M4B") {
			return LayoutDiscFiles
		}
		return LayoutDiscDirs
	}
	if len(meta.Tracks) == 1 {
		return LayoutSingle
	}
	return LayoutMulti
}

// checkDiscs requires every track of a disc layout to carry a disc number, and LayoutDiscFiles to have one file per disc.
func checkDiscs(meta *metadata.Metadata, layout Layout) error {
	if layout != LayoutDiscDirs && layout != LayoutDiscFiles {
		return nil
	}
	perDisc := map[int]int{}
	for i, tr := range meta.Tracks {
		if tr.Disc <= 0 {
			return fmt.Errorf("%w: disc release but track %d (%s) has no disc number", ErrLayout, i+1, tr.Path)
		}
		perDisc[tr.Disc]++
	}
	if layout == LayoutDiscFiles {
		if meta.Tracks[0].Container != "M4B" {
			return fmt.Errorf("%w: one-file-per-disc layout needs M4B, got %q", ErrLayout, meta.Tracks[0].Codec)
		}
		for d, n := range perDisc {
			if n > 1 {
				return fmt.Errorf("%w: disc %d has %d M4B files, want 1", ErrLayout, d, n)
			}
		}
	}
	return nil
}

// discNumber parses "Disc N" for sorting; 0 if it does not match.
func discNumber(dir string) int {
	var n int
	if _, err := fmt.Sscanf(dir, "Disc %d", &n); err != nil {
		return 0
	}
	return n
}

// TrackPath returns the planned path of track i relative to output_dir ("<Root>/<RelPath>"), or "" if the plan has no such track.
func (p *Plan) TrackPath(i int) string {
	for _, f := range p.Files {
		if f.Track == i {
			return path.Join(p.Root, f.RelPath)
		}
	}
	return ""
}

// Names returns the planned file base names without extension, in track order, the form naming checks compare.
func (p *Plan) Names() []string {
	out := make([]string, len(p.Files))
	for i, f := range p.Files {
		base := path.Base(f.RelPath)
		out[i] = strings.TrimSuffix(base, path.Ext(base))
	}
	return out
}
