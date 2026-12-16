package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/lang"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
	"github.com/znth-cx/zentag/core/ruleset"
	"github.com/znth-cx/zentag/core/sources/audnexus"
	"github.com/znth-cx/zentag/core/sources/files"
)

// newFFmpegWrapper/newMediaInfoWrapper: package vars, not direct calls,
// so tests can swap in fake Runners.
var (
	newFFmpegWrapper    = ffmpeg.New
	newMediaInfoWrapper = mediainfo.New
	// checkLookupAudnexus is check's audnexus seam; tests swap it.
	checkLookupAudnexus = audnexus.Lookup
)

var (
	jsonOutput     bool
	checkRecursive bool
	checkDeep      bool
)

// errViolationsFound signals nonzero exit; report already printed, avoid dup on stderr.
var errViolationsFound = errors.New("violations found")

// audnexusTimeout bounds check's advisory audnexus lookup.
const audnexusTimeout = 20 * time.Second

var checkCmd = &cobra.Command{
	Use:   "check <path>...",
	Short: "Check audiobook items for RULES compliance",
	Long: `Check reads each item (a directory, or a single file whose parent directory is the item) and reports every
RULES violation, grouped by severity. It never writes. Exit status is nonzero when any trumpable, upgradable or
prohibited violation remains; warnings alone exit 0. --deep also decodes FLAC audio to verify its MD5.`,
	Args: cobra.MinimumNArgs(1),
	RunE: func(cmd *cobra.Command, args []string) error {
		ctx := cmd.Context()
		fw := newFFmpegWrapper(cfg.FFmpegPath, cfg.FFprobePath)
		mi := newMediaInfoWrapper(cfg.MediaInfoPath)

		var reports []checkReport
		for _, arg := range args {
			items, err := files.FindItems([]string{arg}, checkRecursive)
			if err != nil {
				reports = append(reports, checkReport{Path: arg, Violations: []ruleset.Violation{gatherError(err)}})
				continue
			}
			for _, item := range items {
				reports = append(reports, checkItem(ctx, fw, mi, item))
			}
		}

		multi := len(args) > 1 || checkRecursive
		out, err := renderCheck(reports, jsonOutput, multi)
		if err != nil {
			return fmt.Errorf("check: %w", err)
		}
		fmt.Fprintln(cmd.OutOrStdout(), out)

		for _, r := range reports {
			if failing(r.Violations) {
				return errViolationsFound
			}
		}
		return nil
	},
}

func init() {
	checkCmd.Flags().BoolVar(&jsonOutput, "json", false, "output violations as JSON")
	checkCmd.Flags().BoolVarP(&checkRecursive, "recursive", "r", false, "check every item directory below each path")
	checkCmd.Flags().BoolVar(&checkDeep, "deep", false, "also decode FLAC audio and compare it with the STREAMINFO MD5 (slow)")
	rootCmd.AddCommand(checkCmd)
}

// checkReport is one checked item; JSON keeps the violations' v1 keys and adds Field, Fixable and Hint.
type checkReport struct {
	Path       string              `json:"path"`
	Violations []ruleset.Violation `json:"violations"`
}

// failing reports a violation that makes check exit nonzero: anything but a warning.
func failing(vs []ruleset.Violation) bool {
	for _, v := range vs {
		if v.Severity != ruleset.SeverityWarn {
			return true
		}
	}
	return false
}

// gatherError reports an item check could not read, as a violation so --json output stays machine-readable.
func gatherError(err error) ruleset.Violation {
	v := ruleset.Violation{Rule: ruleGatherError, Severity: severityError, Message: err.Error()}
	var pe *files.PartNumberError
	switch {
	case errors.As(err, &pe):
		v.Hint = `multi-file tracks need a leading part number ("01 - …"); zentag transform can ask for a pattern`
	case errors.Is(err, files.ErrDRM):
		v.Hint = "DRM-protected files cannot be uploaded or tagged"
	case errors.Is(err, files.ErrNoMedia):
		v.Hint = "point check at an item directory with .m4b, .m4a, .mp4, .mp3 or .flac files, or use --recursive"
	}
	return v
}

// checkItem gathers one item and validates it.
func checkItem(ctx context.Context, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper, path string) checkReport {
	meta, err := files.GatherWith(ctx, fw, mi, path, files.Options{Deep: checkDeep})
	if err != nil {
		return checkReport{Path: path, Violations: []ruleset.Violation{gatherError(err)}}
	}
	addAudnexus(ctx, meta)
	info, statErr := os.Stat(path)
	bareFile := statErr == nil && !info.IsDir()
	vs := validateItem(ctx, meta, mi, bareFile)
	if vs == nil {
		vs = []ruleset.Violation{}
	}
	return checkReport{Path: path, Violations: vs}
}

// addAudnexus fills meta.Audnexus from the file's ASIN for the advisory year/edition/chapter checks. A lookup failure only logs:
// audnexus is never a reason for check to fail. Offline mode (config offline or ZENTAG_OFFLINE) skips it.
func addAudnexus(ctx context.Context, meta *metadata.Metadata) {
	if meta.ASIN == "" || cfg.IsOffline() { // config offline or ZENTAG_OFFLINE, same switch as transform
		return
	}
	lctx, cancel := context.WithTimeout(ctx, audnexusTimeout)
	defer cancel()
	res, err := checkLookupAudnexus(lctx, newAudnexusWrapper(""), meta.ASIN, "")
	if err != nil {
		checkLogger().WarnContext(ctx, "check: audnexus lookup failed, continuing without it", "asin", meta.ASIN, "error", err)
		return
	}
	info := &metadata.AudnexusInfo{ReleaseYear: res.ReleaseYear(), ISBN: res.ISBN}
	if res.Metadata != nil {
		info.Edition = res.Metadata.Edition
		meta.AudnexusChapterCount = res.Metadata.AudnexusChapterCount
	}
	if c := res.Chapters; c != nil {
		info.Chapters = c.Metadata()
		info.ChaptersAccurate = c.Accurate
		info.RuntimeMs = c.RuntimeLengthMs
		info.BrandIntroMs = c.BrandIntroDurationMs
		info.BrandOutroMs = c.BrandOutroDurationMs
		meta.AudnexusChapterCount = len(c.Chapters)
	}
	meta.Audnexus = info
}

// checkLogger is the CLI logger, or slog's default when RunE runs without PersistentPreRunE (tests).
func checkLogger() *slog.Logger {
	if logger != nil {
		return logger
	}
	return slog.Default()
}

// namingRules are the rule ids ruleset.CheckNaming emits.
var namingRules = map[string]bool{
	ruleset.RuleNaming: true, ruleset.RuleNotInDirectory: true, ruleset.RuleCodecToken: true,
	ruleset.RuleDiscNaming: true, ruleset.RulePartNumberPadding: true, ruleset.RuleChapterName: true,
}

// validateItem runs the ruleset on a gathered item. A single-file path is checked with its parent directory as the item; when that
// directory is not named for the release, not_in_directory says so (warn: the upload still needs a directory) instead of judging the
// unrelated directory's name and contents.
func validateItem(ctx context.Context, meta *metadata.Metadata, mi *mediainfo.Wrapper, bareFile bool) []ruleset.Violation {
	if bareFile && len(meta.Tracks) == 1 {
		file := meta.Tracks[0].Path
		meta.OriginalPath = filepath.Dir(file)
		if expected, ok := inItemDirectory(ctx, namingMeta(meta)); !ok {
			meta.OriginalPath = file
			return bareFileFindings(ruleset.ValidateWithMediaInfo(ctx, meta, mi), expected)
		}
	}
	vs := ruleset.ValidateWithMediaInfo(ctx, meta, mi)
	if nm := namingMeta(meta); nm != meta {
		var kept []ruleset.Violation
		for _, v := range vs {
			if !namingRules[v.Rule] {
				kept = append(kept, v)
			}
		}
		vs = append(kept, ruleset.CheckNaming(ctx, nm)...)
	}
	return vs
}

// dirLanguage finds the Language token of a RULES §3 directory name: "Author - Title (2019) ENG …".
var dirLanguage = regexp.MustCompile(`\(\d{4}\) ([A-Za-z]{3})\b`)

// namingMeta returns meta, or a copy whose Language comes from the directory name when the file has none. A missing language is
// already reported (language/required_tags), so naming then judges the rest of the name instead of failing on the language token too.
func namingMeta(meta *metadata.Metadata) *metadata.Metadata {
	if meta.Language != "" {
		return meta
	}
	m := dirLanguage.FindStringSubmatch(filepath.Base(meta.OriginalPath))
	if m == nil {
		return meta
	}
	code, ok := lang.Normalize(strings.ToLower(m[1]))
	if !ok {
		return meta
	}
	cp := *meta
	cp.Language = code
	return &cp
}

// inItemDirectory reports whether meta.OriginalPath is named as RULES §3 wants for meta, and returns that name ("" if unknown).
func inItemDirectory(ctx context.Context, meta *metadata.Metadata) (string, bool) {
	expected, err := naming.DirectoryName(ctx, meta)
	if err != nil {
		return "", false
	}
	actual := filepath.Base(meta.OriginalPath)
	if actual == expected {
		return expected, true
	}
	if meta.Edition == "" {
		if _, ok := naming.DetectEdition(ctx, meta, actual); ok {
			return expected, true
		}
	}
	return expected, false
}

// bareFileFindings adapts a bare file's report: one not_in_directory warning with the directory to create, and no findings about the
// unrelated parent directory's other files.
func bareFileFindings(vs []ruleset.Violation, expected string) []ruleset.Violation {
	out := []ruleset.Violation{}
	for _, v := range vs {
		switch {
		case v.Rule == ruleset.RuleNotInDirectory, v.Rule == ruleset.RuleExtraFiles:
			continue
		case v.Rule == ruleset.RuleCoverPlacement && strings.Contains(v.Message, "loose"):
			continue
		}
		out = append(out, v)
	}
	hint := "upload inside a directory named after the release (RULES §3); zentag transform creates it"
	if expected != "" {
		hint = fmt.Sprintf("upload inside a directory named %q; zentag transform creates it", expected)
	}
	return append(out, ruleset.Violation{
		Rule:     ruleset.RuleNotInDirectory,
		Severity: ruleset.SeverityWarn,
		Message:  "file is not inside a directory named for the release (RULES §6: even single files are uploaded in a directory)",
		Fixable:  ruleset.IsFixable(ruleset.RuleNotInDirectory),
		Hint:     hint,
	})
}

// renderCheck renders the reports as text or JSON. One item prints a plain violation array (the v1 shape); several items, or
// --recursive, print [{"path", "violations"}, …].
func renderCheck(reports []checkReport, asJSON, multi bool) (string, error) {
	if asJSON {
		var v any = reports
		if !multi && len(reports) == 1 {
			v = reports[0].Violations
		}
		data, err := json.MarshalIndent(v, "", "  ")
		if err != nil {
			return "", fmt.Errorf("format report: %w", err)
		}
		return string(data), nil
	}
	if !multi && len(reports) == 1 {
		return formatCheckReport(reports[0].Violations), nil
	}
	var b strings.Builder
	for i, r := range reports {
		if i > 0 {
			b.WriteString("\n\n")
		}
		fmt.Fprintf(&b, "%s\n%s", checkPathStyle.Render(r.Path), formatCheckReport(r.Violations))
	}
	return b.String(), nil
}
