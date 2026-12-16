package verify

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/znth-cx/zentag/core/lang"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
)

func init() {
	bin := os.Getenv("MEDIAINFO")
	if bin == "" {
		bin = "mediainfo"
	}
	Visibility = MediaInfoVisibility(mediainfo.New(bin))
}

// MediaInfoVisibility adapts core/mediainfo's field key table to the Visibility seam: every RULES-required field we wrote must be
// visible at its MediaInfo key with the exact value (RULES §4); the cover must show as General.Cover = "Yes" (MediaInfo ≥ 25.07,
// otherwise a warn) and written chapters as at least one Menu track. The CLI rewires it with the configured mediainfo path.
func MediaInfoVisibility(w *mediainfo.Wrapper) func(ctx context.Context, path string, want map[string]string) ([]Problem, error) {
	return func(ctx context.Context, path string, want map[string]string) ([]Problem, error) {
		format := formatForPath(path)
		if format == "" {
			return nil, fmt.Errorf("verify visibility: unknown format for %s", path)
		}
		rep, err := w.Visibility(ctx, path, format)
		if err != nil {
			return nil, err
		}
		var ps []Problem
		add := func(sev Severity, code, format string, args ...any) {
			ps = append(ps, Problem{Step: StepVisibility, Severity: sev, Code: code, Path: path, Detail: fmt.Sprintf(format, args...)})
		}
		for field, value := range want {
			switch field {
			case "cover":
				if !rep.CoverJudged {
					add(Warn, "cover_visibility_unjudged", "MediaInfo %s cannot report General.Cover (needs ≥ 25.07)", rep.Version)
				} else if !rep.Cover {
					add(Error, "tag_visibility", "cover not shown by MediaInfo (General.Cover != Yes)")
				}
				continue
			case "chapters":
				if n, _ := strconv.Atoi(value); n > 0 && rep.Menus == 0 {
					add(Error, "tag_visibility", "%d chapters written but MediaInfo shows no Menu track", n)
				}
				continue
			}
			row, ok := mediainfo.RequiredRow(format, field)
			if !ok {
				continue // only RULES-required fields are judged
			}
			seen, ok := rep.Location(row.Location)
			if !ok || !seen.Judged {
				continue
			}
			if !seen.Visible {
				add(Error, "tag_visibility", "%s (%s) not shown by MediaInfo at %s", field, row.Location, seen.Key)
				continue
			}
			got, exp := strings.TrimSpace(seen.Value), strings.TrimSpace(value)
			if field == metadata.FieldLanguage {
				// MediaInfo shows mdhd/TLAN as a 639-1 display code ("en"); compare canonical 639-3.
				g, _ := lang.FromMediaInfo(got)
				e, _ := lang.Normalize(exp)
				got, exp = g, e
			}
			if got != exp {
				add(Error, "tag_visibility_value", "%s (%s) shows %q in MediaInfo, wrote %q", field, row.Location, seen.Value, value)
			}
		}
		return ps, nil
	}
}

// formatForPath maps an output file to its field table format.
func formatForPath(path string) string {
	switch strings.ToLower(filepath.Ext(path)) {
	case ".m4b", ".m4a", ".mp4":
		return "M4B"
	case ".mp3":
		return "MP3"
	case ".flac":
		return "FLAC"
	}
	return ""
}
