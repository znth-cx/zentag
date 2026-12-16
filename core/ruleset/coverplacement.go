package ruleset

import (
	"context"
	"fmt"
	"os"
	"path/filepath"

	"github.com/znth-cx/zentag/core/cover"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
)

// itemDir returns path if it is a directory, else its parent (single-file M4B).
func itemDir(path string) string {
	if info, err := os.Stat(path); err == nil && !info.IsDir() {
		return filepath.Dir(path)
	}
	return path
}

// CheckCoverPlacement checks RULES §6/§8 cover locations: M4B covers are embedded with no loose image beside the file;
// MP3/FLAC need a real JPEG cover.jpg in the item root. The loose cover's size is cover_size's.
func CheckCoverPlacement(ctx context.Context, meta *metadata.Metadata) []Violation {
	if meta == nil || len(meta.Tracks) == 0 {
		return nil
	}

	var violations []Violation
	dir := itemDir(meta.OriginalPath)

	switch formatOf(meta) {
	case "M4B":
		if len(meta.CoverImage) == 0 {
			violations = append(violations, newViolation(RuleCoverPlacement, SeverityTrumpable, "M4B files must have embedded cover image").withField(metadata.FieldCover))
		}
		loose, err := cover.LooseImages(dir)
		if err != nil {
			return violations
		}
		for _, name := range loose {
			msg := fmt.Sprintf("M4B files should not have loose image %s (cover must be embedded)", name)
			if name == plan.CoverFileName {
				msg = "M4B files should not have loose cover.jpg file (cover must be embedded)"
			}
			violations = append(violations, newViolation(RuleCoverPlacement, SeverityTrumpable, msg).withField(metadata.FieldCover).
				withHint("RULES §6: loose covers are trumpable for M4B uploads"))
		}

	case "MP3", "FLAC":
		coverPath := filepath.Join(dir, plan.CoverFileName)
		data, err := os.ReadFile(coverPath)
		if err != nil || !hasExactName(dir, plan.CoverFileName) {
			return append(violations, newViolation(RuleCoverPlacement, SeverityTrumpable, "cover.jpg must be present in root directory").withField(metadata.FieldCover).
				withHint("RULES §8: multi-file audiobooks need cover.jpg in the root of the folder"))
		}
		if !cover.IsJPEG(data) {
			violations = append(violations, newViolation(RuleCoverPlacement, SeverityTrumpable, "cover.jpg is not a JPEG file").withField(metadata.FieldCover).
				withHint("zentag transform converts it to JPEG"))
		}
		if len(data) != len(meta.CoverImage) {
			// CheckCover already judged the same image's size when it is the item's cover
			violations = append(violations, coverSizeViolations("cover.jpg", len(data))...)
		}
	}

	return violations
}

// hasExactName reports whether dir holds an entry named exactly name (case-sensitive even on case-insensitive file systems).
func hasExactName(dir, name string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Name() == name {
			return true
		}
	}
	return false
}
