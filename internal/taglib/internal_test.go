package taglib

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"os"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// TestWasmProvenance: the embedded wasm is the one UPSTREAM.md records.
func TestWasmProvenance(t *testing.T) {
	if binaryPath != "" {
		t.Skip("binaryPath override in use")
	}
	doc, err := os.ReadFile("UPSTREAM.md")
	require.NoError(t, err)
	m := regexp.MustCompile("(?m)^- wasm sha256: `([0-9a-f]{64})`").FindSubmatch(doc)
	require.NotNil(t, m, "UPSTREAM.md has no wasm sha256 line")
	sum := sha256.Sum256(binary)
	assert.Equal(t, string(m[1]), hex.EncodeToString(sum[:]), "rebuild with build/build.sh, which updates UPSTREAM.md")

	c := regexp.MustCompile("(?m)^- TagLib commit: `([0-9a-f]{40})`").FindSubmatch(doc)
	require.NotNil(t, c, "UPSTREAM.md records no TagLib commit")
	size := regexp.MustCompile(`(?m)^- wasm size: (\d+) bytes`).FindSubmatch(doc)
	require.NotNil(t, size)
	assert.Equal(t, string(size[1]), strconv.Itoa(len(binary)))
}

func TestSanitize(t *testing.T) {
	tests := []struct{ in, want string }{
		{"plain", "plain"},
		{"bad\xe9byte", "bad\uFFFDbyte"},
		{"\xff", "\uFFFD"},
		{"A\x00B", "AB"},
		{"a\r\nb\rc", "a\nb\nc"},
		{"  trim \t\n", "trim"},
		{"E\u0301mile", "Émile"},
		{"\uFEFFbom", "\uFEFFbom"},
		{"", ""},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, sanitize(tt.in), "%q", tt.in)
	}
	assert.Equal(t, []string{"a", "b"}, sanitizeAll([]string{" a ", "", "\x00", "b"}))
}

func TestTruncateUTF8(t *testing.T) {
	assert.Equal(t, "abc", truncateUTF8("abc", 255))
	s := strings.Repeat("a", 254) + "é"
	assert.Equal(t, strings.Repeat("a", 254), truncateUTF8(s, 255))
	e := strings.Repeat("📚", 100) // 400 bytes
	got := truncateUTF8(e, 255)
	assert.Equal(t, 252, len(got))
	assert.True(t, utf8.ValidString(got))
}

func TestValidMP4Key(t *testing.T) {
	for _, k := range []string{"©nam", "covr", "aART", "----:com.apple.iTunes:SERIES-PART", "----:com.apple.iTunes:SÉRIES"} {
		assert.NoError(t, validMP4Key(k), k)
	}
	for _, k := range []string{"", "nam", "names", "村nam", "\x00nam", "----", "----:a", "----:a:b:c", "----::b", "bad\xff"} {
		assert.ErrorIs(t, validMP4Key(k), ErrInvalidValue, k)
	}
}

func TestEncodeChapters(t *testing.T) {
	w, err := encodeChapters(ChapterQT, []Chapter{{"A", 0}, {"B", 1500 * time.Millisecond}}, 0)
	require.NoError(t, err)
	rs, err := decodeTLV(w.b)
	require.NoError(t, err)
	chs, err := decodeChapters(rs)
	require.NoError(t, err)
	assert.Equal(t, []Chapter{{"A", 0}, {"B", 1500 * time.Millisecond}}, chs)

	_, err = encodeChapters(ChapterKind(7), nil, 0)
	assert.ErrorIs(t, err, ErrInvalidValue)
	_, err = encodeChapters(ChapterQT, []Chapter{{"A", 0}, {"B", 2 * time.Second}}, time.Second)
	assert.ErrorIs(t, err, ErrInvalidValue)
	w, err = encodeChapters(ChapterQT, []Chapter{{"multi\n line\ttitle", 0}}, 0)
	require.NoError(t, err)
	rs, _ = decodeTLV(w.b)
	chs, _ = decodeChapters(rs)
	assert.Equal(t, "multi line title", chs[0].Title)
}

func TestTLVRoundTrip(t *testing.T) {
	var w, inner tlvWriter
	inner.text(tKey, "©nam")
	inner.int(tInt, -5)
	w.nested(tItem, &inner)
	w.rec(tBytes, []byte{0, 0, 1})
	w.rec(tUnparsed, nil)
	rs, err := decodeTLV(w.b)
	require.NoError(t, err)
	require.Len(t, rs, 3)
	assert.Equal(t, w.b, encodeTLV(rs))
	in, err := decodeTLV(rs[0].data)
	require.NoError(t, err)
	v, err := in[1].int()
	require.NoError(t, err)
	assert.Equal(t, int64(-5), v)

	for _, bad := range [][]byte{{1}, {5, 0, 0, 0, 1, 'a'}, {0xff, 0xff, 0xff, 0xff, 1}} {
		_, err := decodeTLV(bad)
		assert.ErrorIs(t, err, errTLV)
	}
	_, err = record{data: []byte{1, 2}}.int()
	assert.ErrorIs(t, err, errTLV)
}

// FuzzTLV: the decoders never panic on any payload, and decode∘encode is the identity.
func FuzzTLV(f *testing.F) {
	var w, inner tlvWriter
	inner.text(tKey, "©nam")
	inner.int(tType, int64(MP4TypeText))
	inner.text(tText, "x")
	w.nested(tItem, &inner)
	f.Add(w.b)
	f.Add([]byte{})
	f.Add([]byte{8, 0, 0, 0, tInt, 1, 2, 3, 4, 5, 6, 7, 8})
	f.Fuzz(func(t *testing.T, b []byte) {
		rs, err := decodeTLV(b)
		if err != nil {
			return
		}
		if !bytes.Equal(encodeTLV(rs), b) {
			t.Fatalf("re-encode differs")
		}
		_, _ = decodeItems(rs)
		_, _ = decodeChapters(rs)
		_, _ = decodeStructure(rs)
		_, _ = decodeFrames(rs)
		_, _ = decodeFields(rs)
		_, _ = decodeProperties(rs)
		for _, r := range rs {
			nested, err := decodeTLV(r.data)
			if err == nil {
				_, _ = decodeItems(nested)
				_, _ = decodeStructure(nested)
			}
		}
	})
}

// TestDoRecovers: a panic inside a call becomes ErrWasm and poisons the handle, it never escapes.
func TestDoRecovers(t *testing.T) {
	f, err := Open("testdata/zt-aac.m4b", OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	defer f.Close()
	err = f.do("boom", func() error { panic("bad pointer") })
	require.ErrorIs(t, err, ErrWasm)
	_, err = f.MP4Items()
	require.ErrorIs(t, err, ErrWasm)
	require.NoError(t, f.Close())
}

func TestRecoverWasm(t *testing.T) {
	err := func() (err error) {
		defer recoverWasm("read tags", "x", &err)
		panic("memory error")
	}()
	require.ErrorIs(t, err, ErrWasm)
	require.ErrorIs(t, statusErr(stSave), ErrSavingFile)
	require.Error(t, statusErr(99))
	require.False(t, errors.Is(statusErr(99), ErrWasm))
}
