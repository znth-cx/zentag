package ruleset

import (
	"context"
	"fmt"
	"log/slog"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
	"github.com/znth-cx/zentag/core/plan"
)

var partNumberPattern = regexp.MustCompile(`^(\d+)\.`)

// multiFileTrackPattern is RULES §3's multi-file track name: "PartNumber. ChapterName - Title (Year)".
var multiFileTrackPattern = regexp.MustCompile(`^\d+\. (.*?\S.*?) - .+ \(\d{4}\)$`)

// discLike matches directory/file names meant as a disc ("CD1", "disc 01", "Disk_2"); RULES §3 wants exactly "Disc N".
var discLike = regexp.MustCompile(`(?i)^(disc|disk|cd)[\s_.-]*0*(\d+)$`)

// exactDisc is the only accepted disc name: "Disc", a space, an unpadded integer.
var exactDisc = regexp.MustCompile(`^Disc [1-9]\d*$`)

// codecTokens are RULES §3's Codec tokens (USAC, never xHE-AAC).
var codecTokens = []string{"AAC", "USAC", "MP3", "FLAC", "DD", "DDP", "TrueHD"}

// CheckNaming checks RULES.md §3 names of an existing item: directory and track names (naming), source token, codec token (codec_token),
// PartNumber padding per disc (part_number_padding), ChapterName presence (chapter_name), disc names (disc_naming), and that a single file sits in a directory (not_in_directory).
// Title case is CheckTitle's. Returns nil if Author/Title/Narrator/Tracks empty: CheckRequiredTags/CheckPrimaryKeys already flags that gap.
func CheckNaming(ctx context.Context, meta *metadata.Metadata) []Violation {
	if len(meta.Author) == 0 || meta.Author[0] == "" || meta.Title == "" ||
		len(meta.Narrator) == 0 || meta.Narrator[0] == "" || len(meta.Tracks) == 0 {
		return nil
	}

	slog.DebugContext(ctx, "ruleset: checking naming", "path", meta.OriginalPath)

	var violations []Violation

	if len(meta.Tracks) == 1 && meta.OriginalPath == meta.Tracks[0].Path {
		return append(violations, newViolation(RuleNotInDirectory, SeverityTrumpable, "single file must be inside a directory").
			withHint("RULES §6: even single-file uploads go inside a directory named like the file; zentag transform creates it"))
	}

	violations = append(violations, checkCodecToken(meta)...)
	violations = append(violations, checkDiscNaming(meta)...)

	expectedDir, err := naming.DirectoryName(ctx, meta)
	if err != nil {
		slog.WarnContext(ctx, "ruleset: could not build expected directory name", "path", meta.OriginalPath, "error", err)
		return violations
	}

	actualDir := filepath.Base(meta.OriginalPath)
	// effectiveDir is the directory name tracks are expected to match. When the
	// on-disk name carries an edition the metadata doesn't (common for check,
	// where Edition is rarely tagged), accept it instead of false-flagging.
	effectiveDir := expectedDir
	if actualDir != expectedDir {
		accepted := false
		if meta.Edition == "" {
			if ed, ok := naming.DetectEdition(ctx, meta, actualDir); ok {
				slog.DebugContext(ctx, "ruleset: directory carries edition absent from metadata, accepting", "path", meta.OriginalPath, "edition", ed)
				effectiveDir = actualDir
				accepted = true
			}
		}
		if !accepted {
			violations = append(violations, newViolation(RuleNaming, SeverityTrumpable, fmt.Sprintf("directory name does not match expected %q", expectedDir)).
				withHint("the torrent title is the directory name (RULES §3)"))
		}
	}

	violations = append(violations, validateSourceToken(ctx, meta)...)

	baseName := func(p string) string { return strings.TrimSuffix(filepath.Base(p), filepath.Ext(p)) }

	if len(meta.Tracks) == 1 {
		actualTrack := baseName(meta.Tracks[0].Path)
		if actualTrack != effectiveDir {
			violations = append(violations, newViolation(RuleNaming, SeverityTrumpable, fmt.Sprintf("track %s name does not match expected %q", meta.Tracks[0].Path, expectedDir)))
		}
		return violations
	}

	violations = append(violations, validatePartNumberFormat(meta)...)
	violations = append(violations, validateChapterNames(meta)...)

	for i, tr := range meta.Tracks {
		expectedTrack, err := naming.TrackName(ctx, meta, i)
		if err != nil {
			slog.WarnContext(ctx, "ruleset: could not build expected track name", "path", tr.Path, "error", err)
			continue
		}
		actualTrack := baseName(tr.Path)
		if actualTrack != expectedTrack {
			violations = append(violations, newViolation(RuleNaming, SeverityTrumpable, fmt.Sprintf("track %s name does not match expected %q", tr.Path, expectedTrack)))
		}
	}

	return violations
}

// CheckPlanNaming runs the naming rules on transform's planned output by checking a copy of meta whose paths are the plan's,
// plus m4b_split_file on the planned files. Planned names come from core/naming, so this mostly guards the plan against metadata naming cannot express.
func CheckPlanNaming(ctx context.Context, meta *metadata.Metadata, p *plan.Plan) []Violation {
	if p == nil {
		return nil
	}
	planned := *meta
	planned.OriginalPath = p.Root
	planned.Tracks = slices.Clone(meta.Tracks)
	for _, f := range p.Files {
		if f.Track >= 0 && f.Track < len(planned.Tracks) {
			planned.Tracks[f.Track].Path = filepath.Join(p.Root, filepath.FromSlash(f.RelPath))
		}
	}
	violations := CheckNaming(ctx, &planned)
	violations = append(violations, CheckM4BSingleFile(&planned)...)
	return violations
}

// validateSourceToken validates the [Source] token per RULES.md §3.
func validateSourceToken(ctx context.Context, meta *metadata.Metadata) []Violation {
	if meta.Source == "" {
		return nil
	}

	expectedSource := fmt.Sprintf("[%s]", meta.Source)
	actualDir := filepath.Base(meta.OriginalPath)

	if !strings.Contains(actualDir, expectedSource) {
		return []Violation{newViolation(RuleNaming, SeverityTrumpable, fmt.Sprintf("directory name missing source token %q", expectedSource))}
	}

	return nil
}

// checkCodecToken checks RULES §3's Codec: the probed codec must be a RULES token, and the directory's token must match it (USAC, not xHE-AAC).
func checkCodecToken(meta *metadata.Metadata) []Violation {
	codec := meta.Tracks[0].Codec
	if codec == "" {
		return nil
	}
	if !slices.Contains(codecTokens, codec) {
		return []Violation{newViolation(RuleCodecToken, SeverityTrumpable, fmt.Sprintf("codec %q is not a RULES codec token (%s)", codec, strings.Join(codecTokens, ", "))).withFixable(false)}
	}
	actualDir := filepath.Base(meta.OriginalPath)
	i := strings.LastIndex(actualDir, "]")
	if i < 0 {
		return nil // no [Source] token: the naming mismatch already covers it
	}
	fields := strings.Fields(actualDir[i+1:])
	if len(fields) < 2 || !strings.HasSuffix(fields[len(fields)-1], "kbps") {
		return nil
	}
	got := fields[len(fields)-2]
	if got == codec {
		return nil
	}
	v := newViolation(RuleCodecToken, SeverityTrumpable, fmt.Sprintf("directory codec token %q does not match probed codec %q", got, codec))
	if strings.EqualFold(got, "xHE-AAC") {
		v = v.withHint("RULES §3 names xHE-AAC as USAC")
	}
	return []Violation{v}
}

// checkDiscNaming checks RULES §3 disc names: disc subdirectories (layout a) and disc M4B files (layout b) must be exactly "Disc N".
func checkDiscNaming(meta *metadata.Metadata) []Violation {
	var violations []Violation
	seen := map[string]bool{}
	flag := func(name, want string) {
		if seen[name] {
			return
		}
		seen[name] = true
		v := newViolation(RuleDiscNaming, SeverityTrumpable, fmt.Sprintf("disc %q is not named \"Disc N\"", name))
		hint := "zentag does not handle disc releases; fix it manually"
		if want != "" {
			hint = fmt.Sprintf("rename it to %q (%s)", want, hint)
		}
		v = v.withHint(hint)
		violations = append(violations, v)
	}
	root := filepath.Clean(meta.OriginalPath)
	for _, tr := range meta.Tracks {
		dir := filepath.Dir(tr.Path)
		if filepath.Clean(dir) != root && dir != "." {
			name := filepath.Base(dir)
			switch {
			case tr.Disc > 0 && name != naming.DiscName(tr.Disc):
				flag(name, naming.DiscName(tr.Disc))
			case tr.Disc == 0 && !exactDisc.MatchString(name):
				if m := discLike.FindStringSubmatch(name); m != nil {
					n, _ := strconv.Atoi(m[2])
					flag(name, naming.DiscName(n))
				}
			}
		}
		if formatOf(meta) == "M4B" && len(meta.Tracks) > 1 {
			base := strings.TrimSuffix(filepath.Base(tr.Path), filepath.Ext(tr.Path))
			if !exactDisc.MatchString(base) {
				if m := discLike.FindStringSubmatch(base); m != nil {
					n, _ := strconv.Atoi(m[2])
					flag(base, naming.DiscName(n))
				}
			}
		}
	}
	return violations
}

// validatePartNumberFormat validates PartNumber padding per RULES.md §3, computed per disc.
func validatePartNumberFormat(meta *metadata.Metadata) []Violation {
	if len(meta.Tracks) <= 1 {
		return nil
	}

	var violations []Violation
	for i, tr := range meta.Tracks {
		baseName := filepath.Base(tr.Path)
		ext := filepath.Ext(baseName)
		nameWithoutExt := strings.TrimSuffix(baseName, ext)

		matches := partNumberPattern.FindStringSubmatch(nameWithoutExt)
		if len(matches) < 2 {
			continue
		}

		expectedWidth := naming.PartNumberWidth(meta, i)
		if len(matches[1]) != expectedWidth {
			violations = append(violations, newViolation(RulePartNumberPadding, SeverityTrumpable,
				fmt.Sprintf("track %s has part number width %d, expected %d based on the highest part number", tr.Path, len(matches[1]), expectedWidth)))
		}
	}

	return violations
}

// validateChapterNames checks RULES §3 ChapterName: multi-file tracks are "PartNumber. ChapterName - Title (Year)", ChapterName non-empty ("Chapter N" if unknown).
// M4B disc files ("Disc N.m4b") are exempt.
func validateChapterNames(meta *metadata.Metadata) []Violation {
	if formatOf(meta) == "M4B" && naming.IsDiscRelease(meta) {
		return nil
	}
	var violations []Violation
	for _, tr := range meta.Tracks {
		name := strings.TrimSuffix(filepath.Base(tr.Path), filepath.Ext(tr.Path))
		if !partNumberPattern.MatchString(name) {
			continue // no part number at all: the naming mismatch says what is expected
		}
		if !multiFileTrackPattern.MatchString(name) {
			violations = append(violations, newViolation(RuleChapterName, SeverityTrumpable, fmt.Sprintf("track %s has no ChapterName", tr.Path)).
				withHint(`RULES §3: "PartNumber. ChapterName - Title (Year)", with "Chapter N" when there are no chapter names`))
		}
	}
	return violations
}
