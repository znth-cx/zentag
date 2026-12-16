package main

import (
	"encoding/json"
	"fmt"
	"io"
	"path/filepath"
	"strings"

	"github.com/znth-cx/zentag/core/ruleset"
	"github.com/znth-cx/zentag/core/writers"
)

// transformReportVersion is the --json schema version; bump on any incompatible change (consumers and the golden test key on it).
const transformReportVersion = 1

// Item statuses in the --json report.
const (
	statusPlanned = "planned" // --dry-run: nothing written
	statusWritten = "written" // output renamed into place
	statusAborted = "aborted" // the user declined; progress saved
	statusRefused = "refused" // a pre-write gate stopped it (Refusal, missing required fields, existing target)
	statusFailed  = "failed"  // gather, write or verify error
)

// transformReport is transform --json's document: one entry per input path, in argument order.
type transformReport struct {
	Version int          `json:"version"`
	DryRun  bool         `json:"dry_run"`
	Items   []itemReport `json:"items"`
}

// itemReport is one input's plan and outcome. Paths are slash-separated on every OS.
type itemReport struct {
	Input  string `json:"input"`
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
	// OutputDir is the item directory (output_dir/<Root>): planned for a dry run, final after a write.
	OutputDir string `json:"output_dir,omitempty"`
	// Trash is where --overwrite moved the previous item directory.
	Trash string `json:"trash,omitempty"`

	Plan            *planReport         `json:"plan,omitempty"`
	Tags            []plannedTag        `json:"tags,omitempty"`
	Normalise       []normaliseNote     `json:"normalise,omitempty"`
	MissingRequired []string            `json:"missing_required,omitempty"`
	Violations      []ruleset.Violation `json:"violations"`

	// Written is what the engines did per output file (after a write).
	Written []writtenFile `json:"written,omitempty"`
	// Check is the check report of the written output; nil when nothing was written.
	Check *[]ruleset.Violation `json:"check,omitempty"`
}

// writtenFile is one engine FileResult, paths relative to the item directory.
type writtenFile struct {
	Path      string   `json:"path"`
	Recipe    string   `json:"recipe,omitempty"`    // ffmpeg recipe before TagLib ("R-N", "R-C", "concat+R-N")
	Reasons   []string `json:"reasons,omitempty"`   // triggers behind the recipe
	Reencoded bool     `json:"reencoded,omitempty"` // FLAC re-encode
	Notes     []string `json:"notes,omitempty"`
	Warnings  []string `json:"warnings,omitempty"` // verification warnings (errors fail the write)
}

// writtenReport maps the engine result for the report; nil without a result.
func writtenReport(res *writers.Result) []writtenFile {
	if res == nil {
		return nil
	}
	var out []writtenFile
	for _, f := range res.Files {
		w := writtenFile{Path: filepath.Base(f.Path), Recipe: f.Recipe, Reasons: f.Reasons, Reencoded: f.Reencoded, Notes: f.Notes}
		for _, p := range f.Problems {
			w.Warnings = append(w.Warnings, p.String())
		}
		out = append(out, w)
	}
	return out
}

// writeWrittenNotes prints the engines' recipes, re-encodes, notes and warnings, one line each.
func writeWrittenNotes(w io.Writer, files []writtenFile) {
	for _, f := range files {
		if f.Recipe != "" {
			fmt.Fprintf(w, "  %s: remuxed with ffmpeg %s (%s)\n", f.Path, f.Recipe, strings.Join(f.Reasons, "; "))
		}
		if f.Reencoded {
			fmt.Fprintf(w, "  %s: re-encoded losslessly to repair the FLAC MD5\n", f.Path)
		}
		for _, n := range f.Notes {
			fmt.Fprintf(w, "  %s: %s\n", f.Path, n)
		}
		for _, p := range f.Warnings {
			fmt.Fprintf(w, "  %s: warning: %s\n", f.Path, p)
		}
	}
}

// planReport is core/plan.Plan plus what the writers will do with each file.
type planReport struct {
	Root          string           `json:"root"`
	Layout        string           `json:"layout"`
	Dirs          []string         `json:"dirs,omitempty"`
	Files         []planFileReport `json:"files"`
	CoverFile     string           `json:"cover_file,omitempty"` // loose cover relative to root (MP3/FLAC)
	CoverEmbedded bool             `json:"cover_embedded"`       // M4B covr (or embed_cover_multifile)
	Merge         bool             `json:"merge,omitempty"`      // sources are joined into the one file
	ChapterSource string           `json:"chapter_source,omitempty"`
	Chapters      []chapterReport  `json:"chapters,omitempty"` // single-file M4B only
}

type planFileReport struct {
	Path       string       `json:"path"`           // relative to root
	Sources    []string     `json:"sources"`        // input file(s); several with merge
	Tags       []plannedTag `json:"tags,omitempty"` // per-file numbering
	FixFLACMD5 bool         `json:"fix_flac_md5,omitempty"`
	Normalise  bool         `json:"normalise,omitempty"` // M4B: the R-N remux runs first
}

type chapterReport struct {
	Title   string `json:"title"`
	StartMs int64  `json:"start_ms"`
	EndMs   int64  `json:"end_ms"`
}

// newItemReport fills the plan part of an item's report; the caller sets Status/Error/OutputDir.
func newItemReport(input string, ip *itemPlan) itemReport {
	r := itemReport{Input: displayPath(input), Violations: []ruleset.Violation{}}
	if ip == nil {
		return r
	}
	r.Violations = ip.Violations
	r.MissingRequired = ip.Missing
	r.Tags = ip.Tags
	for _, n := range ip.Normalise {
		n.File = displayPath(n.File)
		r.Normalise = append(r.Normalise, n)
	}
	if ip.Plan == nil {
		return r
	}
	p := ip.Plan
	pr := &planReport{
		Root:          p.Root,
		Layout:        string(p.Layout),
		Dirs:          p.Dirs,
		CoverFile:     p.CoverFile,
		CoverEmbedded: len(ip.Meta.CoverImage) > 0 && (p.CoverFile == "" || ip.embedsCover()),
		Merge:         ip.Merge,
	}
	normalised := map[string]bool{}
	for _, n := range ip.Normalise {
		normalised[n.File] = n.Recipe != "" || len(n.Reasons) > 0
	}
	for i, f := range p.Files {
		fr := planFileReport{Path: f.RelPath, Tags: ip.FileTags[i]}
		if ip.Merge {
			for _, tr := range ip.Sources {
				fr.Sources = append(fr.Sources, displayPath(tr.Path))
				fr.Normalise = fr.Normalise || normalised[tr.Path]
			}
		} else {
			src := ip.Meta.Tracks[f.Track].Path
			fr.Sources = []string{displayPath(src)}
			fr.Normalise = normalised[src]
		}
		for _, k := range ip.FLACFix {
			fr.FixFLACMD5 = fr.FixFLACMD5 || (ip.ReencodeFLAC && k == f.Track)
		}
		pr.Files = append(pr.Files, fr)
	}
	if ip.Format == "M4B" && len(ip.Meta.Tracks) == 1 {
		tr := ip.Meta.Tracks[0]
		pr.ChapterSource = string(tr.ChapterSource)
		for _, ch := range tr.Chapters {
			pr.Chapters = append(pr.Chapters, chapterReport{Title: ch.Title, StartMs: ch.Start.Milliseconds(), EndMs: ch.End.Milliseconds()})
		}
	}
	r.Plan = pr
	return r
}

// embedsCover reports whether a multi-file item also embeds its cover (embed_cover_multifile).
func (ip *itemPlan) embedsCover() bool {
	for _, t := range ip.Tags {
		if t.Field == "cover" {
			return true
		}
	}
	return false
}

// writeJSONReport prints the --json document.
func writeJSONReport(w io.Writer, rep *transformReport) error {
	data, err := json.MarshalIndent(rep, "", "  ")
	if err != nil {
		return fmt.Errorf("transform: marshal report: %w", err)
	}
	_, err = fmt.Fprintln(w, string(data))
	return err
}

// descriptionPreview caps long tag values in the text plan.
const descriptionPreview = 72

// writePlanText prints the human-readable dry-run plan of one item.
func writePlanText(w io.Writer, outputDir string, r itemReport) error {
	var b strings.Builder
	fmt.Fprintf(&b, "Plan for %s\n", r.Input)
	if r.Plan == nil {
		fmt.Fprintf(&b, "  Layout:   cannot be planned: %s\n", r.Error)
	} else {
		p := r.Plan
		fmt.Fprintf(&b, "  Output:   %s\n", displayPath(filepath.Join(outputDir, p.Root)))
		layout := p.Layout
		if p.Merge {
			layout += " (merged from split parts)"
		}
		fmt.Fprintf(&b, "  Layout:   %s\n", layout)
		b.WriteString("  Files:\n")
		for _, f := range p.Files {
			fmt.Fprintf(&b, "    %s  <-  %s", f.Path, strings.Join(baseNames(f.Sources), " + "))
			var notes []string
			if f.Normalise {
				notes = append(notes, "normalise remux")
			}
			if f.FixFLACMD5 {
				notes = append(notes, "re-encode for MD5")
			}
			for _, t := range f.Tags {
				notes = append(notes, t.Key+"="+t.Value)
			}
			if len(notes) > 0 {
				fmt.Fprintf(&b, "  [%s]", strings.Join(notes, ", "))
			}
			b.WriteByte('\n')
		}
		switch {
		case p.CoverFile != "" && p.CoverEmbedded:
			fmt.Fprintf(&b, "  Cover:    %s (also embedded)\n", p.CoverFile)
		case p.CoverFile != "":
			fmt.Fprintf(&b, "  Cover:    %s\n", p.CoverFile)
		case p.CoverEmbedded:
			b.WriteString("  Cover:    embedded\n")
		default:
			b.WriteString("  Cover:    none\n")
		}
		if len(p.Chapters) > 0 {
			src := p.ChapterSource
			if src == "" {
				src = "file"
			}
			fmt.Fprintf(&b, "  Chapters: %d (from %s)\n", len(p.Chapters), src)
		}
	}
	for _, n := range r.Normalise {
		switch {
		case n.Error != "":
			fmt.Fprintf(&b, "  Preflight %s: %s\n", filepath.Base(n.File), n.Error)
		case len(n.Reasons) > 0:
			fmt.Fprintf(&b, "  Normalise %s: %s\n", filepath.Base(n.File), strings.Join(n.Reasons, "; "))
		case n.Recipe != "":
			fmt.Fprintf(&b, "  Remux %s: ffmpeg %s (m4b_chapter_writer)\n", filepath.Base(n.File), n.Recipe)
		}
		if len(n.Deferred) > 0 {
			fmt.Fprintf(&b, "  TagLib fixes %s in place: %s\n", filepath.Base(n.File), strings.Join(n.Deferred, "; "))
		}
	}
	if len(r.Tags) > 0 {
		b.WriteString("  Tags:\n")
		width := 0
		for _, t := range r.Tags {
			width = max(width, len([]rune(t.Key)))
		}
		for _, t := range r.Tags {
			v := strings.ReplaceAll(t.Value, "\n", " ⏎ ")
			if len([]rune(v)) > descriptionPreview {
				v = string([]rune(v)[:descriptionPreview-1]) + "…"
			}
			req := ""
			if t.Required {
				req = "  (required)"
				if t.Value == "" {
					v = "<missing>"
				}
			}
			fmt.Fprintf(&b, "    %-*s  %s%s\n", width, t.Key, v, req)
		}
	}
	if len(r.MissingRequired) > 0 {
		var hints []string
		for _, f := range r.MissingRequired {
			hints = append(hints, fmt.Sprintf("%s (%s)", f, missingHint(f)))
		}
		fmt.Fprintf(&b, "  Missing required: %s\n", strings.Join(hints, ", "))
	}
	if r.Error != "" && r.Plan != nil {
		fmt.Fprintf(&b, "  Refused:  %s\n", r.Error)
	}
	report, err := formatReport(r.Violations, false)
	if err != nil {
		return err
	}
	b.WriteString("  Planned-output violations:\n")
	for _, line := range strings.Split(strings.TrimRight(report, "\n"), "\n") {
		b.WriteString("    " + line + "\n")
	}
	_, err = io.WriteString(w, b.String())
	return err
}

func baseNames(paths []string) []string {
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = filepath.Base(filepath.FromSlash(p))
	}
	return out
}
