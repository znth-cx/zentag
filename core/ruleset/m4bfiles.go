package ruleset

import (
	"path/filepath"
	"regexp"

	"github.com/znth-cx/zentag/core/metadata"
)

var discPattern = regexp.MustCompile(`(?i)^disc\s*\d+$`)

// CheckM4BSingleFile checks RULES §6: an M4B upload is one file, unless it is a disc release ("Disc N.m4b").
func CheckM4BSingleFile(meta *metadata.Metadata) []Violation {
	if meta == nil || len(meta.Tracks) == 0 {
		return nil
	}

	if formatOf(meta) != "M4B" {
		return nil
	}

	if len(meta.Tracks) == 1 {
		return nil
	}

	allDiscNamed := true
	for _, tr := range meta.Tracks {
		baseName := filepath.Base(tr.Path)
		ext := filepath.Ext(baseName)
		var nameWithoutExt string
		if ext == "" {
			nameWithoutExt = baseName
		} else {
			nameWithoutExt = baseName[:len(baseName)-len(ext)]
		}

		if !discPattern.MatchString(nameWithoutExt) {
			allDiscNamed = false
			break
		}
	}

	if allDiscNamed {
		return nil
	}

	return []Violation{newViolation(RuleM4BSplitFile, SeverityTrumpable,
		"M4B uploads should be single files or disc releases with proper disc naming (e.g., \"Disc 1.m4b\", \"Disc 2.m4b\")").
		withHint("zentag transform --merge joins split M4B parts losslessly")}
}
