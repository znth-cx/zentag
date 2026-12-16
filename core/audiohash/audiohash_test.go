package audiohash

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func synchsafe(n int) []byte {
	return []byte{byte(n >> 21 & 0x7F), byte(n >> 14 & 0x7F), byte(n >> 7 & 0x7F), byte(n & 0x7F)}
}

// id3v2 builds a tag with body bytes; footer adds the v2.4 footer.
func id3v2(version byte, body []byte, footer bool) []byte {
	flags := byte(0)
	if footer {
		flags = 0x10
	}
	h := append([]byte{'I', 'D', '3', version, 0, flags}, synchsafe(len(body))...)
	out := append(h, body...)
	if footer {
		out = append(out, append([]byte{'3', 'D', 'I', version, 0, flags}, synchsafe(len(body))...)...)
	}
	return out
}

func id3v1() []byte {
	b := make([]byte, 128)
	copy(b, "TAGtitle")
	return b
}

func enhancedTag() []byte {
	b := make([]byte, 227)
	copy(b, "TAG+")
	return b
}

func apev2(items []byte, header bool) []byte {
	footer := func(isHeader bool) []byte {
		f := make([]byte, 32)
		copy(f, "APETAGEX")
		binary.LittleEndian.PutUint32(f[8:], 2000)
		binary.LittleEndian.PutUint32(f[12:], uint32(len(items)+32))
		var flags uint32
		if header {
			flags |= 1 << 31
		}
		if isHeader {
			flags |= 1 << 29
		}
		binary.LittleEndian.PutUint32(f[20:], flags)
		return f
	}
	var out []byte
	if header {
		out = append(out, footer(true)...)
	}
	return append(append(out, items...), footer(false)...)
}

func lyrics3v2(text string) []byte {
	body := "LYRICSBEGIN" + "LYR" + fmt.Sprintf("%05d", len(text)) + text
	return []byte(body + fmt.Sprintf("%06d", len(body)) + "LYRICS200")
}

func lyrics3v1(text string) []byte { return []byte("LYRICSBEGIN" + text + "LYRICSEND") }

func frames() []byte {
	var b []byte
	for i := 0; i < 50; i++ {
		b = append(b, 0xFF, 0xFB, 0x50, 0xC4, byte(i), byte(i*3), 'T', 'A', 'X')
	}
	return b
}

func TestMP3PayloadRange(t *testing.T) {
	audio := frames()
	tests := []struct {
		name        string
		front, back []byte
	}{
		{"no tags", nil, nil},
		{"id3v2.3", id3v2(3, make([]byte, 100), false), nil},
		{"id3v2.4 with footer", id3v2(4, make([]byte, 64), true), nil},
		{"two leading tags", append(id3v2(3, make([]byte, 10), false), id3v2(4, make([]byte, 20), false)...), nil},
		{"id3v1", nil, id3v1()},
		{"enhanced tag + id3v1", nil, append(enhancedTag(), id3v1()...)},
		{"apev2 with header + id3v1", nil, append(apev2([]byte("items"), true), id3v1()...)},
		{"apev2 without header", nil, apev2([]byte("itemsitems"), false)},
		{"lyrics3v2 + id3v1", nil, append(lyrics3v2("la la la"), id3v1()...)},
		{"lyrics3v1 + id3v1", nil, append(lyrics3v1("old lyrics"), id3v1()...)},
		{"apev2 + lyrics3v2 + id3v1", nil, append(append(apev2([]byte("x"), true), lyrics3v2("y")...), id3v1()...)},
		{"appended id3v2.4", nil, id3v2(4, make([]byte, 33), true)},
		{"everything", id3v2(4, make([]byte, 9), true), append(append(id3v2(4, make([]byte, 7), true), apev2([]byte("i"), false)...), id3v1()...)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			file := append(append(append([]byte{}, tt.front...), audio...), tt.back...)
			r, err := MP3PayloadRange(bytes.NewReader(file), int64(len(file)))
			require.NoError(t, err)
			assert.Equal(t, Range{Offset: int64(len(tt.front)), Length: int64(len(audio))}, r)
		})
	}
}

func TestMP3PayloadRange_Robust(t *testing.T) {
	t.Run("bad synchsafe size is audio", func(t *testing.T) {
		file := append([]byte{'I', 'D', '3', 3, 0, 0, 0x80, 0, 0, 0}, frames()...)
		r, err := MP3PayloadRange(bytes.NewReader(file), int64(len(file)))
		require.NoError(t, err)
		assert.Equal(t, int64(0), r.Offset)
	})
	t.Run("tag larger than file", func(t *testing.T) {
		file := append([]byte{'I', 'D', '3', 3, 0, 0}, synchsafe(1<<20)...)
		r, err := MP3PayloadRange(bytes.NewReader(file), int64(len(file)))
		require.NoError(t, err)
		assert.Equal(t, Range{0, 10}, r)
	})
	t.Run("only tags", func(t *testing.T) {
		file := append(id3v2(4, make([]byte, 5), false), id3v1()...)
		r, err := MP3PayloadRange(bytes.NewReader(file), int64(len(file)))
		require.NoError(t, err)
		assert.Equal(t, int64(0), r.Length)
	})
	t.Run("corrupt APE size", func(t *testing.T) {
		ape := apev2([]byte("x"), false)
		binary.LittleEndian.PutUint32(ape[len(ape)-32+12:], 1<<30)
		file := append(frames(), ape...)
		r, err := MP3PayloadRange(bytes.NewReader(file), int64(len(file)))
		require.NoError(t, err)
		assert.Equal(t, int64(len(file)), r.Length)
	})
	t.Run("empty", func(t *testing.T) {
		r, err := MP3PayloadRange(bytes.NewReader(nil), 0)
		require.NoError(t, err)
		assert.Equal(t, Range{}, r)
	})
}

func TestMP3Payload_Files(t *testing.T) {
	plain := filepath.Join("testdata", "tone.mp3")
	raw, err := os.ReadFile(plain)
	require.NoError(t, err)
	sum, n, err := MP3Payload(plain)
	require.NoError(t, err)
	assert.Equal(t, sha256.Sum256(raw), sum, "the untagged file is all payload")
	assert.Equal(t, int64(len(raw)), n)

	tagged, n2, err := MP3Payload(filepath.Join("testdata", "tone-tagged.mp3"))
	require.NoError(t, err)
	assert.Equal(t, sum, tagged, "ffmpeg's ID3v2.4 + ID3v1 are excluded")
	assert.Equal(t, n, n2)

	_, _, err = MP3Payload(filepath.Join("testdata", "missing.mp3"))
	require.Error(t, err)
}

func TestFLACFrames_Files(t *testing.T) {
	plain := filepath.Join("testdata", "tone.flac")
	sum, n, err := FLACFrames(plain)
	require.NoError(t, err)
	assert.Greater(t, n, int64(1000))
	tagged, _, err := FLACFrames(filepath.Join("testdata", "tone-tagged.flac"))
	require.NoError(t, err)
	assert.Equal(t, sum, tagged, "different Vorbis comments, same frames")

	md5a, err := FLACStreamMD5(plain)
	require.NoError(t, err)
	md5b, err := FLACStreamMD5(filepath.Join("testdata", "tone-tagged.flac"))
	require.NoError(t, err)
	assert.Equal(t, md5a, md5b)
	assert.NotEqual(t, [16]byte{}, md5a)

	// ID3v2 in front and ID3v1/APE behind (what misbehaving taggers leave) are excluded too.
	raw, err := os.ReadFile(plain)
	require.NoError(t, err)
	dirty := append(append(id3v2(3, make([]byte, 40), false), raw...), append(apev2([]byte("a"), true), id3v1()...)...)
	p := filepath.Join(t.TempDir(), "dirty.flac")
	require.NoError(t, os.WriteFile(p, dirty, 0o644))
	got, _, err := FLACFrames(p)
	require.NoError(t, err)
	assert.Equal(t, sum, got)
	md5c, err := FLACStreamMD5(p)
	require.NoError(t, err)
	assert.Equal(t, md5a, md5c)
}

func TestFLACFrames_Errors(t *testing.T) {
	_, _, err := FLACFrames(filepath.Join("testdata", "tone.mp3"))
	require.ErrorIs(t, err, ErrNotFLAC)
	_, err = FLACStreamMD5(filepath.Join("testdata", "tone.mp3"))
	require.ErrorIs(t, err, ErrNotFLAC)

	raw, err := os.ReadFile(filepath.Join("testdata", "tone.flac"))
	require.NoError(t, err)
	trunc := raw[:20]
	p := filepath.Join(t.TempDir(), "trunc.flac")
	require.NoError(t, os.WriteFile(p, trunc, 0o644))
	_, _, err = FLACFrames(p)
	require.Error(t, err)

	// A first block that is not STREAMINFO.
	bad := append([]byte{}, raw...)
	bad[4] = bad[4]&0x80 | 4
	p = filepath.Join(t.TempDir(), "bad.flac")
	require.NoError(t, os.WriteFile(p, bad, 0o644))
	_, err = FLACStreamMD5(p)
	require.Error(t, err)
}
