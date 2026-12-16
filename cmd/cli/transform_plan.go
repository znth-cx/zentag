package main

import (
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"strings"

	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
	"github.com/znth-cx/zentag/core/ruleset"
	"github.com/znth-cx/zentag/core/sources/files"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/core/writers/M4BEngine"
	"github.com/znth-cx/zentag/core/writers/MergeEngine"
	"github.com/znth-cx/zentag/internal/taglib"
)

// itemPlan is everything transform knows about one item's output before writing: the dry run prints it, the
// pre-write gate reads Refusal/Missing, and the writers use Plan's names.
type itemPlan struct {
	Meta    *metadata.Metadata // the metadata the plan was built from (MergeEngine.Merged's single track with Merge)
	Plan    *plan.Plan         // nil when PlanErr is set
	PlanErr error
	Format  string           // "M4B", "MP3", "FLAC"; "" when unknown
	Merge   bool             // split parts are joined into Plan's single M4B
	Sources []metadata.Track // the input tracks (before any merged view)

	Tags      []plannedTag         // book-wide tags the writers will write (core/tagwrite, + extra_tags), + the existing-tags summary
	FileTags  map[int][]plannedTag // per-file tags (track/disc numbers), keyed by Plan.Files index
	Normalise []normaliseNote      // M4B preflight (M4BEngine.Assess)
	FLACFix   []int                // track indexes whose STREAMINFO MD5 is unset or wrong
	// ReencodeFLAC: --fix-flac-md5 (or the TUI prompt) re-encodes FLACFix's tracks.
	ReencodeFLAC bool

	Violations []ruleset.Violation // ruleset.ValidatePlan on the planned output
	Missing    []string            // required fields still empty (metadata.Field* keys)
	Refusal    error               // a reason transform must not write (Dolby remux without --force-remux, DRM, split without --merge, bad extra_tags)
}

// plannedTag is one tag item a writer will set.
type plannedTag struct {
	Field    string `json:"field"`              // metadata.Field* key, or "chapters", "zentag", "track", "disc", "extra", "existing"
	Key      string `json:"key"`                // atom / frame / Vorbis field name
	Value    string `json:"value"`              // value as written (cleaned, multi-values joined per RULES §4)
	Required bool   `json:"required,omitempty"` // required (series fields only with a series)
}

// normaliseNote is the normalise decision (M4BEngine.Assess) for one M4B source.
type normaliseNote struct {
	File     string   `json:"file"`
	Entry    string   `json:"sample_entry,omitempty"` // first audio track's sample entry ("mp4a", "ec-3", ...)
	Recipe   string   `json:"recipe,omitempty"`       // ffmpeg recipe before TagLib: "" (byte copy), "R-N", "R-C"
	Reasons  []string `json:"reasons,omitempty"`      // triggers that force the R-N normalise
	Deferred []string `json:"deferred,omitempty"`     // triggers the TagLib session resolves itself
	Dolby    bool     `json:"dolby,omitempty"`        // ec-3/ac-3/mlpa/ac-4: never remuxed by default, a remux can drop the Atmos flag from dec3
	DRM      bool     `json:"drm,omitempty"`          // aax/aaxc/drms: refused
	Error    string   `json:"error,omitempty"`        // the walk failed; the engine decides
	refuse   error    // Assess's refusal (wraps writers.ErrRefused)
}

var (
	// errNeedsMerge: non-interactive split M4B without --merge.
	errNeedsMerge = errors.New("is a split M4B; pass --merge to join the parts losslessly into one M4B")
	// errMissingRequired: --yes with required fields still empty.
	errMissingRequired = errors.New("required fields are missing")
)

// preflightM4B runs the engine's own normalise decision on an M4B source, so the pre-write gate (Dolby, DRM) and the
// dry run say exactly what M4BEngine will do. A seam so CLI tests need no real MP4 files.
var preflightM4B = func(path string, opts writers.Options) normaliseNote {
	n := normaliseNote{File: path}
	f, err := isobmff.Walk(path)
	if err != nil {
		n.Error = err.Error()
		return n
	}
	a := M4BEngine.Assess(f, opts, 0, M4BEngine.TagLibReasons(path)...)
	n.Entry, n.Recipe, n.Dolby, n.DRM, n.refuse = a.SampleEntry, string(a.Recipe), a.Dolby, f.DRM(), a.Refuse
	for _, r := range a.Reasons {
		n.Reasons = append(n.Reasons, r.String())
	}
	for _, r := range a.Deferred {
		n.Deferred = append(n.Deferred, r.String())
	}
	return n
}

// mergedMeta is MergeEngine.Merged as a seam: the single-track metadata the merge plan is built from.
var mergedMeta = func(meta *metadata.Metadata) (*metadata.Metadata, error) {
	m, _, err := MergeEngine.Merged(meta)
	return m, err
}

// plannedTagSet builds the tag table for meta (core/tagwrite, the writers' own values); a seam for tests.
var plannedTagSet = plannedTagsFromTagwrite

// formatOfMeta is the output format token of meta's first track.
func formatOfMeta(meta *metadata.Metadata) string {
	if meta == nil || len(meta.Tracks) == 0 {
		return ""
	}
	tr := meta.Tracks[0]
	switch {
	case tr.Container == "M4B":
		return "M4B"
	case tr.Codec == "MP3":
		return "MP3"
	case tr.Codec == "FLAC":
		return "FLAC"
	}
	return ""
}

// tagwriteFormat maps a format token onto core/tagwrite's.
func tagwriteFormat(format string) tagwrite.Format {
	switch format {
	case "M4B":
		return tagwrite.M4B
	case "MP3":
		return tagwrite.MP3
	case "FLAC":
		return tagwrite.FLAC
	}
	return ""
}

// isSplitM4B reports several M4B parts that are not a disc release.
func isSplitM4B(meta *metadata.Metadata) bool { return files.IsSplitM4B(meta) }

// flacMD5Broken reports a FLAC track whose STREAMINFO MD5 is unset (all zero) or, after --deep, wrong.
func flacMD5Broken(tr metadata.Track) bool {
	return tr.Codec == "FLAC" && ((tr.FLACMD5 != "" && strings.Trim(tr.FLACMD5, "0") == "") || (tr.FLACMD5Match != nil && !*tr.FLACMD5Match))
}

// buildItemPlan lays out meta's output, validates the *planned* output and collects the pre-write refusals.
func buildItemPlan(ctx context.Context, meta *metadata.Metadata, opts transformOptions) *itemPlan {
	ip := &itemPlan{Meta: meta, Format: formatOfMeta(meta), Sources: meta.Tracks, ReencodeFLAC: opts.FixFLACMD5}

	if isSplitM4B(meta) {
		if opts.Merge {
			ip.Merge = true
			m, err := mergedMeta(meta)
			if err != nil {
				ip.Refusal = fmt.Errorf("%s: cannot merge: %w", displayPath(meta.OriginalPath), err)
			} else {
				ip.Meta = m
			}
		} else {
			ip.Refusal = fmt.Errorf("%s (%d parts) %w", displayPath(meta.OriginalPath), len(meta.Tracks), errNeedsMerge)
		}
	}

	ip.Plan, ip.PlanErr = plan.Build(ctx, ip.Meta)
	ip.Violations = ruleset.ValidatePlan(ctx, ip.Meta, ip.Plan) // a nil plan runs the metadata rules only
	if ip.Violations == nil {
		ip.Violations = []ruleset.Violation{}
	}
	ip.Missing = missingRequired(ip.Meta)
	var err error
	ip.Tags, ip.FileTags, err = plannedTagSet(ip.Meta, ip.Plan, opts)
	if err != nil && ip.Refusal == nil {
		ip.Refusal = fmt.Errorf("config extra_tags: %w", err)
	}

	if ip.Format == "M4B" {
		wopts := opts.writerOptions()
		for _, tr := range meta.Tracks {
			n := preflightM4B(tr.Path, wopts)
			ip.Normalise = append(ip.Normalise, n)
			if ip.Refusal == nil && n.refuse != nil {
				ip.Refusal = fmt.Errorf("%s: %w", displayPath(tr.Path), n.refuse)
			}
		}
	}
	if ip.Format == "FLAC" {
		for i, tr := range meta.Tracks {
			if flacMD5Broken(tr) {
				ip.FLACFix = append(ip.FLACFix, i)
			}
		}
	}
	logger.DebugContext(ctx, "transform: planned output", "path", meta.OriginalPath, "violations", len(ip.Violations), "missing", ip.Missing, "refusal", ip.Refusal)
	return ip
}

// missingRequired lists the required fields meta leaves empty, in tag-table order; --yes refuses to write while any remain.
func missingRequired(meta *metadata.Metadata) []string {
	var out []string
	first := func(v []string) string {
		if len(v) == 0 {
			return ""
		}
		return strings.TrimSpace(v[0])
	}
	if first(meta.Author) == "" {
		out = append(out, metadata.FieldAuthor)
	}
	if strings.TrimSpace(meta.Title) == "" {
		out = append(out, metadata.FieldTitle)
	}
	if meta.Year <= 0 {
		out = append(out, metadata.FieldYear)
	}
	if first(meta.Narrator) == "" {
		out = append(out, metadata.FieldNarrator)
	}
	if l := strings.ToLower(strings.TrimSpace(meta.Language)); l == "" || l == "und" {
		out = append(out, metadata.FieldLanguage)
	}
	if strings.TrimSpace(meta.ISBN) == "" && strings.TrimSpace(meta.ASIN) == "" {
		out = append(out, metadata.FieldISBN+"|"+metadata.FieldASIN)
	}
	if len(meta.CoverImage) == 0 {
		out = append(out, metadata.FieldCover)
	}
	return out
}

// missingHint maps a missing field to the flag that fills it.
func missingHint(field string) string {
	switch field {
	case metadata.FieldISBN + "|" + metadata.FieldASIN:
		return "--isbn or --asin"
	default:
		return "--" + field
	}
}

// plannedTagsFromTagwrite lists the write set exactly as core/tagwrite gives it to the engines (string hygiene,
// language codes, ISBN-13, numbering), plus the M4B covr/mdhd/chapters, embedded pictures when
// embed_cover_multifile is on, the extra_tags, and one "existing tags" row: what the merge does with the tags the
// first source file already has (kept, rewritten). Book-wide rows come from the first track; track/disc rows go per file.
func plannedTagsFromTagwrite(meta *metadata.Metadata, p *plan.Plan, opts transformOptions) ([]plannedTag, map[int][]plannedTag, error) {
	format := formatOfMeta(meta)
	f := tagwriteFormat(format)
	if f == "" {
		return nil, nil, nil
	}
	in := func(i int) tagwrite.Input {
		return tagwrite.Input{Meta: meta, Track: i, Extra: opts.ExtraTags.For(f)}
	}
	perFile := func(r tagwrite.Row) bool { return r.Field == tagwrite.FieldTrack || r.Field == tagwrite.FieldDisc }
	required := func(r tagwrite.Row, v string) bool {
		return r.Required == tagwrite.Required || (r.Required == tagwrite.IfSeries && v != "")
	}

	vals := tagwrite.Values(f, in(0))
	var tags []plannedTag
	for _, r := range tagwrite.Table(f) {
		if perFile(r) {
			continue
		}
		v := vals[r.Field]
		if v == "" && r.Required != tagwrite.Required {
			continue // an empty required row stays, so the plan shows it as missing
		}
		tags = append(tags, plannedTag{Field: r.Field, Key: r.Location, Value: v, Required: required(r, v)})
	}
	cover := coverSummary(meta)
	switch f {
	case tagwrite.M4B:
		tags = append(tags,
			plannedTag{Field: metadata.FieldCover, Key: "covr", Value: cover, Required: true},
			plannedTag{Field: metadata.FieldLanguage, Key: "mdhd", Value: tagwrite.MediaLanguage(meta), Required: true})
		if chs := meta.Tracks[0].Chapters; len(chs) > 0 && len(meta.Tracks) == 1 {
			kind := "QuickTime + Nero"
			if len(chs) > 255 {
				kind = "QuickTime only (> 255)"
			}
			tags = append(tags, plannedTag{Field: "chapters", Key: "chapters", Value: fmt.Sprintf("%d (%s)", len(chs), kind)})
		}
	case tagwrite.MP3:
		if opts.EmbedCoverMultifile && cover != "" {
			tags = append(tags, plannedTag{Field: metadata.FieldCover, Key: "APIC", Value: cover})
		}
	case tagwrite.FLAC:
		if opts.EmbedCoverMultifile && cover != "" {
			tags = append(tags, plannedTag{Field: metadata.FieldCover, Key: "PICTURE", Value: cover})
		}
	}
	extra, err := tagwrite.ParseExtra(f, opts.ExtraTags.For(f))
	if err != nil {
		return tags, nil, err
	}
	for _, kv := range extra {
		tags = append(tags, plannedTag{Field: "extra", Key: kv.Key, Value: kv.Value})
	}
	if row, ok := existingTagsRow(meta, f, in(0), opts.EmbedCoverMultifile); ok {
		tags = append(tags, row)
	}

	if p == nil {
		return tags, nil, nil
	}
	fileTags := map[int][]plannedTag{}
	for k, pf := range p.Files {
		v := tagwrite.Values(f, in(pf.Track))
		for _, r := range tagwrite.Table(f) {
			if !perFile(r) || v[r.Field] == "" {
				continue
			}
			val := v[r.Field]
			if f == tagwrite.FLAC { // TRACKNUMBER/TRACKTOTAL, DISCNUMBER/DISCTOTAL from n/total
				n, total, _ := strings.Cut(val, "/")
				if strings.HasSuffix(r.Location, "TOTAL") {
					val = total
				} else {
					val = n
				}
				if val == "" {
					continue
				}
			}
			fileTags[k] = append(fileTags[k], plannedTag{Field: r.Field, Key: r.Location, Value: val})
		}
	}
	if len(fileTags) == 0 {
		fileTags = nil
	}
	return tags, fileTags, nil
}

// coverSummary describes the cover a writer will store, "" when there is none.
func coverSummary(meta *metadata.Metadata) string {
	if len(meta.CoverImage) == 0 {
		return ""
	}
	mime := meta.CoverMIME
	if mime == "" {
		mime = "image"
	}
	return fmt.Sprintf("%s, %d bytes", mime, len(meta.CoverImage))
}

// displayPath is the path as JSON and messages show it: slash-separated on every OS.
func displayPath(p string) string { return filepath.ToSlash(p) }

// requiredFieldSet is the set of fields the edit form marks as required (the required tags plus ISBN/ASIN).
var requiredFieldSet = []string{
	metadata.FieldAuthor, metadata.FieldTitle, metadata.FieldYear, metadata.FieldNarrator,
	metadata.FieldLanguage, metadata.FieldISBN, metadata.FieldASIN, metadata.FieldCover,
}

// isRequiredField reports whether the edit form marks field as required.
func isRequiredField(field string) bool { return slices.Contains(requiredFieldSet, field) }

// existingTagDecisions reads path's tag items read-only and returns what the writer's merge does with each (kept,
// rewritten, replaced, removed); a seam so CLI tests need no real media.
var existingTagDecisions = func(path string, f tagwrite.Format, in tagwrite.Input, embedCover bool) ([]tagwrite.Decision, error) {
	tf, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tf.Close()
	switch f {
	case tagwrite.M4B:
		items, err := tf.MP4Items()
		if err != nil {
			return nil, err
		}
		atoms, err := tf.MP4ItemAtoms()
		if err != nil {
			return nil, err
		}
		return tagwrite.MergeM4B(in, nil, items, atoms).Decisions, nil
	case tagwrite.MP3:
		frames, err := tf.ID3v2Frames()
		if err != nil {
			return nil, err
		}
		return tagwrite.MergeMP3(in, nil, frames, embedCover).Decisions, nil
	case tagwrite.FLAC:
		fields, err := tf.XiphFields()
		if err != nil {
			return nil, err
		}
		return tagwrite.MergeFLAC(in, nil, fields).Decisions, nil
	}
	return nil, nil
}

// existingTagsRow is the plan's "existing tags" row for the first source file (the first part of a merge): transform keeps
// the tags already there and rewrites only conflicts. ok is false when the file cannot be read.
func existingTagsRow(meta *metadata.Metadata, f tagwrite.Format, in tagwrite.Input, embedCover bool) (plannedTag, bool) {
	if len(meta.Tracks) == 0 || meta.Tracks[0].Path == "" {
		return plannedTag{}, false
	}
	ds, err := existingTagDecisions(meta.Tracks[0].Path, f, in, embedCover)
	if err != nil {
		logger.Debug("transform: existing tags not read for the plan", "path", meta.Tracks[0].Path, "error", err)
		return plannedTag{}, false
	}
	v := tagwrite.Summarize(ds).String()
	if len(meta.Tracks) > 1 {
		v += " in " + filepath.Base(meta.Tracks[0].Path) + " (each file is merged the same way)"
	}
	return plannedTag{Field: "existing", Key: "existing tags", Value: v}, true
}

// existingTagsLine is the existing-tags summary for the text confirmation, "" when the plan has none.
func existingTagsLine(ip *itemPlan) string {
	for _, t := range ip.Tags {
		if t.Field == "existing" {
			return "Existing tags: " + t.Value + "\n"
		}
	}
	return ""
}
