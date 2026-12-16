package audnexus

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/metadata"
)

const chapterListJSON = `{
  "asin": "B08G9PRS1K",
  "brandIntroDurationMs": 2043,
  "brandOutroDurationMs": 5061,
  "isAccurate": true,
  "region": "us",
  "runtimeLengthMs": 3000,
  "runtimeLengthSec": 3,
  "chapters": [
    {"title": " Chapter 1 ", "lengthMs": 1000, "startOffsetMs": 0, "startOffsetSec": 0},
    {"title": "Chapter 2", "lengthMs": 2000.4, "startOffsetMs": 1000, "startOffsetSec": 1}
  ]
}`

func TestParseChapters(t *testing.T) {
	c, err := parseChapters([]byte(chapterListJSON), "uk")
	require.NoError(t, err)
	assert.Equal(t, &Chapters{
		ASIN:                 "B08G9PRS1K",
		Region:               "us",
		Accurate:             true,
		BrandIntroDurationMs: 2043,
		BrandOutroDurationMs: 5061,
		RuntimeLengthMs:      3000,
		Chapters: []Chapter{
			{Title: "Chapter 1", StartOffsetMs: 0, LengthMs: 1000},
			{Title: "Chapter 2", StartOffsetMs: 1000, LengthMs: 2000},
		},
	}, c)
	assert.Equal(t, 2043*time.Millisecond, c.BrandIntro())
	assert.Equal(t, 5061*time.Millisecond, c.BrandOutro())
	assert.Equal(t, 3*time.Second, c.Runtime())
}

func TestParseChapters_RegionDefaultsToRequested(t *testing.T) {
	c, err := parseChapters([]byte(`{"chapters":[]}`), "de")
	require.NoError(t, err)
	assert.Equal(t, "de", c.Region)
	assert.False(t, c.Accurate)
}

func TestParseChapters_Malformed(t *testing.T) {
	_, err := parseChapters([]byte(`{"chapters":`), "us")
	assert.Error(t, err)
}

// bookChapters: 10-minute book with a 2 s brand intro and 5 s brand outro inside its first/last chapters.
func bookChapters() *Chapters {
	return &Chapters{
		BrandIntroDurationMs: 2000,
		BrandOutroDurationMs: 5000,
		RuntimeLengthMs:      600_000,
		Chapters: []Chapter{
			{Title: "Opening Credits", StartOffsetMs: 0, LengthMs: 30_000},
			{Title: "Chapter 1", StartOffsetMs: 30_000, LengthMs: 540_000},
			{Title: "End Credits", StartOffsetMs: 570_000, LengthMs: 30_000},
		},
	}
}

func TestTolerance(t *testing.T) {
	assert.Equal(t, 2*time.Second, Tolerance(10*time.Minute), "short books use the 2 s floor")
	assert.Equal(t, 36*time.Second, Tolerance(10*time.Hour), "0.1% of 10 h")
}

func TestChaptersFit(t *testing.T) {
	c := bookChapters()
	tests := []struct {
		name string
		file time.Duration
		want Fit
	}{
		{"exact", 600 * time.Second, FitFull},
		{"within 2 s", 601900 * time.Millisecond, FitFull},
		{"intro cut", 598 * time.Second, FitNoIntro},
		{"outro cut", 595 * time.Second, FitNoOutro},
		{"both cut", 593 * time.Second, FitNoBrand},
		{"too short", 580 * time.Second, FitNone},
		{"too long", 603 * time.Second, FitNone},
		{"zero duration", 0, FitNone},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, c.Fit(tt.file), "got %s", c.Fit(tt.file))
		})
	}
}

func TestChaptersFit_NoBrandDurations(t *testing.T) {
	c := bookChapters()
	c.BrandIntroDurationMs, c.BrandOutroDurationMs = 0, 0
	assert.Equal(t, FitFull, c.Fit(600*time.Second))
	assert.Equal(t, FitNone, c.Fit(595*time.Second))
}

func TestChaptersFit_NilOrEmpty(t *testing.T) {
	var c *Chapters
	assert.Equal(t, FitNone, c.Fit(time.Hour))
	assert.Equal(t, FitNone, (&Chapters{RuntimeLengthMs: 1000}).Fit(time.Second))
	assert.Nil(t, c.Metadata())
}

func TestChaptersFor(t *testing.T) {
	c := bookChapters()
	tests := []struct {
		fit  Fit
		want []metadata.Chapter
	}{
		{FitFull, []metadata.Chapter{
			{Title: "Opening Credits", Start: 0, End: 30 * time.Second},
			{Title: "Chapter 1", Start: 30 * time.Second, End: 570 * time.Second},
			{Title: "End Credits", Start: 570 * time.Second, End: 600 * time.Second},
		}},
		{FitNoIntro, []metadata.Chapter{
			{Title: "Opening Credits", Start: 0, End: 28 * time.Second},
			{Title: "Chapter 1", Start: 28 * time.Second, End: 568 * time.Second},
			{Title: "End Credits", Start: 568 * time.Second, End: 598 * time.Second},
		}},
		{FitNoOutro, []metadata.Chapter{
			{Title: "Opening Credits", Start: 0, End: 30 * time.Second},
			{Title: "Chapter 1", Start: 30 * time.Second, End: 570 * time.Second},
			{Title: "End Credits", Start: 570 * time.Second, End: 595 * time.Second},
		}},
		{FitNoBrand, []metadata.Chapter{
			{Title: "Opening Credits", Start: 0, End: 28 * time.Second},
			{Title: "Chapter 1", Start: 28 * time.Second, End: 568 * time.Second},
			{Title: "End Credits", Start: 568 * time.Second, End: 593 * time.Second},
		}},
	}
	for _, tt := range tests {
		t.Run(tt.fit.String(), func(t *testing.T) {
			assert.Equal(t, tt.want, c.For(tt.fit))
		})
	}
	assert.Equal(t, c.For(FitFull), c.For(FitNone))
	assert.Equal(t, c.For(FitFull), c.Metadata())
}

func TestChaptersFor_DropsChaptersInsideTheCut(t *testing.T) {
	c := &Chapters{
		BrandIntroDurationMs: 2000,
		RuntimeLengthMs:      10_000,
		Chapters: []Chapter{
			{Title: "Audible Logo", StartOffsetMs: 0, LengthMs: 2000},
			{Title: "Chapter 1", StartOffsetMs: 2000, LengthMs: 8000},
		},
	}
	assert.Equal(t, []metadata.Chapter{{Title: "Chapter 1", Start: 0, End: 8 * time.Second}}, c.For(FitNoIntro))
}

func TestGather_SetsAudnexusChapterCount(t *testing.T) {
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: &fakeHTTPClient{
		do: func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.String(), "/chapters") {
				return jsonResponse(http.StatusOK, chapterListJSON), nil
			}
			return jsonResponse(http.StatusOK, minimalBookJSON), nil
		},
	}}

	got, err := Gather(context.Background(), w, "B08G9PRS1K", "")
	require.NoError(t, err)
	assert.Equal(t, 2, got.AudnexusChapterCount)
}

func TestLookup_ChaptersNotFoundLeavesNil(t *testing.T) {
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: &fakeHTTPClient{
		do: func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.String(), "/chapters") {
				return jsonResponse(http.StatusNotFound, `{"error":{"code":"NOT_FOUND"}}`), nil
			}
			return jsonResponse(http.StatusOK, minimalBookJSON), nil
		},
	}}

	r, err := Lookup(context.Background(), w, "B08G9PRS1K", "")
	require.NoError(t, err)
	assert.Nil(t, r.Chapters)
	assert.Equal(t, 0, r.Metadata.AudnexusChapterCount)
}

func TestLookup_ChapterFailureIsNotFatal(t *testing.T) {
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: &fakeHTTPClient{
		do: func(req *http.Request) (*http.Response, error) {
			if strings.Contains(req.URL.String(), "/chapters") {
				return jsonResponse(http.StatusInternalServerError, ""), nil
			}
			return jsonResponse(http.StatusOK, minimalBookJSON), nil
		},
	}}

	r, err := Lookup(context.Background(), w, "B08G9PRS1K", "")
	require.NoError(t, err)
	assert.Nil(t, r.Chapters)
}
