package mediainfo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/metadata"
)

// m1mJSON is MediaInfo 26.05's view of a mutagen-tagged M4B (trimmed), plus a cover and a menu.
const m1mJSON = `{"creatingLibrary":{"name":"MediaInfoLib","version":"26.05"},"media":{"track":[
 {"@type":"General","Format":"MPEG-4","Title":"M1 Title","Performer":"M1 Author","Composer":"M1 Narrator","Publisher":"M1 Publisher",
  "Recorded_Date":"2019","ISBN":"9780306406157","Cover":"Yes","Description":{"@dt":"binary.base64","#value":"QQlC"},
  "Genre":["Fiction","Drama"],"extra":{"SERIESPART":"1","YEAR":"2019","SERIES":"M1 Series","ASIN":"B00M1ASINX"}},
 {"@type":"Audio","Format":"AAC","Duration":"0.500","StreamSize":"3875","BitRate":"61878","Language":"en"},
 {"@type":"Menu"},{"@type":"Menu"}]}}`

func TestParseReport_ValuesAndTechnical(t *testing.T) {
	r, err := ParseReport([]byte(m1mJSON))
	require.NoError(t, err)
	assert.Equal(t, "26.05", r.Version)
	assert.Equal(t, 2, r.Menus)
	assert.Equal(t, "A\tB", r.General.Get("Description"), "base64 values (control characters) are decoded")
	assert.Equal(t, "Fiction / Drama", r.General.Get("Genre"), "repeated values join with \" / \" as MediaInfo's text view does")
	assert.Equal(t, "M1 Series", r.Get("General.extra.series"), "extra keys match case-insensitively")
	tech := r.Technical()
	assert.Equal(t, TechnicalInfo{Container: "MPEG-4", Codec: "AAC", Bitrate: 62, DurationMs: 500, AudioBytes: 3875}, tech)
}

// Atmos comes from MediaInfo's bitstream parse (MediaInfo 26.05 on E-AC-3 JOC in MP4 and raw .ec3; TrueHD Atmos), never from dec3.
func TestTechnical_Atmos(t *testing.T) {
	for name, c := range map[string]struct {
		audio string
		want  bool
	}{
		"E-AC-3 JOC in MP4": {`"Format":"E-AC-3","Format_Commercial_IfAny":"Dolby Digital Plus with Dolby Atmos","Format_AdditionalFeatures":"JOC"`, true},
		"features only":     {`"Format":"E-AC-3","Format_AdditionalFeatures":"JOC"`, true},
		"older Format":      {`"Format":"E-AC-3 JOC"`, true},
		"TrueHD Atmos":      {`"Format":"MLP FBA","Format_Commercial_IfAny":"Dolby TrueHD with Dolby Atmos","Format_AdditionalFeatures":"16-ch"`, true},
		"plain DD+":         {`"Format":"E-AC-3","Format_Commercial_IfAny":"Dolby Digital Plus"`, false},
		"AAC":               {`"Format":"AAC"`, false},
	} {
		r, err := ParseReport([]byte(`{"media":{"track":[{"@type":"General","Format":"MPEG-4"},{"@type":"Audio",` + c.audio + `}]}}`))
		require.NoError(t, err, name)
		assert.Equal(t, c.want, r.Technical().Atmos, name)
	}
}

func TestVisibility_M4BKeys(t *testing.T) {
	r, err := ParseReport([]byte(m1mJSON))
	require.NoError(t, err)
	v := r.Visibility("M4B")
	for field, want := range map[string]string{
		metadata.FieldAuthor: "M1 Author", metadata.FieldNarrator: "M1 Narrator", metadata.FieldTitle: "M1 Title",
		metadata.FieldYear: "2019", metadata.FieldSeries: "M1 Series", metadata.FieldSeriesPart: "1",
		metadata.FieldISBN: "9780306406157", metadata.FieldASIN: "B00M1ASINX", metadata.FieldLanguage: "en",
	} {
		s, ok := v.Field(field)
		require.True(t, ok, field)
		assert.True(t, s.Visible, field)
		assert.Equal(t, want, s.Value, field)
	}
	assert.True(t, v.Visible("©ART", "M1 Author"))
	assert.False(t, v.Visible("©ART", "Someone Else"))
	assert.True(t, v.Cover)
	assert.True(t, v.CoverJudged)
	s, _ := v.Location("----:com.apple.iTunes:SERIES-PART")
	assert.Equal(t, "General.extra.SERIESPART", s.Key, "MediaInfo drops the hyphen")
	s, _ = v.Location("----:com.apple.iTunes:SUBTITLE")
	assert.False(t, s.Visible)
	assert.True(t, s.Judged)
}

// Other MediaInfo versions may spell keys differently; the aliases are accepted.
func TestVisibility_AliasKeys(t *testing.T) {
	r, err := ParseReport([]byte(`{"media":{"track":[{"@type":"General","Format":"MPEG-4","extra":{"SERIES-PART":"2","ISBN":"9780306406157"}},{"@type":"Audio"}]}}`))
	require.NoError(t, err)
	v := r.Visibility("M4B")
	s, _ := v.Field(metadata.FieldSeriesPart)
	assert.True(t, s.Visible)
	assert.Equal(t, "General.extra.SERIES-PART", s.Key)
	s, _ = v.Field(metadata.FieldISBN)
	assert.Equal(t, "General.extra.ISBN", s.Key)
}

// General.Cover needs MediaInfo >= 25.07; before that the cover is not judged.
func TestVisibility_CoverNeedsMediaInfo2507(t *testing.T) {
	r, err := ParseReport([]byte(`{"creatingLibrary":{"version":"24.12"},"media":{"track":[{"@type":"General","Format":"MPEG-4"},{"@type":"Audio"}]}}`))
	require.NoError(t, err)
	v := r.Visibility("M4B")
	assert.False(t, v.CoverJudged)
	s, _ := v.Field(metadata.FieldCover)
	assert.False(t, s.Judged)
	assert.True(t, r.AtLeast(24, 12))
	assert.False(t, r.AtLeast(25, 7))
}

func TestKeyTable_EveryRequiredFieldHasAKey(t *testing.T) {
	for _, format := range []string{"M4B", "MP3", "FLAC"} {
		for _, field := range []string{metadata.FieldAuthor, metadata.FieldTitle, metadata.FieldYear, metadata.FieldNarrator,
			metadata.FieldSeries, metadata.FieldSeriesPart, metadata.FieldLanguage, metadata.FieldISBN, metadata.FieldASIN} {
			row, ok := RequiredRow(format, field)
			if assert.True(t, ok, "%s %s", format, field) {
				assert.NotEmpty(t, row.Keys, "%s %s", format, field)
			}
		}
	}
	_, ok := RequiredRow("M4B", metadata.FieldCover)
	assert.True(t, ok)
}

func TestTagSet_NamedKeysPerFormat(t *testing.T) {
	r, err := ParseReport([]byte(m1mJSON))
	require.NoError(t, err)
	tags := r.TagSet()
	assert.Equal(t, "M4B", tags.Format)
	assert.Equal(t, []string{"M1 Author"}, tags.Author)
	assert.Equal(t, []string{"M1 Narrator"}, tags.Narrator)
	assert.Equal(t, 2019, tags.Year)
	assert.Equal(t, "en", tags.Language)
	assert.Equal(t, []metadata.SeriesEntry{{Name: "M1 Series", Part: "1"}}, tags.Series)
	assert.Equal(t, "©ART", tags.Provenance[metadata.FieldAuthor].Location, "MediaInfo's key is mapped back to the key-table location")
	assert.False(t, tags.Provenance[metadata.FieldAuthor].Legacy)

	flac, err := ParseReport([]byte(`{"media":{"track":[{"@type":"General","Format":"FLAC","WrittenBy":"F Author","Performer":"F Artist","extra":{"NARRATOR":"F Narrator"}},{"@type":"Audio","Language":"en"}]}}`))
	require.NoError(t, err)
	ft := flac.TagSet()
	assert.Equal(t, []string{"F Author"}, ft.Author, "FLAC AUTHOR is WrittenBy; Performer is ARTIST")
	assert.Equal(t, "AUTHOR", ft.Provenance[metadata.FieldAuthor].Location)
	assert.Equal(t, []string{"F Narrator"}, ft.Narrator)
}
