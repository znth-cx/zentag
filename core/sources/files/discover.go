package files

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
)

// ErrNoMedia is returned when a directory holds no supported audio files (directly or in disc subdirectories).
var ErrNoMedia = errors.New("no media files found")

// discName matches directory/file names meant as a disc: exactly "Disc N" and the spellings rips use ("CD1", "disc 01", "Disk_2"),
// so discovery accepts them and check's disc_naming can say what to rename them to.
var discName = regexp.MustCompile(`(?i)^(disc|disk|cd)[\s_.-]*0*(\d+)$`)

// DiscNumber parses a disc directory or file base name; 0 when name is not disc-like.
func DiscNumber(name string) int {
	m := discName.FindStringSubmatch(strings.TrimSpace(name))
	if m == nil {
		return 0
	}
	n, err := strconv.Atoi(m[2])
	if err != nil {
		return 0
	}
	return n
}

// MediaFile is one resolved audio file of an item.
type MediaFile struct {
	Path       string
	PartNumber int // multi-file order; restarts per disc; 0 for a single file
	Disc       int // 1-based disc number in a disc release, else 0
}

// Layout is how an item's audio files are arranged on disk.
type Layout struct {
	// Input is the path as given; Root is the item directory (the parent directory when Input is a file).
	Input, Root string
	// SingleFile is set when Input names a file rather than a directory.
	SingleFile bool
	Files      []MediaFile
	DiscLayout metadata.DiscLayout
	Discs      int
	// Split marks several MP4 parts that are not discs: a split M4B that transform merges.
	Split bool
}

// Fingerprint identifies one media file's state for session staleness checks.
type Fingerprint struct {
	Path    string
	Size    int64
	ModTime time.Time
}

// Fingerprints stats every media file of the layout.
func (l *Layout) Fingerprints() ([]Fingerprint, error) {
	out := make([]Fingerprint, 0, len(l.Files))
	for _, f := range l.Files {
		fi, err := os.Stat(f.Path)
		if err != nil {
			return nil, fmt.Errorf("fingerprint %q: %w", f.Path, err)
		}
		out = append(out, Fingerprint{Path: f.Path, Size: fi.Size(), ModTime: fi.ModTime().UTC()})
	}
	return out, nil
}

// isMediaName reports a supported audio extension: .m4b/.m4a/.mp4, .mp3, .flac.
func isMediaName(name string) bool {
	return mediaExtensions[strings.ToLower(filepath.Ext(name))]
}

// Discover resolves path into an item layout: a single file, a flat multi-file directory, "Disc N/" subdirectories, "Disc N.m4b"
// files or a split M4B. partNumberRe is nil for the default leading digits, or a caller-validated pattern.
func Discover(path string, partNumberRe *regexp.Regexp) (*Layout, error) {
	info, err := os.Stat(path)
	if err != nil {
		return nil, fmt.Errorf("gather %q: %w", path, err)
	}
	if !info.IsDir() {
		return &Layout{Input: path, Root: filepath.Dir(path), SingleFile: true, Files: []MediaFile{{Path: path}}}, nil
	}
	l := &Layout{Input: path, Root: path}

	names, discDirs, err := scanDir(path)
	if err != nil {
		return nil, err
	}
	switch {
	case len(names) == 0 && len(discDirs) > 0:
		return l, l.discDirs(discDirs, partNumberRe)
	case len(names) == 0:
		return nil, fmt.Errorf("gather %q: %w", path, ErrNoMedia)
	case len(names) == 1:
		l.Files = []MediaFile{{Path: filepath.Join(path, names[0])}}
		return l, nil
	case allMP4(names):
		l.mp4Parts(names)
		return l, nil
	}
	files, err := numberedFiles(path, names, partNumberRe, 0)
	if err != nil {
		return nil, err
	}
	l.Files = files
	return l, nil
}

// scanDir lists dir's media files and its disc-like subdirectories that hold media files.
func scanDir(dir string) (names []string, discDirs []string, err error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, nil, fmt.Errorf("gather %q: %w", dir, err)
	}
	for _, e := range entries {
		switch {
		case e.IsDir() && DiscNumber(e.Name()) > 0:
			sub, _, err := scanDir(filepath.Join(dir, e.Name()))
			if err == nil && len(sub) > 0 {
				discDirs = append(discDirs, e.Name())
			}
		case !e.IsDir() && isMediaName(e.Name()):
			names = append(names, e.Name())
		}
	}
	return names, discDirs, nil
}

// discDirs fills a "Disc N/" layout: each disc directory's tracks are numbered on their own.
func (l *Layout) discDirs(dirs []string, re *regexp.Regexp) error {
	sort.Slice(dirs, func(i, j int) bool { return DiscNumber(dirs[i]) < DiscNumber(dirs[j]) })
	seen := map[int]string{}
	for _, d := range dirs {
		n := DiscNumber(d)
		if prev, ok := seen[n]; ok {
			return fmt.Errorf("gather %q: duplicate disc %d: %q and %q", l.Root, n, prev, d)
		}
		seen[n] = d
		dir := filepath.Join(l.Root, d)
		names, _, err := scanDir(dir)
		if err != nil {
			return err
		}
		var files []MediaFile
		if len(names) == 1 {
			files = []MediaFile{{Path: filepath.Join(dir, names[0]), PartNumber: 1}}
			if p, err := matchPartNumber(names[0], re); err == nil {
				files[0].PartNumber = p
			}
		} else if files, err = numberedFiles(dir, names, re, n); err != nil {
			return err
		}
		for i := range files {
			files[i].Disc = n
		}
		l.Files = append(l.Files, files...)
	}
	l.DiscLayout = metadata.DiscLayoutDirs
	l.Discs = len(dirs)
	return nil
}

// mp4Parts fills a multi-MP4 layout: "Disc N.m4b" files are a disc release, anything else is a split M4B in natural name order.
func (l *Layout) mp4Parts(names []string) {
	allDiscs := true
	for _, n := range names {
		if DiscNumber(strings.TrimSuffix(n, filepath.Ext(n))) == 0 {
			allDiscs = false
		}
	}
	if allDiscs {
		sort.Slice(names, func(i, j int) bool {
			return DiscNumber(strings.TrimSuffix(names[i], filepath.Ext(names[i]))) < DiscNumber(strings.TrimSuffix(names[j], filepath.Ext(names[j])))
		})
		for _, n := range names {
			d := DiscNumber(strings.TrimSuffix(n, filepath.Ext(n)))
			l.Files = append(l.Files, MediaFile{Path: filepath.Join(l.Root, n), Disc: d})
		}
		l.DiscLayout = metadata.DiscLayoutFiles
		l.Discs = len(names)
		return
	}
	sort.Slice(names, func(i, j int) bool { return naturalLess(names[i], names[j]) })
	for i, n := range names {
		l.Files = append(l.Files, MediaFile{Path: filepath.Join(l.Root, n), PartNumber: i + 1})
	}
	l.Split = true
}

// numberedFiles gives each multi-file track its part number (leading digits or re) and sorts by it; disc is only for messages.
func numberedFiles(dir string, names []string, re *regexp.Regexp, disc int) ([]MediaFile, error) {
	var files []MediaFile
	seen := make(map[int]string, len(names))
	for _, name := range names {
		part, err := matchPartNumber(name, re)
		if err != nil {
			return nil, fmt.Errorf("gather %q: %w", dir, &PartNumberError{File: name, Err: err})
		}
		if prev, ok := seen[part]; ok {
			return nil, fmt.Errorf("gather %q: duplicate part number %d: %q and %q", dir, part, prev, name)
		}
		seen[part] = name
		files = append(files, MediaFile{Path: filepath.Join(dir, name), PartNumber: part, Disc: disc})
	}
	sort.Slice(files, func(i, j int) bool { return files[i].PartNumber < files[j].PartNumber })
	return files, nil
}

func allMP4(names []string) bool {
	for _, n := range names {
		if !mediainfo.IsMP4Ext(n) {
			return false
		}
	}
	return true
}

// naturalLess orders names with embedded numbers numerically ("Part 2" before "Part 10").
func naturalLess(a, b string) bool {
	for a != "" && b != "" {
		da, db := leadingNumber(a), leadingNumber(b)
		if da != "" && db != "" {
			na, _ := strconv.Atoi(da)
			nb, _ := strconv.Atoi(db)
			if na != nb {
				return na < nb
			}
			a, b = a[len(da):], b[len(db):]
			continue
		}
		ra, rb := []rune(a)[0], []rune(b)[0]
		if la, lb := unicode.ToLower(ra), unicode.ToLower(rb); la != lb {
			return la < lb
		}
		a, b = a[len(string(ra)):], b[len(string(rb)):]
	}
	return len(a) < len(b)
}

func leadingNumber(s string) string {
	i := 0
	for i < len(s) && s[i] >= '0' && s[i] <= '9' {
		i++
	}
	if i > 9 {
		i = 9
	}
	return s[:i]
}

// IsSplitM4B reports a split M4B/M4A (several MP4 tracks that are not a disc release): RULES §6 wants one file, transform merges it.
func IsSplitM4B(meta *metadata.Metadata) bool {
	if meta == nil || len(meta.Tracks) < 2 || meta.DiscLayout != metadata.DiscLayoutNone {
		return false
	}
	for _, tr := range meta.Tracks {
		if tr.Container != "M4B" || tr.Disc > 0 {
			return false
		}
	}
	return true
}

// FindItems expands paths into check items. A file or a directory is one item; with recursive, every directory below a path
// that holds audio files directly, or "Disc N" children with audio, is one item, and a disc directory is never an item of its own.
func FindItems(paths []string, recursive bool) ([]string, error) {
	var items []string
	for _, p := range paths {
		info, err := os.Stat(p)
		if err != nil {
			return nil, fmt.Errorf("check %q: %w", p, err)
		}
		if !recursive || !info.IsDir() {
			items = append(items, p)
			continue
		}
		found, err := walkItems(p)
		if err != nil {
			return nil, err
		}
		if len(found) == 0 {
			return nil, fmt.Errorf("check %q: %w", p, ErrNoMedia)
		}
		items = append(items, found...)
	}
	return items, nil
}

// walkItems finds item directories under root in lexical order.
func walkItems(root string) ([]string, error) {
	names, discDirs, err := scanDir(root)
	if err != nil {
		return nil, err
	}
	var items []string
	if len(names) > 0 || len(discDirs) > 0 {
		items = append(items, root)
	}
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil, fmt.Errorf("check %q: %w", root, err)
	}
	for _, e := range entries {
		if !e.IsDir() || (len(discDirs) > 0 && DiscNumber(e.Name()) > 0) {
			continue
		}
		sub, err := walkItems(filepath.Join(root, e.Name()))
		if err != nil {
			return nil, err
		}
		items = append(items, sub...)
	}
	return items, nil
}
