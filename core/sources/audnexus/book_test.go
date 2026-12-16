package audnexus

import (
	"context"
	"reflect"
	"testing"

	"github.com/znth-cx/zentag/core/metadata"
)

func TestBookToMetadata_FullMapping(t *testing.T) {
	b := book{
		ASIN:          "B08G9PRS1K",
		Authors:       []person{{Name: "Andy Weir"}},
		Narrators:     []person{{Name: "Ray Porter"}},
		PublisherName: "Audible Studios",
		Genres: []genre{
			{Name: "Science Fiction & Fantasy", Type: "genre"},
			{Name: "Space Opera", Type: "tag"},
		},
		ISBN:            "9781603935470",
		Language:        "english",
		FormatType:      "unabridged",
		ReleaseDate:     "2021-05-04T00:00:00.000Z",
		SeriesPrimary:   &series{Name: "Standalone", Position: "1"},
		SeriesSecondary: &series{Name: "Omnibus", Position: "1-3"},
		Subtitle:        "A Novel",
		Summary:         "<p>Full <b>synopsis</b>.</p>",
		Title:           "Project Hail Mary",
	}

	got := b.toMetadata(context.Background())

	want := &metadata.Metadata{
		MetadataOrigin: metadata.OriginAudnexus,
		Author:         []string{"Andy Weir"},
		Title:          "Project Hail Mary",
		Subtitle:       "A Novel",
		Publisher:      []string{"Audible Studios"},
		Year:           2021,
		Narrator:       []string{"Ray Porter"},
		Description:    "Full synopsis.",
		Genre:          []string{"Science Fiction & Fantasy", "Space Opera"},
		Series: []metadata.SeriesEntry{
			{Name: "Standalone", Part: "1"},
			{Name: "Omnibus", Part: "1-3"},
		},
		Language: "eng",
		ISBN:     "9781603935470",
		ASIN:     "B08G9PRS1K",
		Edition:  "",
	}

	if !reflect.DeepEqual(got, want) {
		t.Errorf("toMetadata() =\n%+v\nwant\n%+v", got, want)
	}
}

func TestBookToMetadata_AbridgedSetsEdition(t *testing.T) {
	b := book{FormatType: "abridged"}
	got := b.toMetadata(context.Background())
	if got.Edition != "Abridged" {
		t.Errorf("Edition = %q, want %q", got.Edition, "Abridged")
	}
}

func TestBookToMetadata_SinglePrimarySeries(t *testing.T) {
	b := book{SeriesPrimary: &series{Name: "Standalone", Position: "1"}}
	got := b.toMetadata(context.Background())
	want := []metadata.SeriesEntry{{Name: "Standalone", Part: "1"}}
	if !reflect.DeepEqual(got.Series, want) {
		t.Errorf("Series = %+v, want %+v", got.Series, want)
	}
}

func TestBookToMetadata_UnknownLanguageLeavesEmpty(t *testing.T) {
	b := book{Language: "not-a-real-language"}
	got := b.toMetadata(context.Background())
	if got.Language != "" {
		t.Errorf("Language = %q, want empty", got.Language)
	}
}

func TestBookToMetadata_UnparseableReleaseDateLeavesYearZero(t *testing.T) {
	b := book{ReleaseDate: "not-a-date"}
	got := b.toMetadata(context.Background())
	if got.Year != 0 {
		t.Errorf("Year = %d, want 0", got.Year)
	}
}

func TestBookToMetadata_DescriptionFallsBackToBlurb(t *testing.T) {
	b := book{Description: "Short &amp; plain blurb."}
	got := b.toMetadata(context.Background())
	if got.Description != "Short & plain blurb." {
		t.Errorf("Description = %q", got.Description)
	}
}

func TestBookToMetadata_DescriptionScrubbed(t *testing.T) {
	b := book{Summary: "<p><b>Brought to you by Penguin.</b><br /><br />A boy finds a dragon.</p>"}
	got := b.toMetadata(context.Background())
	if got.Description != "A boy finds a dragon." {
		t.Errorf("Description = %q", got.Description)
	}
}

func TestBookToMetadata_SeriesPositionNormalised(t *testing.T) {
	b := book{
		SeriesPrimary:   &series{Name: "The Stormlight Archive", Position: "Book 1"},
		SeriesSecondary: &series{Name: "  ", Position: "2"},
	}
	got := b.toMetadata(context.Background())
	want := []metadata.SeriesEntry{{Name: "The Stormlight Archive", Part: "1"}}
	if !reflect.DeepEqual(got.Series, want) {
		t.Errorf("Series = %+v, want %+v", got.Series, want)
	}
}

func TestBookToMetadata_DateOnlyReleaseDate(t *testing.T) {
	got := book{ReleaseDate: "2019-03-05"}.toMetadata(context.Background())
	if got.Year != 2019 {
		t.Errorf("Year = %d, want 2019", got.Year)
	}
}

func TestNormalizeSeriesPosition(t *testing.T) {
	tests := map[string]string{
		"1":                        "1",
		" 2 ":                      "2",
		"Book 1":                   "1",
		"book 12":                  "12",
		"Vol. 3":                   "3",
		"Volume 4":                 "4",
		"Part 2":                   "2",
		"#7":                       "7",
		"Band 5":                   "5",
		"Folge 120":                "120",
		"Tome 2":                   "2",
		"01":                       "1",
		"0.5":                      "0.5",
		"1.5":                      "1.5",
		"Book 2.5":                 "2.5",
		"1-3":                      "1-3",
		"1 - 3":                    "1-3",
		"4, Dramatized Adaptation": "4",
		"Book Two":                 "2",
		"Prequel":                  "Prequel",
		"":                         "",
	}
	for in, want := range tests {
		if got := NormalizeSeriesPosition(in); got != want {
			t.Errorf("NormalizeSeriesPosition(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestEditionSuggestion(t *testing.T) {
	tests := []struct {
		name string
		b    book
		want string
	}{
		{"unabridged", book{FormatType: "unabridged"}, ""},
		{"abridged", book{FormatType: "abridged"}, "Abridged"},
		{"abridged any case", book{FormatType: " Abridged "}, "Abridged"},
		{"graphic audio publisher", book{FormatType: "unabridged", PublisherName: "GraphicAudio"}, "GraphicAudio"},
		{"dramatized series", book{SeriesPrimary: &series{Name: "Dune (Dramatized Adaptation)"}}, "Full-Cast"},
		{"full cast subtitle", book{Subtitle: "A Full-Cast Production"}, "Full-Cast"},
		{"abridged beats full cast", book{FormatType: "abridged", Subtitle: "Full Cast Dramatisation"}, "Abridged"},
		{"fiction is not an edition", book{LiteratureType: "fiction"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.b.editionSuggestion(); got != tt.want {
				t.Errorf("editionSuggestion() = %q, want %q", got, tt.want)
			}
		})
	}
}
