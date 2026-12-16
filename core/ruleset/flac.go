package ruleset

import (
	"context"
	"fmt"
	"log/slog"
	"regexp"
	"strings"

	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
)

var (
	md5HashPattern = regexp.MustCompile(`^[0-9a-fA-F]{32}$`)
)

// zeroMD5 is the STREAMINFO signature an encoder writes when it did not compute one ("unset" per the FLAC format spec).
const zeroMD5 = "00000000000000000000000000000000"

// CheckFLACMD5 validates FLAC files have a proper MD5 hash per RULES.md §6, using a MediaInfo dump for tracks whose
// STREAMINFO MD5 the reader did not supply (Track.FLACMD5 == ""); CheckFLACMD5Info covers the others.
func CheckFLACMD5(ctx context.Context, meta *metadata.Metadata, mi *mediainfo.Wrapper) []Violation {
	if meta == nil {
		return nil
	}

	if len(meta.Tracks) == 0 {
		return nil
	}

	var violations []Violation

	for i, track := range meta.Tracks {
		if !isFLAC(track) || track.FLACMD5 != "" {
			continue
		}

		md5Hash, err := extractFLACMD5(ctx, track.Path, mi)
		if err != nil {
			slog.WarnContext(ctx, "failed to extract FLAC MD5", "path", track.Path, "error", err)
			continue
		}

		if md5Hash == "" || md5Hash == zeroMD5 {
			violations = append(violations, missingMD5(i))
			continue
		}

		if !isValidMD5Hash(md5Hash) {
			violations = append(violations, newViolation(RuleFLACMD5, SeverityTrumpable, fmt.Sprintf("track %d (FLAC): invalid MD5 hash format %q", i+1, md5Hash)))
		}
	}

	return violations
}

// CheckFLACMD5Info checks RULES §6 from reader-supplied facts: an unset (all-zero) or malformed STREAMINFO MD5 is trumpable;
// a --deep decode that does not match it (Track.FLACMD5Match false) means a corrupt stream, upgradable and not fixable by re-tagging.
func CheckFLACMD5Info(meta *metadata.Metadata) []Violation {
	if meta == nil {
		return nil
	}
	var violations []Violation
	for i, track := range meta.Tracks {
		if !isFLAC(track) || track.FLACMD5 == "" {
			continue
		}
		sum := strings.ToLower(track.FLACMD5)
		switch {
		case sum == zeroMD5:
			violations = append(violations, missingMD5(i))
		case !isValidMD5Hash(sum):
			violations = append(violations, newViolation(RuleFLACMD5, SeverityTrumpable, fmt.Sprintf("track %d (FLAC): invalid MD5 hash format %q", i+1, track.FLACMD5)))
		case track.FLACMD5Match != nil && !*track.FLACMD5Match:
			violations = append(violations, newViolation(RuleFLACMD5, SeverityUpgradable, fmt.Sprintf("track %d (FLAC): decoded audio does not match the STREAMINFO MD5", i+1)).
				withFixable(false).
				withHint("the stream is corrupt or was altered; a new rip is needed"))
		}
	}
	return violations
}

// missingMD5 is the trumpable finding for an absent or all-zero MD5, fixable by an opt-in lossless re-encode.
func missingMD5(i int) Violation {
	return newViolation(RuleFLACMD5, SeverityTrumpable, fmt.Sprintf("track %d (FLAC): missing MD5 hash", i+1)).
		withHint("zentag transform --fix-flac-md5 re-encodes losslessly with a correct MD5")
}

func isFLAC(track metadata.Track) bool {
	return strings.EqualFold(track.Container, "FLAC") || strings.EqualFold(track.Codec, "FLAC")
}

func extractFLACMD5(ctx context.Context, path string, mi *mediainfo.Wrapper) (string, error) {
	if mi == nil {
		return "", fmt.Errorf("mediainfo wrapper is nil")
	}

	dump, err := mi.Dump(ctx, path)
	if err != nil {
		return "", fmt.Errorf("mediainfo dump failed: %w", err)
	}

	md5Line, found := findMD5InDump(dump)
	if !found {
		return "", nil
	}

	md5Hash := extractHashFromLine(md5Line)
	return md5Hash, nil
}

func findMD5InDump(dump string) (string, bool) {
	lines := strings.Split(dump, "\n")
	for _, line := range lines {
		line = strings.TrimSpace(line)
		if strings.Contains(strings.ToLower(line), "md5") && strings.Contains(line, ":") {
			return line, true
		}
	}
	return "", false
}

func extractHashFromLine(line string) string {
	parts := strings.SplitN(line, ":", 2)
	if len(parts) < 2 {
		return ""
	}

	hash := strings.TrimSpace(parts[1])

	if md5HashPattern.MatchString(hash) {
		return strings.ToLower(hash)
	}

	words := strings.Fields(hash)
	for _, word := range words {
		if md5HashPattern.MatchString(word) {
			return strings.ToLower(word)
		}
	}

	return ""
}

func isValidMD5Hash(hash string) bool {
	return md5HashPattern.MatchString(hash)
}
