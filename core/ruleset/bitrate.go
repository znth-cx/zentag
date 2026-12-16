package ruleset

import (
	"fmt"

	"github.com/znth-cx/zentag/core/metadata"
)

const (
	// minBitrateKBPS is RULES.md §6's upgradable threshold.
	minBitrateKBPS = 60
)

// CheckBitrate checks RULES.md §6: the duration-weighted average bitrate below 60 kbps is upgradable; in a multi-track item,
// each single track below 60 kbps is also a warn.
func CheckBitrate(meta *metadata.Metadata) []Violation {
	if meta == nil || len(meta.Tracks) == 0 {
		return nil
	}

	var violations []Violation
	if avg := metadata.AverageBitrate(meta.Tracks); avg > 0 && avg < minBitrateKBPS {
		msg := fmt.Sprintf("bitrate %d kbps is below the minimum %d kbps", avg, minBitrateKBPS)
		if len(meta.Tracks) > 1 {
			msg = fmt.Sprintf("average bitrate %d kbps is below the minimum %d kbps", avg, minBitrateKBPS)
		}
		violations = append(violations, newViolation(RuleBitrate, SeverityUpgradable, msg).
			withHint("upgradable unless it is the best quality source available"))
	}
	if len(meta.Tracks) == 1 {
		return violations
	}
	for i, track := range meta.Tracks {
		if track.Bitrate > 0 && track.Bitrate < minBitrateKBPS {
			violations = append(violations, newViolation(RuleBitrate, SeverityWarn,
				fmt.Sprintf("track %d has bitrate %d kbps (minimum %d kbps)", i+1, track.Bitrate, minBitrateKBPS)))
		}
	}
	return violations
}
