package main

import (
	"regexp"
	"slices"
	"strings"

	"github.com/znth-cx/zentag/core/adscrub"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
)

// suggestion is one change transform applied to freshly gathered metadata (titles, comma-joined names, tone's PART); the
// TUI shows the original so the user can revert it.
type suggestion struct {
	Field string // metadata.FieldTitle, FieldSubtitle, FieldAuthor, FieldNarrator or FieldSeriesPart
	From  string
	To    string
	Why   string
}

// partMarker is a GraphicAudio-style "(1 of 5)" part suffix, which stays on the title.
var partMarker = regexp.MustCompile(`\s*\(\s*\d+\s+of\s+\d+\s*\)\s*$`)

// subtitleTrim are the separators left between a title and a stripped subtitle.
const subtitleTrim = ":-–— \t"

// suggestTitle fixes title/subtitle: strip a known subtitle the title ends with, else split "Title: Subtitle" when
// no subtitle is known, then APA title case (RULES §3). A "(1 of 5)" part marker is set aside first and put back on the title.
func suggestTitle(title, subtitle, language string) (newTitle, newSubtitle string) {
	title, subtitle = strings.TrimSpace(title), strings.TrimSpace(subtitle)
	if title == "" {
		return title, subtitle
	}
	marker := ""
	if loc := partMarker.FindStringIndex(title); loc != nil && loc[0] > 0 {
		marker = strings.TrimSpace(title[loc[0]:])
		title = strings.TrimSpace(title[:loc[0]])
	}

	lt, ls := strings.ToLower(title), strings.ToLower(subtitle)
	switch {
	case subtitle != "" && lt != ls && strings.HasSuffix(lt, ls):
		if stripped := strings.TrimRight(title[:len(title)-len(subtitle)], subtitleTrim); stripped != "" {
			title = stripped
		}
	case subtitle == "":
		if i := strings.Index(title, ": "); i > 0 && strings.TrimSpace(title[i+2:]) != "" {
			subtitle = naming.TitleCase(strings.TrimSpace(title[i+2:]), language)
			title = strings.TrimRight(title[:i], subtitleTrim)
		}
	}

	title = naming.TitleCase(title, language)
	if marker != "" {
		title += " " + marker
	}
	return title, subtitle
}

// applySuggestions rewrites meta's title/subtitle (suggestTitle) and returns what changed (nil when nothing did).
func applySuggestions(meta *metadata.Metadata) []suggestion {
	title, subtitle := suggestTitle(meta.Title, meta.Subtitle, meta.Language)
	var out []suggestion
	if title != meta.Title {
		why := "APA title case (RULES §3)"
		if !strings.EqualFold(title, meta.Title) {
			why = "subtitle removed from the title (RULES §3/§4), APA title case"
		}
		out = append(out, suggestion{Field: metadata.FieldTitle, From: meta.Title, To: title, Why: why})
		meta.Title = title
	}
	if subtitle != meta.Subtitle {
		out = append(out, suggestion{Field: metadata.FieldSubtitle, From: meta.Subtitle, To: subtitle, Why: "split from the title"})
		meta.Subtitle = subtitle
	}
	for _, f := range []struct {
		field string
		vals  *[]string
	}{{metadata.FieldAuthor, &meta.Author}, {metadata.FieldNarrator, &meta.Narrator}} {
		if split := splitNames(*f.vals); !slices.Equal(split, *f.vals) {
			out = append(out, suggestion{Field: f.field, From: joinCSV(*f.vals), To: joinCSV(split),
				Why: `a comma separates names; write "\," for a comma inside a name`})
			*f.vals = split
		}
	}
	// Genres too: RULES §4 stores them ';'-separated, so "Military, Space Opera" in one
	// tag value becomes two genres.
	if split := splitList(meta.Genre); !slices.Equal(split, meta.Genre) {
		out = append(out, suggestion{Field: metadata.FieldGenre, From: joinCSV(meta.Genre), To: joinCSV(split),
			Why: `a comma separates genres (written ';'-separated, RULES §4); write "\," for a comma inside a genre`})
		meta.Genre = split
	}
	return out
}

// splitList splits comma-joined values into one value each, dropping blanks.
func splitList(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, p := range strings.Split(v, ",") {
			if p = strings.TrimSpace(p); p != "" {
				out = append(out, p)
			}
		}
	}
	return out
}

// tonePartSuggestion offers tone's PART tag for an empty series part. With apply it fills the part
// and returns the suggestion (the editor shows it, so the user can clear it); otherwise it only returns the value found.
func tonePartSuggestion(meta *metadata.Metadata, apply bool) (*suggestion, string) {
	if len(meta.Series) != 1 || meta.Series[0].Name == "" || meta.Series[0].Part != "" {
		return nil, ""
	}
	part := metadata.TonePart(meta.FileTags)
	if part == "" || !apply {
		return nil, part
	}
	meta.Series[0].Part = part
	return &suggestion{Field: metadata.FieldSeriesPart, To: part, Why: "from tone's PART tag"}, part
}

// nameSuffix is a generational or academic suffix that belongs to the name before its comma ("King, Jr.").
var nameSuffix = regexp.MustCompile(`(?i)^(jr|sr|[ivx]+|ph\.?\s?d|m\.?d|esq)\.?$`)

// splitNames splits comma-joined names (a tag holding "Christopher Hopper, J.N. Chaney") into one value per name, keeping a
// suffix such as "Jr." with its name (a comma separates names; "\," escapes one in a name).
func splitNames(vals []string) []string {
	var out []string
	for _, v := range vals {
		for _, p := range strings.Split(v, ",") {
			p = strings.TrimSpace(p)
			switch {
			case p == "":
			case len(out) > 0 && nameSuffix.MatchString(p) && strings.Contains(v, out[len(out)-1]):
				out[len(out)-1] += ", " + p
			default:
				out = append(out, p)
			}
		}
	}
	return out
}

// scrubAds cleans everything transform writes, whatever the source: the description becomes plain text (HTML
// stripped, entities decoded) without ad spans, and the other free-text fields lose their ad spans (an all-ad value is
// dropped). Audnexus descriptions are already clean; file tags ("Ripped by X" in COMM/desc) are not. The removed spans
// feed the TUI diff.
func scrubAds(meta *metadata.Metadata) []adscrub.Span {
	var removed []adscrub.Span
	if strings.TrimSpace(meta.Description) != "" {
		_, clean, spans := adscrub.CleanDescription(meta.Description)
		meta.Description = clean
		removed = append(removed, spans...)
	}
	one := func(v string) string {
		clean, spans := adscrub.Scrub(v)
		if len(spans) == 0 {
			return v
		}
		removed = append(removed, spans...)
		return strings.TrimSpace(clean)
	}
	list := func(vs []string) []string {
		var out []string
		for _, v := range vs {
			if c := one(v); c != "" {
				out = append(out, c)
			}
		}
		return out
	}
	meta.Subtitle = one(meta.Subtitle)
	meta.Edition = one(meta.Edition)
	meta.Publisher = list(meta.Publisher)
	meta.Genre = list(meta.Genre)
	return removed
}
