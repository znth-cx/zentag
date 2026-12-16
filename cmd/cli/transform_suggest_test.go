package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/znth-cx/zentag/core/metadata"
)

func TestSuggestTitle(t *testing.T) {
	cases := []struct {
		name                   string
		title, subtitle        string
		wantTitle, wantSubtile string
	}{
		{"title case only", "the way of kings", "", "The Way of Kings", ""},
		{"E19 split and case", "the history of NASA: an iPhone story", "", "The History of NASA", "An iPhone Story"},
		{"known subtitle stripped", "Dune: The Desert Planet", "The Desert Planet", "Dune", "The Desert Planet"},
		{"known subtitle with dash", "Dune - the desert planet", "The Desert Planet", "Dune", "The Desert Planet"},
		{"colon tail is not the known subtitle", "Star Wars: Thrawn", "A Novel", "Star Wars: Thrawn", "A Novel"},
		{"GraphicAudio part kept on the title", "the stand: part one (1 of 5)", "", "The Stand (1 of 5)", "Part One"},
		{"part marker with known subtitle", "the stand (2 of 5)", "", "The Stand (2 of 5)", ""},
		{"title equal to subtitle untouched", "Same", "Same", "Same", "Same"},
		{"empty", "", "", "", ""},
		{"leading colon is not a split", ": odd", "", ": Odd", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotT, gotS := suggestTitle(c.title, c.subtitle, "eng")
			assert.Equal(t, c.wantTitle, gotT)
			assert.Equal(t, c.wantSubtile, gotS)
		})
	}
}

func TestSuggestTitle_Idempotent(t *testing.T) {
	t1, s1 := suggestTitle("the history of NASA: an iPhone story", "", "eng")
	t2, s2 := suggestTitle(t1, s1, "eng")
	assert.Equal(t, t1, t2)
	assert.Equal(t, s1, s2)
}

func TestApplySuggestions_RecordsChanges(t *testing.T) {
	m := &metadata.Metadata{Title: "the history of NASA: an iPhone story", Language: "eng"}
	got := applySuggestions(m)
	assert.Equal(t, "The History of NASA", m.Title)
	assert.Equal(t, "An iPhone Story", m.Subtitle)
	if assert.Len(t, got, 2) {
		assert.Equal(t, suggestion{Field: metadata.FieldTitle, From: "the history of NASA: an iPhone story", To: "The History of NASA",
			Why: "subtitle removed from the title (RULES §3/§4), APA title case"}, got[0])
		assert.Equal(t, metadata.FieldSubtitle, got[1].Field)
		assert.Empty(t, got[1].From)
	}

	m = &metadata.Metadata{Title: "the hobbit"}
	got = applySuggestions(m)
	if assert.Len(t, got, 1) {
		assert.Equal(t, "APA title case (RULES §3)", got[0].Why)
	}
	assert.Nil(t, applySuggestions(m), "already applied: nothing to suggest")
}

func TestSummarizeSuggestions(t *testing.T) {
	assert.Empty(t, summarizeSuggestions(nil))
	assert.Equal(t, "Suggested title: \"B\" (was \"b\"; case)\n", summarizeSuggestions([]suggestion{{Field: "title", From: "b", To: "B", Why: "case"}}))
}

func TestScrubAds_FileTextLosesAdsAndHTML(t *testing.T) {
	m := &metadata.Metadata{
		Description: `<p>A sweeping tale of <b>courage</b> &amp; loss.</p><p>Listen to more great titles at https://www.audible.com/ today!</p>`,
		Publisher:   []string{"Good Press", "Ripped by X"},
		Subtitle:    "A Novel",
	}
	removed := scrubAds(m)
	assert.Equal(t, "A sweeping tale of courage & loss.", m.Description, "E21: HTML stripped, ad removed")
	assert.Equal(t, []string{"Good Press"}, m.Publisher, "an all-ad value is dropped")
	assert.Equal(t, "A Novel", m.Subtitle)
	assert.Len(t, removed, 2)

	plain := &metadata.Metadata{Description: "Ripped by X"}
	scrubAds(plain)
	assert.Empty(t, plain.Description, "E13: COMM 'Ripped by X' is not a description")
	assert.Nil(t, scrubAds(&metadata.Metadata{Description: "Tom & Jerry go to town."}))
}

func TestSplitJoinCSV(t *testing.T) {
	assert.Equal(t, []string{"A", "B"}, splitCSV("A, B"))
	assert.Equal(t, []string{"Martin Luther King, Jr.", "B"}, splitCSV(`Martin Luther King\, Jr., B`))
	assert.Equal(t, []string{`C:\x`}, splitCSV(`C:\x`), "a backslash not before a comma is literal")
	assert.Nil(t, splitCSV(" , "))
	for _, vs := range [][]string{{"A", "B"}, {"King, Jr.", "B"}, {`a\b`}} {
		assert.Equal(t, vs, splitCSV(joinCSV(vs)), "round trip %q", vs)
	}
	assert.Equal(t, `King\, Jr., B`, joinCSV([]string{"King, Jr.", "B"}))
}

func TestSplitNames(t *testing.T) {
	assert.Equal(t, []string{"Christopher Hopper", "J.N. Chaney"}, splitNames([]string{"Christopher Hopper, J.N. Chaney"}))
	assert.Equal(t, []string{"Martin Luther King, Jr.", "Sam Smith"}, splitNames([]string{"Martin Luther King, Jr., Sam Smith"}))
	assert.Equal(t, []string{"A", "B"}, splitNames([]string{"A", "B"}))

	m := &metadata.Metadata{Title: "T", Author: []string{"Christopher Hopper, J.N. Chaney"}, Narrator: []string{"N"}}
	sugs := applySuggestions(m)
	assert.Equal(t, []string{"Christopher Hopper", "J.N. Chaney"}, m.Author)
	if assert.Len(t, sugs, 1) {
		assert.Equal(t, metadata.FieldAuthor, sugs[0].Field)
		assert.Equal(t, `Christopher Hopper\, J.N. Chaney`, sugs[0].From, "the was-line is typed back as one name")
	}
}

func TestApplySuggestions_SplitsGenres(t *testing.T) {
	m := &metadata.Metadata{Title: "T", Genre: []string{"First Contact, Military, Adventure, Space Opera"}}
	sugs := applySuggestions(m)
	assert.Equal(t, []string{"First Contact", "Military", "Adventure", "Space Opera"}, m.Genre)
	if assert.Len(t, sugs, 1) {
		assert.Equal(t, metadata.FieldGenre, sugs[0].Field)
		assert.Equal(t, "First Contact, Military, Adventure, Space Opera", sugs[0].To)
	}
	assert.Equal(t, "First Contact;Military;Adventure;Space Opera", metadata.JoinTags(m.Genre), "written ';'-separated")

	m = &metadata.Metadata{Title: "T", Genre: []string{"Fantasy", "Horror"}}
	assert.Empty(t, applySuggestions(m), "already separate genres are left alone")
}

func TestTonePartSuggestion(t *testing.T) {
	tags := []metadata.TagItem{{Key: "----:com.pilabor.tone:PART", Value: "6"}}
	m := &metadata.Metadata{Series: []metadata.SeriesEntry{{Name: "Ruins of the Earth"}}, FileTags: tags}
	s, found := tonePartSuggestion(m, false)
	assert.Nil(t, s)
	assert.Equal(t, "6", found)
	assert.Empty(t, m.Series[0].Part, "not filled without the option")

	s, _ = tonePartSuggestion(m, true)
	if assert.NotNil(t, s) {
		assert.Equal(t, metadata.FieldSeriesPart, s.Field)
	}
	assert.Equal(t, "6", m.Series[0].Part)

	s, found = tonePartSuggestion(&metadata.Metadata{Series: []metadata.SeriesEntry{{Name: "S", Part: "2"}}, FileTags: tags}, true)
	assert.Nil(t, s, "an existing part wins")
	assert.Empty(t, found)
	assert.Equal(t, "3", metadata.TonePart([]metadata.TagItem{{Key: "TXXX:PART", Value: " 3 "}}))
	assert.Empty(t, metadata.TonePart([]metadata.TagItem{{Key: "PART", Value: "3"}}), "Vorbis PART is a classical work part")
}
