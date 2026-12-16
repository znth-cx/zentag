package adscrub

import (
	"sort"
	"strings"
	"unicode/utf8"
)

// Span is text Scrub removed, as byte offsets into Scrub's input, so the TUI can show a diff.
type Span struct {
	Start, End int
	Text       string
	Pattern    string // Pattern.ID
	Kind       Kind
}

// Match is one ad hit in a tag value, for the advertisement rule.
type Match struct {
	Field   string
	Pattern string // Pattern.ID
	Kind    Kind
	Text    string // the sentence or tag that would be removed
}

// ExemptKey is the zentag version tag. It records which zentag wrote the file and is never an ad.
const ExemptKey = "ZENTAG"

// IsExempt reports whether field is the ZENTAG version tag in any of its spellings: M4B
// "----:com.apple.iTunes:ZENTAG", MP3 "TXXX:ZENTAG", FLAC "ZENTAG" (any case), and the
// MediaInfo key "General.extra.ZENTAG".
func IsExempt(field string) bool {
	name := strings.TrimSpace(field)
	if i := strings.LastIndexAny(name, ":."); i >= 0 {
		name = name[i+1:]
	}
	return strings.EqualFold(name, ExemptKey)
}

// Find reports the ad hits in one tag value. field is the raw key (atom, frame or Vorbis
// name); the ZENTAG key is always exempt. HTML values are converted to text first, so
// markup cannot hide a hit.
func Find(field, value string) []Match {
	if IsExempt(field) || strings.TrimSpace(value) == "" {
		return nil
	}
	if looksLikeHTML.MatchString(value) {
		value = HTMLToText(value)
	}
	var out []Match
	for _, h := range hits(value) {
		out = append(out, Match{Field: field, Pattern: h.Pattern, Kind: h.Kind, Text: h.Text})
	}
	return out
}

// CleanDescription is HTMLToText followed by Scrub, the transform path for retail synopses.
// Span offsets refer to the plain text, which is returned as well for the diff view.
func CleanDescription(htmlText string) (plain, clean string, removed []Span) {
	plain = HTMLToText(htmlText)
	clean, removed = Scrub(plain)
	return plain, clean, removed
}

// Scrub removes ad text from plain text and returns the clean text and the removed spans
// (merged, sorted, offsets into text). Text without hits is returned unchanged.
func Scrub(text string) (string, []Span) {
	hs := hits(text)
	if len(hs) == 0 {
		return text, nil
	}
	spans := merge(text, hs)

	var b strings.Builder
	last := 0
	for _, s := range spans {
		start, end := widen(text, s.Start, s.End)
		if start < last {
			start = last
		}
		b.WriteString(text[last:start])
		last = end
	}
	b.WriteString(text[last:])
	return tidy(b.String()), spans
}

// hits runs the table: match-scope rows on the whole text, then sentence-scope rows on each
// sentence with the match-scope hits blanked out. Hits are unmerged, one per pattern hit.
func hits(text string) []Span {
	var out []Span
	masked := []byte(text)
	for _, p := range Patterns {
		if p.Scope != ScopeMatch {
			continue
		}
		for _, loc := range p.Re.FindAllStringIndex(text, -1) {
			m := text[loc[0]:loc[1]]
			if p.Reject != nil && p.Reject.MatchString(m) {
				continue
			}
			out = append(out, Span{Start: loc[0], End: loc[1], Text: m, Pattern: p.ID, Kind: p.Kind})
			for i := loc[0]; i < loc[1]; i++ {
				masked[i] = ' '
			}
		}
	}

	ms := string(masked)
	for _, r := range sentences(ms) {
		sent := ms[r[0]:r[1]]
		if strings.TrimSpace(sent) == "" {
			continue
		}
		for _, p := range Patterns {
			if p.Scope != ScopeSentence {
				continue
			}
			m := p.Re.FindString(sent)
			if m == "" || (p.Reject != nil && p.Reject.MatchString(m)) {
				continue
			}
			out = append(out, Span{Start: r[0], End: r[1], Text: text[r[0]:r[1]], Pattern: p.ID, Kind: p.Kind})
			break // one reason per sentence is enough
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].Start < out[j].Start })
	return out
}

// merge joins overlapping hits; the first (earliest) hit names the merged span.
func merge(text string, hs []Span) []Span {
	var out []Span
	for _, h := range hs {
		if n := len(out); n > 0 && h.Start < out[n-1].End {
			if h.End > out[n-1].End {
				out[n-1].End = h.End
				out[n-1].Text = text[out[n-1].Start:out[n-1].End]
			}
			continue
		}
		out = append(out, h)
	}
	return out
}

// widen grows a removal over the whitespace it leaves behind: trailing spaces when text
// follows, otherwise leading spaces (so "Dune [ABB]." becomes "Dune."), and the newline
// of a line that becomes empty.
func widen(text string, start, end int) (int, int) {
	if end < len(text) && isHSpace(text[end]) {
		for end < len(text) && isHSpace(text[end]) {
			end++
		}
	} else {
		for start > 0 && isHSpace(text[start-1]) {
			start--
		}
	}
	lineStart := start == 0 || text[start-1] == '\n'
	lineEnd := end == len(text) || text[end] == '\n'
	if lineStart && lineEnd && end < len(text) {
		end++
	}
	return start, end
}

func isHSpace(c byte) bool { return c == ' ' || c == '\t' }

// tidy trims lines and collapses blank-line runs left behind by removals.
func tidy(s string) string {
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.TrimSpace(l)
	}
	s = strings.Join(lines, "\n")
	s = blankLineRuns.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}

// sentenceEnd and closer are the runes that end a sentence and may trail its terminator.
const (
	sentenceEnd = ".!?…"
	closer      = `"'”’)]»`
)

// sentences splits text into [start,end) byte ranges, one per sentence, never across a
// newline. A sentence ends at a run of . ! ? … (plus closing quotes or brackets) followed by
// whitespace. Abbreviations split early ("Dr." alone); patterns tolerate that.
func sentences(text string) [][2]int {
	var out [][2]int
	lineStart := 0
	for lineStart <= len(text) {
		lineEnd := strings.IndexByte(text[lineStart:], '\n')
		if lineEnd < 0 {
			lineEnd = len(text)
		} else {
			lineEnd += lineStart
		}
		out = append(out, splitLine(text, lineStart, lineEnd)...)
		lineStart = lineEnd + 1
	}
	return out
}

func splitLine(text string, from, to int) [][2]int {
	var out [][2]int
	start := skipSpace(text, from, to)
	i := start
	for i < to {
		r, size := utf8.DecodeRuneInString(text[i:to])
		if !strings.ContainsRune(sentenceEnd, r) {
			i += size
			continue
		}
		j := i + size
		for j < to {
			r2, s2 := utf8.DecodeRuneInString(text[j:to])
			if !strings.ContainsRune(sentenceEnd, r2) && !strings.ContainsRune(closer, r2) {
				break
			}
			j += s2
		}
		if j < to && !isHSpace(text[j]) {
			i = j // "www.x.com", "3.5": not a boundary
			continue
		}
		out = append(out, [2]int{start, j})
		start = skipSpace(text, j, to)
		i = start
	}
	if start < to {
		end := to
		for end > start && isHSpace(text[end-1]) {
			end--
		}
		out = append(out, [2]int{start, end})
	}
	return out
}

func skipSpace(text string, i, to int) int {
	for i < to && isHSpace(text[i]) {
		i++
	}
	return i
}
