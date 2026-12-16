package ruleset

import (
	"bytes"
	"context"
	"image"
	"image/color"
	"image/jpeg"
	"math/rand"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/cover"
	"github.com/znth-cx/zentag/core/metadata"
)

// noiseJPEG returns a w x h JPEG of random noise. Noise is near-incompressible, so large dims reliably exceed cover.MaxBytes.
func noiseJPEG(t *testing.T, w, h, quality int) []byte {
	t.Helper()
	img := image.NewNRGBA(image.Rect(0, 0, w, h))
	r := rand.New(rand.NewSource(1))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			img.Set(x, y, color.NRGBA{R: uint8(r.Intn(256)), G: uint8(r.Intn(256)), B: uint8(r.Intn(256)), A: 255})
		}
	}
	var buf bytes.Buffer
	require.NoError(t, jpeg.Encode(&buf, img, &jpeg.Options{Quality: quality}))
	return buf.Bytes()
}

func TestCheckCover_MissingCover(t *testing.T) {
	violations := CheckCover(context.Background(), &metadata.Metadata{})
	assert.Len(t, violations, 1)
	assert.Equal(t, "cover", violations[0].Rule)
	assert.Equal(t, "missing cover", violations[0].Message)
}

func TestCheckCover_OversizedRejected(t *testing.T) {
	img := noiseJPEG(t, 2000, 2000, 90)
	require.Greater(t, len(img), cover.MaxBytes, "fixture must exceed MaxBytes for this test to be meaningful")

	violations := CheckCover(context.Background(), &metadata.Metadata{CoverImage: img})
	assert.Len(t, violations, 1)
	assert.Equal(t, RuleCoverSize, violations[0].Rule)
	assert.Equal(t, SeverityTrumpable, violations[0].Severity)
	assert.True(t, violations[0].Fixable)
	assert.Contains(t, violations[0].Message, "exceeds")
}

func TestCheckCover_ValidJPEGClean(t *testing.T) {
	img := noiseJPEG(t, 500, 500, 50)
	assert.Empty(t, CheckCover(context.Background(), &metadata.Metadata{CoverImage: img}))
}

func TestCheckCover_SmallCoverWarnsQuality(t *testing.T) {
	violations := CheckCover(context.Background(), &metadata.Metadata{CoverImage: noiseJPEG(t, 20, 600, 90)})
	assert.Len(t, violations, 1)
	assert.Equal(t, RuleCoverQuality, violations[0].Rule)
	assert.Equal(t, SeverityWarn, violations[0].Severity)
	assert.False(t, violations[0].Fixable)
}

func TestCheckCover_NotJPEGOrPNG(t *testing.T) {
	violations := CheckCover(context.Background(), &metadata.Metadata{CoverImage: []byte("GIF89a not really")})
	assert.Len(t, violations, 1)
	assert.Equal(t, RuleCover, violations[0].Rule)
}

func TestCoverSizeViolations_D11Thresholds(t *testing.T) {
	assert.Empty(t, coverSizeViolations("c", 3_000_001), "3 MB decimal is below the 3 MiB limit")
	assert.Empty(t, coverSizeViolations("c", cover.TrumpableBytes))
	over := coverSizeViolations("c", cover.TrumpableBytes+1)
	assert.Len(t, over, 1)
	assert.Equal(t, SeverityTrumpable, over[0].Severity)
}
