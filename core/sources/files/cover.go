package files

import (
	"bytes"
	"context"
	"image"
	_ "image/jpeg" // register JPEG decoder for image.DecodeConfig
	_ "image/png"  // register PNG decoder for image.DecodeConfig
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/metadata"
)

var looseCoverNames = []string{"cover.jpg", "cover.jpeg", "cover.png"}

// findLooseCover looks for cover.jpg/jpeg/png (case-insensitive) in dir per RULES.md §8, returning nil if not found.
func findLooseCover(dir string) []byte {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		name := strings.ToLower(e.Name())
		for _, candidate := range looseCoverNames {
			if name == candidate {
				data, err := os.ReadFile(filepath.Join(dir, e.Name()))
				if err != nil {
					return nil
				}
				return data
			}
		}
	}
	return nil
}

// coverPixelCount returns width*height, or 0 if undecidable.
func coverPixelCount(data []byte) int {
	cfg, _, err := image.DecodeConfig(bytes.NewReader(data))
	if err != nil {
		return 0
	}
	return cfg.Width * cfg.Height
}

// selectItemCover sets meta's cover: the embedded image of the first file (TagLib: covr, APIC, PICTURE; ffmpeg when TagLib could not
// read the file) against a loose cover.jpg/jpeg/png in the item root, keeping the larger; embedded wins ties. For a single-file M4B the
// loose fallback is what transform embeds.
func selectItemCover(ctx context.Context, fw *ffmpeg.Wrapper, meta *metadata.Metadata, layout *Layout, first fileFacts) error {
	var embedded []byte
	var embeddedMIME string
	switch {
	case first.tags != nil:
		if len(first.tags.Covers) > 0 {
			embedded, embeddedMIME = first.tags.Covers[0].Data, first.tags.Covers[0].MIME
		}
	case fw != nil:
		img, mime, err := fw.ReadCover(ctx, first.mf.Path)
		if err != nil {
			return err
		}
		embedded, embeddedMIME = img, mime
	}

	loose := findLooseCover(layout.Root)
	switch {
	case loose == nil:
		meta.CoverImage, meta.CoverMIME = embedded, embeddedMIME
	case embedded == nil || coverPixelCount(loose) > coverPixelCount(embedded):
		meta.CoverImage, meta.CoverMIME = loose, http.DetectContentType(loose)
	default:
		meta.CoverImage, meta.CoverMIME = embedded, embeddedMIME
	}
	return nil
}
