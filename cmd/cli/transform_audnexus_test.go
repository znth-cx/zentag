package main

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/session"
	"github.com/znth-cx/zentag/core/sources/audnexus"
	"github.com/znth-cx/zentag/internal/config"
	"github.com/znth-cx/zentag/internal/logging"
)

// audnexusServer fakes api.audnex.us: /books/{asin} and /books/{asin}/chapters; it counts requests.
func audnexusServer(book, chapters string, calls *int) *fakeAudnexusHTTPClient {
	return &fakeAudnexusHTTPClient{do: func(req *http.Request) (*http.Response, error) {
		*calls++
		body, status := book, http.StatusOK
		if strings.HasSuffix(req.URL.Path, "/chapters") {
			body = chapters
			if body == "" {
				status = http.StatusNotFound
			}
		}
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}}, nil
	}}
}

const (
	testBookJSON = `{"asin":"B0TESTASIN","title":"Audnexus Title","language":"english","formatType":"unabridged",
		"isbn":"9780306406157","releaseDate":"2019-05-01T00:00:00.000Z",
		"summary":"<p>A tale.</p><p>Listen to more great titles at https://www.audible.com/ today!</p>"}`
	testChaptersJSON = `{"asin":"B0TESTASIN","isAccurate":true,"brandIntroDurationMs":2000,"brandOutroDurationMs":3000,
		"runtimeLengthMs":3605000,"chapters":[{"title":"Opening","startOffsetMs":0,"lengthMs":2000},
		{"title":"One","startOffsetMs":2000,"lengthMs":1800000},{"title":"Two","startOffsetMs":1802000,"lengthMs":1803000}]}`
)

func TestConfigureAudnexus_AppliesConfigAndFlags(t *testing.T) {
	setTestConfig(t)
	cfg.AudnexusCacheTTL = 90 * time.Minute
	cfg.RegionFallback = false
	shared := &audnexus.Cache{Dir: t.TempDir(), TTL: time.Hour}
	w := configureAudnexus(&audnexus.Wrapper{Cache: shared}, transformOptions{Refresh: true})
	assert.True(t, w.Refresh)
	assert.True(t, w.NoRegionFallback)
	assert.Equal(t, 90*time.Minute, w.Cache.TTL)
	assert.Equal(t, time.Hour, shared.TTL, "the shared cache value is copied, not mutated")

	cfg.RegionFallback = true
	w = configureAudnexus(&audnexus.Wrapper{}, transformOptions{})
	assert.False(t, w.NoRegionFallback)
	assert.False(t, w.Refresh)
	assert.Nil(t, w.Cache, "no cache stays no cache")
}

func TestLookupAudnexus_FillsAudnexusInfoAndDemotesISBN(t *testing.T) {
	logger = logging.New(false)
	var calls int
	w := &audnexus.Wrapper{BaseURL: "https://api.audnex.us", Client: audnexusServer(testBookJSON, testChaptersJSON, &calls)}
	hit, err := lookupAudnexus(context.Background(), w, "B0TESTASIN", "")
	require.NoError(t, err)
	m := hit.Meta
	assert.Empty(t, m.ISBN, "audnexus ISBN is never a merge candidate")
	require.NotNil(t, m.Audnexus)
	assert.Equal(t, "9780306406157", m.Audnexus.ISBN)
	assert.Equal(t, 2019, m.Audnexus.ReleaseYear)
	assert.Equal(t, int64(3605000), m.Audnexus.RuntimeMs)
	assert.Equal(t, int64(2000), m.Audnexus.BrandIntroMs)
	assert.True(t, m.Audnexus.ChaptersAccurate)
	assert.Len(t, m.Audnexus.Chapters, 3)
	assert.Equal(t, 3, m.AudnexusChapterCount)
	assert.Equal(t, "A tale.", m.Description, "HTML-free and ad-scrubbed")
	require.NotEmpty(t, hit.Removed, "the removed ad span is kept for the TUI diff")
	assert.Contains(t, adDiff(hit.Removed), "audible.com")
}

func TestFitAudnexusChapters(t *testing.T) {
	info := &metadata.AudnexusInfo{RuntimeMs: 3605000, BrandIntroMs: 2000, BrandOutroMs: 3000, Chapters: []metadata.Chapter{
		{Title: "Opening", End: 2 * time.Second},
		{Title: "One", Start: 2 * time.Second, End: 1802 * time.Second},
		{Title: "Two", Start: 1802 * time.Second, End: 3605 * time.Second},
	}}
	m4b := func(ms int64) *metadata.Metadata {
		return &metadata.Metadata{Audnexus: info, Tracks: []metadata.Track{{Container: "M4B", DurationMs: ms}}}
	}

	f, ok := fitAudnexusChapters(m4b(3_605_500))
	require.True(t, ok)
	assert.Equal(t, audnexus.FitFull, f.Fit)
	assert.Equal(t, 500*time.Millisecond, f.Delta)

	f, ok = fitAudnexusChapters(m4b(3_600_000)) // no brand intro/outro in the file
	require.True(t, ok)
	assert.Equal(t, audnexus.FitNoBrand, f.Fit)
	assert.Equal(t, time.Duration(0), f.Delta)
	assert.Equal(t, "One", f.Chapters[0].Title, "the brand-intro chapter shrinks to nothing and is dropped")

	f, _ = fitAudnexusChapters(m4b(1_000_000))
	assert.Equal(t, audnexus.FitNone, f.Fit)

	_, ok = fitAudnexusChapters(&metadata.Metadata{Audnexus: info, Tracks: []metadata.Track{{Codec: "MP3"}, {Codec: "MP3"}}})
	assert.False(t, ok, "multi-file items have no single chapter list")
	_, ok = fitAudnexusChapters(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B"}}})
	assert.False(t, ok)
}

func TestApplyAudnexusChaptersFlag(t *testing.T) {
	logger = logging.New(false)
	info := &metadata.AudnexusInfo{RuntimeMs: 60_000, Chapters: []metadata.Chapter{{Title: "A", End: 30 * time.Second}, {Title: "B", Start: 30 * time.Second, End: time.Minute}}}
	m := &metadata.Metadata{Audnexus: info, Tracks: []metadata.Track{{Container: "M4B", DurationMs: 60_500, Chapters: []metadata.Chapter{{Title: "Only", End: time.Minute}},
		NeroChapters: []metadata.Chapter{{Title: "Only"}}}}}
	assert.True(t, applyAudnexusChaptersFlag(context.Background(), m))
	assert.Len(t, m.Tracks[0].Chapters, 2)
	assert.Equal(t, metadata.ChapterSourceAudnexus, m.Tracks[0].ChapterSource)
	assert.Nil(t, m.Tracks[0].NeroChapters)

	far := &metadata.Metadata{Audnexus: info, Tracks: []metadata.Track{{Container: "M4B", DurationMs: 90_000}}}
	assert.False(t, applyAudnexusChaptersFlag(context.Background(), far), "only within max(2 s, 0.1 %)")
	assert.Nil(t, far.Tracks[0].Chapters)
}

func TestTransform_OfflineNeverCallsAudnexus(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	cfg.Offline = true
	filePath, _ := transformM4BFixture(t)
	setTransformFlag(t, "asin", "B0TESTASIN")
	var calls int
	swapAudnexusWrapper(t, &audnexus.Wrapper{BaseURL: "https://api.audnex.us", Client: audnexusServer(testBookJSON, "", &calls)})
	setTransformFlag(t, "dry-run", "true")

	out, err := runTransformCmd(t, "", filePath)
	require.NoError(t, err)
	assert.Zero(t, calls, "ZENTAG_OFFLINE / offline: no network")
	assert.Contains(t, out, "Test Book", "file metadata only")
}

func TestTransform_YesMergesAudnexusRecommended(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	t.Setenv(config.OfflineEnv, "") // the shared test config sets it; this test needs the (fake) lookup
	fakeFreeBytes(t, 1<<40, nil)
	filePath, _ := transformM4BFixture(t)
	stubPreflight(t, func(p string) normaliseNote { return normaliseNote{File: p} })
	setTransformFlag(t, "asin", "B0TESTASIN")
	var calls int
	swapAudnexusWrapper(t, &audnexus.Wrapper{BaseURL: "https://api.audnex.us", Client: audnexusServer(testBookJSON, testChaptersJSON, &calls)})
	setTransformFlag(t, "yes", "true")

	out, err := runTransformCmd(t, "", filePath) // the Title conflict is resolved to the recommended value without stdin
	require.NoError(t, err)
	assert.Contains(t, out, "Audnexus Title")
	assert.Positive(t, calls)
}

func TestTransform_StaleSessionRegathersAndStagingIsCleaned(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	fakeFreeBytes(t, 1<<40, nil)
	filePath, _ := transformM4BFixture(t)
	stubPreflight(t, func(p string) normaliseNote { return normaliseNote{File: p} })
	ctx := context.Background()

	sess := expectedM4BMeta()
	sess.Title = "Resumed Book"
	sess.Tracks[0].Path = filePath
	require.NoError(t, session.Save(ctx, cfg.SessionDir, filePath, sess))
	stale := filepath.Join(cfg.OutputDir, stagingPrefix+"killed")
	require.NoError(t, os.MkdirAll(filepath.Join(stale, "Half Written"), 0o755))
	require.NoError(t, session.SetStaging(ctx, cfg.SessionDir, filePath, sess, stale))

	// the source changes after the session was saved: it is stale
	later := time.Now().Add(time.Hour)
	require.NoError(t, os.Chtimes(filePath, later, later))
	setTransformFlag(t, "yes", "true")

	out, err := runTransformCmd(t, "", filePath)
	require.NoError(t, err)
	assert.NoDirExists(t, stale, "the killed run's staging dir is removed")
	assert.Contains(t, out, "Test Book", "stale session ignored, item gathered again")
	assert.NotContains(t, out, "Resumed Book")
}

func TestTransform_FreshSessionResumesWithYes(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	fakeFreeBytes(t, 1<<40, nil)
	filePath, _ := transformM4BFixture(t)
	stubPreflight(t, func(p string) normaliseNote { return normaliseNote{File: p} })
	sess := expectedM4BMeta()
	sess.Title = "resumed book" // a user's deliberate lower case survives: suggestions apply to fresh gathers only
	sess.Tracks[0].Path = filePath
	sess.CoverImage, sess.CoverMIME = pngBytes(t, 10, 10), "image/png"
	sess.ISBN = "9780765326355"
	require.NoError(t, session.Save(context.Background(), cfg.SessionDir, filePath, sess))
	setTransformFlag(t, "yes", "true")
	setTransformFlag(t, "json", "true")

	out, err := runTransformCmd(t, "", filePath)
	require.NoError(t, err, out)
	assert.Contains(t, out, `"value": "resumed book"`)
}

func TestLoadCover_OfflineRefusesURLs(t *testing.T) {
	setTestConfig(t)
	cfg.Offline = true
	_, _, err := loadCover(context.Background(), "HTTPS://example.invalid/c.jpg")
	require.ErrorIs(t, err, errOfflineURL)
	p := filepath.Join(t.TempDir(), "c.png")
	require.NoError(t, os.WriteFile(p, pngBytes(t, 4, 4), 0o644))
	img, mime, err := loadCover(context.Background(), p)
	require.NoError(t, err, "local files still load")
	assert.Equal(t, "image/png", mime)
	assert.NotEmpty(t, img)
}
