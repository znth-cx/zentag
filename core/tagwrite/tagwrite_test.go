package tagwrite

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/cover"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/internal/taglib"
)

// fullMeta sets every field the tables write, with RULES escapes and string-hygiene hazards in it.
func fullMeta() *metadata.Metadata {
	return &metadata.Metadata{
		Author:      []string{"Jane Doe; Jr", `Max \ Mustermann`},
		Title:       " The Book\r\n",
		Subtitle:    "A Subtitle",
		Publisher:   []string{"Pub House"},
		Year:        2019,
		Narrator:    []string{"John Smith", "Kate Reading"},
		Description: "Line one.\r\nLine two.",
		Genre:       []string{"Fantasy", "Epic"},
		Series:      []metadata.SeriesEntry{{Name: "Series One", Part: "1"}, {Name: "Other", Part: "2.5"}},
		Language:    "fre",
		ISBN:        "0-306-40615-2",
		ASIN:        "b00abcdefg",
		Tracks:      []metadata.Track{{Path: "a"}},
	}
}

const (
	wantAuthor   = `Jane Doe\; Jr;Max \\ Mustermann`
	wantNarrator = "John Smith;Kate Reading"
	wantISBN     = "9780306406157"
)

// TestM4BItems_EveryRow asserts every M4BTable row, in table order, and nothing else.
func TestM4BItems_EveryRow(t *testing.T) {
	items, err := M4BItems(Input{Meta: fullMeta(), Version: "1.2.3"}, []byte{0xff, 0xd8, 0xff}, taglib.CoverJPEG)
	require.NoError(t, err)
	text := func(k, v string) taglib.MP4Item {
		return taglib.MP4Item{Key: k, Type: taglib.MP4TypeText, Values: []string{v}}
	}
	want := []taglib.MP4Item{
		text("©ART", wantAuthor),
		text("aART", wantAuthor),
		text("©nam", "The Book"),
		text("©alb", "The Book"),
		text("©day", "2019"),
		text("----:com.apple.iTunes:YEAR", "2019"),
		text("©wrt", wantNarrator),
		text("©nrt", wantNarrator),
		text("----:com.apple.iTunes:SERIES", "Series One;Other"),
		text("----:com.apple.iTunes:SERIES-PART", "1;2.5"),
		text("----:com.apple.iTunes:ISBN", wantISBN),
		text("----:com.apple.iTunes:ASIN", "B00ABCDEFG"),
		text("----:com.apple.iTunes:PUBLISHER", "Pub House"),
		text("desc", "Line one.\nLine two."),
		text("©gen", "Fantasy;Epic"),
		text("----:com.apple.iTunes:ZENTAG", "1.2.3"),
		{Key: "covr", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: taglib.CoverJPEG, Data: []byte{0xff, 0xd8, 0xff}}}},
	}
	assert.Equal(t, want, items)
	for _, it := range items {
		assert.NotEqual(t, "----:com.apple.iTunes:SUBTITLE", it.Key, "no SUBTITLE freeform in M4B")
		for _, legacy := range []string{"AUTHOR", "NARRATOR", "LANGUAGE"} {
			assert.NotEqual(t, freeform+legacy, it.Key, "no legacy freeforms")
		}
		assert.NotContains(t, []string{"©cmt", "©too", "stik", "trkn", "cprt"}, it.Key)
	}
	assert.Equal(t, "fra", MediaLanguage(fullMeta()), "mdhd gets ISO 639-2/T")
}

func TestM4BItems_DiscAndMinimal(t *testing.T) {
	m := &metadata.Metadata{Title: "T", Discs: 2, Tracks: []metadata.Track{{Disc: 1}, {Disc: 2}}}
	items, err := M4BItems(Input{Meta: m, Track: 1}, nil, 0)
	require.NoError(t, err)
	assert.Equal(t, []taglib.MP4Item{
		{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"T"}},
		{Key: "©alb", Type: taglib.MP4TypeText, Values: []string{"T"}},
		{Key: "disk", Type: taglib.MP4TypeIntPair, Values: []string{"2", "2"}},
		{Key: "----:com.apple.iTunes:ZENTAG", Type: taglib.MP4TypeText, Values: []string{"dev"}},
	}, items, "disc M4B gets disk n/total; ZENTAG defaults to version.Version; no covr without a cover")

	single := &metadata.Metadata{Title: "T", Tracks: []metadata.Track{{Disc: 1}}}
	items, err = M4BItems(Input{Meta: single}, nil, 0)
	require.NoError(t, err)
	for _, it := range items {
		assert.NotEqual(t, "disk", it.Key, "no disk on a single-file M4B")
		assert.NotEqual(t, "trkn", it.Key, "no trkn for single files")
	}
	assert.Equal(t, "", MediaLanguage(&metadata.Metadata{Language: "und"}), "und is missing")
}

// TestMP3Frames_EveryRow asserts every MP3Table row in table order.
func TestMP3Frames_EveryRow(t *testing.T) {
	m := fullMeta()
	m.Tracks = []metadata.Track{{PartNumber: 1}, {PartNumber: 2}, {PartNumber: 3}}
	frames, err := MP3Frames(Input{Meta: m, Track: 1, Version: "v"})
	require.NoError(t, err)
	tx := func(id, v string) taglib.ID3Frame {
		return taglib.ID3Frame{ID: id, Text: []string{v}, Encoding: taglib.ID3UTF8}
	}
	txxx := func(d, v string) taglib.ID3Frame {
		return taglib.ID3Frame{ID: "TXXX", Description: d, Text: []string{v}, Encoding: taglib.ID3UTF8}
	}
	want := []taglib.ID3Frame{
		tx("TIT2", "The Book"),
		tx("TPE1", wantAuthor),
		tx("TDRC", "2019"),
		tx("TLAN", "fra"),
		tx("TCOM", wantNarrator),
		txxx("SERIES", "Series One;Other"),
		txxx("SERIES-PART", "1;2.5"),
		txxx("ISBN", wantISBN),
		txxx("ASIN", "B00ABCDEFG"),
		tx("TALB", "The Book"),
		tx("TPUB", "Pub House"),
		txxx("YEAR", "2019"),
		{ID: "COMM", Language: "fra", Text: []string{"Line one.\nLine two."}, Encoding: taglib.ID3UTF8},
		tx("TCON", "Fantasy;Epic"),
		tx("TIT3", "A Subtitle"),
		txxx("NARRATOR", wantNarrator),
		tx("TPE2", wantAuthor),
		tx("TRCK", "2/3"),
		txxx("ZENTAG", "v"),
	}
	assert.Equal(t, want, frames)
	for _, f := range frames {
		assert.NotEqual(t, "APIC", f.ID, "no embedded cover in multi-file output")
		assert.NotContains(t, []string{"AUTHOR", "PUBLISHER", "LANGUAGE", "PERFORMER"}, f.Description, "legacy TXXX")
	}
}

func TestMP3Frames_DiscsAndCommLanguage(t *testing.T) {
	m := &metadata.Metadata{Title: "T", Description: "d", Discs: 2, DiscLayout: metadata.DiscLayoutDirs,
		Tracks: []metadata.Track{{Disc: 1, PartNumber: 1}, {Disc: 1, PartNumber: 2}, {Disc: 2, PartNumber: 1}}}
	frames, err := MP3Frames(Input{Meta: m, Track: 2})
	require.NoError(t, err)
	byID := map[string]taglib.ID3Frame{}
	for _, f := range frames {
		byID[f.ID] = f
	}
	assert.Equal(t, []string{"1/1"}, byID["TRCK"].Text, "numbered within the disc")
	assert.Equal(t, []string{"2/2"}, byID["TPOS"].Text)
	assert.Equal(t, "und", byID["COMM"].Language, "COMM needs a language even without TLAN")
	_, hasTLAN := byID["TLAN"]
	assert.False(t, hasTLAN)
}

// TestFLACFields_EveryRow asserts every FLACTable row.
func TestFLACFields_EveryRow(t *testing.T) {
	m := fullMeta()
	m.Language = "cmn"
	m.Discs = 2
	m.Tracks = []metadata.Track{{Disc: 1, PartNumber: 1}, {Disc: 1, PartNumber: 2}, {Disc: 2, PartNumber: 1}}
	fields, err := FLACFields(Input{Meta: m, Track: 1, Version: "v"})
	require.NoError(t, err)
	one := func(v string) []string { return []string{v} }
	assert.Equal(t, map[string][]string{
		"AUTHOR": one(wantAuthor), "TITLE": one("The Book"), "YEAR": one("2019"), "NARRATOR": one(wantNarrator),
		"SERIES": one("Series One;Other"), "SERIES-PART": one("1;2.5"), "LANGUAGE": one("cmn"),
		"ISBN": one(wantISBN), "ASIN": one("B00ABCDEFG"), "ARTIST": one(wantAuthor), "SUBTITLE": one("A Subtitle"),
		"PUBLISHER": one("Pub House"), "COMPOSER": one(wantNarrator), "DESCRIPTION": one("Line one.\nLine two."),
		"GENRE": one("Fantasy;Epic"), "ALBUM": one("The Book"), "DATE": one("2019"),
		"TRACKNUMBER": one("2"), "TRACKTOTAL": one("2"), "DISCNUMBER": one("1"), "DISCTOTAL": one("2"),
		"ZENTAG": one("v"),
	}, fields, "FLAC LANGUAGE is 639-3, numbering split into number/total fields")
}

// TestTables_CoverPlan pins the table row counts, so a dropped row fails loudly.
func TestTables_CoverPlan(t *testing.T) {
	assert.Len(t, M4BTable, 17, "ilst text rows; covr/mdhd/chapters are in M4BSpecial")
	assert.Len(t, M4BSpecial, 3)
	assert.Len(t, MP3Table, 20, "MP3 rows")
	assert.Len(t, FLACTable, 22, "FLAC rows, Track/Disc split into four fields, MD5 checked by verify")
	for _, f := range []Format{M4B, MP3, FLAC} {
		seen := map[string]bool{}
		for _, r := range Table(f) {
			assert.False(t, seen[r.Location], "%s %s listed twice", f, r.Location)
			seen[r.Location] = true
		}
	}
}

func TestValues_EdgeCases(t *testing.T) {
	m := &metadata.Metadata{Year: 99999, ISBN: "123", Series: []metadata.SeriesEntry{{Name: "S"}}, Language: "xx"}
	v := Values(M4B, Input{Meta: m})
	assert.Empty(t, v[metadata.FieldYear], "out-of-range year not written")
	assert.Equal(t, "123", v[metadata.FieldISBN], "invalid ISBN written cleaned, unconverted, for check to report")
	assert.Equal(t, "S", v[metadata.FieldSeries])
	assert.Empty(t, v[metadata.FieldSeriesPart], "no SERIES-PART when no part is known")
	assert.Empty(t, v[metadata.FieldLanguage])
	assert.Equal(t, "0042", Values(M4B, Input{Meta: &metadata.Metadata{Year: 42}})[metadata.FieldYear])
	assert.Equal(t, "a�b", Clean("a\xffb\x00"), "invalid UTF-8 becomes U+FFFD, NUL is dropped")
	assert.Equal(t, "é"[0:0]+"é", Clean("é"), "NFC")
}

func TestParseExtra(t *testing.T) {
	kv, err := ParseExtra(M4B, []string{"©too=x", "----:com.example:FOO= bar ", "©cmt="})
	require.NoError(t, err)
	assert.Equal(t, []KV{{"©too", "x"}, {"----:com.example:FOO", "bar"}}, kv, "empty values are dropped")
	items, err := M4BItems(Input{Meta: &metadata.Metadata{}, Extra: []string{"©too=x"}}, nil, 0)
	require.NoError(t, err)
	assert.Contains(t, items, taglib.MP4Item{Key: "©too", Type: taglib.MP4TypeText, Values: []string{"x"}})

	bad := map[Format][]string{
		M4B:  {"noequals", "©ART=x", "----:com.apple.iTunes:series=x", "covr=x", "toolong=x", "----:x=y"},
		MP3:  {"TPE1=x", "TXXX:isbn=x", "APIC=x", "TXXX=x", "tit1=x"},
		FLAC: {"author=x", "BAD=KEY=x"[0:0] + "=x", "ZENTAG=x"},
	}
	for f, entries := range bad {
		for _, e := range entries {
			_, err := ParseExtra(f, []string{e})
			assert.Error(t, err, "%s %q", f, e)
		}
	}
	_, err = ParseExtra(MP3, []string{"TXXX:FOO=a", "TXXX:foo=b"})
	assert.Error(t, err, "duplicate extra keys")
	fr, err := MP3Frames(Input{Meta: &metadata.Metadata{}, Extra: []string{"TXXX:FOO=a", "TIT1=b"}})
	require.NoError(t, err)
	assert.Contains(t, fr, taglib.ID3Frame{ID: "TXXX", Description: "FOO", Text: []string{"a"}, Encoding: taglib.ID3UTF8})
	assert.Contains(t, fr, taglib.ID3Frame{ID: "TIT1", Text: []string{"b"}, Encoding: taglib.ID3UTF8})
	ff, err := FLACFields(Input{Meta: &metadata.Metadata{}, Extra: []string{"comment=c"}})
	require.NoError(t, err)
	assert.Equal(t, []string{"c"}, ff["COMMENT"])
	assert.Equal(t, []string{"m"}, ExtraTags{M4B: []string{"m"}}.For(M4B))
}

func TestChapters(t *testing.T) {
	long := strings.Repeat("é", 200) // 400 bytes
	p, err := Chapters([]metadata.Chapter{
		{Title: "  One\x00 \r\n two ", Start: 0},
		{Title: "", Start: 1500 * time.Microsecond * 1000},
		{Title: long, Start: 3 * time.Second},
	}, 10*time.Second)
	require.NoError(t, err)
	assert.Equal(t, []taglib.Chapter{{Title: "One two", Start: 0}, {Title: "Chapter 2", Start: 1500 * time.Millisecond}, {Title: long, Start: 3 * time.Second}}, p.QT)
	require.Len(t, p.Nero, 3)
	assert.Len(t, p.Nero[2].Title, 254, "Nero title cut to <= 255 bytes on a code-point boundary")
	assert.Empty(t, p.Note)

	for name, chs := range map[string][]metadata.Chapter{
		"not at 0":     {{Start: time.Second}},
		"not rising":   {{Start: 0}, {Start: time.Second}, {Start: time.Second}},
		"sub-ms tie":   {{Start: 0}, {Start: 500 * time.Microsecond}},
		"past the end": {{Start: 0}, {Start: 11 * time.Second}},
	} {
		_, err := Chapters(chs, 10*time.Second)
		assert.Error(t, err, name)
	}

	many := make([]metadata.Chapter, 256)
	for i := range many {
		many[i].Start = time.Duration(i) * time.Second
	}
	p, err = Chapters(many, 0)
	require.NoError(t, err)
	assert.Len(t, p.QT, 256)
	assert.Nil(t, p.Nero, "more than 255 chapters: QT only")
	assert.Contains(t, p.Note, "256 chapters")

	none, err := Chapters(nil, time.Second)
	require.NoError(t, err)
	assert.Empty(t, none.QT)

	ff := FFChapters([]taglib.Chapter{{Title: "A", Start: 0}, {Title: "B", Start: time.Second}}, 3*time.Second)
	assert.Equal(t, []metadata.Chapter{{Title: "A", Start: 0, End: time.Second}, {Title: "B", Start: time.Second, End: 3 * time.Second}}, ff)
	assert.Equal(t, time.Second+time.Millisecond, FFChapters([]taglib.Chapter{{Title: "B", Start: time.Second}}, 0)[0].End)
}

func pngOf(t *testing.T, w, h int, noisy bool) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	seed := uint32(1)
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			c := color.RGBA{uint8(x), uint8(y), 80, 255}
			if noisy {
				seed = seed*1664525 + 1013904223
				c = color.RGBA{uint8(seed >> 24), uint8(seed >> 16), uint8(seed >> 8), 255}
			}
			img.Set(x, y, c)
		}
	}
	var b bytes.Buffer
	require.NoError(t, png.Encode(&b, img))
	return b.Bytes()
}

func TestPrepareCover(t *testing.T) {
	ctx := context.Background()
	small := pngOf(t, 64, 64, false)
	data, f, err := PrepareCover(ctx, small, M4B)
	require.NoError(t, err)
	assert.Equal(t, taglib.CoverPNG, f, "a PNG within the cap stays PNG in covr (type 14)")
	assert.Equal(t, small, data)

	data, f, err = PrepareCover(ctx, small, MP3)
	require.NoError(t, err)
	assert.Equal(t, taglib.CoverJPEG, f, "loose and multi-file covers are always JPEG")
	assert.True(t, cover.IsJPEG(data))

	big := pngOf(t, 1400, 1400, true)
	require.Greater(t, len(big), cover.ProduceMaxBytes)
	data, f, err = PrepareCover(ctx, big, M4B)
	require.NoError(t, err)
	assert.Equal(t, taglib.CoverJPEG, f)
	assert.LessOrEqual(t, len(data), cover.ProduceMaxBytes)

	_, _, err = PrepareCover(ctx, []byte("not an image"), M4B)
	assert.Error(t, err)
	data, _, err = PrepareCover(ctx, nil, M4B)
	assert.NoError(t, err)
	assert.Nil(t, data)
}

func TestVisible(t *testing.T) {
	m := fullMeta()
	assert.Equal(t, map[string]string{
		metadata.FieldAuthor: wantAuthor, metadata.FieldTitle: "The Book", metadata.FieldYear: "2019",
		metadata.FieldNarrator: wantNarrator, metadata.FieldSeries: "Series One;Other", metadata.FieldSeriesPart: "1;2.5",
		metadata.FieldISBN: wantISBN, metadata.FieldASIN: "B00ABCDEFG", metadata.FieldLanguage: "fra", metadata.FieldCover: "Yes",
	}, Visible(M4B, Input{Meta: m}, true))
	v := Visible(FLAC, Input{Meta: m}, false)
	assert.Equal(t, "fra", v[metadata.FieldLanguage])
	assert.NotContains(t, v, metadata.FieldCover)
	assert.NotContains(t, Visible(MP3, Input{Meta: m}, false), metadata.FieldPublisher, "optional fields are not visibility-checked")
}
