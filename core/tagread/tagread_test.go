package tagread

import (
	"context"
	"encoding/binary"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/internal/taglib"
)

// fakeFile is a tagFile with canned TagLib answers.
type fakeFile struct {
	kind   taglib.Kind
	props  taglib.Properties
	items  []taglib.MP4Item
	mdhd   string
	qt     []taglib.Chapter
	nero   []taglib.Chapter
	frames []taglib.ID3Frame
	fields map[string][]string
	md5    [16]byte
}

func (f *fakeFile) Kind() taglib.Kind                       { return f.kind }
func (f *fakeFile) Close() error                            { return nil }
func (f *fakeFile) Properties() (taglib.Properties, error)  { return f.props, nil }
func (f *fakeFile) MP4Items() ([]taglib.MP4Item, error)     { return f.items, nil }
func (f *fakeFile) MP4MediaLanguage() (string, error)       { return f.mdhd, nil }
func (f *fakeFile) ID3v2Frames() ([]taglib.ID3Frame, error) { return f.frames, nil }
func (f *fakeFile) XiphFields() (map[string][]string, error) {
	return f.fields, nil
}
func (f *fakeFile) FLACMD5() ([16]byte, error) { return f.md5, nil }
func (f *fakeFile) MP4Chapters(k taglib.ChapterKind) ([]taglib.Chapter, error) {
	if k == taglib.ChapterNero {
		return f.nero, nil
	}
	return f.qt, nil
}

func useFake(t *testing.T, f *fakeFile) {
	t.Helper()
	old := openFile
	openFile = func(string) (tagFile, error) { return f, nil }
	t.Cleanup(func() { openFile = old })
}

func text(key string, vals ...string) taglib.MP4Item {
	return taglib.MP4Item{Key: key, Type: taglib.MP4TypeText, Values: vals}
}

func TestReadMP4_RULESLocationsAndProvenance(t *testing.T) {
	useFake(t, &fakeFile{
		kind:  taglib.KindMP4,
		props: taglib.Properties{Length: 30 * time.Second},
		items: []taglib.MP4Item{
			text("©ART", "Jane Doe;John Roe"),
			text("©nam", "The Book"),
			text("©day", "2021-05-04"),
			text("©wrt", "Nora Narrator"),
			text(freeform+"SERIES", `Saga\;One`),
			text(freeform+"SERIES-PART", "1"),
			text(freeform+"ISBN", "9780306406157"),
			text("----:com.apple.iTunes:asin", "B00TESTASI"), // freeform name case differs between writers
			text(freeform+"ZENTAG", "v0.3.1"),
			text("©too", "Lavf60"),
			{Key: "covr", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: taglib.CoverJPEG, Data: []byte{0xff, 0xd8, 0xff}}, {Format: taglib.CoverPNG, Data: []byte("\x89PNG")}}},
			{Key: "disk", Type: taglib.MP4TypeIntPair, Values: []string{"1", "2"}},
		},
		mdhd: "fra",
		qt:   []taglib.Chapter{{Title: "One", Start: 0}, {Title: "Two", Start: 10 * time.Second}},
	})
	f, err := Read(context.Background(), "book.m4b", Options{})
	require.NoError(t, err)

	assert.Equal(t, "M4B", f.Format)
	assert.Equal(t, []string{"Jane Doe", "John Roe"}, f.Author)
	assert.Equal(t, "The Book", f.Title)
	assert.Equal(t, 2021, f.Year)
	assert.Equal(t, []string{"Nora Narrator"}, f.Narrator)
	assert.Equal(t, []metadata.SeriesEntry{{Name: "Saga;One", Part: "1"}}, f.Series)
	assert.Equal(t, "fra", f.Language)
	assert.Equal(t, "B00TESTASI", f.ASIN)
	assert.Equal(t, "v0.3.1", f.ZentagVersion)
	assert.Equal(t, 1, f.Disc)
	assert.Equal(t, 2, f.DiscTotal)
	require.Len(t, f.Covers, 2)
	assert.Equal(t, "image/jpeg", f.Covers[0].MIME)
	assert.Equal(t, "image/png", f.Covers[1].MIME)

	assert.Equal(t, metadata.FieldSource{Location: "©ART", Raw: []string{"Jane Doe;John Roe"}}, f.Provenance[metadata.FieldAuthor])
	assert.Equal(t, `Saga\;One`, f.Provenance[metadata.FieldSeries].Raw[0], "raw keeps the RULES escapes")
	assert.Equal(t, "mdhd", f.Provenance[metadata.FieldLanguage].Location)
	assert.Equal(t, "----:com.apple.iTunes:asin", f.Provenance[metadata.FieldASIN].Location, "location is spelled as found")
	assert.Contains(t, f.Items, metadata.TagItem{Key: "©too", Value: "Lavf60"})

	require.Len(t, f.QTChapters, 2)
	assert.Equal(t, 10*time.Second, f.QTChapters[0].End, "End is the next start")
	assert.Equal(t, 30*time.Second, f.QTChapters[1].End, "last chapter ends at the duration")
	assert.Nil(t, f.NeroChapters)
}

func TestReadMP4_FallbacksAndLegacy(t *testing.T) {
	useFake(t, &fakeFile{
		kind: taglib.KindMP4,
		items: []taglib.MP4Item{
			text(freeform+"AUTHOR", "Old Author"),
			text(freeform+"NARRATOR", "Old Narrator"),
			text(freeform+"LANGUAGE", "English"),
			text("©alb", "Album Title"),
			text(freeform+"YEAR", "2019"),
			text("CDEK", "B00JUNK123"),
		},
		mdhd: "und",
	})
	f, err := Read(context.Background(), "book.m4b", Options{})
	require.NoError(t, err)
	assert.Equal(t, []string{"Old Author"}, f.Author)
	assert.Equal(t, metadata.FieldSource{Location: freeform + "AUTHOR", Legacy: true, Raw: []string{"Old Author"}}, f.Provenance[metadata.FieldAuthor])
	assert.True(t, f.Provenance[metadata.FieldNarrator].Legacy)
	assert.Equal(t, "©alb", f.Provenance[metadata.FieldTitle].Location)
	assert.Equal(t, freeform+"YEAR", f.Provenance[metadata.FieldYear].Location)
	assert.Equal(t, 2019, f.Year)
	assert.Equal(t, "eng", f.Language, "an und mdhd counts as missing, so the legacy freeform is used")
	assert.Equal(t, metadata.FieldSource{Location: freeform + "LANGUAGE", Legacy: true, Raw: []string{"English"}}, f.Provenance[metadata.FieldLanguage])
	assert.Empty(t, f.ASIN, "CDEK is a greedy-only fallback")

	g, err := Read(context.Background(), "book.m4b", Options{Greedy: true})
	require.NoError(t, err)
	assert.Equal(t, "B00JUNK123", g.ASIN)
	assert.Equal(t, "CDEK", g.Provenance[metadata.FieldASIN].Location)
}

func TestReadMP4_UndeterminedLanguageKeepsRaw(t *testing.T) {
	useFake(t, &fakeFile{kind: taglib.KindMP4, items: []taglib.MP4Item{text("©nam", "T")}, mdhd: "und"})
	f, err := Read(context.Background(), "book.m4b", Options{})
	require.NoError(t, err)
	assert.Empty(t, f.Language)
	assert.Equal(t, metadata.FieldSource{Location: "mdhd", Raw: []string{"und"}}, f.Provenance[metadata.FieldLanguage])
}

func TestReadMP4_MultipleDataChildren(t *testing.T) {
	useFake(t, &fakeFile{kind: taglib.KindMP4, items: []taglib.MP4Item{text("©ART", "A", "B")}})
	f, err := Read(context.Background(), "book.m4b", Options{})
	require.NoError(t, err)
	assert.Equal(t, []string{"A", "B"}, f.Author)
	assert.Equal(t, []string{"A", "B"}, f.Provenance[metadata.FieldAuthor].Raw, "one Raw entry per data child (multi_value_atoms)")
}

// atom renders an ilst child with one data child per payload.
func atom(name string, typ uint32, payloads ...[]byte) []byte {
	var body []byte
	for _, p := range payloads {
		d := make([]byte, 16, 16+len(p))
		binary.BigEndian.PutUint32(d, uint32(16+len(p)))
		copy(d[4:], "data")
		binary.BigEndian.PutUint32(d[8:], typ)
		body = append(body, append(d, p...)...)
	}
	h := make([]byte, 8)
	binary.BigEndian.PutUint32(h, uint32(8+len(body)))
	copy(h[4:], name)
	return append(h, body...)
}

// Items TagLib cannot parse come back Unparsed with their atom bytes; their values still count at that location.
func TestReadMP4_UnparsedItemsKeepTheirValues(t *testing.T) {
	utf16be := []byte{0, 'J', 0, 'o', 0, 0xe9} // "Joé"
	useFake(t, &fakeFile{kind: taglib.KindMP4, items: []taglib.MP4Item{
		{Key: "©ART", Unparsed: true, Raw: atom("©ART", 2, utf16be)},
		{Key: "©day", Unparsed: true, Raw: atom("©day", 21, []byte{0x07, 0xe3})},
		{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"Parsed"}},
		{Key: "©nam", Unparsed: true, Raw: atom("©nam", 1, []byte("Raw duplicate"))},
		{Key: "----:com.apple.iTunes:", Unparsed: true, Raw: atom("----", 1, []byte("nameless"))},
	}})
	f, err := Read(context.Background(), "book.m4b", Options{})
	require.NoError(t, err)
	assert.Equal(t, []string{"Joé"}, f.Author)
	assert.Equal(t, metadata.FieldSource{Location: "©ART", Raw: []string{"Joé"}}, f.Provenance[metadata.FieldAuthor])
	assert.Equal(t, 2019, f.Year, "a foreign-typed (integer) ©day still holds the year")
	assert.Equal(t, "Parsed", f.Title, "a parsed item wins over a raw one of the same key")
	assert.Contains(t, f.Items, metadata.TagItem{Key: "----:com.apple.iTunes:", Value: "nameless"})
}

func TestReadMPEG_Frames(t *testing.T) {
	jpeg := []byte{0xff, 0xd8, 0xff, 0xe0, 1, 2, 3}
	apic := append([]byte("APIC\x00\x00\x00\x00\x00\x00"), append([]byte("\x00image/jpeg\x00\x03desc\x00"), jpeg...)...)
	useFake(t, &fakeFile{
		kind:  taglib.KindMPEG,
		props: taglib.Properties{SampleRate: 44100},
		frames: []taglib.ID3Frame{
			{ID: "TIT2", Text: []string{"The Book"}},
			{ID: "TPE1", Text: []string{"Jane Doe", "John Roe"}},
			{ID: "TDRC", Text: []string{"2020"}},
			{ID: "TLAN", Text: []string{"eng"}},
			{ID: "TXXX", Description: "NARRATOR", Text: []string{"Nora"}},
			{ID: "TXXX", Description: "SERIES-PART", Text: []string{"2"}},
			{ID: "TXXX", Description: "series", Text: []string{"Saga"}},
			{ID: "TXXX", Description: "AUTHOR", Text: []string{"Legacy Author"}},
			{ID: "COMM", Description: "ID3v1 Comment", Language: "eng", Text: []string{"Ripped by X"}},
			{ID: "COMM", Language: "eng", Text: []string{"A synopsis."}},
			{ID: "TRCK", Text: []string{"3/12"}},
			{ID: "APIC", Text: []string{"[image/jpeg]"}, Raw: apic},
			{ID: "WXXX", Text: []string{"http://ripper.example"}, Raw: []byte("WXXX")},
			{ID: "PRIV", Text: []string{"[priv]"}, Raw: []byte("PRIV")},
		},
	})
	f, err := Read(context.Background(), "a.mp3", Options{})
	require.NoError(t, err)
	assert.Equal(t, "MP3", f.Format)
	assert.Equal(t, []string{"Jane Doe", "John Roe"}, f.Author)
	assert.Equal(t, []string{"Jane Doe", "John Roe"}, f.Provenance[metadata.FieldAuthor].Raw, "NUL-separated ID3 values stay separate")
	assert.Equal(t, "TXXX:NARRATOR", f.Provenance[metadata.FieldNarrator].Location, "TCOM missing: the optional location is used")
	assert.Equal(t, []metadata.SeriesEntry{{Name: "Saga", Part: "2"}}, f.Series)
	assert.Equal(t, "TXXX:series", f.Provenance[metadata.FieldSeries].Location)
	assert.Equal(t, "A synopsis.", f.Description, "only the undescribed COMM is the description")
	assert.Equal(t, 3, f.Track)
	assert.Equal(t, 12, f.TrackTotal)
	require.Len(t, f.Covers, 1)
	assert.Equal(t, jpeg, f.Covers[0].Data)
	assert.Contains(t, f.Items, metadata.TagItem{Key: "COMM:ID3v1 Comment", Value: "Ripped by X"})
	assert.Contains(t, f.Items, metadata.TagItem{Key: "WXXX", Value: "http://ripper.example"})
	assert.Contains(t, f.Items, metadata.TagItem{Key: "TXXX:AUTHOR", Value: "Legacy Author"})
	for _, it := range f.Items {
		assert.NotEqual(t, "PRIV", it.Key, "binary frames are not text items")
	}
}

func TestReadFLAC_Fields(t *testing.T) {
	var md5 [16]byte
	md5[0] = 0xab
	useFake(t, &fakeFile{
		kind: taglib.KindFLAC,
		fields: map[string][]string{
			"ARTIST":     {"Jane Doe"},
			"TITLE":      {"The Book"},
			"DATE":       {"2018"},
			"NARRATOR":   {"Nora", "Other"},
			"LANGUAGE":   {"deu"},
			"ASIN":       {"B00TESTASI"},
			"CHAPTER001": {"00:00:00.000"},
		},
		md5: md5,
	})
	f, err := Read(context.Background(), "a.flac", Options{})
	require.NoError(t, err)
	assert.Equal(t, "FLAC", f.Format)
	assert.Equal(t, "ARTIST", f.Provenance[metadata.FieldAuthor].Location, "AUTHOR missing: ARTIST is the fallback (tag_location)")
	assert.Equal(t, "DATE", f.Provenance[metadata.FieldYear].Location)
	assert.Equal(t, 2018, f.Year)
	assert.Equal(t, []string{"Nora", "Other"}, f.Provenance[metadata.FieldNarrator].Raw, "repeated Vorbis fields stay separate")
	assert.Equal(t, "deu", f.Language)
	assert.True(t, f.HasChapterFrames)
	assert.Equal(t, "ab000000000000000000000000000000", f.FLACMD5)
}

// TagLib opens any .mp3 as MPEG, even one without audio frames; that is not a readable audio file.
func TestReadMPEG_NoFramesIsInvalid(t *testing.T) {
	useFake(t, &fakeFile{kind: taglib.KindMPEG})
	_, err := Read(context.Background(), "empty.mp3", Options{})
	assert.ErrorIs(t, err, taglib.ErrInvalidFile)
}

func TestRead_UnsupportedKind(t *testing.T) {
	useFake(t, &fakeFile{kind: taglib.KindOther})
	_, err := Read(context.Background(), "a.ogg", Options{})
	assert.ErrorIs(t, err, ErrUnsupported)
}

// TestRead_RealFiles runs the real TagLib over the committed internal/taglib fixtures (made by ffmpeg/mutagen).
func TestRead_RealFiles(t *testing.T) {
	dir := filepath.Join("..", "..", "internal", "taglib", "testdata")
	m4b, err := Read(context.Background(), filepath.Join(dir, "zt-aac.m4b"), Options{})
	require.NoError(t, err)
	assert.Equal(t, "M4B", m4b.Format)
	assert.Equal(t, "Junk Title", m4b.Title)
	assert.Equal(t, []string{"Junk Artist"}, m4b.Author)
	assert.Len(t, m4b.QTChapters, 3)
	assert.Len(t, m4b.NeroChapters, 3)
	assert.Equal(t, "Middle", m4b.QTChapters[1].Title)

	mp3, err := Read(context.Background(), filepath.Join(dir, "zt.mp3"), Options{})
	require.NoError(t, err)
	assert.Equal(t, "MP3", mp3.Format)
	assert.Equal(t, "Junk Title", mp3.Title)

	flac, err := Read(context.Background(), filepath.Join(dir, "zt.flac"), Options{})
	require.NoError(t, err)
	assert.Equal(t, "FLAC", flac.Format)
	assert.Equal(t, []string{"Junk Artist"}, flac.Author)
	assert.Len(t, flac.FLACMD5, 32)
	require.Len(t, flac.Covers, 1, "the PICTURE block is read")
	assert.Equal(t, "image/jpeg", flac.Covers[0].MIME)
}

// TestDescriptionSources_ToneDes: tone and Audible keep the full description in ©des; ©cmt often holds only a summary
// (seen in the wild: a ©cmt that lacked the first paragraph).
func TestDescriptionSources_ToneDes(t *testing.T) {
	assert.Equal(t, []string{"desc", "ldes", "©des", "©cmt"}, SourcesFor("M4B", metadata.FieldDescription))
}
