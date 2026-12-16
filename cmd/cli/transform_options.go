package main

import (
	"errors"

	"github.com/spf13/cobra"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/config"
)

// transformOptions is every transform switch in one value, so the per-item pipeline and the engine
// options are built from one place instead of re-reading cobra flags. Config-derived fields are resolved here too.
type transformOptions struct {
	Yes    bool // accept recommended values without prompting; still fails on unresolved required fields
	DryRun bool // print the planned output and its violations, write nothing (not even a session)
	JSON   bool // machine-readable plan/result on stdout

	Merge            bool // join split M4B/M4A parts into one M4B
	FixFLACMD5       bool // re-encode FLAC losslessly to repair a missing/bad STREAMINFO MD5
	AudnexusChapters bool // use audnexus chapters when the runtime fits within tolerance
	TonePart         bool // fill an empty series part from tone's PART tag
	Overwrite        bool // replace an existing item directory (old one goes to .zentag-trash-<ts>)
	ForceRemux       bool // allow the ffmpeg normalise remux on Dolby audio (it can drop the Atmos flag from dec3)
	KeepFailed       bool // keep the staging copy when verification fails
	Refresh          bool // ignore cached audnexus responses
	Deep             bool // decode-level verification (also on with config verify_deep)
	Clean            bool // discard this item's saved session first

	Region  string // audnexus region; "" = us
	Offline bool   // config offline / ZENTAG_OFFLINE: no audnexus or cover-URL lookups

	ChapterWriter       string             // config m4b_chapter_writer
	EmbedCoverMultifile bool               // config embed_cover_multifile
	ExtraTags           tagwrite.ExtraTags // config extra_tags
}

// writerOptions is the engine view of the options.
func (o transformOptions) writerOptions() writers.Options {
	return writers.Options{
		ChapterWriter:       o.ChapterWriter,
		EmbedCoverMultifile: o.EmbedCoverMultifile,
		ExtraTags:           o.ExtraTags,
		ForceRemux:          o.ForceRemux,
		FixFLACMD5:          o.FixFLACMD5,
		KeepFailed:          o.KeepFailed,
		Deep:                o.Deep,
	}
}

// extraTagsFromConfig maps config extra_tags (format -> entries) onto the engines' struct.
func extraTagsFromConfig(c *config.Config) tagwrite.ExtraTags {
	if c == nil {
		return tagwrite.ExtraTags{}
	}
	return tagwrite.ExtraTags{M4B: c.ExtraTags["m4b"], MP3: c.ExtraTags["mp3"], FLAC: c.ExtraTags["flac"]}
}

// errJSONNeedsUnattended: --json output would interleave with text prompts on a non-terminal stdin.
var errJSONNeedsUnattended = errors.New("--json needs --yes or --dry-run when not run in a terminal")

// optionsFromFlags reads transform's flags and the loaded config.
func optionsFromFlags(cmd *cobra.Command) (transformOptions, error) {
	f := cmd.Flags()
	b := func(name string) bool { v, _ := f.GetBool(name); return v }
	o := transformOptions{
		Yes:              b("yes"),
		DryRun:           b("dry-run"),
		JSON:             b("json"),
		Merge:            b("merge"),
		FixFLACMD5:       b("fix-flac-md5"),
		AudnexusChapters: b("audnexus-chapters"),
		TonePart:         b("tone-part"),
		Overwrite:        b("overwrite"),
		ForceRemux:       b("force-remux"),
		KeepFailed:       b("keep-failed"),
		Refresh:          b("refresh"),
		Deep:             b("deep"),
		Clean:            cleanFlag,
	}
	o.Region, _ = f.GetString("region")
	if cfg != nil {
		o.Offline = cfg.IsOffline()
		o.Deep = o.Deep || cfg.VerifyDeep
		o.ChapterWriter = cfg.M4BChapterWriter
		o.EmbedCoverMultifile = cfg.EmbedCoverMultifile
		o.ExtraTags = extraTagsFromConfig(cfg)
	}
	if o.ChapterWriter == "" {
		o.ChapterWriter = config.DefaultM4BChapterWriter
	}
	if o.JSON && !o.Yes && !o.DryRun && !isInteractive(cmd) {
		return o, errJSONNeedsUnattended
	}
	return o, nil
}

// interactive reports whether this run drives the TUI: a terminal, and neither --yes nor --dry-run.
func (o transformOptions) interactive(cmd *cobra.Command) bool {
	return !o.Yes && !o.DryRun && isInteractive(cmd)
}

// unattended reports whether prompts are skipped and recommended values taken (--yes, or a dry run's preview).
func (o transformOptions) unattended() bool { return o.Yes || o.DryRun }
