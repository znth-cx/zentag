package metadata

import (
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestMetadataOriginConstants(t *testing.T) {
	assert.EqualValues(t, "user_args", OriginUserArgs)
	assert.EqualValues(t, "audnexus", OriginAudnexus)
	assert.EqualValues(t, "file_metadata", OriginFileMetadata)
}

func TestReleaseSourceConstants(t *testing.T) {
	assert.EqualValues(t, "WEB", ReleaseSourceWEB)
	assert.EqualValues(t, "CD", ReleaseSourceCD)
	assert.EqualValues(t, "VINYL", ReleaseSourceVinyl)
}

func TestMetadataZeroValue(t *testing.T) {
	var m Metadata

	assert.Equal(t, 0, m.Year, "zero Year means unset")
	assert.Nil(t, m.Author)
	assert.Nil(t, m.Tracks)
	assert.Nil(t, m.Series)
	assert.Empty(t, m.MetadataOrigin)
	assert.Empty(t, m.Source)
}

func TestMetadataFullConstruction(t *testing.T) {
	m := Metadata{
		OriginalPath:   "/books/example",
		MetadataOrigin: OriginFileMetadata,
		Author:         []string{"Primary Author", "Second Author"},
		Title:          "Example Title",
		Subtitle:       "Example Subtitle",
		Publisher:      []string{"Example Publisher"},
		Year:           2019,
		Narrator:       []string{"Primary Narrator"},
		Description:    "Synopsis text.",
		Genre:          []string{"Fantasy"},
		Series: []SeriesEntry{
			{Name: "Example Series", Part: "1"},
		},
		Language:   "en",
		ISBN:       "9780000000000",
		ASIN:       "B000000000",
		CoverImage: []byte{0xFF, 0xD8},
		CoverMIME:  "image/jpeg",
		Edition:    "Abridged",
		Source:     ReleaseSourceWEB,
		Tracks: []Track{
			{
				Path:       "/books/example/file.m4b",
				PartNumber: 0,
				Container:  "M4B",
				Codec:      "AAC",
				Bitrate:    128,
				Chapters: []Chapter{
					{Title: "Chapter 1", Start: 0, End: 10 * time.Minute},
				},
			},
		},
	}

	assert.Equal(t, "Primary Author", m.Author[0])
	assert.Equal(t, "Primary Narrator", m.Narrator[0])
	assert.Equal(t, 2019, m.Year)
	assert.Len(t, m.Tracks, 1)
	assert.Equal(t, "Chapter 1", m.Tracks[0].Chapters[0].Title)
	assert.Equal(t, 10*time.Minute, m.Tracks[0].Chapters[0].End)
}

func TestAverageBitrate(t *testing.T) {
	tests := []struct {
		name   string
		tracks []Track
		want   int
	}{
		{"empty", nil, 0},
		{"single CBR exact", []Track{{DurationMs: 1000, AudioBytes: 16000, Bitrate: 128}}, 128},
		{"weighted by bytes and duration", []Track{
			{DurationMs: 60_000, AudioBytes: 60 * 128_000 / 8},
			{DurationMs: 180_000, AudioBytes: 180 * 64_000 / 8},
		}, 80},
		{"rounds to nearest", []Track{{DurationMs: 1000, AudioBytes: 8063}}, 65},
		{"fallback duration-weighted probed bitrate", []Track{
			{DurationMs: 1000, Bitrate: 100},
			{DurationMs: 3000, Bitrate: 60},
		}, 70},
		{"fallback equal weights", []Track{{Bitrate: 100}, {Bitrate: 50}}, 75},
		{"fallback ignores unknown bitrate", []Track{{Bitrate: 0}, {Bitrate: 50}}, 50},
		{"all unknown", []Track{{}, {}}, 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, AverageBitrate(tt.tracks))
		})
	}
}

func TestTotalDurationMs(t *testing.T) {
	assert.Equal(t, int64(3000), TotalDurationMs([]Track{{DurationMs: 1000}, {DurationMs: 2000}}))
	assert.Equal(t, int64(0), TotalDurationMs([]Track{{DurationMs: 1000}, {}}))
	assert.Equal(t, int64(0), TotalDurationMs(nil))
}

// TestMetadata_JSONV1SessionStillLoads: a v1 session (no new keys) decodes, and new keys are omitted when unset.
func TestMetadata_JSONV1SessionStillLoads(t *testing.T) {
	v1 := `{"OriginalPath":"/b","MetadataOrigin":"session","Author":["A"],"Title":"T","Subtitle":"","Publisher":null,"Year":2020,
"Narrator":["N"],"Description":"","Genre":null,"Series":[{"Name":"S","Part":"1"}],"Language":"eng","ISBN":"","ASIN":"B000000000",
"CoverImage":null,"CoverMIME":"","Edition":"","Source":"WEB","Tracks":[{"Path":"/b/x.m4b","PartNumber":0,"Container":"M4B","Codec":"AAC","Bitrate":64,
"Chapters":[{"Title":"C1","Start":0,"End":1000000000}]}],"AudnexusChapterCount":3}`
	var m Metadata
	require.NoError(t, json.Unmarshal([]byte(v1), &m))
	assert.Equal(t, "T", m.Title)
	assert.Equal(t, 64, m.Tracks[0].Bitrate)
	assert.Nil(t, m.Provenance)
	assert.Nil(t, m.Audnexus)

	out, err := json.Marshal(Metadata{Tracks: []Track{{Path: "x"}}})
	require.NoError(t, err)
	for _, key := range []string{"Provenance", "FileTags", "CoverCount", "Discs", "DiscLayout", "Audnexus", "DurationMs", "AudioBytes", "ChapterSource", "ChapterKinds", "NeroChapters", "FLACMD5", "Disc"} {
		assert.NotContains(t, string(out), `"`+key+`":`, "unset %s must be omitted", key)
	}
	// existing keys keep their Go-name spelling
	for _, key := range []string{`"OriginalPath"`, `"Tracks"`, `"AudnexusChapterCount"`, `"PartNumber"`} {
		assert.Contains(t, string(out), key)
	}
}

func TestMetadata_JSONRoundTripsNewFields(t *testing.T) {
	match := false
	visible := true
	in := Metadata{
		Discs:      2,
		DiscLayout: DiscLayoutDirs,
		Provenance: map[string]FieldSource{FieldAuthor: {Location: "©ART", Raw: []string{`A\;B;C`}, Visible: &visible}},
		FileTags:   []TagItem{{Key: "©too", Value: "Lavf"}},
		CoverCount: 1,
		Audnexus:   &AudnexusInfo{RuntimeMs: 5000, ReleaseYear: 2021, Chapters: []Chapter{{Title: "Intro"}}},
		Tracks: []Track{{
			Disc: 1, DurationMs: 1000, AudioBytes: 8000,
			ChapterSource: ChapterSourceQT, ChapterKinds: []ChapterSource{ChapterSourceQT, ChapterSourceNero},
			NeroChapters: []Chapter{{Title: "x"}}, FLACMD5: "00", FLACMD5Match: &match,
		}},
	}
	data, err := json.Marshal(in)
	require.NoError(t, err)
	var out Metadata
	require.NoError(t, json.Unmarshal(data, &out))
	assert.Equal(t, in, out)
}
