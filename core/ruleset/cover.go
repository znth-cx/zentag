package ruleset

import (
	"context"
	"fmt"
	"log/slog"

	"github.com/znth-cx/zentag/core/cover"
	"github.com/znth-cx/zentag/core/metadata"
)

// CheckCover checks RULES.md §8 on the item's cover image: present and a decodable JPEG/PNG (cover), size (cover_size:
// trumpable above 3 MiB, otherwise fine), and a shortest edge of at least 500 px (cover_quality, warn).
func CheckCover(ctx context.Context, meta *metadata.Metadata) []Violation {
	if len(meta.CoverImage) == 0 {
		return []Violation{newViolation(RuleCover, SeverityTrumpable, "missing cover").withField(metadata.FieldCover).
			withHint("RULES §8: covers are required; pass --cover or let audnexus supply one")}
	}

	info, err := cover.Inspect(meta.CoverImage)
	if err != nil || (info.Format != "jpeg" && info.Format != "png") {
		slog.DebugContext(ctx, "ruleset: cover not jpeg/png", "format", info.Format, "error", err)
		return []Violation{newViolation(RuleCover, SeverityTrumpable, fmt.Sprintf("format %q is not jpeg or png", info.Format)).withField(metadata.FieldCover)}
	}

	var violations []Violation
	violations = append(violations, coverSizeViolations("cover image", len(meta.CoverImage))...)
	if info.TooSmall() {
		violations = append(violations, newViolation(RuleCoverQuality, SeverityWarn,
			fmt.Sprintf("cover is %dx%d px, below %d px on its shortest edge", info.Width, info.Height, cover.MinDimension)).
			withField(metadata.FieldCover).
			withHint("use a larger digital cover if one exists; zentag never upscales"))
	}
	return violations
}

// coverSizeViolations applies the size limit to a cover of n bytes; what names it in the message.
func coverSizeViolations(what string, n int) []Violation {
	switch cover.ClassifySize(n) {
	case cover.SizeTooLarge:
		return []Violation{newViolation(RuleCoverSize, SeverityTrumpable, fmt.Sprintf("%s is %d bytes, exceeds 3MB size limit (%d bytes)", what, n, cover.TrumpableBytes)).
			withField(metadata.FieldCover).
			withHint(fmt.Sprintf("zentag transform re-encodes covers to at most %d bytes", cover.ProduceMaxBytes))}
	}
	return nil
}
