package mediainfo

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"
)

// ErrUnsupportedAudioFormat returned when track's Codec/Profile doesn't match a supported container/codec combination.
var ErrUnsupportedAudioFormat = errors.New("mediainfo: unsupported audio format")

// MP4Extensions are the MPEG-4 audio inputs zentag accepts; M4A/MP4 output is renamed to .m4b.
var MP4Extensions = []string{".m4b", ".m4a", ".mp4"}

// IsMP4Ext reports an MPEG-4 audio extension (case-insensitive).
func IsMP4Ext(path string) bool {
	ext := strings.ToLower(filepath.Ext(path))
	for _, e := range MP4Extensions {
		if ext == e {
			return true
		}
	}
	return false
}

// NormalizeAudioFormat maps extension + codec to RULES.md container/codec tokens.
// M4B codecs: AAC, USAC (xHE-AAC), or Dolby DD/DDP/TrueHD (E-AC-3 JOC folds into DDP). .m4a/.mp4 count as M4B.
func NormalizeAudioFormat(path string, info TechnicalInfo) (container, codec string, err error) {
	format := strings.ToLower(info.Codec)
	profile := strings.ToLower(info.Profile)
	isM4B := IsMP4Ext(path)

	switch {
	// Check before AAC: "xHE-AAC" contains "aac".
	case isM4B && (strings.Contains(format, "usac") || strings.Contains(format, "xhe-aac")):
		return "M4B", "USAC", nil
	case isM4B && strings.Contains(format, "aac"):
		return "M4B", "AAC", nil
	// E-AC-3 before AC-3: "e-ac-3" contains "ac-3".
	case isM4B && strings.Contains(format, "e-ac-3"):
		return "M4B", "DDP", nil
	case isM4B && strings.Contains(format, "ac-3"):
		return "M4B", "DD", nil
	case isM4B && (strings.Contains(format, "truehd") || strings.Contains(format, "mlp")):
		return "M4B", "TrueHD", nil
	case strings.Contains(format, "mpeg audio") && strings.Contains(profile, "layer 3"):
		return "", "MP3", nil
	case strings.Contains(format, "flac"):
		return "", "FLAC", nil
	default:
		return "", "", fmt.Errorf("%w: path %q, format %q, profile %q (supported: AAC/DD/DDP/TrueHD in M4B, MP3, FLAC)", ErrUnsupportedAudioFormat, path, info.Codec, info.Profile)
	}
}
