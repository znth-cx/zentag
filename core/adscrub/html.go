// Package adscrub turns retail HTML descriptions into plain text and finds or removes
// advertising boilerplate in tag values (RULES §4 desc, RULES §6 "personal advertisements").
package adscrub

import (
	"regexp"
	"strings"
	"unicode"

	"golang.org/x/net/html"
)

// looksLikeHTML: plain-text input keeps its own line breaks, which HTML whitespace rules would fold.
var looksLikeHTML = regexp.MustCompile(`(?i)</?[a-z][a-z0-9]*(\s[^<>]*)?/?>|<!--`)

// blockTags end a paragraph: they become a blank line in the text.
var blockTags = map[string]bool{
	"p": true, "div": true, "ul": true, "ol": true, "dl": true, "table": true, "tr": true,
	"blockquote": true, "pre": true, "section": true, "article": true, "header": true,
	"footer": true, "aside": true, "nav": true, "figure": true, "hr": true, "address": true,
	"h1": true, "h2": true, "h3": true, "h4": true, "h5": true, "h6": true,
}

// lineTags start a new line but not a new paragraph.
var lineTags = map[string]bool{"li": true, "dt": true, "dd": true, "td": true, "th": true, "caption": true}

// skipTags hold no readable text.
var skipTags = map[string]bool{"script": true, "style": true, "head": true, "title": true, "template": true, "noscript": true}

// HTMLToText converts an HTML description to plain text: block elements and <br> become
// line breaks, entities are decoded, tags are dropped, whitespace is folded the way a browser
// would, list items get a "- " prefix, and runs of blank lines collapse to one.
// It uses the x/net/html tokenizer, which copes with the unbalanced markup retail sites emit.
// Input without tags is treated as plain text: entities are decoded and its line breaks are kept.
func HTMLToText(s string) string {
	if !looksLikeHTML.MatchString(s) {
		return plainToText(html.UnescapeString(s))
	}

	w := &textWriter{}
	z := html.NewTokenizer(strings.NewReader(s))
	skipDepth := 0
	for {
		tt := z.Next()
		switch tt {
		case html.ErrorToken:
			// io.EOF or a tokenizer error; either way the text so far is all we can use
			return w.String()
		case html.TextToken:
			if skipDepth == 0 {
				w.text(string(z.Text()))
			}
		case html.StartTagToken, html.SelfClosingTagToken:
			name, _ := z.TagName()
			tag := string(name)
			switch {
			case skipTags[tag]:
				if tt == html.StartTagToken {
					skipDepth++
				}
			case tag == "br":
				w.lineBreak()
			case blockTags[tag]:
				w.paragraph()
			case lineTags[tag]:
				w.newLine()
				if tag == "li" {
					w.prefix = "- "
				}
			}
		case html.EndTagToken:
			name, _ := z.TagName()
			tag := string(name)
			switch {
			case skipTags[tag]:
				if skipDepth > 0 {
					skipDepth--
				}
			case blockTags[tag]:
				w.paragraph()
			case lineTags[tag]:
				w.newLine()
			}
		}
	}
}

// textWriter folds whitespace and defers breaks until the next visible text, so leading,
// trailing and repeated breaks never reach the output.
type textWriter struct {
	b      strings.Builder
	space  bool   // a space is owed before the next visible rune
	breaks int    // newlines owed before the next visible rune (0..2)
	prefix string // list marker owed at the start of the next line
}

func (w *textWriter) text(s string) {
	for _, r := range s {
		if unicode.IsSpace(r) {
			w.space = true
			continue
		}
		if w.b.Len() > 0 {
			switch {
			case w.breaks > 0:
				w.b.WriteString(strings.Repeat("\n", w.breaks))
			case w.space:
				w.b.WriteByte(' ')
			}
		}
		if w.prefix != "" {
			w.b.WriteString(w.prefix)
			w.prefix = ""
		}
		w.breaks, w.space = 0, false
		w.b.WriteRune(r)
	}
}

// lineBreak: one <br> is a newline, two or more are a blank line.
func (w *textWriter) lineBreak() {
	if w.b.Len() > 0 && w.breaks < 2 {
		w.breaks++
	}
}

func (w *textWriter) newLine() {
	if w.b.Len() > 0 && w.breaks < 1 {
		w.breaks = 1
	}
}

func (w *textWriter) paragraph() {
	if w.b.Len() > 0 {
		w.breaks = 2
	}
}

func (w *textWriter) String() string { return w.b.String() }

var blankLineRuns = regexp.MustCompile(`\n{3,}`)

// plainToText tidies text that has no markup: CRLF to LF, spaces (NBSP included) folded and
// trimmed per line, blank-line runs collapsed.
func plainToText(s string) string {
	s = strings.ReplaceAll(s, "\r\n", "\n")
	s = strings.ReplaceAll(s, "\r", "\n")
	lines := strings.Split(s, "\n")
	for i, l := range lines {
		lines[i] = strings.Join(strings.Fields(l), " ")
	}
	s = strings.Join(lines, "\n")
	s = blankLineRuns.ReplaceAllString(s, "\n\n")
	return strings.TrimSpace(s)
}
