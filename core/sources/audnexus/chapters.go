package audnexus

import (
	"encoding/json"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/znth-cx/zentag/core/metadata"
)

// Chapter is one audnexus chapter, in milliseconds from the start of the retail audio.
type Chapter struct {
	Title         string
	StartOffsetMs int64
	LengthMs      int64
}

// Start is the chapter start as a duration.
func (c Chapter) Start() time.Duration { return time.Duration(c.StartOffsetMs) * time.Millisecond }

// End is Start + LengthMs.
func (c Chapter) End() time.Duration {
	return time.Duration(c.StartOffsetMs+c.LengthMs) * time.Millisecond
}

// Chapters is the full /books/{ASIN}/chapters answer: timings plus the Audible brand
// intro/outro ("This is Audible") that some rips cut off.
type Chapters struct {
	ASIN                 string
	Region               string
	Accurate             bool // audnexus's isAccurate
	BrandIntroDurationMs int64
	BrandOutroDurationMs int64
	RuntimeLengthMs      int64
	Chapters             []Chapter
}

// Runtime is runtimeLengthMs as a duration.
func (c *Chapters) Runtime() time.Duration { return ms(c.RuntimeLengthMs) }

// BrandIntro is brandIntroDurationMs as a duration.
func (c *Chapters) BrandIntro() time.Duration { return ms(c.BrandIntroDurationMs) }

// BrandOutro is brandOutroDurationMs as a duration.
func (c *Chapters) BrandOutro() time.Duration { return ms(c.BrandOutroDurationMs) }

func ms(v int64) time.Duration { return time.Duration(v) * time.Millisecond }

// chapterResponse mirrors the openapi Chapter schema; numbers are JSON "number", so floats.
type chapterResponse struct {
	ASIN                 string  `json:"asin"`
	Region               string  `json:"region"`
	IsAccurate           bool    `json:"isAccurate"`
	BrandIntroDurationMs float64 `json:"brandIntroDurationMs"`
	BrandOutroDurationMs float64 `json:"brandOutroDurationMs"`
	RuntimeLengthMs      float64 `json:"runtimeLengthMs"`
	Chapters             []struct {
		Title         string  `json:"title"`
		StartOffsetMs float64 `json:"startOffsetMs"`
		LengthMs      float64 `json:"lengthMs"`
	} `json:"chapters"`
}

// parseChapters decodes a /chapters body; region fills in when the body omits it.
func parseChapters(body []byte, region string) (*Chapters, error) {
	var r chapterResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return nil, fmt.Errorf("decoding chapters response: %w", err)
	}
	c := &Chapters{
		ASIN:                 r.ASIN,
		Region:               r.Region,
		Accurate:             r.IsAccurate,
		BrandIntroDurationMs: roundMs(r.BrandIntroDurationMs),
		BrandOutroDurationMs: roundMs(r.BrandOutroDurationMs),
		RuntimeLengthMs:      roundMs(r.RuntimeLengthMs),
	}
	if c.Region == "" {
		c.Region = region
	}
	for _, ch := range r.Chapters {
		c.Chapters = append(c.Chapters, Chapter{
			Title:         strings.TrimSpace(ch.Title),
			StartOffsetMs: roundMs(ch.StartOffsetMs),
			LengthMs:      roundMs(ch.LengthMs),
		})
	}
	return c, nil
}

func roundMs(v float64) int64 {
	if v < 0 || math.IsNaN(v) || math.IsInf(v, 0) {
		return 0
	}
	return int64(math.Round(v))
}

// Fit says which audnexus runtime variant a file's duration matches.
type Fit int

const (
	FitNone    Fit = iota // no variant is within tolerance
	FitFull               // file has the whole retail audio
	FitNoIntro            // file lacks the brand intro
	FitNoOutro            // file lacks the brand outro
	FitNoBrand            // file lacks both
)

func (f Fit) String() string {
	switch f {
	case FitFull:
		return "full"
	case FitNoIntro:
		return "no-intro"
	case FitNoOutro:
		return "no-outro"
	case FitNoBrand:
		return "no-brand"
	default:
		return "none"
	}
}

// minFitTolerance and fitToleranceRatio give a tolerance of max(2 s, 0.1 %).
const (
	minFitTolerance   = 2 * time.Second
	fitToleranceRatio = 0.001
)

// Tolerance is the allowed |file − runtime| for a runtime, max(2 s, 0.1 %).
func Tolerance(runtime time.Duration) time.Duration {
	t := time.Duration(float64(runtime) * fitToleranceRatio)
	if t < minFitTolerance {
		return minFitTolerance
	}
	return t
}

// fitCandidate is one runtime variant Fit tries.
type fitCandidate struct {
	fit Fit
	d   time.Duration
}

// Fit compares a file's duration with runtimeLengthMs, then with the brand intro and/or outro
// removed, and returns the closest variant within tolerance. Without chapters or a runtime it is FitNone.
func (c *Chapters) Fit(fileDuration time.Duration) Fit {
	if c == nil || len(c.Chapters) == 0 || c.RuntimeLengthMs <= 0 || fileDuration <= 0 {
		return FitNone
	}
	rt, in, out := c.Runtime(), c.BrandIntro(), c.BrandOutro()
	candidates := []fitCandidate{{FitFull, rt}}
	if in > 0 {
		candidates = append(candidates, fitCandidate{FitNoIntro, rt - in})
	}
	if out > 0 {
		candidates = append(candidates, fitCandidate{FitNoOutro, rt - out})
	}
	if in > 0 && out > 0 {
		candidates = append(candidates, fitCandidate{FitNoBrand, rt - in - out})
	}
	best, bestDiff := FitNone, time.Duration(math.MaxInt64)
	for _, cand := range candidates {
		diff := fileDuration - cand.d
		if diff < 0 {
			diff = -diff
		}
		if diff <= Tolerance(cand.d) && diff < bestDiff {
			best, bestDiff = cand.fit, diff
		}
	}
	return best
}

// Metadata maps the chapters to metadata.Chapter (Start, End) for the full retail audio.
func (c *Chapters) Metadata() []metadata.Chapter {
	return c.For(FitFull)
}

// For maps the chapters onto a file matching fit: FitNoIntro shifts every chapter back by the
// brand intro (the first chapter shrinks), FitNoOutro trims the end by the outro. Chapters that
// end up empty are dropped. FitNone is treated as FitFull.
func (c *Chapters) For(fit Fit) []metadata.Chapter {
	if c == nil || len(c.Chapters) == 0 {
		return nil
	}
	var shift, limit time.Duration
	if fit == FitNoIntro || fit == FitNoBrand {
		shift = c.BrandIntro()
	}
	limit = time.Duration(math.MaxInt64)
	if c.RuntimeLengthMs > 0 {
		limit = c.Runtime() - shift
		if fit == FitNoOutro || fit == FitNoBrand {
			limit -= c.BrandOutro()
		}
	}
	out := make([]metadata.Chapter, 0, len(c.Chapters))
	for _, ch := range c.Chapters {
		start := max(ch.Start()-shift, 0)
		end := min(ch.End()-shift, limit)
		if end <= start {
			continue
		}
		out = append(out, metadata.Chapter{Title: ch.Title, Start: start, End: end})
	}
	return out
}
