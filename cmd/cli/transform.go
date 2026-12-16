package main

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"
	"github.com/znth-cx/zentag/core/adscrub"
	"github.com/znth-cx/zentag/core/cover"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
	"github.com/znth-cx/zentag/core/ruleset"
	"github.com/znth-cx/zentag/core/session"
	"github.com/znth-cx/zentag/core/sources/audnexus"
	"github.com/znth-cx/zentag/core/sources/files"
	"github.com/znth-cx/zentag/core/verify"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/core/writers/ItemEngine"
	"golang.org/x/term"
)

var cleanFlag bool

// newAudnexusWrapper: package var, not a direct call, so tests can
// swap in a fake HTTPClient.
var newAudnexusWrapper = audnexus.New

// engineWrite/engineMerge: the engine API (ItemEngine) as vars so tests can fake the writers. Engines write into the
// request's StagingDir and verify every file; transform renames the staging dir into place.
var (
	engineWrite = ItemEngine.Write
	engineMerge = ItemEngine.Merge
)

// verifyOutput is the item-level check after the engines' per-file verification: the staged directory holds exactly
// the planned files (RULES §6 extra files), nothing more.
var verifyOutput = verifyPlannedFiles

// postCheck is the automatic check of the written item; it reuses check's per-item pipeline.
var postCheck = func(ctx context.Context, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper, dir string) checkReport {
	return checkItem(ctx, fw, mi, dir)
}

// errFixableRemains: the written output still has a violation zentag transform should have fixed.
var errFixableRemains = errors.New("the output still has violations transform should fix")

// gatherGreedy is files.GatherGreedy as a var so tests can hand transform fixed metadata, independent of the reader stack.
var gatherGreedy = files.GatherGreedy

// errTransformFailed: several inputs, at least one failed; each failure was already reported.
var errTransformFailed = errors.New("transform failed")

var transformCmd = &cobra.Command{
	Use:   "transform <path>...",
	Short: "Fetch the best metadata and rewrite an item's files",
	Long: "Gathers an item's metadata (files, audnexus, flags), lets you review it, and writes a RULES-compliant copy into output_dir.\n" +
		"Several paths are processed one after another. --dry-run prints the planned output and its violations without writing;\n" +
		"--yes accepts recommended values without prompting and refuses to write while a required field is empty.",
	Args: cobra.MinimumNArgs(1),
	RunE: runTransform,
}

// runTransform processes every path in order. A failed item does not stop the others; the exit status is nonzero if any failed.
func runTransform(cmd *cobra.Command, args []string) error {
	ctx := cmd.Context()
	opts, err := optionsFromFlags(cmd)
	if err != nil {
		return fmt.Errorf("transform: %w", err)
	}
	fw := newFFmpegWrapper(cfg.FFmpegPath, cfg.FFprobePath)
	mi := newMediaInfoWrapper(cfg.MediaInfoPath)
	verify.Visibility = verify.MediaInfoVisibility(mi) // tag visibility judged by the configured mediainfo

	rep := &transformReport{Version: transformReportVersion, DryRun: opts.DryRun}
	var errs []error
	for _, path := range args {
		ir, err := transformItem(ctx, cmd, opts, fw, mi, path)
		rep.Items = append(rep.Items, ir)
		if err != nil {
			errs = append(errs, err)
			if len(args) > 1 && !opts.JSON {
				fmt.Fprintln(cmd.ErrOrStderr(), err)
			}
		}
		if ctx.Err() != nil {
			break // interrupted: do not start the next item
		}
	}
	if opts.JSON {
		if err := writeJSONReport(cmd.OutOrStdout(), rep); err != nil {
			return err
		}
	}
	switch {
	case len(errs) == 0:
		return nil
	case len(args) == 1:
		return errs[0]
	default:
		return fmt.Errorf("%w: %d of %d items", errTransformFailed, len(errs), len(args))
	}
}

// transformItem runs one item: gather or resume, resolve, review, plan, gate, write. The report is filled even on error.
// errDiscRelease refuses a disc release ("Disc N/" folders or "Disc N.m4b" files): zentag does not support them.
var errDiscRelease = errors.New(`disc release ("Disc N" folders or files): zentag does not support disc releases; tag and name them manually`)

func transformItem(ctx context.Context, cmd *cobra.Command, opts transformOptions, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper, path string) (itemReport, error) {
	rep := itemReport{Input: displayPath(path), Violations: []ruleset.Violation{}}
	fail := func(status string, err error) (itemReport, error) {
		rep.Status, rep.Error = status, err.Error()
		return rep, err
	}
	out := cmd.OutOrStdout()
	text := !opts.JSON
	interactive := opts.interactive(cmd)

	userArgs, err := userArgsFromFlags(ctx, cmd)
	if err != nil {
		return fail(statusFailed, fmt.Errorf("transform %q: %w", path, err))
	}

	// Disc releases are out of zentag's scope: refuse before anything is gathered or written.
	if layout, err := files.Discover(path, nil); err == nil && layout.DiscLayout != metadata.DiscLayoutNone {
		refusal := fmt.Errorf("transform %q: %w", path, errDiscRelease)
		if opts.DryRun { // like every other refusal, a dry run only reports it
			rep.Status, rep.Error = statusPlanned, refusal.Error()
			if text {
				fmt.Fprintf(out, "%s\nDry run: nothing written.\n", refusal)
			}
			return rep, nil
		}
		return fail(statusRefused, refusal)
	}

	// --clean discards only this item's session.
	if opts.Clean && !opts.DryRun {
		if err := session.Clean(ctx, cfg.SessionDir, path); err != nil {
			return fail(statusFailed, fmt.Errorf("transform %q: %w", path, err))
		}
	}

	var merged *metadata.Metadata
	var conflicts []metadata.Conflict
	var filesCfg *filesTabConfig // built when interactive; feeds ASIN/conflicts/edit tabs' Files tab
	var hit *audnexusHit
	var suggestions []suggestion
	resumed := false

	if sm := resumeSession(ctx, path, opts); sm != nil {
		// Resume: skip re-gathering and conflict resolution, re-merging
		// would repopulate fields the user deliberately cleared. User
		// args still override on top; --clean forces a fresh gather.
		merged = sm
		merged.MetadataOrigin = metadata.OriginSession
		applyUserOverrides(merged, userArgs)
		resumed = true
		logger.InfoContext(ctx, "transform: resuming from saved session", "path", path)
	} else {
		fileMeta, err := gatherFileMeta(ctx, cmd, interactive, fw, mi, path)
		if err != nil {
			return fail(statusFailed, err)
		}
		if fileMeta.Edition == "" {
			fileMeta.Edition = folderEdition(ctx, fileMeta, path)
		}
		sources := []*metadata.Metadata{userArgs}
		flagASIN, _ := cmd.Flags().GetString("asin")
		asin := resolveASIN(cmd, fileMeta)
		if interactive {
			filesCfg = newFilesTabConfig(ctx, fw, mi, fileMeta.Tracks)
		}
		switch {
		case opts.Offline:
			if asin != "" || flagASIN == "" {
				logger.InfoContext(ctx, "transform: offline, skipping the audnexus lookup", "asin", asin)
			}
		case flagASIN == "" && interactive:
			// ASIN tab always shows unless --asin was passed, even with a
			// file-tag ASIN prefill: user still confirms/changes it.
			// Runs the audnexus lookup itself (runASINForm).
			asin, hit, err = runASINForm(ctx, cmd.InOrStdin(), out, transformAudnexus(opts), opts.Region, asin, filesCfg)
			if err != nil {
				return fail(statusFailed, err)
			}
			if asin != "" {
				userArgs.ASIN = asin // fold in so Merge picks it up
			}
		case asin != "":
			hit, err = lookupAudnexus(ctx, transformAudnexus(opts), asin, opts.Region)
			if err != nil {
				logger.Warn("transform: audnexus lookup failed, continuing without it", "asin", asin, "error", err)
			}
		}
		if hit != nil {
			sources = append(sources, hit.Meta)
		}
		sources = append(sources, fileMeta)
		merged, conflicts = metadata.Merge(ctx, sources...)
	}

	if merged.Source == "" {
		merged.Source = metadata.ReleaseSourceWEB
	}

	in := bufio.NewScanner(cmd.InOrStdin())

	// dumps working metadata so a crash can resume; save failure is warn-only. A dry run saves nothing.
	saveSession := func(m *metadata.Metadata) {
		if opts.DryRun {
			return
		}
		if err := session.Save(ctx, cfg.SessionDir, path, m); err != nil {
			logger.Warn("transform: could not save session", "error", err)
		}
	}
	aborted := func(msg string) (itemReport, error) {
		rep.Status = statusAborted
		if text {
			fmt.Fprintln(out, msg)
		}
		return rep, nil
	}

	// Phase 1: resolve conflicts. Abort still applies/saves current
	// selections so a re-run resumes where the user left off.
	if len(conflicts) > 0 {
		switch {
		case interactive:
			choices, accepted, err := runConflictForm(ctx, cmd.InOrStdin(), out, conflicts, filesCfg)
			if err != nil {
				return fail(statusFailed, err)
			}
			merged = metadata.ApplyResolutions(merged, conflicts, choices)
			if !accepted {
				saveSession(merged)
				return aborted("Aborted, progress saved. Re-run to resume (or --clean to discard).")
			}
		case opts.unattended():
			merged = metadata.ApplyResolutions(merged, conflicts, nil) // recommended values; a hard tie stays empty
		default:
			// Non-interactive fallback: numeric conflict picks + y/N.
			choices, err := promptConflicts(in, out, conflicts)
			if err != nil {
				return fail(statusFailed, err)
			}
			merged = metadata.ApplyResolutions(merged, conflicts, choices)
		}
	}

	// Scrub ads on every run: file tags carry rip credits and HTML too, not only audnexus.
	removed := scrubAds(merged)
	if hit != nil {
		removed = append(append([]adscrub.Span(nil), hit.Removed...), removed...)
	}
	if !resumed {
		// Title suggestions on fresh metadata only: a resumed session keeps whatever the user made of the suggestion.
		suggestions = applySuggestions(merged)
		if s, found := tonePartSuggestion(merged, interactive || opts.TonePart); s != nil {
			suggestions = append(suggestions, *s)
		} else if found != "" && text {
			fmt.Fprintf(out, "Series part is empty; tone's PART tag holds %q. Pass --tone-part to use it.\n", found)
		}
		if opts.AudnexusChapters && !interactive {
			applyAudnexusChaptersFlag(ctx, merged)
		}
	}
	fixCover(ctx, merged)
	saveSession(merged) // after fixCover so declining still keeps its changes

	if interactive {
		// Phase 2: edit all metadata. runEditForm always returns the
		// edited copy, even on abort/decline, so edits persist.
		edited, accepted, err := runEditForm(ctx, cmd.InOrStdin(), out, merged, fw, mi, filesCfg, editExtras{opts: opts, suggestions: suggestions, audnexus: hit, removed: removed})
		if err != nil {
			return fail(statusFailed, err)
		}
		merged = edited
		fixCover(ctx, merged) // edit form's cover may need resizing
		saveSession(merged)
		if !accepted {
			return aborted("Aborted, progress saved. Re-run to resume (or --clean to discard).")
		}
	}

	if interactive {
		ab, err := promptWriteChoices(ctx, cmd.InOrStdin(), out, merged, &opts)
		if err != nil {
			return fail(statusFailed, err)
		}
		if ab {
			return aborted("Aborted, progress saved. Re-run to resume (or --clean to discard).")
		}
	}

	ip := buildItemPlan(ctx, merged, opts)
	rep = newItemReport(path, ip)
	if ip.Plan != nil {
		rep.OutputDir = displayPath(filepath.Join(cfg.OutputDir, ip.Plan.Root))
	}
	gate := preWriteGate(path, ip, opts)

	if opts.DryRun {
		rep.Status = statusPlanned
		if gate != nil {
			rep.Error = gate.Error() // informational: a real run would refuse
		}
		if text {
			if err := writePlanText(out, cfg.OutputDir, rep); err != nil {
				return fail(statusFailed, err)
			}
			fmt.Fprintln(out, "Dry run: nothing written.")
		}
		return rep, nil
	}
	if gate != nil {
		return fail(statusRefused, gate)
	}

	if !interactive && !opts.Yes {
		summary, err := summarizeMetadata(merged, ip.Violations)
		if err != nil {
			return fail(statusFailed, fmt.Errorf("transform %q: %w", path, err))
		}
		proceed, err := confirmProceed(in, out, summarizeSuggestions(suggestions)+summary+existingTagsLine(ip))
		if err != nil {
			return fail(statusFailed, err)
		}
		if !proceed {
			return aborted("Aborted, no files written.")
		}
	}

	target, trash, res, err := writePlannedOutput(ctx, cmd, fw, ip, opts, path)
	rep.Written = writtenReport(res)
	if err != nil {
		status := statusFailed
		if errors.Is(err, errTargetExists) || errors.Is(err, errNoSpace) || errors.Is(err, writers.ErrRefused) {
			status = statusRefused
		}
		return fail(status, fmt.Errorf("transform %q: %w", path, err))
	}
	rep.Status, rep.OutputDir, rep.Trash = statusWritten, displayPath(target), displayPath(trash)
	if text {
		fmt.Fprintf(out, "Wrote %q\n", target)
		if trash != "" {
			fmt.Fprintf(out, "Previous version moved to %q\n", trash)
		}
		writeWrittenNotes(out, rep.Written)
	}

	// Check the output as check would, print the report, and fail while a fixable violation remains.
	cr := postCheck(ctx, fw, mi, target)
	rep.Check = &cr.Violations
	if text {
		report, err := renderCheck([]checkReport{cr}, false, false)
		if err == nil {
			fmt.Fprintf(out, "Check of the output:\n%s\n", report)
		}
	}
	if fixable := fixableFailures(cr.Violations); len(fixable) > 0 {
		return fail(statusWritten, fmt.Errorf("transform %q: %w: %s", path, errFixableRemains, strings.Join(fixable, ", ")))
	}
	return rep, nil
}

// fixableFailures lists the rule ids of violations transform should have fixed: fixable and not a warning.
func fixableFailures(vs []ruleset.Violation) []string {
	var out []string
	for _, v := range vs {
		if v.Fixable && v.Severity != ruleset.SeverityWarn && !slices.Contains(out, v.Rule) {
			out = append(out, v.Rule)
		}
	}
	return out
}

// preWriteGate is the last stop before writing: refusals (Dolby remux, DRM, unmerged split), required fields still empty
// (with --yes, or when they are why the layout cannot be planned), and an unplannable layout. nil means transform may write.
func preWriteGate(path string, ip *itemPlan, opts transformOptions) error {
	switch {
	case ip.Refusal != nil:
		return fmt.Errorf("transform: %w", ip.Refusal)
	case len(ip.Missing) > 0 && (opts.Yes || ip.PlanErr != nil):
		var hints []string
		for _, f := range ip.Missing {
			hints = append(hints, fmt.Sprintf("%s (%s)", f, missingHint(f)))
		}
		return fmt.Errorf("transform %q: %w: %s", path, errMissingRequired, strings.Join(hints, ", "))
	case ip.PlanErr != nil:
		return fmt.Errorf("transform: %w", ip.PlanErr) // plan errors already name the item
	}
	return nil
}

// resumeSession loads path's session for a resume. A session recording a staging dir means an earlier write was killed: that
// directory is removed first. A stale session (the media files changed since) is ignored with a warning, so the item
// is gathered afresh. A dry run reads the session but changes nothing.
func resumeSession(ctx context.Context, path string, opts transformOptions) *metadata.Metadata {
	if opts.Clean {
		return nil
	}
	st, found, err := session.LoadState(ctx, cfg.SessionDir, path)
	if err != nil {
		logger.Warn("transform: ignoring unreadable session", "error", err)
		return nil
	}
	if !found {
		return nil
	}
	if st.StagingDir != "" && !opts.DryRun {
		removeStaleStaging(ctx, cfg.OutputDir, st.StagingDir)
		if err := session.SetStaging(ctx, cfg.SessionDir, path, nil, ""); err != nil {
			logger.Warn("transform: could not clear the staging record", "error", err)
		}
	}
	if stale, why := st.Stale(path); stale {
		logger.Warn("transform: saved session is stale, gathering the item again", "path", path, "reason", why)
		return nil
	}
	return st.Metadata
}

// writePlannedOutput writes ip into a staging dir through the engines, checks the staged layout and renames it into output_dir.
func writePlannedOutput(ctx context.Context, cmd *cobra.Command, fw *ffmpeg.Wrapper, ip *itemPlan, opts transformOptions, itemPath string) (target, trash string, res *writers.Result, err error) {
	size, err := inputBytes(&metadata.Metadata{Tracks: ip.Sources})
	if err != nil {
		return "", "", nil, err
	}
	spin := opts.interactive(cmd)
	target, trash, err = stagedWrite(ctx, cfg.OutputDir, ip.Plan.Root, size, opts.Overwrite, opts.KeepFailed, stageFuncs{
		record: func(root string) error {
			return session.SetStaging(ctx, cfg.SessionDir, itemPath, ip.Meta, root)
		},
		write: func(ctx context.Context, itemDir string) error {
			do := func(ctx context.Context) error {
				var werr error
				res, werr = writePlanned(ctx, fw, ip, itemDir, opts)
				return werr
			}
			if spin {
				return runSpinner(ctx, cmd.OutOrStdout(), fmt.Sprintf("Writing %d file(s) to %s…", len(ip.Plan.Files), ip.Plan.Root), do)
			}
			return do(ctx)
		},
		verify:        func(ctx context.Context, itemDir string) error { return verifyOutput(ctx, itemDir, ip) },
		verifyFailure: isVerifyFailure,
	})
	return target, trash, res, err
}

// isVerifyFailure reports an engine's verification failure, whose staging copy --keep-failed keeps.
func isVerifyFailure(err error) bool {
	var ve *writers.VerifyError
	return errors.As(err, &ve)
}

// writePlanned runs the engine for ip into itemDir (= the request's StagingDir): ItemEngine for an item, the merge for
// split parts. The engines create disc subdirectories and the loose cover.jpg themselves.
func writePlanned(ctx context.Context, fw *ffmpeg.Wrapper, ip *itemPlan, itemDir string, opts transformOptions) (*writers.Result, error) {
	req := writers.Request{Meta: ip.Meta, Plan: ip.Plan, StagingDir: itemDir}
	wopts := opts.writerOptions()
	if err := wopts.Validate(); err != nil {
		return nil, err
	}
	if ip.Merge {
		parts := make([]string, len(ip.Sources))
		for i, tr := range ip.Sources {
			parts[i] = tr.Path
		}
		return engineMerge(ctx, req, parts, fw, wopts)
	}
	return engineWrite(ctx, req, fw, wopts)
}

// verifyPlannedFiles checks the staged item as a whole: every planned file exists and is non-empty, and nothing else was
// written into the item directory (RULES §6 extra files). The per-file checks ran inside the engines.
func verifyPlannedFiles(_ context.Context, itemDir string, ip *itemPlan) error {
	dirs, files := map[string]bool{}, map[string]bool{}
	for _, d := range ip.Plan.Dirs {
		dirs[d] = true
	}
	for _, f := range ip.Plan.Files {
		files[f.RelPath] = true
	}
	if ip.Plan.CoverFile != "" && len(ip.Meta.CoverImage) > 0 {
		files[ip.Plan.CoverFile] = true
	}
	var problems []string
	for rel := range files {
		fi, err := os.Stat(filepath.Join(itemDir, filepath.FromSlash(rel)))
		switch {
		case err != nil:
			problems = append(problems, "missing "+rel)
		case fi.IsDir() || fi.Size() == 0:
			problems = append(problems, "empty "+rel)
		}
	}
	err := filepath.WalkDir(itemDir, func(p string, d os.DirEntry, err error) error {
		if err != nil || p == itemDir {
			return err
		}
		rel, _ := filepath.Rel(itemDir, p)
		rel = filepath.ToSlash(rel)
		if (d.IsDir() && !dirs[rel]) || (!d.IsDir() && !files[rel]) {
			problems = append(problems, "unexpected "+rel)
		}
		return nil
	})
	if err != nil {
		return fmt.Errorf("walk %q: %w", itemDir, err)
	}
	if len(problems) > 0 {
		slices.Sort(problems)
		return errors.New(strings.Join(problems, "; "))
	}
	return nil
}

func init() {
	f := transformCmd.Flags()
	f.String("author", "", `comma-separated author(s), primary first; write "\," for a comma inside a name`)
	f.String("title", "", "book title")
	f.String("subtitle", "", "book subtitle")
	f.String("publisher", "", "comma-separated publisher(s), primary first")
	f.Int("year", 0, "publication year")
	f.String("narrator", "", `comma-separated narrator(s), primary first; write "\," for a comma inside a name`)
	f.String("genre", "", "comma-separated genre(s), primary first")
	f.String("series", "", "series name")
	f.String("series-part", "", "part number within --series")
	f.String("language", "", "ISO-639-3 language code")
	f.String("isbn", "", "ISBN")
	f.String("asin", "", "Audible ASIN, also used for the audnexus lookup")
	f.String("edition", "", `edition, e.g. "Abridged", "Full-Cast"`)
	f.String("cover", "", "cover image, as a URL or local filepath")
	f.String("source", "", "release source: WEB, CD, VINYL, or CASSETTE")
	f.String("region", "", "audnexus region code (default us)")
	f.BoolVar(&cleanFlag, "clean", false, "ignore and discard this item's saved session before running")

	f.BoolP("yes", "y", false, "accept recommended values without prompting; refuses to write while a required field is empty")
	f.Bool("dry-run", false, "print the planned layout, names, tags and planned-output violations, then exit without writing")
	f.Bool("json", false, "print a machine-readable plan/result instead of text")
	f.Bool("merge", false, "join split M4B/M4A parts losslessly into one M4B")
	f.Bool("fix-flac-md5", false, "re-encode FLAC losslessly when its STREAMINFO MD5 is missing or wrong")
	f.Bool("audnexus-chapters", false, "use audnexus chapters when the file duration matches the audnexus runtime")
	f.Bool("tone-part", false, "fill an empty series part from tone's PART tag (the editor offers it without this flag)")
	f.Bool("overwrite", false, "replace an existing output directory (the old one moves to .zentag-trash-<time>)")
	f.Bool("force-remux", false, "allow the ffmpeg normalise remux on Dolby (E-AC-3/AC-3/TrueHD/AC-4) audio")
	f.Bool("keep-failed", false, "keep the staging copy when output verification fails")
	f.Bool("refresh", false, "ignore cached audnexus responses")
	f.Bool("deep", false, "also decode the written audio fully during verification")
	rootCmd.AddCommand(transformCmd)
}

// isInteractive: true only when both in/out are real terminals. Tests
// and piped/CI usage wire non-*os.File streams, so they take the text
// fallback path, which still requires explicit y/N; never unattended.
func isInteractive(cmd *cobra.Command) bool {
	inFile, ok := cmd.InOrStdin().(*os.File)
	if !ok {
		return false
	}
	outFile, ok := cmd.OutOrStdout().(*os.File)
	if !ok {
		return false
	}
	return term.IsTerminal(int(inFile.Fd())) && term.IsTerminal(int(outFile.Fd()))
}

// fixCover resizes merged's cover in place if it fails RULES.md §8;
// resize failure keeps original (warn only). No-op if no cover.
func fixCover(ctx context.Context, merged *metadata.Metadata) {
	if len(merged.CoverImage) == 0 {
		return
	}
	if ok, reason := cover.Validate(ctx, merged.CoverImage); !ok {
		fixed, fixErr := cover.Resize(ctx, merged.CoverImage)
		if fixErr != nil {
			logger.Warn("transform: cover resize failed, keeping original", "reason", reason, "error", fixErr)
			return
		}
		merged.CoverImage = fixed
		merged.CoverMIME = "image/jpeg"
	}
}

// applyUserOverrides copies src's set fields (from userArgsFromFlags)
// over dst, so --flags win when resuming a session without a re-merge.
func applyUserOverrides(dst, src *metadata.Metadata) {
	if len(src.Author) > 0 {
		dst.Author = src.Author
	}
	if src.Title != "" {
		dst.Title = src.Title
	}
	if src.Subtitle != "" {
		dst.Subtitle = src.Subtitle
	}
	if len(src.Publisher) > 0 {
		dst.Publisher = src.Publisher
	}
	if src.Year != 0 {
		dst.Year = src.Year
	}
	if len(src.Narrator) > 0 {
		dst.Narrator = src.Narrator
	}
	if len(src.Genre) > 0 {
		dst.Genre = src.Genre
	}
	if len(src.Series) > 0 {
		dst.Series = src.Series
	}
	if src.Language != "" {
		dst.Language = src.Language
	}
	if src.ISBN != "" {
		dst.ISBN = src.ISBN
	}
	if src.ASIN != "" {
		dst.ASIN = src.ASIN
	}
	if src.Edition != "" {
		dst.Edition = src.Edition
	}
	if src.Source != "" {
		dst.Source = src.Source
	}
	if len(src.CoverImage) > 0 {
		dst.CoverImage = src.CoverImage
		dst.CoverMIME = src.CoverMIME
	}
}

// splitCSV splits a user-typed list on commas; "\," is a comma inside a name ("Martin Luther King\, Jr.").
func splitCSV(s string) []string {
	var out []string
	var cur strings.Builder
	flush := func() {
		if p := strings.TrimSpace(cur.String()); p != "" {
			out = append(out, p)
		}
		cur.Reset()
	}
	for i := 0; i < len(s); i++ {
		switch {
		case s[i] == '\\' && i+1 < len(s) && s[i+1] == ',':
			cur.WriteByte(',')
			i++
		case s[i] == ',':
			flush()
		default:
			cur.WriteByte(s[i])
		}
	}
	flush()
	return out
}

// joinCSV is splitCSV's inverse for display in a form: a comma inside a value is written "\,".
func joinCSV(vs []string) string {
	esc := make([]string, len(vs))
	for i, v := range vs {
		esc[i] = strings.ReplaceAll(v, ",", `\,`)
	}
	return strings.Join(esc, ", ")
}

// userArgsFromFlags builds the user-args Metadata source (highest
// merge precedence). Only flags actually passed populate a field, so
// unset flags never shadow another source with a zero value.
func userArgsFromFlags(ctx context.Context, cmd *cobra.Command) (*metadata.Metadata, error) {
	f := cmd.Flags()
	meta := &metadata.Metadata{MetadataOrigin: metadata.OriginUserArgs}

	// series-part only pairs inside a --series entry, alone it is lost.
	if f.Changed("series-part") && !f.Changed("series") {
		return nil, errors.New("--series-part requires --series")
	}

	if f.Changed("author") {
		s, _ := f.GetString("author")
		meta.Author = splitCSV(s)
	}
	if f.Changed("title") {
		meta.Title, _ = f.GetString("title")
	}
	if f.Changed("subtitle") {
		meta.Subtitle, _ = f.GetString("subtitle")
	}
	if f.Changed("publisher") {
		s, _ := f.GetString("publisher")
		meta.Publisher = splitCSV(s)
	}
	if f.Changed("year") {
		meta.Year, _ = f.GetInt("year")
	}
	if f.Changed("narrator") {
		s, _ := f.GetString("narrator")
		meta.Narrator = splitCSV(s)
	}
	if f.Changed("genre") {
		s, _ := f.GetString("genre")
		meta.Genre = splitCSV(s)
	}
	if f.Changed("series") {
		name, _ := f.GetString("series")
		part, _ := f.GetString("series-part")
		meta.Series = []metadata.SeriesEntry{{Name: name, Part: part}}
	}
	if f.Changed("language") {
		meta.Language, _ = f.GetString("language")
	}
	if f.Changed("isbn") {
		meta.ISBN, _ = f.GetString("isbn")
	}
	if f.Changed("asin") {
		meta.ASIN, _ = f.GetString("asin")
	}
	if f.Changed("edition") {
		meta.Edition, _ = f.GetString("edition")
	}
	if f.Changed("source") {
		s, _ := f.GetString("source")
		meta.Source = metadata.ReleaseSource(s)
	}
	if f.Changed("cover") {
		s, _ := f.GetString("cover")
		img, mime, err := loadCover(ctx, s)
		if err != nil {
			return nil, fmt.Errorf("transform: load cover %q: %w", s, err)
		}
		meta.CoverImage = img
		meta.CoverMIME = mime
	}
	return meta, nil
}

// errOfflineURL: offline mode (config offline / ZENTAG_OFFLINE) never fetches a cover URL.
var errOfflineURL = errors.New("offline: cover URLs are not fetched; pass a local file")

// loadCover is cover.Load that refuses URLs while offline, so an offline run makes no network request at all.
func loadCover(ctx context.Context, src string) ([]byte, string, error) {
	if cfg.IsOffline() {
		if l := strings.ToLower(strings.TrimSpace(src)); strings.HasPrefix(l, "http://") || strings.HasPrefix(l, "https://") {
			return nil, "", errOfflineURL
		}
	}
	return cover.Load(ctx, src)
}

// gatherFileMeta runs files.GatherGreedy, retrying with a user-supplied
// part-number regexp on *files.PartNumberError. A declined/aborted
// prompt (or non-interactive run) surfaces the original gather error
// instead of looping forever.
func gatherFileMeta(ctx context.Context, cmd *cobra.Command, interactive bool, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper, path string) (*metadata.Metadata, error) {
	var partNumberRe *regexp.Regexp
	for {
		fileMeta, err := gatherGreedy(ctx, fw, mi, path, partNumberRe)
		if err == nil {
			return fileMeta, nil
		}

		var partErr *files.PartNumberError
		if !errors.As(err, &partErr) || !interactive {
			return nil, err
		}
		re, promptErr := promptPartNumberRegex(ctx, cmd.InOrStdin(), cmd.OutOrStdout(), path)
		if promptErr != nil {
			return nil, promptErr
		}
		if re == nil {
			return nil, err // declined/aborted: surface original gather error
		}
		partNumberRe = re
	}
}

// folderEdition is the Edition token of the item's folder name ("" when the folder is not a RULES §3 name for meta with an
// edition added): tags have no edition field, so it would otherwise be lost from the output name.
func folderEdition(ctx context.Context, meta *metadata.Metadata, path string) string {
	dir, err := filepath.Abs(path)
	if err != nil {
		return ""
	}
	if fi, err := os.Stat(dir); err != nil {
		return ""
	} else if !fi.IsDir() {
		dir = filepath.Dir(dir)
	}
	probe := *meta
	probe.OriginalPath = dir
	if probe.Source == "" {
		probe.Source = metadata.ReleaseSourceWEB
	}
	ed, _ := naming.DetectEdition(ctx, namingMeta(&probe), filepath.Base(dir))
	return ed
}

// resolveASIN: --asin flag if set, else fileMeta's ASIN, else "" (no lookup).
func resolveASIN(cmd *cobra.Command, fileMeta *metadata.Metadata) string {
	if asin, _ := cmd.Flags().GetString("asin"); asin != "" {
		return asin
	}
	return fileMeta.ASIN
}

// promptConflicts: blank keeps recommended, "-1" omits the field, any
// other in-range index picks that candidate. Invalid input reprompts.
func promptConflicts(in *bufio.Scanner, out io.Writer, conflicts []metadata.Conflict) (map[string]int, error) {
	choices := make(map[string]int, len(conflicts))
	for _, c := range conflicts {
		fmt.Fprintf(out, "Field: %s\n", c.Field)
		for i, v := range c.Values {
			marker := ""
			if i == c.Recommended {
				marker = " (recommended)"
			}
			fmt.Fprintf(out, "  [%d]%s %q (%s)\n", i, marker, v, c.Origins[i])
		}
		fmt.Fprintf(out, "Choice [%d]: ", c.Recommended)

		choice := c.Recommended
		for {
			if !in.Scan() {
				if err := in.Err(); err != nil {
					return nil, fmt.Errorf("transform: reading conflict choice: %w", err)
				}
				break // EOF: keep recommended default
			}
			line := strings.TrimSpace(in.Text())
			if line == "" {
				break // blank: keep recommended default
			}
			n, err := strconv.Atoi(line)
			if err != nil || n < -1 || n >= len(c.Values) {
				fmt.Fprintf(out, "invalid choice %q, enter -1 or 0-%d: ", line, len(c.Values)-1)
				continue
			}
			choice = n
			break
		}
		choices[c.Field] = choice
	}
	return choices, nil
}

// summarizeSuggestions lists title suggestions for the text confirmation; "" when there are none.
func summarizeSuggestions(s []suggestion) string {
	if len(s) == 0 {
		return ""
	}
	var b strings.Builder
	for _, x := range s {
		fmt.Fprintf(&b, "Suggested %s: %q (was %q; %s)\n", x.Field, x.To, x.From, x.Why)
	}
	return b.String()
}

func summarizeMetadata(meta *metadata.Metadata, violations []ruleset.Violation) (string, error) {
	report, err := formatReport(violations, false)
	if err != nil {
		return "", err
	}

	var b strings.Builder
	fmt.Fprintf(&b, "Author: %s\n", joinCSV(meta.Author))
	fmt.Fprintf(&b, "Title: %s\n", meta.Title)
	if meta.Subtitle != "" {
		fmt.Fprintf(&b, "Subtitle: %s\n", meta.Subtitle)
	}
	fmt.Fprintf(&b, "Year: %d\n", meta.Year)
	fmt.Fprintf(&b, "Narrator: %s\n", joinCSV(meta.Narrator))
	fmt.Fprintf(&b, "Language: %s\n", meta.Language)
	if meta.Edition != "" {
		fmt.Fprintf(&b, "Edition: %s\n", meta.Edition)
	}
	fmt.Fprintf(&b, "Source: %s\n", meta.Source)
	if len(meta.CoverImage) > 0 {
		fmt.Fprintf(&b, "Cover: found (%s, %d bytes)\n", meta.CoverMIME, len(meta.CoverImage))
	} else {
		fmt.Fprintf(&b, "Cover: none\n")
	}
	fmt.Fprintf(&b, "Tracks: %d\n", len(meta.Tracks))
	b.WriteString(report)
	return b.String(), nil
}

// confirmProceed: true only for "y"/"yes" (case-insensitive); any
// other answer or EOF declines.
func confirmProceed(in *bufio.Scanner, out io.Writer, summary string) (bool, error) {
	fmt.Fprintln(out, summary)
	fmt.Fprint(out, "Proceed? [y/N]: ")

	if !in.Scan() {
		if err := in.Err(); err != nil {
			return false, fmt.Errorf("transform: reading confirmation: %w", err)
		}
		return false, nil
	}
	answer := strings.ToLower(strings.TrimSpace(in.Text()))
	return answer == "y" || answer == "yes", nil
}
