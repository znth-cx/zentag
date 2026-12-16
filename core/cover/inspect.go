package cover

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"image"
	"os"
	"path/filepath"
	"strings"
)

// Info is what check needs to know about one cover image without decoding pixels.
type Info struct {
	Format string // image.DecodeConfig format name: "jpeg", "png", ...
	Width  int
	Height int
	Bytes  int
}

// Inspect reads img's format and dimensions; an error means it is not a decodable image.
func Inspect(img []byte) (Info, error) {
	cfg, format, err := image.DecodeConfig(bytes.NewReader(img))
	if err != nil {
		return Info{Bytes: len(img)}, fmt.Errorf("cover: inspect: %w", err)
	}
	return Info{Format: format, Width: cfg.Width, Height: cfg.Height, Bytes: len(img)}, nil
}

// TooSmall reports a shortest edge below MinDimension (the cover_quality warning).
func (i Info) TooSmall() bool {
	return min(i.Width, i.Height) < MinDimension
}

// IsJPEG checks the JPEG SOI + marker magic bytes, the way a multi-file cover.jpg must really be a JPEG.
func IsJPEG(img []byte) bool {
	return len(img) >= 3 && img[0] == 0xFF && img[1] == 0xD8 && img[2] == 0xFF
}

// pngSignature is the fixed 8-byte PNG file signature.
var pngSignature = []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}

// IsPNG checks the 8-byte PNG signature.
func IsPNG(img []byte) bool {
	return bytes.HasPrefix(img, pngSignature)
}

// SizeVerdict classifies a cover's byte size against the RULES §8 limit.
type SizeVerdict int

const (
	SizeOK       SizeVerdict = iota // at most 3 MiB
	SizeTooLarge                    // above 3 MiB: trumpable
)

// ClassifySize classifies a byte count against TrumpableBytes.
func ClassifySize(n int) SizeVerdict {
	switch {
	case n > TrumpableBytes:
		return SizeTooLarge
	default:
		return SizeOK
	}
}

// imageExts are the extensions LooseImages treats as cover-like files.
var imageExts = map[string]bool{
	".jpg": true, ".jpeg": true, ".png": true, ".gif": true, ".bmp": true, ".webp": true, ".tif": true, ".tiff": true,
}

// IsImageName reports whether name has an image extension LooseImages would list.
func IsImageName(name string) bool {
	return imageExts[strings.ToLower(filepath.Ext(name))]
}

// LooseImages lists image files directly in dir (sorted by name), for detecting covers beside an M4B or several candidates beside MP3/FLAC.
func LooseImages(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil, fmt.Errorf("cover: list %q: %w", dir, err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() && IsImageName(e.Name()) {
			out = append(out, e.Name())
		}
	}
	return out, nil
}

// Distinct drops byte-identical duplicates (keeping first occurrence), so several copies of one picture count as one cover.
func Distinct(images [][]byte) [][]byte {
	seen := make(map[[32]byte]bool, len(images))
	var out [][]byte
	for _, img := range images {
		sum := sha256.Sum256(img)
		if seen[sum] {
			continue
		}
		seen[sum] = true
		out = append(out, img)
	}
	return out
}
