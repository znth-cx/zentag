package ffmpeg

import (
	"fmt"
	"strings"

	"github.com/znth-cx/zentag/core/isobmff"
)

// Contract is what an R-N/R-C output must look like. Chapters and Language apply to R-C only.
type Contract struct {
	Recipe   Recipe
	Chapters []string // R-C: the chapter titles written, in order; empty means R-C ran without chapters
	Language string   // R-C: the expected mdhd language of the soun track; "" skips the check
}

// Violation is one broken contract item, named so the error says exactly what ffmpeg got wrong.
type Violation struct {
	Item   string
	Detail string
}

func (v Violation) String() string { return v.Item + ": " + v.Detail }

// ContractError is a CheckOutput failure; the M4B pipeline treats it as a hard error before TagLib opens the file.
type ContractError struct {
	Path       string
	Recipe     Recipe
	Violations []Violation
}

func (e *ContractError) Error() string {
	parts := make([]string, len(e.Violations))
	for i, v := range e.Violations {
		parts[i] = v.String()
	}
	return fmt.Sprintf("ffmpeg %s output %q breaks the remux contract: %s", e.Recipe, e.Path, strings.Join(parts, "; "))
}

// maxNero is chpl's u8 count limit.
const maxNero = 255

// tooAtom is the encoder item ffmpeg adds without +bitexact; the contract tolerates it because the TagLib write
// replaces the remuxed file's ilst with the source's own items merged with zentag's (the source's ©too, if any, is kept).
const tooAtom = "\xa9too"

// CheckOutput checks a walked ffmpeg MP4 output against c. An empty result means the contract holds.
func CheckOutput(f *isobmff.File, c Contract) []Violation {
	var out []Violation
	add := func(item, format string, args ...any) {
		out = append(out, Violation{Item: item, Detail: fmt.Sprintf(format, args...)})
	}
	for _, e := range f.Errors {
		add("walk", "%s", e)
	}
	if f.Fragmented() {
		add("fragmented", "output has movie fragments")
	}
	if len(f.Keys) > 0 {
		add("keys", "%d keys table(s) (mdta metadata)", len(f.Keys))
	}
	for _, m := range f.Metas {
		if m.Handler != "mdir" {
			add("meta_handler", "%s handler %q, want mdir", m.Box.Path, m.Handler)
		}
	}
	for _, it := range f.Items {
		if it.Name != tooAtom {
			add("ilst", "item %q in %s; ffmpeg must write no tags", it.Key(), it.ILST)
		}
	}
	var soun, vide, text []*isobmff.Track
	for _, t := range f.Tracks {
		switch {
		case t.IsAudio():
			soun = append(soun, t)
		case t.Handler == "vide":
			vide = append(vide, t)
		case t.IsText():
			text = append(text, t)
		}
	}
	if len(soun) != 1 {
		add("soun_tracks", "%d soun tracks, want 1", len(soun))
	}
	if len(vide) > 0 {
		add("vide", "%d vide track(s)", len(vide))
	}

	wantChapters := c.Recipe == RecipeChapters && len(c.Chapters) > 0
	if !wantChapters {
		for _, t := range f.Tracks {
			if t.Trefs > 0 || len(t.Refs) > 0 {
				add("tref", "track %d has a tref %v", t.TrackID(), t.ChapterIDs())
			}
		}
		if len(f.Chpl) > 0 {
			add("chpl", "%d Nero chpl box(es)", len(f.Chpl))
		}
		if len(text) > 0 {
			add("text_track", "%d text track(s)", len(text))
		}
	} else {
		checkChapterContract(f, c, soun, text, add)
	}
	if c.Recipe == RecipeChapters && c.Language != "" && len(soun) == 1 && soun[0].Language() != c.Language {
		add("mdhd_language", "soun track language %q, want %q", soun[0].Language(), c.Language)
	}
	return out
}

func checkChapterContract(f *isobmff.File, c Contract, soun, text []*isobmff.Track, add func(string, string, ...any)) {
	if len(text) != 1 {
		add("text_track", "%d text tracks, want exactly 1", len(text))
		return
	}
	tt := text[0]
	if tt.Tkhd == nil || tt.Tkhd.Enabled() {
		add("text_enabled", "chapter track %d must have the tkhd enabled flag clear", tt.TrackID())
	}
	if len(soun) == 1 {
		ids := soun[0].ChapterIDs()
		if len(ids) != 1 || ids[0] != tt.TrackID() || ids[0] == 0 {
			add("tref_chap", "audio tref/chap = %v, want [%d]", ids, tt.TrackID())
		}
	}
	n := len(c.Chapters)
	switch {
	case len(f.Chpl) != 1:
		add("chpl", "%d chpl boxes, want 1", len(f.Chpl))
	case n <= maxNero && f.Chpl[0].Count != n:
		add("chpl_count", "chpl has %d chapters, want %d", f.Chpl[0].Count, n)
	}
	if len(tt.Chapters) != n {
		add("chapter_titles", "QT track has %d samples, want %d", len(tt.Chapters), n)
		return
	}
	for i, s := range tt.Chapters {
		if s.Title != c.Chapters[i] {
			add("chapter_titles", "QT sample %d title %q, want %q", i+1, s.Title, c.Chapters[i])
		}
	}
}
