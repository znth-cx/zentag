package taglib_test

// TagLib regression checks on the zt-* fixtures, grouped by area: B fields, C multi-value, D strings,
// E cover, F language, G Nero chapters, H QuickTime chapters. Case IDs number the checks per area.
// Expectations follow zentag's contract rather than raw TagLib where the API deliberately differs:
// values are sanitised (NFC, no NUL, trimmed) and chapter lists are validated before TagLib sees them.

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/internal/taglib"
)

// layout is the mdat payloads and every chunk offset relative to the start of the mdat payload that
// holds it.
type layout struct {
	mdat    [][]byte
	offsets []int64
}

func layoutOf(t testing.TB, path string) layout {
	t.Helper()
	b, err := os.ReadFile(path)
	require.NoError(t, err)
	var l layout
	var starts []int64
	var abs []int64
	var walk func(b []byte, base int64)
	walk = func(b []byte, base int64) {
		for i := 0; i+8 <= len(b); {
			size := int64(binary.BigEndian.Uint32(b[i:]))
			hdr := int64(8)
			if size == 1 {
				size, hdr = int64(binary.BigEndian.Uint64(b[i+8:])), 16
			}
			if size < hdr || int64(i)+size > int64(len(b)) {
				return
			}
			body := b[int64(i)+hdr : int64(i)+size]
			switch string(b[i+4 : i+8]) {
			case "mdat":
				l.mdat = append(l.mdat, body)
				starts = append(starts, base+int64(i)+hdr)
			case "moov", "trak", "mdia", "minf", "stbl":
				walk(body, base+int64(i)+hdr)
			case "stco":
				for j := range int(binary.BigEndian.Uint32(body[4:])) {
					abs = append(abs, int64(binary.BigEndian.Uint32(body[8+4*j:])))
				}
			case "co64":
				for j := range int(binary.BigEndian.Uint32(body[4:])) {
					abs = append(abs, int64(binary.BigEndian.Uint64(body[8+8*j:])))
				}
			}
			i += int(size)
		}
	}
	walk(b, 0)
	for _, a := range abs {
		rel := int64(-1)
		for k, s := range starts {
			if a >= s && a < s+int64(len(l.mdat[k])) {
				rel = int64(k)<<40 | (a - s)
			}
		}
		l.offsets = append(l.offsets, rel)
	}
	return l
}

// assertAudioIntact: after a tag-only edit, mdat bytes are identical and every chunk offset still
// points at the same payload byte.
func assertAudioIntact(t testing.TB, before, after layout) {
	t.Helper()
	require.Equal(t, len(before.mdat), len(after.mdat))
	for i := range before.mdat {
		assert.True(t, bytes.Equal(before.mdat[i], after.mdat[i]), "mdat %d changed", i)
	}
	assert.Equal(t, before.offsets, after.offsets, "chunk offsets moved relative to mdat")
	assert.NotContains(t, after.offsets, int64(-1), "a chunk offset points outside every mdat")
}

func replaceOne(t testing.TB, path, key string, values ...string) taglib.MP4Item {
	t.Helper()
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{{Key: key, Type: taglib.MP4TypeText, Values: values}}))
	})
	return itemMap(must(open(t, path, true).MP4Items()))[key]
}

// TestTT_B_Fields: per-field write/read/replace/remove; DATE and YEAR stay distinct.
func TestTT_B_Fields(t *testing.T) {
	t.Parallel()
	for _, it := range rulesM4BItems(t) {
		if it.Type != taglib.MP4TypeText {
			continue
		}
		t.Run(it.Key, func(t *testing.T) {
			t.Parallel()
			path := fixture(t, "zt-faststart.m4b")
			before := layoutOf(t, path)
			assert.Equal(t, it.Values, replaceOne(t, path, it.Key, it.Values...).Values, "write")
			assert.Equal(t, []string{"replaced"}, replaceOne(t, path, it.Key, "replaced").Values, "replace")
			edit(t, path, func(f *taglib.File) { require.NoError(t, f.MP4ReplaceItems(nil)) })
			assert.Empty(t, must(open(t, path, true).MP4Items()), "remove")
			assertAudioIntact(t, before, layoutOf(t, path))
		})
	}

	path := fixture(t, "zt-aac.m4b")
	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{
			{Key: "©day", Type: taglib.MP4TypeText, Values: []string{"2019-05-01"}},
			{Key: "----:com.apple.iTunes:YEAR", Type: taglib.MP4TypeText, Values: []string{"2019"}},
		}))
	})
	got := itemMap(must(open(t, path, true).MP4Items()))
	assert.Equal(t, []string{"2019-05-01"}, got["©day"].Values, "DATE verbatim")
	assert.Equal(t, []string{"2019"}, got["----:com.apple.iTunes:YEAR"].Values, "YEAR stays distinct")
}

// TestTT_C_MultiValue: the separator grammar reaches the file byte for byte in one data atom.
func TestTT_C_MultiValue(t *testing.T) {
	t.Parallel()
	many := make([]string, 200)
	for i := range many {
		many[i] = fmt.Sprintf("Name %03d %s", i, strings.Repeat("x", 90))
	}
	values := map[string]string{
		"C01": "Alice", "C02": "Alice;Bob", "C03": "Alice;Bob;Carol;Dave;Eve", "C04": `Smith\; Jr.;Bob`,
		"C05": `AC\\DC;Bob`, "C06": `A\\;B`, "C07": `A\\\;B`, "C08": `Trailing\`, "C09a": ";;", "C09b": ";A",
		"C09c": "A;", "C09d": "A;;B", "C10a": "A ; B", "C10b": "A;\tB", "C11": strings.Join(many, ";"),
	}
	path := fixture(t, "zt-aac.m4b")
	for id, v := range values {
		t.Run(id, func(t *testing.T) {
			got := replaceOne(t, path, "©ART", v)
			assert.Equal(t, []string{v}, got.Values)
		})
	}
}

// TestTT_D_Strings: string content. D02 NFD, D09 NUL and D10 padding are sanitised.
func TestTT_D_Strings(t *testing.T) {
	t.Parallel()
	tests := []struct{ id, in, want string }{
		{"D01", "!\"#$%&'()*+,-./:<=>?@[]^_`{|}~", ""},
		{"D02 NFC", "Émile Zola Øystein ß ñ", ""},
		{"D02 NFD", "E\u0301mile", "Émile"},
		{"D03", "\u0080\u009f\u00A0x", ""},
		{"D04", "村上春樹 한국어 ภาษาไทย हिन्दी", ""},
		{"D05", "نجيب محفوظ \u200F עמוס עוז", ""},
		{"D06", "📚 🧑🏽‍🦰 𝔄", ""},
		{"D07 lone surrogate", "a\xed\xa0\x80b", "a\uFFFDb"}, // one U+FFFD per invalid run
		{"D08", "\uFEFFBOM", ""},
		{"D09", "A\x00B", "AB"},
		{"D10", "  padded  ", "padded"},
		{"D11", strings.Repeat("T", 64<<10), ""},
		{"D12", "1e5", ""},
	}
	path := fixture(t, "zt-aac.m4b")
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			want := tt.want
			if want == "" {
				want = tt.in
			}
			assert.Equal(t, []string{want}, replaceOne(t, path, "©nam", tt.in).Values)
		})
	}
}

// TestTT_E_Cover: byte-exact covers, replacing small↔large on moov-at-head, one covr data, removal.
func TestTT_E_Cover(t *testing.T) {
	t.Parallel()
	jpg := must(os.ReadFile(filepath.Join("testdata", "zt-cover.jpg")))
	big := append(append([]byte{}, jpg...), bytes.Repeat([]byte{0}, 3_000_000-len(jpg))...)
	path := fixture(t, "zt-faststart.m4b")
	before := layoutOf(t, path)
	for _, img := range [][]byte{jpg, big, jpg} {
		edit(t, path, func(f *taglib.File) {
			require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{
				{Key: "covr", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: taglib.CoverJPEG, Data: img}}},
			}))
		})
		covr := itemMap(must(open(t, path, true).MP4Items()))["covr"]
		require.Len(t, covr.Covers, 1, "one covr data")
		assert.True(t, bytes.Equal(img, covr.Covers[0].Data), "byte-exact, %d bytes", len(img))
		assertAudioIntact(t, before, layoutOf(t, path))
	}
	edit(t, path, func(f *taglib.File) { require.NoError(t, f.MP4ReplaceItems(nil)) })
	assert.NotContains(t, itemMap(must(open(t, path, true).MP4Items())), "covr", "covr item removed")
	b := must(os.ReadFile(path))
	assert.False(t, bytes.Contains(b, []byte("covr")), "no covr atom left")
	assertAudioIntact(t, before, layoutOf(t, path))
}

// TestTT_F_Language: setting mdhd over und; the freeform LANGUAGE and mdhd are independent; moov-at-head.
func TestTT_F_Language(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"zt-aac.m4b", "zt-faststart.m4b", "zt-eac3.m4b"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			path := fixture(t, name)
			before := layoutOf(t, path)
			edit(t, path, func(f *taglib.File) {
				require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{
					{Key: "----:com.apple.iTunes:LANGUAGE", Type: taglib.MP4TypeText, Values: []string{"English"}},
				}))
			})
			assert.Equal(t, "und", must(open(t, path, true).MP4MediaLanguage()), "freeform does not touch mdhd")
			edit(t, path, func(f *taglib.File) { require.NoError(t, f.MP4SetMediaLanguage("deu")) })
			g := open(t, path, true)
			assert.Equal(t, "deu", must(g.MP4MediaLanguage()))
			assert.Equal(t, []string{"English"}, itemMap(must(g.MP4Items()))["----:com.apple.iTunes:LANGUAGE"].Values, "mdhd does not touch the freeform")
			assertAudioIntact(t, before, layoutOf(t, path))
		})
	}
}

// TestTT_G_Nero: ten chapters, the 255 cap, the byte-255 title boundary, awkward titles.
func TestTT_G_Nero(t *testing.T) {
	t.Parallel()
	chapters := func(n int, title func(i int) string) []taglib.Chapter {
		chs := make([]taglib.Chapter, n)
		for i := range chs {
			chs[i] = taglib.Chapter{Title: title(i), Start: time.Duration(i) * 20 * time.Millisecond}
		}
		return chs
	}
	tests := []struct {
		id   string
		chs  []taglib.Chapter
		want func(i int, c taglib.Chapter) string
	}{
		{"G01", chapters(10, func(i int) string { return fmt.Sprintf("Chapter %d", i+1) }), nil},
		{"G05 255", chapters(255, func(i int) string { return "c" }), nil},
		{"G06 255 bytes", chapters(1, func(int) string { return strings.Repeat("a", 255) }), nil},
		{"G06 multibyte", chapters(1, func(int) string { return strings.Repeat("é", 200) }), func(int, taglib.Chapter) string { return strings.Repeat("é", 127) }},
		{"G10", chapters(3, func(i int) string { return []string{"a;b", `c\d`, "📚 نجيب"}[i] }), nil},
	}
	for _, tt := range tests {
		t.Run(tt.id, func(t *testing.T) {
			t.Parallel()
			path := fixture(t, "zt-faststart.m4b")
			before := layoutOf(t, path)
			edit(t, path, func(f *taglib.File) { require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, tt.chs)) })
			got := must(open(t, path, true).MP4Chapters(taglib.ChapterNero))
			require.Len(t, got, len(tt.chs))
			for i, c := range tt.chs {
				want := c.Title
				if tt.want != nil {
					want = tt.want(i, c)
				}
				assert.Equal(t, want, got[i].Title)
				assert.Equal(t, c.Start, got[i].Start)
			}
			assertAudioIntact(t, before, layoutOf(t, path))
		})
	}
}

// TestTT_H_QT: a text trak referenced by the audio track's tref/chap; repeated replacement keeps one
// chapter track and one reference; more than 255 chapters; awkward titles.
func TestTT_H_QT(t *testing.T) {
	t.Parallel()
	for _, n := range []int{1, 10, 300} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			t.Parallel()
			path := fixture(t, "zt-faststart.m4b")
			chs := make([]taglib.Chapter, n)
			for i := range chs {
				chs[i] = taglib.Chapter{Title: fmt.Sprintf("%d; \\ 📚 نجيب", i), Start: time.Duration(i) * 10 * time.Millisecond}
			}
			for range 3 {
				edit(t, path, func(f *taglib.File) { require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, chs)) })
			}
			f := open(t, path, true)
			assert.Equal(t, chs, must(f.MP4Chapters(taglib.ChapterQT)))
			s := must(f.MP4Structure())
			var text []uint32
			for _, tr := range s.Tracks {
				if tr.Handler == "text" {
					text = append(text, tr.ID)
				}
			}
			require.Len(t, text, 1, "one chapter trak")
			assert.Equal(t, text, s.Tracks[0].ChapterRefs, "audio tref/chap points at it")
			assert.InDelta(t, 6, must(f.Properties()).Length.Seconds(), 0.1)
		})
	}
}
