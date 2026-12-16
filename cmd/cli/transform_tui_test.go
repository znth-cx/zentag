package main

import (
	"context"
	"io"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/sources/audnexus"
)

func TestFormatDuration(t *testing.T) {
	cases := []struct {
		in   time.Duration
		want string
	}{
		{0, "0:00:00"},
		{5 * time.Second, "0:00:05"},
		{90 * time.Second, "0:01:30"},
		{time.Hour + 2*time.Minute + 3*time.Second, "1:02:03"},
		{-1 * time.Second, "0:00:00"}, // clamped
	}
	for _, c := range cases {
		assert.Equal(t, c.want, formatDuration(c.in), "d=%s", c.in)
	}
}

func TestGroupIndexFromKey(t *testing.T) {
	cases := []struct {
		key  string
		want int
	}{
		{"g0_title", 0},
		{"g1_5", 1},
		{"g2_confirm", 2},
		{"g10_x", 10},
		{"title", -1},   // no g prefix
		{"g_title", -1}, // no digits
		{"", -1},
	}
	for _, c := range cases {
		assert.Equal(t, c.want, groupIndexFromKey(c.key), "key=%q", c.key)
	}
}

func TestValidateYear(t *testing.T) {
	assert.NoError(t, validateYear(""))   // unset ok
	assert.NoError(t, validateYear("  ")) // blank ok
	assert.NoError(t, validateYear("1937"))
	assert.Error(t, validateYear("0"))
	assert.Error(t, validateYear("-5"))
	assert.Error(t, validateYear("nineteen"))
	assert.Error(t, validateYear("10000"))       // above metadata.MaxYear
	assert.Error(t, validateYear("99999999999")) // would wrap int32
}

func TestValidateISBN(t *testing.T) {
	assert.NoError(t, validateISBN(""))                  // unset ok
	assert.NoError(t, validateISBN("978-0-7653-2635-5")) // valid ISBN-13 with hyphens
	assert.NoError(t, validateISBN("0306406152"))        // valid ISBN-10
	assert.Error(t, validateISBN("9780765326354"))       // bad checksum
	assert.Error(t, validateISBN("12345"))               // wrong length
	assert.Error(t, validateISBN("978076532635X"))       // non-digit in ISBN-13
}

func TestValidateLanguage(t *testing.T) {
	assert.NoError(t, validateLanguage(""))        // unset ok
	assert.NoError(t, validateLanguage("eng"))     // valid code
	assert.NoError(t, validateLanguage("ENG"))     // case-insensitive code
	assert.NoError(t, validateLanguage("English")) // resolvable name
	assert.NoError(t, validateLanguage("english")) // case-insensitive name
	assert.NoError(t, validateLanguage("en"))      // ISO-639-1 alias for English
	assert.NoError(t, validateLanguage("En"))      // alias wins over banned name "En" (code "enc")
	assert.Error(t, validateLanguage("enc"))       // banned code
	assert.Error(t, validateLanguage("zz"))        // unknown code
	assert.Error(t, validateLanguage("clingon"))   // unknown name
}

func TestResolveLanguage(t *testing.T) {
	code, ok := resolveLanguage("English")
	assert.True(t, ok)
	assert.Equal(t, "eng", code)

	code, ok = resolveLanguage("ENG")
	assert.True(t, ok)
	assert.Equal(t, "eng", code)

	code, ok = resolveLanguage("fra")
	assert.True(t, ok)
	assert.Equal(t, "fra", code)

	code, ok = resolveLanguage("en")
	assert.True(t, ok)
	assert.Equal(t, "eng", code, `"en" must always resolve to English`)

	_, ok = resolveLanguage("enc")
	assert.False(t, ok, "banned code must still be rejected")

	_, ok = resolveLanguage("")
	assert.False(t, ok)
	_, ok = resolveLanguage("zz")
	assert.False(t, ok)
}

func TestCoverStatus(t *testing.T) {
	assert.Equal(t, "current: none", coverStatus(&metadata.Metadata{}))
	assert.Equal(t, "current: image/jpeg, 3 bytes",
		coverStatus(&metadata.Metadata{CoverImage: []byte{1, 2, 3}, CoverMIME: "image/jpeg"}))
}

func TestApplyUserOverrides_SetFieldsWin(t *testing.T) {
	dst := &metadata.Metadata{
		Title:    "Session Title",
		Subtitle: "Session Subtitle",
		Author:   []string{"Session Author"},
		Year:     2000,
	}
	src := &metadata.Metadata{
		Title:  "Flag Title",
		Author: []string{"Flag Author"},
		Year:   2020,
	}

	applyUserOverrides(dst, src)
	assert.Equal(t, "Flag Title", dst.Title)
	assert.Equal(t, []string{"Flag Author"}, dst.Author)
	assert.Equal(t, 2020, dst.Year)
	// unset fields keep session value
	assert.Equal(t, "Session Subtitle", dst.Subtitle)
}

func TestApplyUserOverrides_UnsetFieldsDoNotClobber(t *testing.T) {
	dst := &metadata.Metadata{
		Subtitle:  "Session Subtitle",
		Publisher: []string{"Session Pub"},
		Source:    metadata.ReleaseSourceCD,
	}
	applyUserOverrides(dst, &metadata.Metadata{}) // no flags set

	assert.Equal(t, "Session Subtitle", dst.Subtitle)
	assert.Equal(t, []string{"Session Pub"}, dst.Publisher)
	assert.Equal(t, metadata.ReleaseSourceCD, dst.Source)
}

func TestApplyUserOverrides_CoverReplacedWithMIME(t *testing.T) {
	dst := &metadata.Metadata{CoverImage: []byte{1}, CoverMIME: "image/png"}
	src := &metadata.Metadata{CoverImage: []byte{9, 9}, CoverMIME: "image/jpeg"}

	applyUserOverrides(dst, src)
	assert.Equal(t, []byte{9, 9}, dst.CoverImage)
	assert.Equal(t, "image/jpeg", dst.CoverMIME)
}

func TestLayoutEditTabs(t *testing.T) {
	cases := []struct {
		chapters, audnexus bool
		want               editTabs
	}{
		{false, false, editTabs{book: 0, chapters: -1, audnexus: -1, submit: 1}},
		{true, false, editTabs{book: 0, chapters: 1, audnexus: -1, submit: 2}},
		{false, true, editTabs{book: 0, chapters: -1, audnexus: 1, submit: 2}},
		{true, true, editTabs{book: 0, chapters: 1, audnexus: 2, submit: 3}},
	}
	for _, c := range cases {
		got := layoutEditTabs(c.chapters, c.audnexus)
		assert.Equal(t, c.want, got)
		assert.Equal(t, c.want.submit+1, got.count())
	}
}

func TestEditState_RoundTripAndApply(t *testing.T) {
	m := &metadata.Metadata{
		Title: "T", Subtitle: "S", Author: []string{"A", "B"}, Year: 1999, Narrator: []string{"N"}, Language: "eng",
		Series: []metadata.SeriesEntry{{Name: "Ser", Part: "2"}}, Source: metadata.ReleaseSourceCD,
		Tracks: []metadata.Track{{Chapters: []metadata.Chapter{{Title: "c"}}}},
	}
	s := newEditState(m)
	assert.Equal(t, "A, B", s.Author)
	assert.Equal(t, "1999", s.Year)
	assert.Equal(t, "Ser", s.SeriesName)

	s.Language = "English"
	s.Year = "nineteen" // invalid: live checks treat it as unset
	s.SeriesName = " "
	out := s.apply(m)
	assert.Equal(t, "eng", out.Language)
	assert.Zero(t, out.Year)
	assert.Nil(t, out.Series)
	out.Tracks[0].Chapters[0].Title = "changed"
	assert.Equal(t, "c", m.Tracks[0].Chapters[0].Title, "apply deep-copies tracks")
	assert.Equal(t, 1999, m.Year, "m is never mutated")
}

func TestLiveChecker_FieldNotesAndSummary(t *testing.T) {
	m := &metadata.Metadata{
		Title: "lower case title", Author: []string{"A"}, Year: 2000, Narrator: []string{"N"}, Language: "eng",
		Source: metadata.ReleaseSourceWEB, Tracks: []metadata.Track{{Path: "x.m4b", Container: "M4B", Codec: "AAC", Bitrate: 64}},
	}
	c := &liveChecker{ctx: context.Background(), base: m}
	s := newEditState(m)
	res := c.check(s)
	assert.NotEmpty(t, res.Root)
	title := strings.Join(res.fieldNotes(metadata.FieldTitle), "\n")
	assert.Contains(t, title, "title_case", "live planned-output violation under the field")
	assert.Contains(t, strings.Join(res.fieldNotes(metadata.FieldCover), "\n"), "✗ required")
	assert.Contains(t, strings.Join(res.fieldNotes(metadata.FieldISBN), "\n"), "✗ required", "isbn|asin marks both fields")
	assert.Contains(t, strings.Join(res.fieldNotes(metadata.FieldASIN), "\n"), "✗ required")
	sum := res.summary()
	assert.Contains(t, sum, "Output: "+res.Root)
	assert.Contains(t, sum, "Missing required: isbn or asin, cover")
	assert.Contains(t, sum, "title_case")

	// memoised per state, recomputed on change
	assert.Equal(t, res, c.check(s))
	s.Title = "Lower Case Title"
	assert.NotContains(t, strings.Join(c.check(s).fieldNotes(metadata.FieldTitle), "\n"), "title_case")

	s.Author = ""
	res = c.check(s)
	assert.Error(t, res.PlanErr)
	assert.Contains(t, res.summary(), "cannot be planned yet")
}

func TestWithNotes(t *testing.T) {
	assert.Equal(t, "static", withNotes("static", nil))
	assert.Equal(t, "a", withNotes("", []string{"a"}))
	assert.Equal(t, "s\na\nb\n… 2 more on the Submit tab", withNotes("s", []string{"a", "b", "c", "d"}))
}

func TestRequiredTitleAndNotes(t *testing.T) {
	assert.Equal(t, "Title *", requiredTitle("Title", metadata.FieldTitle))
	assert.Equal(t, "Genre", requiredTitle("Genre", metadata.FieldGenre))
	sugs := []suggestion{{Field: metadata.FieldTitle, From: "the x", To: "The X", Why: "APA title case (RULES §3)"}}
	assert.Equal(t, `suggested (APA title case (RULES §3)); was "the x"`, suggestionNote(sugs, metadata.FieldTitle))
	assert.Empty(t, suggestionNote(sugs, metadata.FieldSubtitle))
	assert.Empty(t, isbnNote(&metadata.Metadata{}))
	assert.Empty(t, isbnNote(&metadata.Metadata{ISBN: "9780306406157", Audnexus: &metadata.AudnexusInfo{ISBN: "9780306406157"}}))
	assert.Contains(t, isbnNote(&metadata.Metadata{Audnexus: &metadata.AudnexusInfo{ISBN: "9780306406157"}}), "print edition")
	assert.Empty(t, adDiff(nil))
}

func TestChapterCompare(t *testing.T) {
	file := []metadata.Chapter{{Title: "One", Start: 0}, {Title: "Two", Start: 61 * time.Second}}
	fit := chapterFit{
		Fit: audnexus.FitFull, FileDuration: time.Hour, Runtime: time.Hour - time.Second, Delta: time.Second,
		Chapters: []metadata.Chapter{{Title: "Opening", Start: 0}, {Title: "Chapter 1", Start: time.Minute}, {Title: "Chapter 2", Start: 30 * time.Minute}},
	}
	out := chapterCompare(file, fit)
	assert.Contains(t, out, "File 1:00:00 · audnexus runtime 0:59:59 · tolerance 0:00:03")
	assert.Contains(t, out, "Duration check: fits (full, Δ +0:00:01)")
	assert.Contains(t, out, "File (2)")
	assert.Contains(t, out, "Audnexus (3)")
	assert.Contains(t, out, "+0:00:01", "start delta of row 2")
	lines := strings.Split(out, "\n")
	assert.Contains(t, lines[len(lines)-1], "0:30:00 Chapter 2", "audnexus-only rows still show")

	none := chapterCompare(nil, chapterFit{Fit: audnexus.FitNone, Runtime: time.Hour, FileDuration: 2 * time.Hour, Delta: time.Hour})
	assert.Contains(t, none, "no match (Δ +1:00:00)")
	unknown := chapterCompare(nil, chapterFit{Runtime: time.Hour})
	assert.Contains(t, unknown, "file duration unknown")
}

func TestSignedDurationAndDefaultUse(t *testing.T) {
	assert.Equal(t, "-0:00:02", signedDuration(-2*time.Second))
	assert.Equal(t, "+1:00:00", signedDuration(time.Hour))
	three := []metadata.Chapter{{}, {}, {}}
	assert.True(t, defaultUseAudnexus(nil, chapterFit{Fit: audnexus.FitFull, Chapters: three}), "file has none")
	assert.False(t, defaultUseAudnexus(three, chapterFit{Fit: audnexus.FitFull, Chapters: three}), "file has as many")
	assert.False(t, defaultUseAudnexus(nil, chapterFit{Fit: audnexus.FitNone, Chapters: three}), "timings do not fit")
}

func TestTruncateRunes(t *testing.T) {
	assert.Equal(t, "abc", truncateRunes("abc", 3))
	assert.Equal(t, "ab…", truncateRunes("abcd", 3))
	assert.Equal(t, "äö…", truncateRunes("äöüß", 3))
}

// editFormItem is a single M4B with file and audnexus chapters, so every edit tab exists.
func editFormItem() *metadata.Metadata {
	return &metadata.Metadata{
		Title: "the item", Author: []string{"A"}, Year: 2000, Narrator: []string{"N"}, Language: "eng", ASIN: "B000000001",
		Source: metadata.ReleaseSourceWEB,
		Tracks: []metadata.Track{{Path: "x.m4b", Container: "M4B", Codec: "AAC", Bitrate: 64, DurationMs: 60_000,
			Chapters: []metadata.Chapter{{Title: "Only", End: time.Minute}}}},
		Audnexus: &metadata.AudnexusInfo{RuntimeMs: 60_000, ISBN: "9780306406157",
			Chapters: []metadata.Chapter{{Title: "A", End: 30 * time.Second}, {Title: "B", Start: 30 * time.Second, End: time.Minute}}},
	}
}

func runEditFormScripted(t *testing.T, keys string, m *metadata.Metadata) (*metadata.Metadata, bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	files := &filesTabConfig{paths: []string{"x.m4b"}, fetchDump: func(byte, string) (string, error) { return "", nil }, dumpCache: map[string]string{}}
	var out strings.Builder
	edited, accepted, err := runEditForm(ctx, strings.NewReader(keys), &out, m, nil, nil, files, editExtras{
		suggestions: []suggestion{{Field: metadata.FieldTitle, From: "the item", To: "The Item", Why: "APA title case (RULES §3)"}},
		audnexus:    &audnexusHit{Removed: nil},
	})
	assert.NoError(t, err)
	assert.NoError(t, ctx.Err(), "form must finish on the scripted keys")
	return edited, accepted
}

func TestRunEditForm_AbortKeepsEditsUnaccepted(t *testing.T) {
	m := editFormItem()
	edited, accepted := runEditFormScripted(t, "\x03", m) // ctrl+c
	assert.False(t, accepted)
	assert.Equal(t, "the item", edited.Title)
	assert.Equal(t, "Only", edited.Tracks[0].Chapters[0].Title, "abort never applies the audnexus chapter choice silently")
}

func TestRunEditForm_SubmitWithAudnexusChapters(t *testing.T) {
	m := editFormItem()
	// pgdn ×3: Book data → Chapters → Audnexus chapters → Submit; enter confirms "Yes, write"
	edited, accepted := runEditFormScripted(t, "\x1b[6~\x1b[6~\x1b[6~\r", m)
	assert.True(t, accepted)
	assert.Len(t, edited.Tracks[0].Chapters, 2, "audnexus chapters preselected: the file has fewer and the runtime fits")
	assert.Equal(t, metadata.ChapterSourceAudnexus, edited.Tracks[0].ChapterSource)
	assert.Len(t, m.Tracks[0].Chapters, 1, "m untouched")
}

// answerConfirms makes confirmForm answer from answers (in order) and records the questions.
func answerConfirms(t *testing.T, answers ...bool) *[]string {
	t.Helper()
	var asked []string
	old := confirmForm
	confirmForm = func(_ context.Context, _ io.Reader, _ io.Writer, title, _ string, _ bool) (bool, bool, error) {
		asked = append(asked, title)
		if len(asked) > len(answers) {
			t.Fatalf("unexpected question %q", title)
		}
		return answers[len(asked)-1], false, nil
	}
	t.Cleanup(func() { confirmForm = old })
	return &asked
}

func TestPromptWriteChoices_MergeAndFLACQuestions(t *testing.T) {
	split := &metadata.Metadata{Tracks: []metadata.Track{{Path: "a.m4b", Container: "M4B"}, {Path: "b.m4b", Container: "M4B"}}}
	asked := answerConfirms(t, true)
	var opts transformOptions
	ab, err := promptWriteChoices(context.Background(), nil, nil, split, &opts)
	assert.NoError(t, err)
	assert.False(t, ab)
	assert.True(t, opts.Merge, "interactive mode asks first")
	assert.Equal(t, []string{"Merge the 2 M4B parts into one file?"}, *asked)

	zero := strings.Repeat("0", 32)
	flac := &metadata.Metadata{Tracks: []metadata.Track{{Codec: "FLAC", FLACMD5: zero}, {Codec: "FLAC", FLACMD5: "0123456789abcdef0123456789abcdef"}}}
	asked = answerConfirms(t, false)
	opts = transformOptions{}
	_, err = promptWriteChoices(context.Background(), nil, nil, flac, &opts)
	assert.NoError(t, err)
	assert.False(t, opts.FixFLACMD5, "declined")
	assert.Equal(t, []string{"Re-encode 1 FLAC file(s) to repair the STREAMINFO MD5?"}, *asked)

	asked = answerConfirms(t)
	opts = transformOptions{Merge: true, FixFLACMD5: true}
	_, err = promptWriteChoices(context.Background(), nil, nil, split, &opts)
	assert.NoError(t, err)
	assert.Empty(t, *asked, "flags already answer the questions")
}

func TestRunConfirmForm_Scripted(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var out strings.Builder
	yes, ab, err := runConfirmForm(ctx, strings.NewReader("\r"), &out, "Merge?", "d", true)
	assert.NoError(t, err)
	assert.False(t, ab)
	assert.True(t, yes, "enter keeps the default")
	_, ab, err = runConfirmForm(ctx, strings.NewReader("\x03"), &out, "Merge?", "d", true)
	assert.NoError(t, err)
	assert.True(t, ab, "ctrl+c aborts")
}
