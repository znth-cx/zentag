package audnexus

import (
	"context"
	"log/slog"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/znth-cx/zentag/core/adscrub"
	"github.com/znth-cx/zentag/core/lang"
	"github.com/znth-cx/zentag/core/metadata"
)

type person struct {
	Name string `json:"name"`
}

// genre: Type ("genre"/"tag") folded into Metadata.Genre, distinction dropped.
type genre struct {
	Name string `json:"name"`
	Type string `json:"type"`
}

type series struct {
	Name     string `json:"name"`
	Position string `json:"position"`
}

// book mirrors the openapi Book schema (audnexus_openapi.json), fields zentag uses only.
type book struct {
	ASIN             string   `json:"asin"`
	Authors          []person `json:"authors"`
	Description      string   `json:"description"` // short plain blurb, often cut off with "..."
	FormatType       string   `json:"formatType"`
	Genres           []genre  `json:"genres"`
	Image            string   `json:"image"`
	ISBN             string   `json:"isbn"`
	Language         string   `json:"language"`
	LiteratureType   string   `json:"literatureType"`
	Narrators        []person `json:"narrators"`
	PublisherName    string   `json:"publisherName"`
	Region           string   `json:"region"`
	ReleaseDate      string   `json:"releaseDate"`
	RuntimeLengthMin float64  `json:"runtimeLengthMin"`
	SeriesPrimary    *series  `json:"seriesPrimary"`
	SeriesSecondary  *series  `json:"seriesSecondary"`
	Subtitle         string   `json:"subtitle"`
	Summary          string   `json:"summary"` // full HTML synopsis
	Title            string   `json:"title"`
}

// toMetadata: bad language/date logged and left zero, not fatal. Reports what audnexus returned,
// except the description (HTML-free and ad-scrubbed) and series parts (normalised).
func (b book) toMetadata(ctx context.Context) *metadata.Metadata {
	_, desc, _ := b.description()
	m := &metadata.Metadata{
		MetadataOrigin: metadata.OriginAudnexus,
		Title:          b.Title,
		Subtitle:       b.Subtitle,
		Description:    desc,
		ISBN:           b.ISBN,
		ASIN:           b.ASIN,
		Edition:        b.editionSuggestion(),
	}

	for _, a := range b.Authors {
		m.Author = append(m.Author, a.Name)
	}
	for _, n := range b.Narrators {
		m.Narrator = append(m.Narrator, n.Name)
	}
	if b.PublisherName != "" {
		m.Publisher = []string{b.PublisherName}
	}
	for _, g := range b.Genres {
		m.Genre = append(m.Genre, g.Name)
	}
	for _, s := range []*series{b.SeriesPrimary, b.SeriesSecondary} {
		if s != nil && strings.TrimSpace(s.Name) != "" {
			m.Series = append(m.Series, metadata.SeriesEntry{Name: strings.TrimSpace(s.Name), Part: NormalizeSeriesPosition(s.Position)})
		}
	}

	if code, ok := lang.CodeForName(b.Language); ok {
		m.Language = code
	} else if b.Language != "" {
		slog.WarnContext(ctx, "audnexus: unrecognized language name", "language", b.Language)
	}

	if t, ok := b.releaseDate(); ok {
		m.Year = t.Year()
	} else if b.ReleaseDate != "" {
		slog.WarnContext(ctx, "audnexus: unparseable release date", "releaseDate", b.ReleaseDate)
	}

	return m
}

// description converts summary (or, when empty, the plain blurb) to text and scrubs ads.
func (b book) description() (plain, clean string, removed []adscrub.Span) {
	src := b.Summary
	if strings.TrimSpace(src) == "" {
		src = b.Description
	}
	return adscrub.CleanDescription(src)
}

// releaseDate parses releaseDate (RFC 3339, or a bare YYYY-MM-DD as a fallback).
func (b book) releaseDate() (time.Time, bool) {
	if t, err := time.Parse(time.RFC3339, b.ReleaseDate); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02", b.ReleaseDate); err == nil {
		return t, true
	}
	return time.Time{}, false
}

// editionMarkers map words in title, subtitle or series name to RULES §3 Edition tokens.
var (
	graphicAudioMarker = regexp.MustCompile(`(?i)\bgraphic\s*audio\b`)
	fullCastMarker     = regexp.MustCompile(`(?i)\b(?:full[\s-]cast|dramati[sz]ed(?:\s+adaptation)?|dramati[sz]ation)\b`)
)

// editionSuggestion maps formatType (and GraphicAudio / full-cast hints) to an Edition token.
// formatType "abridged" wins, since it is audnexus's own field. literatureType (fiction/nonfiction)
// does not map to an edition and is only exposed on Result.
func (b book) editionSuggestion() string {
	if strings.EqualFold(strings.TrimSpace(b.FormatType), "abridged") {
		return "Abridged"
	}
	if graphicAudioMarker.MatchString(b.PublisherName) {
		return "GraphicAudio"
	}
	hints := b.Title + " " + b.Subtitle
	for _, s := range []*series{b.SeriesPrimary, b.SeriesSecondary} {
		if s != nil {
			hints += " " + s.Name
		}
	}
	if fullCastMarker.MatchString(hints) {
		return "Full-Cast"
	}
	return ""
}

var (
	seriesLabel   = regexp.MustCompile(`(?i)^(?:book|bk\.?|volume|vol\.?|part|pt\.?|no\.?|number|nr\.?|episode|ep\.?|band|bd\.?|teil|folge|tome|tomo|libro|livre|deel|#)\s*`)
	seriesNumber  = regexp.MustCompile(`^(\d+(?:\.\d+)?)(?:\s*[-–]\s*(\d+(?:\.\d+)?))?`)
	seriesNumbers = map[string]string{
		"one": "1", "two": "2", "three": "3", "four": "4", "five": "5", "six": "6", "seven": "7",
		"eight": "8", "nine": "9", "ten": "10", "eleven": "11", "twelve": "12",
	}
)

// NormalizeSeriesPosition turns audnexus positions into a bare part: "Book 1" → "1",
// "Vol. 2.5" → "2.5", "01" → "1", "1-3" → "1-3", "4, Dramatized Adaptation" → "4", "Book Two" → "2".
// A position without a number is returned trimmed.
func NormalizeSeriesPosition(pos string) string {
	s := strings.TrimSpace(pos)
	rest := strings.TrimSpace(seriesLabel.ReplaceAllString(s, ""))
	if m := seriesNumber.FindStringSubmatch(rest); m != nil {
		out := trimLeadingZeros(m[1])
		if m[2] != "" {
			out += "-" + trimLeadingZeros(m[2])
		}
		return out
	}
	if words := strings.Fields(rest); len(words) > 0 {
		if n, ok := seriesNumbers[strings.ToLower(strings.Trim(words[0], ",.;:"))]; ok {
			return n
		}
	}
	return s
}

// trimLeadingZeros: "01" → "1", "0.5" stays, "00" → "0".
func trimLeadingZeros(n string) string {
	intPart, frac, hasFrac := strings.Cut(n, ".")
	if v, err := strconv.Atoi(intPart); err == nil {
		intPart = strconv.Itoa(v)
	}
	if hasFrac {
		return intPart + "." + frac
	}
	return intPart
}
