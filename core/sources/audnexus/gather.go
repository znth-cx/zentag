package audnexus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"math"
	"strings"
	"time"

	"github.com/znth-cx/zentag/core/adscrub"
	"github.com/znth-cx/zentag/core/cover"
	"github.com/znth-cx/zentag/core/metadata"
)

// Result is everything one lookup learned. Metadata is what Gather returns; the other fields
// feed checks and the TUI and have no Metadata field.
type Result struct {
	Metadata *metadata.Metadata
	// Region is the region that answered, which differs from the requested one after a fallback.
	Region string
	// ReleaseDate is the audiobook release date; zero when audnexus had none.
	ReleaseDate time.Time
	// RuntimeLengthMin is the book endpoint's runtime; Chapters.RuntimeLengthMs is the precise one.
	RuntimeLengthMin int
	FormatType       string // "unabridged", "abridged", ...
	LiteratureType   string // "fiction" / "nonfiction"
	// ISBN is audnexus's isbn; it may be the print edition's, so treat it as a suggestion.
	ISBN string
	// DescriptionHTML is the raw summary; DescriptionPlain is it without HTML, before ad scrubbing.
	// Metadata.Description is DescriptionPlain minus DescriptionRemoved (offsets into DescriptionPlain).
	DescriptionHTML    string
	DescriptionPlain   string
	DescriptionRemoved []adscrub.Span
	// Chapters is nil when audnexus has no chapter data or the chapter lookup failed.
	Chapters *Chapters
}

// ReleaseYear is ReleaseDate's year, 0 when unknown.
func (r *Result) ReleaseYear() int {
	if r == nil || r.ReleaseDate.IsZero() {
		return 0
	}
	return r.ReleaseDate.Year()
}

// YearMismatch reports a file year that differs from the audnexus release year (rule `year`, W).
// Unknown on either side is not a mismatch.
func (r *Result) YearMismatch(fileYear int) bool {
	y := r.ReleaseYear()
	return y != 0 && fileYear != 0 && y != fileYear
}

// FetchBookJSON fetches raw /books/{ASIN} body undecoded, for previewing before a full Gather.
// It uses the same region fallback and cache as Gather.
func FetchBookJSON(ctx context.Context, w *Wrapper, asin, region string) ([]byte, error) {
	body, _, err := w.fetchBook(ctx, strings.TrimSpace(asin), region)
	if err != nil {
		return nil, fmt.Errorf("audnexus fetch %s: %w", asin, err)
	}
	return body, nil
}

// Gather looks up asin via audnexus API, maps result to metadata.Metadata.
// region: audnexus region code, empty defaults to us; other regions are tried on 404.
func Gather(ctx context.Context, w *Wrapper, asin, region string) (*metadata.Metadata, error) {
	r, err := Lookup(ctx, w, asin, region)
	if err != nil {
		return nil, err
	}
	return r.Metadata, nil
}

// Lookup is Gather plus the audnexus-only facts (chapters with timing, runtime, brand
// intro/outro, release date, format/literature type, removed description spans).
// Cover and chapter failures are logged and leave those parts empty; only the book lookup can fail.
func Lookup(ctx context.Context, w *Wrapper, asin, region string) (*Result, error) {
	asin = strings.TrimSpace(asin)
	slog.DebugContext(ctx, "audnexus gather starting", "asin", asin, "region", region)

	body, foundIn, err := w.fetchBook(ctx, asin, region)
	if err != nil {
		return nil, fmt.Errorf("audnexus gather %s: %w", asin, err)
	}

	var b book
	if err := json.Unmarshal(body, &b); err != nil {
		return nil, fmt.Errorf("audnexus gather %s: decoding response: %w", asin, err)
	}

	m := b.toMetadata(ctx)
	plain, _, removed := b.description()
	if len(removed) > 0 {
		slog.DebugContext(ctx, "audnexus: removed ad text from description", "asin", asin, "spans", len(removed))
	}
	res := &Result{
		Metadata:           m,
		Region:             foundIn,
		RuntimeLengthMin:   int(math.Round(b.RuntimeLengthMin)),
		FormatType:         b.FormatType,
		LiteratureType:     b.LiteratureType,
		ISBN:               b.ISBN,
		DescriptionHTML:    b.Summary,
		DescriptionPlain:   plain,
		DescriptionRemoved: removed,
	}
	if t, ok := b.releaseDate(); ok {
		res.ReleaseDate = t
	}

	if b.Image != "" {
		data, mime, err := fetchCover(ctx, w.Client, b.Image)
		if err != nil {
			slog.WarnContext(ctx, "audnexus: cover fetch failed", "asin", asin, "url", b.Image, "error", err)
		} else if info, err := cover.Inspect(data); err != nil || (info.Format != "jpeg" && info.Format != "png") {
			// garbage bytes (HTML error page etc.) fail here; size is handled later by the writer's downscale
			slog.WarnContext(ctx, "audnexus: cover invalid, skipping", "asin", asin, "url", b.Image, "format", info.Format, "error", err)
		} else {
			m.CoverImage = data
			m.CoverMIME = mime
		}
	}

	// chapters come from the region that had the book; another region's timings may differ
	if chBody, err := w.fetchChapters(ctx, asin, foundIn); err != nil {
		slog.WarnContext(ctx, "audnexus: chapter lookup failed, continuing without it", "asin", asin, "region", foundIn, "error", err)
	} else if chBody != nil {
		ch, err := parseChapters(chBody, foundIn)
		if err != nil {
			slog.WarnContext(ctx, "audnexus: chapter data unreadable, continuing without it", "asin", asin, "region", foundIn, "error", err)
		} else {
			res.Chapters = ch
			m.AudnexusChapterCount = len(ch.Chapters)
		}
	}

	slog.DebugContext(ctx, "audnexus gather succeeded", "asin", asin, "region", foundIn)
	return res, nil
}
