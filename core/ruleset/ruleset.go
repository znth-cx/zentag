// Package ruleset validates metadata.Metadata against RULES.md, returns severity-tagged violations.
package ruleset

import (
	"context"
	"log/slog"

	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
	"github.com/znth-cx/zentag/core/tagwrite"
)

// Severity is RULES.md §6's classification for a violation.
type Severity string

const (
	SeverityTrumpable  Severity = "trumpable"  // fixable via re-tag/re-upload
	SeverityUpgradable Severity = "upgradable" // needs better source, not just tag fix
	SeverityProhibited Severity = "prohibited" // not fixable, not allowed
	// SeverityWarn: advisory finding, not a RULES.md §6 category.
	SeverityWarn Severity = "warn"
)

// Violation is one RULES.md rule failure found in a Metadata object. JSON keeps the v1 keys (Rule, Severity, Message) and adds Field, Fixable, Hint.
type Violation struct {
	Rule     string // short machine-friendly identifier, e.g. "primary_keys", "banned_content"; see RuleIDs
	Severity Severity
	Message  string
	Field    string `json:",omitempty"` // metadata.Field* key the violation is about, when it concerns one field
	Fixable  bool   // zentag transform fixes it automatically
	Hint     string `json:",omitempty"` // what the user can do about it
}

// Rule ids. Stable strings: JSON consumers match on them.
const (
	RulePrimaryKeys        = "primary_keys"
	RuleISBNPrefer13       = "isbn_prefer_13"
	RuleISBNEdition        = "isbn_edition"
	RuleNaming             = "naming"
	RuleTitleCase          = "title_case"
	RuleTitleHasSubtitle   = "title_has_subtitle"
	RulePrimaryOnly        = "primary_only"
	RuleLanguage           = "language"
	RuleYear               = "year"
	RuleSource             = "source"
	RuleEdition            = "edition"
	RuleCodecToken         = "codec_token"
	RulePartNumberPadding  = "part_number_padding"
	RuleChapterName        = "chapter_name"
	RuleDiscNaming         = "disc_naming"
	RuleRequiredTags       = "required_tags"
	RuleTagVisibility      = "tag_visibility"
	RuleTagLocation        = "tag_location"
	RuleTagSeparatorFormat = "tag_separator_format"
	RuleMultiValueAtoms    = "multi_value_atoms"
	RuleLegacyTags         = "legacy_tags"
	RuleCover              = "cover"
	RuleCoverSize          = "cover_size"
	RuleCoverPlacement     = "cover_placement"
	RuleCoverCount         = "cover_count"
	RuleCoverQuality       = "cover_quality"
	RuleChapters           = "chapters"
	RuleChaptersQTMissing  = "chapters_qt_missing"
	RuleChaptersInvalid    = "chapters_invalid"
	RuleAudnexusChapters   = "audnexus_chapters"
	RuleM4BSplitFile       = "m4b_split_file"
	RuleNotInDirectory     = "not_in_directory"
	RuleExtraFiles         = "extra_files"
	RuleFLACMD5            = "flac_md5"
	RuleBitrate            = "bitrate"
	RuleLossyContainer     = "lossy_container"
	RuleLossyTranscode     = "lossy_transcode"
	RuleMixedFormat        = "mixed_format"
	RuleAtmosSlot          = "atmos_slot"
	RuleDolbyNotAtmos      = "dolby_not_atmos"
	RuleBannedContent      = "banned_content"
	RulePublicDomain       = "public_domain"
	// RuleFormatSpecificTags is the per-format required-tag report, kept for JSON consumers.
	RuleFormatSpecificTags = "format_specific_tags"
)

// ruleSpec is one rule's static facts: fixable means transform fixes it automatically.
type ruleSpec struct {
	id      string
	fixable bool
}

// ruleTable lists every rule in report display order.
var ruleTable = []ruleSpec{
	{RulePrimaryKeys, false},
	{RuleISBNPrefer13, true},
	{RuleISBNEdition, false},
	{RuleNaming, true},
	{RuleTitleCase, true},
	{RuleTitleHasSubtitle, false},
	{RulePrimaryOnly, true},
	{RuleLanguage, true},
	{RuleYear, false},
	{RuleSource, true},
	{RuleEdition, false},
	{RuleCodecToken, true},
	{RulePartNumberPadding, true},
	{RuleChapterName, true},
	{RuleDiscNaming, false}, // disc releases are out of zentag's scope: transform refuses them
	{RuleRequiredTags, true},
	{RuleFormatSpecificTags, true},
	{RuleTagVisibility, true},
	{RuleTagLocation, true},
	{RuleTagSeparatorFormat, true},
	{RuleMultiValueAtoms, true},
	{RuleLegacyTags, false}, // transform keeps them, rewriting only a conflicting value
	{RuleCover, true},
	{RuleCoverSize, true},
	{RuleCoverPlacement, true},
	{RuleCoverCount, true},
	{RuleCoverQuality, false},
	{RuleChapters, false},
	{RuleChaptersQTMissing, true},
	{RuleChaptersInvalid, true},
	{RuleAudnexusChapters, false},
	{RuleM4BSplitFile, true},
	{RuleNotInDirectory, true},
	{RuleExtraFiles, true},
	{RuleFLACMD5, true},
	{RuleBitrate, false},
	{RuleLossyContainer, false},
	{RuleLossyTranscode, false},
	{RuleMixedFormat, false},
	{RuleAtmosSlot, false},
	{RuleDolbyNotAtmos, false}, // only DD+/TrueHD Atmos is allowed (RULES §5); the audio cannot be fixed by re-tagging
	{RuleBannedContent, false},
	{RulePublicDomain, false},
}

// RuleIDs lists every rule id the ruleset can emit, in report display order.
var RuleIDs = func() []string {
	ids := make([]string, len(ruleTable))
	for i, r := range ruleTable {
		ids[i] = r.id
	}
	return ids
}()

var fixableRules = func() map[string]bool {
	m := make(map[string]bool, len(ruleTable))
	for _, r := range ruleTable {
		m[r.id] = r.fixable
	}
	return m
}()

// IsFixable reports the default fixability for a rule id.
func IsFixable(rule string) bool { return fixableRules[rule] }

// newViolation builds a Violation with the rule's default Fixable.
func newViolation(rule string, sev Severity, msg string) Violation {
	return Violation{Rule: rule, Severity: sev, Message: msg, Fixable: fixableRules[rule]}
}

func (v Violation) withField(f string) Violation { v.Field = f; return v }

func (v Violation) withHint(h string) Violation { v.Hint = h; return v }

func (v Violation) withFixable(f bool) Violation { v.Fixable = f; return v }

// metadataChecks are the rules that depend only on metadata (no file system, no planned names); shared by Validate and ValidatePlan.
func metadataChecks(ctx context.Context, meta *metadata.Metadata) []Violation {
	var violations []Violation
	violations = append(violations, CheckPrimaryKeys(meta)...)
	violations = append(violations, CheckRequiredTags(meta)...)
	violations = append(violations, CheckLanguage(meta)...)
	violations = append(violations, CheckYear(meta)...)
	violations = append(violations, CheckTitle(meta)...)
	violations = append(violations, CheckPrimaryOnly(meta)...)
	violations = append(violations, CheckEdition(meta)...)
	violations = append(violations, CheckCover(ctx, meta)...)
	violations = append(violations, CheckChapters(meta)...)
	violations = append(violations, CheckChaptersInvalid(meta)...)
	violations = append(violations, CheckAudnexusChapters(meta)...)
	violations = append(violations, CheckBannedContent(meta)...)
	violations = append(violations, CheckPublicDomain(meta)...)
	violations = append(violations, CheckSource(meta)...)
	violations = append(violations, CheckFormatSpecificTags(meta)...)
	violations = append(violations, CheckBitrate(meta)...)
	violations = append(violations, CheckLossyContainer(meta)...)
	violations = append(violations, CheckLossyTranscode(meta)...)
	violations = append(violations, CheckMixedFormat(meta)...)
	violations = append(violations, CheckAtmosSlot(meta)...)
	violations = append(violations, CheckDolbyAtmos(meta)...)
	return violations
}

// Validate runs meta (as read from existing files) through every rule check, returns all violations (nil if none).
func Validate(ctx context.Context, meta *metadata.Metadata) []Violation {
	slog.DebugContext(ctx, "ruleset: validating metadata", "path", meta.OriginalPath)

	violations := metadataChecks(ctx, meta)
	violations = append(violations, CheckNaming(ctx, meta)...)
	violations = append(violations, CheckCoverPlacement(ctx, meta)...)
	violations = append(violations, CheckChaptersQT(meta)...)
	violations = append(violations, CheckM4BSingleFile(meta)...)
	violations = append(violations, CheckExtraFiles(ctx, meta)...)
	violations = append(violations, CheckFLACMD5Info(meta)...)
	violations = append(violations, CheckTagSeparators(meta)...)
	violations = append(violations, CheckMultiValueAtoms(meta)...)
	violations = append(violations, CheckTagLocation(meta)...)
	violations = append(violations, CheckTagVisibility(meta)...)
	violations = append(violations, CheckLegacyTags(meta)...)
	violations = append(violations, CheckCoverCount(meta)...)

	slog.DebugContext(ctx, "ruleset: validation complete", "path", meta.OriginalPath, "violations", len(violations))
	return violations
}

// ValidateWithMediaInfo runs Validate plus CheckFLACMD5 (needs a mediainfo probe for tracks whose STREAMINFO MD5 the reader did not supply).
// Delegates to Validate so the check list can't drift between the two.
func ValidateWithMediaInfo(ctx context.Context, meta *metadata.Metadata, mi *mediainfo.Wrapper) []Violation {
	violations := Validate(ctx, meta)
	violations = append(violations, CheckFLACMD5(ctx, meta, mi)...)
	return violations
}

// ValidatePlan validates the *planned* output of transform before anything is written: metadata rules plus naming rules on the planned names.
// transform keeps the input's tag items and rewrites only conflicts, so the planned output carries meta.FileTags minus the
// items at keys zentag writes (those get the planned values): the legacy_tags rule sees those kept items.
// File-system rules (extra files, loose covers, bare single file) and the provenance/raw-value rules (tag_location,
// tag_visibility, separators, multi-value atoms, FLAC MD5) are skipped: the planned values go to the RULES locations of a fresh
// directory, so they cannot apply.
func ValidatePlan(ctx context.Context, meta *metadata.Metadata, p *plan.Plan) []Violation {
	slog.DebugContext(ctx, "ruleset: validating plan", "path", meta.OriginalPath)
	planned := plannedOutput(meta)
	violations := metadataChecks(ctx, planned)
	violations = append(violations, CheckLegacyTags(planned)...)
	violations = append(violations, CheckPlanNaming(ctx, meta, p)...)
	slog.DebugContext(ctx, "ruleset: plan validation complete", "path", meta.OriginalPath, "violations", len(violations))
	return violations
}

// plannedOutput is meta as transform's output will read: the same field values, and of the input's tag items only those
// at keys zentag does not write (kept, or rewritten at their own key). Provenance describes the input, so it is dropped.
func plannedOutput(meta *metadata.Metadata) *metadata.Metadata {
	out := *meta
	out.Provenance = nil
	if meta.FileTags == nil {
		return &out
	}
	f := tagwriteFormat(formatOf(meta))
	out.FileTags = []metadata.TagItem{}
	for _, it := range meta.FileTags {
		if f == "" || !tagwrite.IsWrittenKey(f, it.Key, nil) {
			out.FileTags = append(out.FileTags, it)
		}
	}
	return &out
}

// tagwriteFormat maps a formatOf token onto core/tagwrite's format ("" when unknown).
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
