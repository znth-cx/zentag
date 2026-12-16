package cover

import (
	"bytes"
	"context"
	"image"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestConstants_D11(t *testing.T) {
	assert.Equal(t, 3_145_728, TrumpableBytes)
	assert.Equal(t, TrumpableBytes, ProduceMaxBytes)
	assert.Equal(t, ProduceMaxBytes, MaxBytes)
}

func TestClassifySize(t *testing.T) {
	tests := []struct {
		n    int
		want SizeVerdict
	}{
		{0, SizeOK},
		{ProduceMaxBytes, SizeOK},
		{3_000_001, SizeOK},
		{TrumpableBytes, SizeOK},
		{TrumpableBytes + 1, SizeTooLarge},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.want, ClassifySize(tt.n), "n=%d", tt.n)
	}
}

func TestInspect(t *testing.T) {
	info, err := Inspect(encodePNGBytes(t, noiseImage(t, 30, 20)))
	require.NoError(t, err)
	assert.Equal(t, "png", info.Format)
	assert.Equal(t, 30, info.Width)
	assert.Equal(t, 20, info.Height)
	assert.True(t, info.TooSmall())

	assert.False(t, Info{Width: 500, Height: 800}.TooSmall())
	assert.True(t, Info{Width: 499, Height: 800}.TooSmall())

	_, err = Inspect([]byte("nope"))
	assert.Error(t, err)
}

func TestMagic(t *testing.T) {
	jpg := encodeJPEGBytes(t, noiseImage(t, 4, 4), 90)
	png := encodePNGBytes(t, noiseImage(t, 4, 4))
	assert.True(t, IsJPEG(jpg))
	assert.False(t, IsJPEG(png))
	assert.True(t, IsPNG(png))
	assert.False(t, IsPNG(jpg))
	assert.False(t, IsJPEG(nil))
}

func TestToJPEG_PNGConverted(t *testing.T) {
	out, err := ToJPEG(context.Background(), encodePNGBytes(t, noiseImage(t, 40, 30)))
	require.NoError(t, err)
	assert.True(t, IsJPEG(out))
	w, h := decodeDims(t, out)
	assert.Equal(t, 40, w, "never resized when it fits")
	assert.Equal(t, 30, h)
}

func TestToJPEG_SmallJPEGPassesThrough(t *testing.T) {
	in := encodeJPEGBytes(t, noiseImage(t, 20, 20), 80)
	out, err := ToJPEG(context.Background(), in)
	require.NoError(t, err)
	assert.True(t, bytes.Equal(in, out))
}

func TestToJPEG_OversizedDownscaledUnderProduceCap(t *testing.T) {
	in := encodePNGBytes(t, noiseImage(t, 2000, 2000))
	out, err := ToJPEG(context.Background(), in)
	require.NoError(t, err)
	assert.LessOrEqual(t, len(out), ProduceMaxBytes)
	_, format, err := image.DecodeConfig(bytes.NewReader(out))
	require.NoError(t, err)
	assert.Equal(t, "jpeg", format)
}

func TestToJPEG_Corrupt(t *testing.T) {
	_, err := ToJPEG(context.Background(), []byte{0xFF, 0xD8, 0xFF, 0x00})
	assert.Error(t, err)
}

func TestLooseImages(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"cover.jpg", "Folder.PNG", "book.m4b", "notes.txt"} {
		require.NoError(t, os.WriteFile(filepath.Join(dir, n), nil, 0o644))
	}
	require.NoError(t, os.Mkdir(filepath.Join(dir, "art.jpg"), 0o755))
	got, err := LooseImages(dir)
	require.NoError(t, err)
	assert.Equal(t, []string{"Folder.PNG", "cover.jpg"}, got)

	_, err = LooseImages(filepath.Join(dir, "missing"))
	assert.Error(t, err)
}

func TestDistinct(t *testing.T) {
	a, b := []byte("a"), []byte("b")
	assert.Len(t, Distinct([][]byte{a, b, []byte("a")}), 2)
	assert.Empty(t, Distinct(nil))
}
