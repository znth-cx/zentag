package ruleset

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
)

// osJunk are files operating systems drop into directories; they would end up in the torrent (RULES §6 extra files).
var osJunk = map[string]bool{".ds_store": true, "thumbs.db": true, "desktop.ini": true, "ehthumbs.db": true, "._.ds_store": true}

// audioExt is the one audio extension allowed per format.
var audioExt = map[string]string{"M4B": ".m4b", "MP3": ".mp3", "FLAC": ".flac"}

// CheckExtraFiles checks RULES §6 "extra files not specified in the rules": only the item's audio files, cover.jpg (MP3/FLAC) and
// "Disc N/" subdirectories (MP3/FLAC) may exist. Dotfiles, OS junk and other subdirectories count. A single-file path checks its parent directory.
func CheckExtraFiles(ctx context.Context, meta *metadata.Metadata) []Violation {
	if meta == nil || meta.OriginalPath == "" {
		return nil
	}
	format := formatOf(meta)
	ext, ok := audioExt[format]
	if !ok {
		return nil
	}
	dir := itemDir(meta.OriginalPath)

	entries, err := os.ReadDir(dir)
	if err != nil {
		slog.WarnContext(ctx, "ruleset: cannot read directory", "path", dir, "error", err)
		return nil
	}

	var violations []Violation
	for _, entry := range entries {
		name := entry.Name()
		if entry.IsDir() {
			if format != "M4B" && exactDisc.MatchString(name) {
				violations = append(violations, extraInDiscDir(ctx, filepath.Join(dir, name), name, ext)...)
				continue
			}
			violations = append(violations, extraFile(name+"/", "only \"Disc N\" subdirectories are allowed (MP3/FLAC disc releases)"))
			continue
		}
		if strings.EqualFold(filepath.Ext(name), ext) {
			continue
		}
		// An .m4a/.mp4 that is one of the item's own tracks is the audio under the wrong extension; naming reports it and
		// transform renames it to .m4b. Any other .m4a (e.g. a preview clip) is still an extra file.
		if format == "M4B" && isTrackFile(meta, filepath.Join(dir, name)) {
			continue
		}
		if format != "M4B" && name == plan.CoverFileName {
			continue
		}
		violations = append(violations, extraFile(name, extraHint(format, name)))
	}
	return violations
}

// extraInDiscDir checks a "Disc N" subdirectory: audio files only.
func extraInDiscDir(ctx context.Context, path, rel, ext string) []Violation {
	entries, err := os.ReadDir(path)
	if err != nil {
		slog.WarnContext(ctx, "ruleset: cannot read directory", "path", path, "error", err)
		return nil
	}
	var violations []Violation
	for _, e := range entries {
		name := rel + "/" + e.Name()
		switch {
		case e.IsDir():
			violations = append(violations, extraFile(name+"/", "disc directories hold audio files only"))
		case !strings.EqualFold(filepath.Ext(e.Name()), ext):
			hint := "disc directories hold audio files only"
			if strings.EqualFold(e.Name(), plan.CoverFileName) {
				hint = "cover.jpg belongs in the item root"
			}
			violations = append(violations, extraFile(name, hint))
		}
	}
	return violations
}

func extraFile(name, hint string) Violation {
	v := newViolation(RuleExtraFiles, SeverityTrumpable, "unexpected file found: "+name)
	if hint != "" {
		v = v.withHint(hint)
	}
	return v
}

// extraHint explains why a specific file is not allowed.
func extraHint(format, name string) string {
	lower := strings.ToLower(name)
	switch {
	case osJunk[lower]:
		return "operating-system junk file; delete it"
	case strings.HasPrefix(name, "."):
		return "hidden files are still part of the upload"
	case format == "M4B" && (strings.HasSuffix(lower, ".jpg") || strings.HasSuffix(lower, ".jpeg") || strings.HasSuffix(lower, ".png")):
		return "M4B covers must be embedded, not loose"
	case lower == plan.CoverFileName:
		return `rename it to exactly "cover.jpg"`
	}
	return "zentag transform output contains only the files RULES allows"
}

// isTrackFile reports whether path is one of meta's track files.
func isTrackFile(meta *metadata.Metadata, path string) bool {
	for _, t := range meta.Tracks {
		if t.Path != "" && filepath.Clean(t.Path) == filepath.Clean(path) {
			return true
		}
	}
	return false
}
