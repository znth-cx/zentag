package main

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/charmbracelet/bubbles/key"
	"github.com/charmbracelet/huh"
	"github.com/znth-cx/zentag/core/adscrub"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
	"github.com/znth-cx/zentag/core/ruleset"
	"github.com/znth-cx/zentag/core/sources/audnexus"
)

// editExtras is what the edit form shows besides the metadata itself.
type editExtras struct {
	opts        transformOptions
	suggestions []suggestion   // title suggestions already applied to m (shown so the user can revert)
	audnexus    *audnexusHit   // this run's lookup; nil on resume or without a lookup
	removed     []adscrub.Span // ad text removed from audnexus and file text, for the diff
}

// editState is the edit form's bound values, one per field. It is comparable, so live checks memoise on it.
type editState struct {
	Title, Subtitle, Author, Publisher, Year, Narrator, Genre string
	SeriesName, SeriesPart, Language, ISBN, ASIN, Edition     string
	Source                                                    metadata.ReleaseSource
	Description                                               string
}

func newEditState(m *metadata.Metadata) editState {
	s := editState{
		Title:       m.Title,
		Subtitle:    m.Subtitle,
		Author:      joinCSV(m.Author),
		Publisher:   joinCSV(m.Publisher),
		Narrator:    joinCSV(m.Narrator),
		Genre:       joinCSV(m.Genre),
		Description: m.Description,
		Language:    m.Language,
		ISBN:        m.ISBN,
		ASIN:        m.ASIN,
		Edition:     m.Edition,
		Source:      m.Source,
	}
	if m.Year != 0 {
		s.Year = strconv.Itoa(m.Year)
	}
	if len(m.Series) > 0 {
		s.SeriesName, s.SeriesPart = m.Series[0].Name, m.Series[0].Part
	}
	return s
}

// apply returns a copy of m with s's values (cover excepted) and deep-copied tracks; m is never mutated.
func (s editState) apply(m *metadata.Metadata) *metadata.Metadata {
	out := *m
	out.Title = strings.TrimSpace(s.Title)
	out.Subtitle = strings.TrimSpace(s.Subtitle)
	out.Author = splitCSV(s.Author)
	out.Publisher = splitCSV(s.Publisher)
	out.Narrator = splitCSV(s.Narrator)
	out.Genre = splitCSV(s.Genre)
	out.Description = strings.TrimSpace(s.Description)
	if code, ok := resolveLanguage(s.Language); ok {
		out.Language = code // normalize "English"/"ENG" -> "eng"
	} else {
		out.Language = strings.TrimSpace(s.Language)
	}
	out.ISBN = strings.TrimSpace(s.ISBN)
	out.ASIN = strings.TrimSpace(s.ASIN)
	out.Edition = strings.TrimSpace(s.Edition)
	out.Source = s.Source
	out.Year = 0
	if y := strings.TrimSpace(s.Year); y != "" && validateYear(y) == nil {
		out.Year, _ = strconv.Atoi(y)
	}
	if name := strings.TrimSpace(s.SeriesName); name != "" {
		out.Series = []metadata.SeriesEntry{{Name: name, Part: strings.TrimSpace(s.SeriesPart)}}
	} else {
		out.Series = nil
	}
	out.Tracks = make([]metadata.Track, len(m.Tracks))
	copy(out.Tracks, m.Tracks)
	for ti := range out.Tracks {
		out.Tracks[ti].Chapters = append([]metadata.Chapter(nil), m.Tracks[ti].Chapters...)
	}
	return &out
}

// editFieldKeys maps a violation's metadata.Field* to the Book data field that shows it.
var editFieldKeys = map[string]string{
	metadata.FieldTitle:       "g0_title",
	metadata.FieldSubtitle:    "g0_subtitle",
	metadata.FieldAuthor:      "g0_author",
	metadata.FieldPublisher:   "g0_publisher",
	metadata.FieldYear:        "g0_year",
	metadata.FieldNarrator:    "g0_narrator",
	metadata.FieldGenre:       "g0_genre",
	metadata.FieldSeries:      "g0_series_name",
	metadata.FieldSeriesPart:  "g0_series_part",
	metadata.FieldLanguage:    "g0_language",
	metadata.FieldISBN:        "g0_isbn",
	metadata.FieldASIN:        "g0_asin",
	metadata.FieldDescription: "g0_description",
	metadata.FieldCover:       "g0_cover",
}

// liveCheck is the planned-output check of one form state: metadata rules plus naming on the planned names
// (ruleset.ValidatePlan), and the required fields. No file is read, so it is cheap enough to run per keystroke.
type liveCheck struct {
	Root       string // planned item directory, "" when it cannot be planned
	PlanErr    error
	Violations []ruleset.Violation
	Missing    []string
}

// liveChecker memoises liveCheck per editState; huh evaluates DescriptionFuncs concurrently, hence the mutex.
type liveChecker struct {
	ctx  context.Context
	base *metadata.Metadata

	mu    sync.Mutex
	last  editState
	valid bool
	res   liveCheck
}

func (c *liveChecker) check(s editState) liveCheck {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.valid && c.last == s {
		return c.res
	}
	meta := s.apply(c.base)
	var p *plan.Plan
	err := namingFieldsMissing(meta)
	if err == nil {
		// only now: naming logs build failures at ERROR on stderr, which would garble the TUI on every keystroke
		p, err = plan.Build(c.ctx, meta)
	}
	res := liveCheck{PlanErr: err, Violations: ruleset.ValidatePlan(c.ctx, meta, p), Missing: missingRequired(meta)}
	if p != nil {
		res.Root = p.Root
	}
	c.last, c.valid, c.res = s, true, res
	return res
}

// errNamingFields: the directory name needs a primary author, a title and a primary narrator (RULES §3).
var errNamingFields = errors.New("the name needs a primary author, a title and a primary narrator")

// namingFieldsMissing pre-checks what naming.DirectoryName would reject, without its error log.
func namingFieldsMissing(m *metadata.Metadata) error {
	if len(m.Author) == 0 || m.Author[0] == "" || m.Title == "" || len(m.Narrator) == 0 || m.Narrator[0] == "" {
		return errNamingFields
	}
	return nil
}

// fieldNotes renders the live problems of one Book data field: missing-required first, then its violations.
func (r liveCheck) fieldNotes(field string) []string {
	var out []string
	for _, f := range r.Missing {
		for _, part := range strings.Split(f, "|") {
			if part == field {
				out = append(out, "✗ required")
			}
		}
	}
	for _, v := range r.Violations {
		if v.Field == field {
			out = append(out, fmt.Sprintf("%s %s: %s", severityMark(v.Severity), v.Rule, v.Message))
		}
	}
	return out
}

// summary renders the Submit tab's planned-output overview.
func (r liveCheck) summary() string {
	var b strings.Builder
	if r.PlanErr != nil {
		fmt.Fprintf(&b, "Output: cannot be planned yet: %v\n", r.PlanErr)
	} else {
		fmt.Fprintf(&b, "Output: %s\n", r.Root)
	}
	if len(r.Missing) > 0 {
		fmt.Fprintf(&b, "Missing required: %s\n", strings.ReplaceAll(strings.Join(r.Missing, ", "), "|", " or "))
	}
	if len(r.Violations) == 0 {
		b.WriteString("No planned-output violations.")
		return b.String()
	}
	counts := map[ruleset.Severity]int{}
	for _, v := range r.Violations {
		counts[v.Severity]++
	}
	var parts []string
	for _, sev := range severityOrder {
		if counts[sev] > 0 {
			parts = append(parts, fmt.Sprintf("%d %s", counts[sev], sev))
		}
	}
	fmt.Fprintf(&b, "Planned-output violations: %s\n", strings.Join(parts, ", "))
	for _, sev := range severityOrder {
		for _, v := range r.Violations {
			if v.Severity == sev {
				fix := ""
				if v.Fixable {
					fix = " (zentag fixes it)"
				}
				fmt.Fprintf(&b, "  %s %s: %s%s\n", severityMark(v.Severity), v.Rule, v.Message, fix)
			}
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func severityMark(s ruleset.Severity) string {
	if s == ruleset.SeverityWarn {
		return "!"
	}
	return "✗"
}

// withNotes appends live notes (at most maxFieldNotes) under a field's static description.
func withNotes(static string, notes []string) string {
	const maxFieldNotes = 2
	if len(notes) > maxFieldNotes {
		notes = append(notes[:maxFieldNotes:maxFieldNotes], fmt.Sprintf("… %d more on the Submit tab", len(notes)-maxFieldNotes))
	}
	if len(notes) == 0 {
		return static
	}
	if static == "" {
		return strings.Join(notes, "\n")
	}
	return static + "\n" + strings.Join(notes, "\n")
}

// requiredTitle marks required fields in their label.
func requiredTitle(title, field string) string {
	if isRequiredField(field) {
		return title + " *"
	}
	return title
}

// suggestionNote is a field's "was" line for an applied title suggestion.
func suggestionNote(sugs []suggestion, field string) string {
	for _, s := range sugs {
		if s.Field == field {
			from := s.From
			if from == "" {
				from = "(empty)"
			}
			return fmt.Sprintf("suggested (%s); was %q", s.Why, from)
		}
	}
	return ""
}

// isbnNote shows audnexus's ISBN as a suggestion only: it may be the print edition's.
func isbnNote(m *metadata.Metadata) string {
	if m.Audnexus == nil || m.Audnexus.ISBN == "" || strings.EqualFold(m.Audnexus.ISBN, m.ISBN) {
		return ""
	}
	return fmt.Sprintf("audnexus suggests %s, which may be the print edition's ISBN (RULES §2)", m.Audnexus.ISBN)
}

// adDiff renders the removed ad spans.
func adDiff(removed []adscrub.Span) string {
	if len(removed) == 0 {
		return ""
	}
	var b strings.Builder
	for _, sp := range removed {
		fmt.Fprintf(&b, "− %q  [%s]\n", strings.TrimSpace(sp.Text), sp.Pattern)
	}
	return strings.TrimRight(b.String(), "\n")
}

// editTabs is the edit form's tab layout: Book data, optional Chapters, optional Audnexus chapters, Submit.
// Indexes are huh group indexes; -1 means the tab is absent. Field keys carry "g<index>_".
type editTabs struct {
	book, chapters, audnexus, submit int
}

func layoutEditTabs(hasChapters, hasAudnexus bool) editTabs {
	t := editTabs{book: 0, chapters: -1, audnexus: -1}
	next := 1
	if hasChapters {
		t.chapters = next
		next++
	}
	if hasAudnexus {
		t.audnexus = next
		next++
	}
	t.submit = next
	return t
}

// count is the number of huh groups.
func (t editTabs) count() int { return t.submit + 1 }

// signedDuration renders d as ±H:MM:SS.
func signedDuration(d time.Duration) string {
	sign := "+"
	if d < 0 {
		sign, d = "-", -d
	}
	return sign + formatDuration(d)
}

// maxCompareRows caps the chapter comparison so the tab stays readable on long books.
const maxCompareRows = 60

// chapterCompare renders the Audnexus chapters tab body: the duration check, then file and audnexus chapters side by side with the start delta.
func chapterCompare(file []metadata.Chapter, f chapterFit) string {
	var b strings.Builder
	fileDur := "unknown"
	if f.FileDuration > 0 {
		fileDur = formatDuration(f.FileDuration)
	}
	fmt.Fprintf(&b, "File %s · audnexus runtime %s · tolerance %s\n", fileDur, formatDuration(f.Runtime), formatDuration(audnexus.Tolerance(f.Runtime)))
	switch {
	case f.FileDuration <= 0:
		b.WriteString("Duration check: file duration unknown, cannot confirm the audnexus timings fit\n")
	case f.Fit == audnexus.FitNone:
		fmt.Fprintf(&b, "Duration check: no match (Δ %s), audnexus timings would drift\n", signedDuration(f.Delta))
	default:
		fmt.Fprintf(&b, "Duration check: fits (%s, Δ %s)\n", f.Fit, signedDuration(f.Delta))
	}
	fmt.Fprintf(&b, "\n%-4s %-34s %-34s %s\n", "#", fmt.Sprintf("File (%d)", len(file)), fmt.Sprintf("Audnexus (%d)", len(f.Chapters)), "Δ start")
	rows := max(len(file), len(f.Chapters))
	cell := func(chs []metadata.Chapter, i int) string {
		if i >= len(chs) {
			return ""
		}
		return truncateRunes(formatDuration(chs[i].Start)+" "+chs[i].Title, 34)
	}
	for i := 0; i < rows && i < maxCompareRows; i++ {
		delta := ""
		if i < len(file) && i < len(f.Chapters) {
			delta = signedDuration(file[i].Start - f.Chapters[i].Start)
		}
		fmt.Fprintf(&b, "%-4d %-34s %-34s %s\n", i+1, cell(file, i), cell(f.Chapters, i), delta)
	}
	if rows > maxCompareRows {
		fmt.Fprintf(&b, "… %d more\n", rows-maxCompareRows)
	}
	return strings.TrimRight(b.String(), "\n")
}

// truncateRunes cuts s to n runes with an ellipsis.
func truncateRunes(s string, n int) string {
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n-1]) + "…"
}

// defaultUseAudnexus preselects audnexus chapters when the file has none or fewer and the runtime fits.
func defaultUseAudnexus(file []metadata.Chapter, f chapterFit) bool {
	return f.Fit != audnexus.FitNone && len(file) < len(f.Chapters)
}

// chapRef locates one chapter so an edited title (flat titles slice,
// same index) writes back to the right track/chapter.
type chapRef struct{ track, chapter int }

// runEditForm: interactive phase-2 replacement for confirmProceed, a
// tabbed huh form over a copy of m (Book data / Chapters / Audnexus
// chapters / Submit). Book data marks required fields (*) and shows the
// planned output's live violations under each field; Submit lists them
// all. Always returns the edited copy; accepted is true only on Submit
// confirm, false on abort or decline (caller persists the copy either
// way so nothing typed is lost). m itself is never mutated.
// filesCfg: shared Files tab config (reuses dump cache across stages);
// nil builds a fresh one.
func runEditForm(ctx context.Context, in io.Reader, out io.Writer, m *metadata.Metadata, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper, filesCfg *filesTabConfig, extras editExtras) (edited *metadata.Metadata, accepted bool, err error) {
	state := newEditState(m)
	coverPath := ""
	checker := &liveChecker{ctx: ctx, base: m}
	live := func() liveCheck { return checker.check(state) }

	// flat titles aligned by index with refs; computed first so tab
	// count/layout is known before building any group
	var titles []string
	var refs []chapRef
	for ti := range m.Tracks {
		for ci := range m.Tracks[ti].Chapters {
			titles = append(titles, m.Tracks[ti].Chapters[ci].Title)
			refs = append(refs, chapRef{ti, ci})
		}
	}
	fit, hasFit := fitAudnexusChapters(m)
	tabs := layoutEditTabs(len(refs) > 0, hasFit)

	// dispOffset accounts for the Files tab (not a huh group, so not
	// counted in tabs).
	const dispOffset = 1
	const navHint = "pgup/pgdn switch tabs · alt+←/→ word · ctrl+w delete word"
	total := tabs.count()

	// input builds a Book data field whose description carries its static text, the suggestion's "was" line and live violations.
	input := func(field, title, static string) *huh.Input {
		key := editFieldKeys[field]
		desc := static
		if note := suggestionNote(extras.suggestions, field); note != "" {
			desc = withNotes(desc, []string{note})
		}
		return huh.NewInput().Key(key).Title(requiredTitle(title, field)).
			DescriptionFunc(func() string { return withNotes(desc, live().fieldNotes(field)) }, &state)
	}

	// explicit accessor so onLeave can normalize a typed name to its ISO
	// code and push it back into the field display
	langAcc := huh.NewPointerAccessor(&state.Language)
	langField := input(metadata.FieldLanguage, "Language", `ISO-639-3 code, e.g. eng; a name like "English" is converted on exit`).
		Validate(validateLanguage).
		Accessor(langAcc)

	bookFields := []huh.Field{
		input(metadata.FieldTitle, "Title", "").Value(&state.Title),
		input(metadata.FieldSubtitle, "Subtitle", "").Value(&state.Subtitle),
		input(metadata.FieldAuthor, "Author", `comma-separated, primary first; "\," keeps a comma in a name`).Value(&state.Author),
		input(metadata.FieldPublisher, "Publisher", "comma-separated, primary first").Value(&state.Publisher),
		input(metadata.FieldYear, "Year", "").Validate(validateYear).Value(&state.Year),
		input(metadata.FieldNarrator, "Narrator", `comma-separated, primary first; "\," keeps a comma in a name`).Value(&state.Narrator),
		input(metadata.FieldGenre, "Genre", "comma-separated, primary first").Value(&state.Genre),
		input(metadata.FieldSeries, "Series name", "").Value(&state.SeriesName),
		input(metadata.FieldSeriesPart, "Series part", "").Value(&state.SeriesPart),
		langField,
		input(metadata.FieldISBN, "ISBN", isbnNote(m)).Validate(validateISBN).Value(&state.ISBN),
		input(metadata.FieldASIN, "ASIN", "").Value(&state.ASIN),
		huh.NewInput().Key("g0_edition").Title("Edition").Value(&state.Edition),
		huh.NewSelect[metadata.ReleaseSource]().Key("g0_source").Title("Source").Options(
			huh.NewOption("WEB", metadata.ReleaseSourceWEB),
			huh.NewOption("CD", metadata.ReleaseSourceCD),
			huh.NewOption("VINYL", metadata.ReleaseSourceVinyl),
			huh.NewOption("CASSETTE", metadata.ReleaseSourceCassette),
		).Value(&state.Source),
	}
	if diff := adDiff(extras.removed); diff != "" {
		bookFields = append(bookFields, huh.NewNote().
			Title("Removed as advertising (not plot: ads, links, rip credits)").
			Description(diff))
	}
	bookFields = append(bookFields,
		huh.NewText().Key("g0_description").Title("Description").
			DescriptionFunc(func() string { return withNotes("", live().fieldNotes(metadata.FieldDescription)) }, &state).
			Value(&state.Description),
		huh.NewInput().Key("g0_cover").Title(requiredTitle("Cover", metadata.FieldCover)).
			DescriptionFunc(func() string { return withNotes(coverStatus(m), live().fieldNotes(metadata.FieldCover)) }, &state).
			Placeholder("leave blank to keep; or enter a new filepath/URL").Value(&coverPath),
	)

	// groupBounds: tab index -> [first, last] field keys, so pagedForm
	// can swallow tab/shift+tab at a tab's edge.
	groupBounds := map[int][2]string{}
	first, last := fieldBounds(bookFields)
	groupBounds[tabs.book] = [2]string{first, last}

	groups := []*huh.Group{
		huh.NewGroup(bookFields...).
			Title("Book data").Description(fmt.Sprintf("Tab %d of %d · * required · problems of the planned output show under each field · %s", tabs.book+1+dispOffset, total+dispOffset, navHint)),
	}

	var regexActions []formAction // nil when item has no chapters

	if tabs.chapters >= 0 {
		// LANDMINE: mutating the bound string alone doesn't refresh an
		// already-built Input's internal textinput buffer, so chapInputs
		// mirrors the *huh.Input values for the bulk-replace to push into.
		chapInputs := make([]*huh.Input, len(refs))
		chapFields := make([]huh.Field, 0, len(refs))
		multiTrack := len(m.Tracks) > 1
		for k, ref := range refs {
			ch := m.Tracks[ref.track].Chapters[ref.chapter]
			label := fmt.Sprintf("Chapter %d", ref.chapter+1)
			if multiTrack {
				label = fmt.Sprintf("Track %d · Chapter %d", ref.track+1, ref.chapter+1)
			}
			f := huh.NewInput().
				Key(fmt.Sprintf("g%d_%d", tabs.chapters, k)).
				Title(label).
				Description(fmt.Sprintf("%s – %s", formatDuration(ch.Start), formatDuration(ch.End))).
				Value(&titles[k])
			chapInputs[k] = f
			chapFields = append(chapFields, f)
		}
		refreshChapterFields := func() {
			for k := range chapInputs {
				chapInputs[k].Accessor(huh.NewPointerAccessor(&titles[k]))
			}
		}

		// Bulk rename: ctrl+r applies regex to every title, ctrl+z undoes
		// last replace. Both no-op silently (no room to surface an error
		// from a keybinding) rather than erroring.
		var regexSearch, regexReplace string
		var preReplace []string // snapshot from just before the last replace; nil if none yet
		applyRegex := func() {
			re, err := regexp.Compile(regexSearch)
			if regexSearch == "" || err != nil {
				return
			}
			prev := make([]string, len(titles))
			copy(prev, titles)
			for i := range titles {
				titles[i] = re.ReplaceAllString(titles[i], regexReplace)
			}
			preReplace = prev
			refreshChapterFields()
		}
		resetRegex := func() {
			if preReplace == nil {
				return
			}
			copy(titles, preReplace)
			preReplace = nil
			refreshChapterFields()
		}
		searchKey := fmt.Sprintf("g%d_regex_search", tabs.chapters)
		replaceKey := fmt.Sprintf("g%d_regex_replace", tabs.chapters)
		regexActions = []formAction{
			{binding: key.NewBinding(key.WithKeys("ctrl+r")), fields: map[string]bool{searchKey: true, replaceKey: true}, fn: applyRegex},
			{binding: key.NewBinding(key.WithKeys("ctrl+z")), fields: map[string]bool{searchKey: true, replaceKey: true}, fn: resetRegex},
		}

		regexFields := []huh.Field{
			huh.NewInput().Key(searchKey).
				Title("Regex Search").
				Description("Go regexp · ctrl+r applies to every chapter title below · ctrl+z undoes last replace").
				Validate(validateRegexPattern).
				Value(&regexSearch),
			huh.NewInput().Key(replaceKey).
				Title("Regex Replace").
				Description("replacement text, may use $1 etc. for capture groups · ctrl+r apply · ctrl+z undo").
				Value(&regexReplace),
		}
		chapFields = append(regexFields, chapFields...)
		first, last := fieldBounds(chapFields)
		groupBounds[tabs.chapters] = [2]string{first, last}

		groups = append(groups, huh.NewGroup(chapFields...).
			Title("Chapters").
			Description(fmt.Sprintf("Tab %d of %d · edit chapter titles · times read-only · %s", tabs.chapters+1+dispOffset, total+dispOffset, navHint)))
	}

	var fileChapters []metadata.Chapter
	if len(m.Tracks) == 1 {
		fileChapters = m.Tracks[0].Chapters
	}
	useAudnexus := hasFit && defaultUseAudnexus(fileChapters, fit)
	if tabs.audnexus >= 0 {
		useKey := fmt.Sprintf("g%d_use_audnexus", tabs.audnexus)
		groupBounds[tabs.audnexus] = [2]string{useKey, useKey}
		audLabel := fmt.Sprintf("Use the %d audnexus chapters", len(fit.Chapters))
		if fit.Fit == audnexus.FitNone {
			audLabel += " (duration does not match: timings may drift)"
		}
		groups = append(groups, huh.NewGroup(
			huh.NewSelect[bool]().Key(useKey).
				Title("Chapters to write").
				Description("audnexus chapters replace the file's (edits on the Chapters tab then do not apply)").
				Options(
					huh.NewOption(fmt.Sprintf("Keep the file's %d chapters", len(fileChapters)), false),
					huh.NewOption(audLabel, true),
				).Value(&useAudnexus),
			huh.NewNote().Title("File vs audnexus").Description(chapterCompare(fileChapters, fit)),
		).Title("Audnexus chapters").Description(fmt.Sprintf("Tab %d of %d · %s", tabs.audnexus+1+dispOffset, total+dispOffset, navHint)))
	}

	confirmWrite := true
	confirmKey := fmt.Sprintf("g%d_confirm", tabs.submit)
	groupBounds[tabs.submit] = [2]string{confirmKey, confirmKey}
	groups = append(groups, huh.NewGroup(
		huh.NewNote().
			Title("Submit").
			Description("You are responsible for the accuracy of every field.\n"+
				"pgup to review the other tabs before writing."),
		huh.NewNote().
			Title("Planned output").
			DescriptionFunc(func() string { return live().summary() }, &state),
		huh.NewConfirm().
			Key(confirmKey).
			Title("Write these files?").
			Affirmative("Yes, write").
			Negative("No, cancel").
			Value(&confirmWrite),
	).Title("Submit").Description(fmt.Sprintf("Tab %d of %d", tabs.submit+1+dispOffset, total+dispOffset)))

	// normalize on exit, not just at save time
	onLeave := map[string]func(){
		"g0_language": func() {
			if code, ok := resolveLanguage(state.Language); ok && code != state.Language {
				state.Language = code
				langField.Accessor(langAcc) // push normalized value into the field display
			}
		},
	}

	// paths come from already-gathered metadata, not a re-scan/filename parse
	if filesCfg == nil {
		filesCfg = newFilesTabConfig(ctx, fw, mi, m.Tracks)
	}

	form := huh.NewForm(groups...).WithShowHelp(true)
	formState, runErr := runPagedForm(ctx, in, out, form, tabs.submit, onLeave, regexActions, groupBounds, filesCfg, nil)
	if runErr != nil {
		return nil, false, runErr
	}
	aborted := formState == huh.StateAborted

	// applies onto a copy; m never mutated; runs even on abort so
	// in-progress edits can be saved to the session
	out2 := state.apply(m)

	if cp := strings.TrimSpace(coverPath); cp != "" {
		img, mime, loadErr := loadCover(ctx, cp)
		switch {
		case loadErr == nil:
			out2.CoverImage = img
			out2.CoverMIME = mime
		case aborted:
			// abort with a half-typed cover shouldn't fail the save: keep
			// existing cover, drop the bad path
		default:
			return nil, false, fmt.Errorf("transform: load cover %q: %w", cp, loadErr)
		}
	}

	for k, ref := range refs {
		out2.Tracks[ref.track].Chapters[ref.chapter].Title = strings.TrimSpace(titles[k])
	}
	// a preselected choice is not the user's decision until they submit; an abort keeps the file's chapters
	if hasFit && useAudnexus && !aborted {
		useAudnexusChapters(out2, fit.Chapters)
	}

	return out2, !aborted && confirmWrite, nil
}

// runConfirmForm asks one yes/no question in the TUI (the merge and FLAC re-encode prompts). aborted is true on ctrl+c.
func runConfirmForm(ctx context.Context, in io.Reader, out io.Writer, title, description string, def bool) (yes, aborted bool, err error) {
	answer := def
	form := huh.NewForm(huh.NewGroup(
		huh.NewConfirm().Key("g0_confirm").Title(title).Description(description).
			Affirmative("Yes").Negative("No").Value(&answer),
	))
	state, err := runPagedForm(ctx, in, out, form, 0, nil, nil, nil, nil, nil)
	if err != nil {
		return false, false, err
	}
	if state == huh.StateAborted {
		return false, true, nil
	}
	return answer, false, nil
}

// confirmForm is runConfirmForm as a seam, so tests can answer the prompts.
var confirmForm = runConfirmForm

// promptWriteChoices asks the interactive questions the flags answer otherwise: merge a split M4B and
// re-encode FLACs with an unset MD5. It updates opts for this item; aborted stops the item.
func promptWriteChoices(ctx context.Context, in io.Reader, out io.Writer, meta *metadata.Metadata, opts *transformOptions) (aborted bool, err error) {
	if isSplitM4B(meta) && !opts.Merge {
		yes, ab, err := confirmForm(ctx, in, out,
			fmt.Sprintf("Merge the %d M4B parts into one file?", len(meta.Tracks)),
			"RULES §6 wants a single M4B. zentag joins the parts losslessly (ffmpeg concat, no re-encode) when codec, profile,\n"+
				"sample rate and channels match; each part's chapters are kept, offset by the part's start.", true)
		if err != nil || ab {
			return ab, err
		}
		opts.Merge = yes
	}
	if !opts.FixFLACMD5 {
		var broken int
		for _, tr := range meta.Tracks {
			if flacMD5Broken(tr) {
				broken++
			}
		}
		if broken > 0 {
			yes, ab, err := confirmForm(ctx, in, out,
				fmt.Sprintf("Re-encode %d FLAC file(s) to repair the STREAMINFO MD5?", broken),
				"A missing or wrong MD5 is trumpable (RULES §6). zentag re-encodes losslessly with ffmpeg's FLAC encoder, which\n"+
					"writes a correct MD5, and accepts the result only if the decoded audio is identical.", true)
			if err != nil || ab {
				return ab, err
			}
			opts.FixFLACMD5 = yes
		}
	}
	return false, nil
}
