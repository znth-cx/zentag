// Package cover validates and fixes audiobook cover images per RULES.md §8 (JPEG/PNG, <3MB).
package cover

import (
	"bytes"
	"context"
	"fmt"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"log/slog"
	"strings"

	_ "golang.org/x/image/bmp"
	_ "golang.org/x/image/tiff"
	_ "golang.org/x/image/webp"
)

// RULES §8 "3MB" means 3 MiB. A cover above 3 MiB is trumpable; anything at or below passes.
const (
	// TrumpableBytes is the RULES limit: a cover above 3 MiB (3,145,728 bytes) is trumpable.
	TrumpableBytes = 3 << 20
	// ProduceMaxBytes caps every cover zentag writes; it is the RULES limit itself.
	ProduceMaxBytes = TrumpableBytes
	// MinDimension is the shortest edge (px) below which check warns about cover quality; covers are never upscaled.
	MinDimension = 500
)

// MaxBytes is the cap Validate and Resize enforce.
//
// Deprecated: use ProduceMaxBytes (writing) or TrumpableBytes (check); MaxBytes equals ProduceMaxBytes.
const MaxBytes = ProduceMaxBytes

// Validate reports whether img is JPEG/PNG of at most ProduceMaxBytes, i.e. fit to write as-is (RULES.md §8).
func Validate(ctx context.Context, img []byte) (ok bool, reason string) {
	_, format, err := image.DecodeConfig(bytes.NewReader(img))

	var problems []string
	if err != nil || (format != "jpeg" && format != "png") {
		problems = append(problems, fmt.Sprintf("format %q is not jpeg or png", format))
	}
	if len(img) > MaxBytes {
		problems = append(problems, fmt.Sprintf("size %d bytes exceeds %d byte limit", len(img), MaxBytes))
	}

	if len(problems) > 0 {
		reason = strings.Join(problems, "; ")
		slog.DebugContext(ctx, "cover validate failed", "reason", reason)
		return false, reason
	}
	slog.DebugContext(ctx, "cover validate passed", "bytes", len(img))
	return true, ""
}
