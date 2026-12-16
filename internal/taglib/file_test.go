package taglib_test

import (
	"bytes"
	"crypto/sha256"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/internal/taglib"
)

// fixture copies testdata/name into a fresh temp dir so tests can write it.
func fixture(t testing.TB, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("testdata", name))
	require.NoError(t, err)
	return tmpf(t, b, name)
}

func open(t testing.TB, path string, ro bool) *taglib.File {
	t.Helper()
	f, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: ro})
	require.NoError(t, err)
	t.Cleanup(func() { _ = f.Close() })
	return f
}

// edit opens path writable, runs fn, saves and closes.
func edit(t testing.TB, path string, fn func(f *taglib.File)) {
	t.Helper()
	f, err := taglib.Open(path, taglib.OpenOptions{})
	require.NoError(t, err)
	fn(f)
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
}

func itemMap(items []taglib.MP4Item) map[string]taglib.MP4Item {
	m := map[string]taglib.MP4Item{}
	for _, it := range items {
		m[it.Key] = it
	}
	return m
}

func TestOpenKind(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name string
		kind taglib.Kind
	}{
		{"zt-aac.m4b", taglib.KindMP4},
		{"zt-faststart.m4b", taglib.KindMP4},
		{"zt-frag.m4a", taglib.KindMP4},
		{"zt-mdta.m4a", taglib.KindMP4},
		{"zt-eac3.m4b", taglib.KindMP4},
		{"eg-alac.m4a", taglib.KindMP4},
		{"zt.mp3", taglib.KindMPEG},
		{"zt.flac", taglib.KindFLAC},
		{"eg.ogg", taglib.KindOther},
		{"eg.wav", taglib.KindOther},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			f := open(t, filepath.Join("testdata", tt.name), true)
			assert.Equal(t, tt.kind, f.Kind())
		})
	}
}

func TestOpenInvalid(t *testing.T) {
	t.Parallel()
	bad := tmpf(t, []byte("not audio at all"), "x.m4b")
	_, err := taglib.Open(bad, taglib.OpenOptions{ReadOnly: true})
	require.ErrorIs(t, err, taglib.ErrInvalidFile)
	for range 2 { // a failed writable open releases its lock
		_, err = taglib.Open(bad, taglib.OpenOptions{})
		require.ErrorIs(t, err, taglib.ErrInvalidFile)
	}

	_, err = taglib.Open(filepath.Join(t.TempDir(), "missing.m4b"), taglib.OpenOptions{ReadOnly: true})
	require.ErrorIs(t, err, taglib.ErrInvalidFile)
}

func TestWrongKind(t *testing.T) {
	t.Parallel()
	f := open(t, filepath.Join("testdata", "zt.mp3"), true)
	_, err := f.MP4Items()
	require.ErrorIs(t, err, taglib.ErrWrongKind)
	_, err = f.XiphFields()
	require.ErrorIs(t, err, taglib.ErrWrongKind)
	_, err = f.FLACMD5()
	require.ErrorIs(t, err, taglib.ErrWrongKind)

	g := open(t, filepath.Join("testdata", "zt.flac"), true)
	_, err = g.ID3v2Frames()
	require.ErrorIs(t, err, taglib.ErrWrongKind)
	_, err = g.MP4Chapters(taglib.ChapterQT)
	require.ErrorIs(t, err, taglib.ErrWrongKind)
}

// TestReadOnly: a read-only handle refuses every write and leaves the bytes alone.
func TestReadOnly(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-aac.m4b")
	before, err := os.ReadFile(path)
	require.NoError(t, err)

	f := open(t, path, true)
	require.ErrorIs(t, f.MP4ReplaceItems(nil), taglib.ErrReadOnly)
	require.ErrorIs(t, f.MP4SetMediaLanguage("eng"), taglib.ErrReadOnly)
	require.ErrorIs(t, f.Save(), taglib.ErrReadOnly)
	require.NoError(t, f.Close())

	after, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(before, after))
}

// TestWritableLock: a second writable handle to one file is refused, read-only ones are not.
func TestWritableLock(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-aac.m4b")
	f, err := taglib.Open(path, taglib.OpenOptions{})
	require.NoError(t, err)

	_, err = taglib.Open(path, taglib.OpenOptions{})
	require.ErrorIs(t, err, taglib.ErrBusy)
	// A different spelling of the same path is the same file.
	_, err = taglib.Open(filepath.Join(filepath.Dir(path), ".", filepath.Base(path)), taglib.OpenOptions{})
	require.ErrorIs(t, err, taglib.ErrBusy)
	require.ErrorIs(t, taglib.WriteTags(path, map[string][]string{"TITLE": {"x"}}, 0), taglib.ErrBusy)

	ro, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	require.NoError(t, ro.Close())

	require.NoError(t, f.Close())
	require.NoError(t, f.Close(), "Close is idempotent")
	g, err := taglib.Open(path, taglib.OpenOptions{})
	require.NoError(t, err)
	require.NoError(t, g.Close())
}

func TestClosed(t *testing.T) {
	t.Parallel()
	f, err := taglib.Open(filepath.Join("testdata", "zt-aac.m4b"), taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	require.NoError(t, f.Close())
	_, err = f.MP4Items()
	require.ErrorIs(t, err, taglib.ErrClosed)
}

func TestFileProperties(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		format     string
		codec      string
		sampleRate uint
		channels   uint
		depth      uint
		length     time.Duration
	}{
		{"zt-aac.m4b", "mp4", "aac", 22050, 1, 0, 6 * time.Second},
		{"zt-faststart.m4b", "mp4", "aac", 22050, 1, 0, 6 * time.Second},
		{"zt-eac3.m4b", "mp4", "eac3", 48000, 1, 0, 2 * time.Second},
		{"eg-alac.m4a", "mp4", "alac", 0, 0, 16, 0},
		{"zt.mp3", "mpeg", "", 22050, 1, 0, 6 * time.Second},
		{"zt.flac", "flac", "", 22050, 1, 16, 6 * time.Second},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			p, err := open(t, filepath.Join("testdata", tt.name), true).Properties()
			require.NoError(t, err)
			assert.Equal(t, tt.format, p.Format)
			assert.Equal(t, tt.codec, p.InnerCodec)
			assert.Equal(t, tt.depth, p.BitDepth)
			if tt.sampleRate != 0 {
				assert.Equal(t, tt.sampleRate, p.SampleRate)
				assert.Equal(t, tt.channels, p.Channels)
			}
			if tt.length != 0 {
				assert.InDelta(t, tt.length.Seconds(), p.Length.Seconds(), 0.1)
			}
			assert.False(t, p.Encrypted)
		})
	}

	p, err := open(t, filepath.Join("testdata", "zt.flac"), true).Properties()
	require.NoError(t, err)
	require.Len(t, p.Images, 1)
	assert.Equal(t, "image/jpeg", p.Images[0].MIMEType)
}

// rulesM4BItems is every M4B item zentag writes, with a joined multi-value author.
func rulesM4BItems(t testing.TB) []taglib.MP4Item {
	cover, err := os.ReadFile(filepath.Join("testdata", "zt-cover.jpg"))
	require.NoError(t, err)
	text := func(k, v string) taglib.MP4Item {
		return taglib.MP4Item{Key: k, Type: taglib.MP4TypeText, Values: []string{v}}
	}
	ff := func(name, v string) taglib.MP4Item { return text("----:com.apple.iTunes:"+name, v) }
	return []taglib.MP4Item{
		text("©ART", `Alice Smith\; Jr.;Bob`),
		text("aART", `Alice Smith\; Jr.;Bob`),
		text("©nam", "The Book: Ünïcödé 村上 📚"),
		text("©alb", "The Book: Ünïcödé 村上 📚"),
		text("©day", "2019"),
		ff("YEAR", "2019"),
		text("©wrt", `AC\\DC`),
		text("©nrt", `AC\\DC`),
		ff("SERIES", "Series One;Series Two"),
		ff("SERIES-PART", "01;1.5"),
		ff("ISBN", "9780306406157"),
		ff("ASIN", "B00ABCDEFG"),
		ff("PUBLISHER", "Pub House"),
		text("desc", "Line one.\n\nLine <p>two</p> &amp;\ttab."),
		text("©gen", "Fantasy;Audiobook"),
		ff("SUBTITLE", "A Subtitle"),
		ff("ZENTAG", "dev"),
		{Key: "disk", Type: taglib.MP4TypeIntPair, Values: []string{"1", "2"}},
		{Key: "covr", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: taglib.CoverJPEG, Data: cover}}},
	}
}

// TestMP4ReplaceItemsRoundTrip: the M4B items round-trip and replace everything that was there.
func TestMP4ReplaceItemsRoundTrip(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"zt-aac.m4b", "zt-faststart.m4b", "zt-eac3.m4b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := fixture(t, name)
			before := itemMap(must(open(t, path, true).MP4Items()))
			if name != "zt-eac3.m4b" {
				require.Contains(t, before, "©cmt", "fixture carries junk")
			}

			want := rulesM4BItems(t)
			edit(t, path, func(f *taglib.File) { require.NoError(t, f.MP4ReplaceItems(want)) })

			f := open(t, path, true)
			got := itemMap(must(f.MP4Items()))
			require.Len(t, got, len(want), "only the written items remain: %v", slices.Collect(mapsKeys(got)))
			for _, w := range want {
				g, ok := got[w.Key]
				require.True(t, ok, w.Key)
				assert.False(t, g.Unparsed, w.Key)
				assert.Equal(t, w.Type, g.Type, w.Key)
				switch w.Type {
				case taglib.MP4TypeCover:
					require.Len(t, g.Covers, 1)
					assert.Equal(t, taglib.CoverJPEG, g.Covers[0].Format)
					assert.Equal(t, sha256.Sum256(w.Covers[0].Data), sha256.Sum256(g.Covers[0].Data))
				default:
					assert.Equal(t, w.Values, g.Values, w.Key)
				}
			}
			p, err := f.Properties()
			require.NoError(t, err)
			assert.InDelta(t, must(open(t, filepath.Join("testdata", name), true).Properties()).Length.Seconds(), p.Length.Seconds(), 0.01)
		})
	}
}

func mapsKeys[K comparable, V any](m map[K]V) func(func(K) bool) {
	return func(yield func(K) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func must[T any](v T, err error) T {
	if err != nil {
		panic(err)
	}
	return v
}

// TestMP4ReplaceItemsSanitize: values are sanitised, bad bytes cannot blank a value, empties write nothing.
func TestMP4ReplaceItemsSanitize(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-aac.m4b")
	nfd := "E\u0301mile Zola" // NFD: E + combining acute
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{
			{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"bad\xe9byte"}},
			{Key: "©ART", Type: taglib.MP4TypeText, Values: []string{"  A\x00B\r\nC  "}},
			{Key: "©wrt", Type: taglib.MP4TypeText, Values: []string{nfd}},
			{Key: "©gen", Type: taglib.MP4TypeText, Values: []string{"  ", "\x00"}},
			{Key: "----:com.apple.iTunes:SERIES", Type: taglib.MP4TypeText},
			{Key: "covr", Type: taglib.MP4TypeCover},
		}))
	})
	got := itemMap(must(open(t, path, true).MP4Items()))
	assert.Equal(t, []string{"bad\uFFFDbyte"}, got["©nam"].Values)
	assert.Equal(t, []string{"AB\nC"}, got["©ART"].Values)
	assert.Equal(t, []string{"Émile Zola"}, got["©wrt"].Values)
	assert.NotContains(t, got, "©gen")
	assert.NotContains(t, got, "----:com.apple.iTunes:SERIES")
	assert.NotContains(t, got, "covr", "no covr without images")
}

func TestMP4ReplaceItemsInvalid(t *testing.T) {
	t.Parallel()
	text := func(k string) taglib.MP4Item {
		return taglib.MP4Item{Key: k, Type: taglib.MP4TypeText, Values: []string{"x"}}
	}
	tests := []struct {
		name  string
		items []taglib.MP4Item
		err   error
	}{
		{"three-char key", []taglib.MP4Item{text("nam")}, taglib.ErrInvalidValue},
		{"non-latin1 key", []taglib.MP4Item{text("村nam")}, taglib.ErrInvalidValue},
		{"NUL key", []taglib.MP4Item{text("\x00nam")}, taglib.ErrInvalidValue},
		{"freeform without name", []taglib.MP4Item{text("----:com.apple.iTunes")}, taglib.ErrInvalidValue},
		{"freeform with colon", []taglib.MP4Item{text("----:com.apple.iTunes:A:B")}, taglib.ErrInvalidValue},
		{"duplicate", []taglib.MP4Item{text("©nam"), text("©nam")}, taglib.ErrInvalidValue},
		{"raw not an atom", []taglib.MP4Item{{Key: "©day", Unparsed: true, Raw: []byte{1}}}, taglib.ErrInvalidValue},
		{"raw size mismatch", []taglib.MP4Item{{Key: "©day", Raw: []byte{0, 0, 0, 9, 'a', 'b', 'c', 'd'}}}, taglib.ErrInvalidValue},
		{"raw NUL key", []taglib.MP4Item{{Key: "\x00abc", Raw: []byte{0, 0, 0, 8, 0, 'a', 'b', 'c'}}}, taglib.ErrInvalidValue},
		{"unparsed without atom", []taglib.MP4Item{{Key: "©day", Unparsed: true}}, taglib.ErrUnsupported},
		{"cover format", []taglib.MP4Item{{Key: "covr", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: 99, Data: []byte{1}}}}}, taglib.ErrInvalidValue},
		{"empty cover", []taglib.MP4Item{{Key: "covr", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: taglib.CoverPNG}}}}, taglib.ErrInvalidValue},
		{"cover elsewhere", []taglib.MP4Item{{Key: "©nam", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: taglib.CoverPNG, Data: []byte{1}}}}}, taglib.ErrInvalidValue},
		{"intpair arity", []taglib.MP4Item{{Key: "disk", Type: taglib.MP4TypeIntPair, Values: []string{"1"}}}, taglib.ErrInvalidValue},
		{"byte range", []taglib.MP4Item{{Key: "stik", Type: taglib.MP4TypeByte, Values: []string{"256"}}}, taglib.ErrInvalidValue},
		{"binary non-freeform", []taglib.MP4Item{{Key: "©nam", Type: taglib.MP4TypeBinary, Data: [][]byte{{1}}}}, taglib.ErrInvalidValue},
		{"void", []taglib.MP4Item{{Key: "©nam", Type: taglib.MP4TypeVoid}}, taglib.ErrInvalidValue},
		{"text trkn", []taglib.MP4Item{{Key: "trkn", Type: taglib.MP4TypeText, Values: []string{"1/2"}}}, taglib.ErrInvalidValue},
		{"int freeform", []taglib.MP4Item{{Key: "----:a:b", Type: taglib.MP4TypeInt, Values: []string{"1"}}}, taglib.ErrInvalidValue},
		{"gnre", []taglib.MP4Item{{Key: "gnre", Type: taglib.MP4TypeText, Values: []string{"x"}}}, taglib.ErrUnsupported},
	}
	path := fixture(t, "zt-aac.m4b")
	f := open(t, path, false)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.ErrorIs(t, f.MP4ReplaceItems(tt.items), tt.err)
		})
	}
	require.NoError(t, f.Save()) // nothing pending: the items stay as they were
	require.NoError(t, f.Close())
	got := itemMap(must(open(t, path, true).MP4Items()))
	assert.Contains(t, got, "©cmt")
}

func TestMP4ItemTypes(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-aac.m4b")
	png, err := os.ReadFile(filepath.Join("testdata", "zt-cover.png"))
	require.NoError(t, err)
	items := []taglib.MP4Item{
		{Key: "trkn", Type: taglib.MP4TypeIntPair, Values: []string{"3", "10"}},
		{Key: "cpil", Type: taglib.MP4TypeBool, Values: []string{"true"}},
		{Key: "tmpo", Type: taglib.MP4TypeInt, Values: []string{"120"}},
		{Key: "stik", Type: taglib.MP4TypeByte, Values: []string{"2"}},
		{Key: "tvsn", Type: taglib.MP4TypeUInt, Values: []string{"4000000000"}},
		{Key: "plID", Type: taglib.MP4TypeLongLong, Values: []string{"-9000000000"}},
		{Key: "----:com.zentag:BIN", Type: taglib.MP4TypeBinary, Data: [][]byte{{0, 1, 2, 0}}},
		{Key: "covr", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: taglib.CoverPNG, Data: png}}},
	}
	edit(t, path, func(f *taglib.File) { require.NoError(t, f.MP4ReplaceItems(items)) })
	got := itemMap(must(open(t, path, true).MP4Items()))
	assert.Equal(t, []string{"3", "10"}, got["trkn"].Values)
	assert.Equal(t, []string{"1"}, got["cpil"].Values)
	assert.Equal(t, []string{"120"}, got["tmpo"].Values)
	assert.Equal(t, []string{"2"}, got["stik"].Values)
	assert.Equal(t, []string{"4000000000"}, got["tvsn"].Values)
	assert.Equal(t, []string{"-9000000000"}, got["plID"].Values)
	assert.Equal(t, [][]byte{{0, 1, 2, 0}}, got["----:com.zentag:BIN"].Data)
	require.Len(t, got["covr"].Covers, 1)
	assert.Equal(t, taglib.CoverPNG, got["covr"].Covers[0].Format)
	assert.Equal(t, png, got["covr"].Covers[0].Data)
}

// TestMP4UnparsedItems: an ilst child TagLib cannot parse is reported raw instead of vanishing.
func TestMP4UnparsedItems(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-aac.m4b")
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{
			{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"T"}},
			{Key: "----:com.zentag:X", Type: taglib.MP4TypeText, Values: []string{"x"}},
		}))
	})
	// Rename the freeform's "name" child to "nmae": TagLib then drops it as a nameless freeform.
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	i := bytes.Index(b, []byte("name\x00\x00\x00\x00X"))
	require.Positive(t, i)
	copy(b[i:], "nmae")
	require.NoError(t, os.WriteFile(path, b, 0o644))

	got := itemMap(must(open(t, path, true).MP4Items()))
	assert.Equal(t, []string{"T"}, got["©nam"].Values)
	var raw *taglib.MP4Item
	for k, it := range got {
		if it.Unparsed {
			raw = &it
			assert.True(t, strings.HasPrefix(k, "----:com.zentag:"), k)
		}
	}
	require.NotNil(t, raw)
	assert.True(t, bytes.HasPrefix(raw.Raw[4:], []byte("----")))
}

// TestMP4MediaLanguage: set and case-fold; rejected inputs leave the file alone.
func TestMP4MediaLanguage(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-aac.m4b")
	lang, err := open(t, path, true).MP4MediaLanguage()
	require.NoError(t, err)
	assert.Equal(t, "und", lang)

	edit(t, path, func(f *taglib.File) { require.NoError(t, f.MP4SetMediaLanguage("ENG")) })
	lang, err = open(t, path, true).MP4MediaLanguage()
	require.NoError(t, err)
	assert.Equal(t, "eng", lang)

	f := open(t, path, false)
	for _, bad := range []string{"", "en", "english", "e1g", "ñño", "中文", "en-US", "\x00\x00\x00"} {
		require.ErrorIs(t, f.MP4SetMediaLanguage(bad), taglib.ErrInvalidValue, "%q", bad)
	}
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
	lang, err = open(t, path, true).MP4MediaLanguage()
	require.NoError(t, err)
	assert.Equal(t, "eng", lang)
}

// TestMP4OneSave: language, items and both chapter kinds persist from one save.
func TestMP4OneSave(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"zt-aac.m4b", "zt-faststart.m4b", "zt-eac3.m4b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := fixture(t, name)
			chs := []taglib.Chapter{{"One", 0}, {"Two", 500 * time.Millisecond}, {"Three", 1500 * time.Millisecond}}
			edit(t, path, func(f *taglib.File) {
				require.NoError(t, f.MP4ReplaceItems(rulesM4BItems(t)))
				require.NoError(t, f.MP4SetMediaLanguage("fra"))
				require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, chs))
				require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, chs))
			})
			f := open(t, path, true)
			assert.Equal(t, "fra", must(f.MP4MediaLanguage()))
			assert.Equal(t, chs, must(f.MP4Chapters(taglib.ChapterQT)))
			assert.Equal(t, chs, must(f.MP4Chapters(taglib.ChapterNero)))
			assert.Len(t, must(f.MP4Items()), len(rulesM4BItems(t)))
			s := must(f.MP4Structure())
			assert.True(t, s.HasNeroChapters)
		})
	}
}

func TestMP4Chapters(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-aac.m4b")
	f := open(t, path, true)
	want := []taglib.Chapter{{"Opening", 0}, {"Middle", 2 * time.Second}, {"End", 4 * time.Second}}
	assert.Equal(t, want, must(f.MP4Chapters(taglib.ChapterQT)))
	assert.Equal(t, want, must(f.MP4Chapters(taglib.ChapterNero)))
	require.NoError(t, f.Close())

	// Replace repeatedly: the list is exactly the last one written.
	for i, n := range []int{1, 10, 3, 50} {
		chs := make([]taglib.Chapter, n)
		for j := range chs {
			chs[j] = taglib.Chapter{Title: strings.Repeat("ß", j%7+1) + " ; \\ 📚", Start: time.Duration(j) * 100 * time.Millisecond}
		}
		edit(t, path, func(f *taglib.File) {
			require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, chs))
			require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, chs))
		})
		g := open(t, path, true)
		assert.Equal(t, chs, must(g.MP4Chapters(taglib.ChapterQT)), "round %d", i)
		assert.Equal(t, chs, must(g.MP4Chapters(taglib.ChapterNero)), "round %d", i)
		s := must(g.MP4Structure())
		texts := 0
		for _, tr := range s.Tracks {
			if tr.Handler == "text" {
				texts++
			}
		}
		assert.Equal(t, 1, texts, "one chapter track after round %d", i)
		p := must(g.Properties())
		assert.InDelta(t, 6, p.Length.Seconds(), 0.1)
		require.NoError(t, g.Close())
	}

	// An empty list removes them.
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, nil))
		require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, nil))
	})
	g := open(t, path, true)
	assert.Empty(t, must(g.MP4Chapters(taglib.ChapterQT)))
	assert.Empty(t, must(g.MP4Chapters(taglib.ChapterNero)))
	assert.False(t, must(g.MP4Structure()).HasNeroChapters)
}

// TestMP4ChapterGuards: chapter order, duration and Nero limits are enforced before TagLib sees the list.
func TestMP4ChapterGuards(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-aac.m4b")
	f := open(t, path, false)
	many := make([]taglib.Chapter, 256)
	for i := range many {
		many[i] = taglib.Chapter{Title: "c", Start: time.Duration(i) * 10 * time.Millisecond}
	}
	bad := map[string][]taglib.Chapter{
		"first after 0":   {{"a", time.Second}},
		"negative":        {{"a", 0}, {"b", -time.Second}},
		"decreasing":      {{"a", 0}, {"b", 2 * time.Second}, {"c", time.Second}},
		"duplicate start": {{"a", 0}, {"b", time.Second}, {"c", time.Second}},
		"sub-ms dup":      {{"a", 0}, {"b", time.Second}, {"c", time.Second + time.Microsecond}},
		"past duration":   {{"a", 0}, {"b", 7 * time.Second}},
	}
	for name, chs := range bad {
		for _, k := range []taglib.ChapterKind{taglib.ChapterQT, taglib.ChapterNero} {
			require.ErrorIs(t, f.MP4SetChapters(k, chs), taglib.ErrInvalidValue, "%s %s", name, k)
		}
	}
	require.ErrorIs(t, f.MP4SetChapters(taglib.ChapterNero, many), taglib.ErrInvalidValue, "Nero caps at 255")
	require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, many[:255]))
	require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, many), "QT has no 255 cap")

	// A title whose byte 255 falls inside a code point is cut before it; NUL goes; empty becomes "Chapter N".
	long := strings.Repeat("a", 254) + "é" + "tail"
	titled := []taglib.Chapter{{long, 0}, {"x\x00y", time.Second}, {" ", 2 * time.Second}}
	require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, titled))
	require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, titled))
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())

	g := open(t, path, true)
	nero := must(g.MP4Chapters(taglib.ChapterNero))
	require.Len(t, nero, 3)
	assert.Equal(t, strings.Repeat("a", 254), nero[0].Title)
	assert.True(t, utf8.ValidString(nero[0].Title))
	assert.Equal(t, "xy", nero[1].Title)
	assert.Equal(t, "Chapter 3", nero[2].Title)
	qt := must(g.MP4Chapters(taglib.ChapterQT))
	require.Len(t, qt, 3)
	assert.Equal(t, long, qt[0].Title, "QT titles are not cut")
}

func TestMP4Structure(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name       string
		moovFirst  bool
		fragmented bool
		mdta       bool
		chapters   bool
		entry      string
	}{
		{"zt-aac.m4b", false, false, false, true, "mp4a"},
		{"zt-faststart.m4b", true, false, false, true, "mp4a"},
		{"zt-frag.m4a", true, true, false, false, "mp4a"},
		{"zt-mdta.m4a", false, false, true, false, "mp4a"},
		{"zt-eac3.m4b", false, false, false, false, "ec-3"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			s, err := open(t, filepath.Join("testdata", tt.name), true).MP4Structure()
			require.NoError(t, err)
			assert.Equal(t, tt.moovFirst, s.MoovBeforeMdat, "moov first")
			assert.Equal(t, tt.fragmented, s.Fragmented, "fragmented")
			assert.Equal(t, tt.mdta, s.HasMdta, "mdta")
			assert.Equal(t, tt.chapters, s.HasNeroChapters, "nero")
			require.NotEmpty(t, s.Tracks)
			audio := s.Tracks[0]
			assert.Equal(t, "soun", audio.Handler)
			assert.Equal(t, tt.entry, audio.SampleEntry)
			assert.Equal(t, uint32(1), audio.ID)
			assert.Equal(t, "stco", audio.ChunkTable)
			if tt.chapters {
				require.Len(t, s.Tracks, 2)
				assert.Equal(t, "text", s.Tracks[1].Handler)
				assert.Equal(t, []uint32{s.Tracks[1].ID}, audio.ChapterRefs)
			} else {
				assert.Empty(t, audio.ChapterRefs)
			}
		})
	}
}

// rulesMP3Frames is every ID3v2 frame zentag writes.
func rulesMP3Frames() []taglib.ID3Frame {
	tx := func(id, v string) taglib.ID3Frame { return taglib.ID3Frame{ID: id, Text: []string{v}} }
	txxx := func(d, v string) taglib.ID3Frame {
		return taglib.ID3Frame{ID: "TXXX", Description: d, Text: []string{v}}
	}
	return []taglib.ID3Frame{
		tx("TIT2", "The Book: Ünïcödé 村上 📚"),
		tx("TPE1", `Alice Smith\; Jr.;Bob`),
		tx("TDRC", "2019"),
		tx("TLAN", "eng"),
		tx("TCOM", `AC\\DC`),
		txxx("SERIES", "Series One"),
		txxx("SERIES-PART", "01"),
		txxx("ISBN", "9780306406157"),
		txxx("ASIN", "B00ABCDEFG"),
		tx("TALB", "The Book"),
		tx("TPUB", "Pub House"),
		txxx("YEAR", "2019"),
		{ID: "COMM", Language: "eng", Text: []string{"Line one.\n\nLine two."}},
		tx("TCON", "Fantasy"),
		tx("TIT3", "A Subtitle"),
		txxx("NARRATOR", `AC\\DC`),
		tx("TPE2", "Alice Smith"),
		tx("TRCK", "3/10"),
		tx("TPOS", "1/2"),
		txxx("ZENTAG", "dev"),
	}
}

// TestID3v2RoundTrip: the MP3 frames round-trip as ID3v2.4 UTF-8 only; ID3v1 and APE are gone.
func TestID3v2RoundTrip(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt.mp3")
	orig, err := os.ReadFile(path)
	require.NoError(t, err)
	require.True(t, bytes.Contains(orig, []byte("APETAGEX")))
	require.Equal(t, "TAG", string(orig[len(orig)-128:len(orig)-125]))

	frames := must(open(t, path, true).ID3v2Frames())
	require.NotEmpty(t, frames)
	var title string
	for _, fr := range frames {
		if fr.ID == "TIT2" {
			title = fr.Text[0]
		}
	}
	assert.Equal(t, "Junk Title", title)

	want := rulesMP3Frames()
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.ID3v2ReplaceFrames(want))
		require.NoError(t, f.MPEGStrip(taglib.TagID3v1|taglib.TagAPE))
	})
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "ID3", string(b[:3]))
	assert.Equal(t, byte(4), b[3], "ID3v2.4")
	assert.False(t, bytes.Contains(b, []byte("APETAGEX")), "APE stripped")
	assert.NotEqual(t, "TAG", string(b[len(b)-128:len(b)-125]), "ID3v1 stripped")
	origAudio := audioTail(t, orig)
	origAudio = origAudio[:bytes.Index(origAudio, []byte("APETAGEX"))]
	assert.True(t, bytes.Equal(origAudio, audioTail(t, b)), "audio frames unchanged")

	got := must(open(t, path, true).ID3v2Frames())
	require.Len(t, got, len(want))
	for i, w := range want {
		g := got[i]
		assert.Equal(t, w.ID, g.ID)
		assert.Equal(t, w.Description, g.Description, w.ID)
		assert.Equal(t, w.Language, g.Language, w.ID)
		assert.Equal(t, w.Text, g.Text, w.ID)
		assert.Equal(t, taglib.ID3UTF8, g.Encoding, w.ID)
	}
	p := must(open(t, path, true).Properties())
	assert.InDelta(t, 6, p.Length.Seconds(), 0.1)
}

// audioTail is the MP3 after its ID3v2 tag (ID3v2 §3.1 syncsafe size).
func audioTail(t testing.TB, b []byte) []byte {
	t.Helper()
	require.Equal(t, "ID3", string(b[:3]))
	n := int(b[6])<<21 | int(b[7])<<14 | int(b[8])<<7 | int(b[9])
	return b[10+n:]
}

func TestID3v2ReplaceFramesInvalid(t *testing.T) {
	t.Parallel()
	f := open(t, fixture(t, "zt.mp3"), false)
	tests := map[string]struct {
		frames []taglib.ID3Frame
		err    error
	}{
		"bad id":         {[]taglib.ID3Frame{{ID: "tit2", Text: []string{"x"}}}, taglib.ErrInvalidValue},
		"short id":       {[]taglib.ID3Frame{{ID: "TT2", Text: []string{"x"}}}, taglib.ErrInvalidValue},
		"APIC":           {[]taglib.ID3Frame{{ID: "APIC", Text: []string{"x"}}}, taglib.ErrUnsupported},
		"raw":            {[]taglib.ID3Frame{{ID: "TIT2", Raw: []byte{1}}}, taglib.ErrUnsupported},
		"COMM no lang":   {[]taglib.ID3Frame{{ID: "COMM", Text: []string{"x"}}}, taglib.ErrInvalidValue},
		"dup TXXX":       {[]taglib.ID3Frame{{ID: "TXXX", Description: "A", Text: []string{"x"}}, {ID: "TXXX", Description: "a", Text: []string{"y"}}}, taglib.ErrInvalidValue},
		"dup TIT2":       {[]taglib.ID3Frame{{ID: "TIT2", Text: []string{"x"}}, {ID: "TIT2", Text: []string{"y"}}}, taglib.ErrInvalidValue},
		"text with desc": {[]taglib.ID3Frame{{ID: "TIT2", Description: "d", Text: []string{"x"}}}, taglib.ErrInvalidValue},
	}
	for name, tt := range tests {
		require.ErrorIs(t, f.ID3v2ReplaceFrames(tt.frames), tt.err, name)
	}
}

// TestXiphRoundTrip: the FLAC fields round-trip, pictures are removed, STREAMINFO MD5 and audio unchanged.
func TestXiphRoundTrip(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt.flac")
	f := open(t, path, true)
	md5 := must(f.FLACMD5())
	assert.NotEqual(t, [16]byte{}, md5)
	fields := must(f.XiphFields())
	assert.Equal(t, []string{"Junk Title"}, fields["TITLE"])
	require.NoError(t, f.Close())

	want := map[string][]string{
		"AUTHOR": {`Alice Smith\; Jr.;Bob`}, "TITLE": {"The Book: 村上 📚"}, "YEAR": {"2019"},
		"NARRATOR": {`AC\\DC`}, "SERIES": {"Series One"}, "SERIES-PART": {"01"}, "LANGUAGE": {"eng"},
		"ISBN": {"9780306406157"}, "ASIN": {"B00ABCDEFG"}, "ARTIST": {"Alice Smith"}, "SUBTITLE": {"Sub"},
		"PUBLISHER": {"Pub"}, "COMPOSER": {"Narr"}, "DESCRIPTION": {"Line one.\n\nLine two."}, "GENRE": {"Fantasy"},
		"ALBUM": {"The Book"}, "DATE": {"2019"}, "TRACKNUMBER": {"3"}, "TRACKTOTAL": {"10"},
		"DISCNUMBER": {"1"}, "DISCTOTAL": {"2"}, "zentag": {"dev"},
	}
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.XiphReplaceFields(want))
		require.NoError(t, f.FLACRemovePictures())
	})
	g := open(t, path, true)
	got := must(g.XiphFields())
	want["ZENTAG"] = want["zentag"]
	delete(want, "zentag")
	assert.Equal(t, want, got)
	assert.Equal(t, md5, must(g.FLACMD5()))
	p := must(g.Properties())
	assert.Empty(t, p.Images)
	assert.InDelta(t, 6, p.Length.Seconds(), 0.1)
	assert.Equal(t, flacFrames(t, filepath.Join("testdata", "zt.flac")), flacFrames(t, path), "audio frames unchanged")
}

// flacFrames hashes a FLAC file's audio frames: everything after the last metadata block.
func flacFrames(t testing.TB, path string) [32]byte {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	i := bytes.Index(b, []byte("fLaC"))
	require.GreaterOrEqual(t, i, 0)
	i += 4
	for {
		last := b[i]&0x80 != 0
		n := int(b[i+1])<<16 | int(b[i+2])<<8 | int(b[i+3])
		i += 4 + n
		if last {
			return sha256.Sum256(b[i:])
		}
	}
}

func TestXiphReplaceFieldsInvalid(t *testing.T) {
	t.Parallel()
	f := open(t, fixture(t, "zt.flac"), false)
	for name, m := range map[string]map[string][]string{
		"equals":    {"A=B": {"x"}},
		"empty key": {"": {"x"}},
		"non-ascii": {"TÍTLE": {"x"}},
		"control":   {"A\nB": {"x"}},
		"case dup":  {"title": {"x"}, "TITLE": {"y"}},
	} {
		require.ErrorIs(t, f.XiphReplaceFields(m), taglib.ErrInvalidValue, name)
	}
}

func TestFLACZeroMD5(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt.flac")
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	// STREAMINFO is the first block; its MD5 is the last 16 of its 34 bytes (FLAC format §METADATA_BLOCK_STREAMINFO).
	require.Equal(t, "fLaC", string(b[:4]))
	clear(b[4+4+18 : 4+4+34])
	require.NoError(t, os.WriteFile(path, b, 0o644))
	assert.Equal(t, [16]byte{}, must(open(t, path, true).FLACMD5()))
}

// TestFLACStripID3: ID3 tags stuck on a FLAC file are removed.
func TestFLACStripID3(t *testing.T) {
	t.Parallel()
	b, err := os.ReadFile(filepath.Join("testdata", "zt.flac"))
	require.NoError(t, err)
	// A minimal ID3v2.4 tag with one TIT2 frame in front of the stream.
	frame := append([]byte("TIT2\x00\x00\x00\x04\x00\x00\x03"), "id3"...)
	tag := append([]byte("ID3\x04\x00\x00\x00\x00\x00"), byte(len(frame)))
	path := tmpf(t, append(append(tag, frame...), b...), "id3.flac")

	edit(t, path, func(f *taglib.File) { require.NoError(t, f.MPEGStrip(taglib.TagID3v1|taglib.TagID3v2)) })
	got, err := os.ReadFile(path)
	require.NoError(t, err)
	assert.Equal(t, "fLaC", string(got[:4]))
}

// TestSaveReopens: saving the same payload twice works, and reads after Save see the file.
func TestSaveReopens(t *testing.T) {
	t.Parallel()
	path := fixture(t, "zt-faststart.m4b")
	f := open(t, path, false)
	items := rulesM4BItems(t)
	for range 2 {
		require.NoError(t, f.MP4ReplaceItems(items))
		require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, []taglib.Chapter{{"A", 0}, {"B", time.Second}}))
		require.NoError(t, f.Save())
		assert.Len(t, must(f.MP4Items()), len(items))
	}
}

// TestLongPath: a path over 300 characters opens and saves.
func TestLongPath(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	for len(dir) < 300 {
		dir = filepath.Join(dir, strings.Repeat("d", 40))
	}
	require.NoError(t, os.MkdirAll(dir, 0o755))
	b, err := os.ReadFile(filepath.Join("testdata", "zt-aac.m4b"))
	require.NoError(t, err)
	path := filepath.Join(dir, "long-name.m4b")
	require.NoError(t, os.WriteFile(path, b, 0o644))
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"long"}}}))
	})
	assert.Equal(t, []string{"long"}, itemMap(must(open(t, path, true).MP4Items()))["©nam"].Values)
}

// TestUnicodePath: directory and file names outside ASCII (and with spaces) reach the WASI mount intact.
func TestUnicodePath(t *testing.T) {
	t.Parallel()
	dir := filepath.Join(t.TempDir(), "Ünïcödé 村上 📚")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	b, err := os.ReadFile(filepath.Join("testdata", "zt.flac"))
	require.NoError(t, err)
	path := filepath.Join(dir, "Tëst ß.flac")
	require.NoError(t, os.WriteFile(path, b, 0o644))
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.XiphReplaceFields(map[string][]string{"TITLE": {"ok"}}))
	})
	assert.Equal(t, map[string][]string{"TITLE": {"ok"}}, must(open(t, path, true).XiphFields()))
}

// TestConcurrentFiles: one module per file, so many handles work side by side.
func TestConcurrentFiles(t *testing.T) {
	t.Parallel()
	names := []string{"zt-aac.m4b", "zt.mp3", "zt.flac", "zt-eac3.m4b"}
	var wg sync.WaitGroup
	errs := make(chan error, 64)
	for i := range 64 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			f, err := taglib.Open(filepath.Join("testdata", names[i%len(names)]), taglib.OpenOptions{ReadOnly: true})
			if err != nil {
				errs <- err
				return
			}
			defer f.Close()
			if _, err := f.Properties(); err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		require.NoError(t, err)
	}
}
