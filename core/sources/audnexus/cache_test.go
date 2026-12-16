package audnexus

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// fakeClock pins the cache clock; advance moves it.
func fakeClock(t *testing.T) func(time.Duration) {
	t.Helper()
	cur := time.Date(2026, 11, 26, 12, 0, 0, 0, time.UTC)
	old := now
	now = func() time.Time { return cur }
	t.Cleanup(func() { now = old })
	return func(d time.Duration) { cur = cur.Add(d) }
}

// countingClient answers /books with minimalBookJSON and /chapters with chapterListJSON.
type countingClient struct{ books, chapters int }

func (c *countingClient) Do(req *http.Request) (*http.Response, error) {
	if filepath.Base(req.URL.Path) == "chapters" {
		c.chapters++
		return jsonResponse(http.StatusOK, chapterListJSON), nil
	}
	c.books++
	return jsonResponse(http.StatusOK, minimalBookJSON), nil
}

func TestDefaultCache_UsesUserCacheDir(t *testing.T) {
	dir := t.TempDir()
	old := userCacheDir
	userCacheDir = func() (string, error) { return dir, nil }
	t.Cleanup(func() { userCacheDir = old })

	c, err := DefaultCache()
	require.NoError(t, err)
	assert.Equal(t, filepath.Join(dir, "zentag", "audnexus"), c.Dir)
	assert.Equal(t, 24*time.Hour, c.TTL)

	w := New("")
	require.NotNil(t, w.Cache)
	assert.Equal(t, c.Dir, w.Cache.Dir)
	assert.Equal(t, defaultRetryBackoff, w.RetryBackoff)
}

func TestNew_NoUserCacheDirDisablesCache(t *testing.T) {
	old := userCacheDir
	userCacheDir = func() (string, error) { return "", errors.New("no home") }
	t.Cleanup(func() { userCacheDir = old })

	assert.Nil(t, New("").Cache)
}

func TestCache_HitWithinTTL(t *testing.T) {
	advance := fakeClock(t)
	client := &countingClient{}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client, Cache: &Cache{Dir: t.TempDir()}}

	_, err := Lookup(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	advance(23 * time.Hour)
	r, err := Lookup(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)

	assert.Equal(t, 1, client.books)
	assert.Equal(t, 1, client.chapters)
	assert.Equal(t, "Project Hail Mary", r.Metadata.Title)
	require.NotNil(t, r.Chapters)
	assert.Len(t, r.Chapters.Chapters, 2)
}

func TestCache_ExpiresAfterTTL(t *testing.T) {
	advance := fakeClock(t)
	client := &countingClient{}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client, Cache: &Cache{Dir: t.TempDir()}}

	_, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	advance(24*time.Hour + time.Second)
	_, err = Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)

	assert.Equal(t, 2, client.books)
}

func TestCache_CustomTTL(t *testing.T) {
	advance := fakeClock(t)
	client := &countingClient{}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client, Cache: &Cache{Dir: t.TempDir(), TTL: time.Hour}}

	_, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	advance(2 * time.Hour)
	_, err = Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)

	assert.Equal(t, 2, client.books)
}

func TestCache_RefreshBypassesAndRewrites(t *testing.T) {
	fakeClock(t)
	client := &countingClient{}
	cache := &Cache{Dir: t.TempDir()}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client, Cache: cache}

	_, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	w.Refresh = true
	_, err = Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	assert.Equal(t, 2, client.books, "--refresh refetches")

	w.Refresh = false
	_, err = Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	assert.Equal(t, 2, client.books, "the refreshed entry is cached again")
}

func TestCache_KeyedByASINAndRegion(t *testing.T) {
	fakeClock(t)
	client := &countingClient{}
	dir := t.TempDir()
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client, Cache: &Cache{Dir: dir}}

	for _, q := range []struct{ asin, region string }{{"B08G9PRS1K", "us"}, {"B08G9PRS1K", "uk"}, {"B000000001", "us"}, {"b08g9prs1k", "US"}} {
		_, err := Gather(context.Background(), w, q.asin, q.region)
		require.NoError(t, err)
	}
	assert.Equal(t, 3, client.books, "ASIN and region case do not split the key")
	for _, name := range []string{"B08G9PRS1K_us_book.json", "B08G9PRS1K_uk_book.json", "B000000001_us_book.json", "B08G9PRS1K_us_chapters.json"} {
		assert.FileExists(t, filepath.Join(dir, name))
	}
}

func TestCache_NotFoundIsCached(t *testing.T) {
	fakeClock(t)
	seq := &statusSequence{statuses: []int{404}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq, Cache: &Cache{Dir: t.TempDir()}, NoRegionFallback: true}

	for range 2 {
		_, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
		require.ErrorIs(t, err, ErrNotFound)
	}
	assert.Len(t, seq.regions, 1)
}

func TestCache_ErrorsAreNotCached(t *testing.T) {
	fakeClock(t)
	noSleep(t)
	seq := &statusSequence{statuses: []int{500, 500, 200}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq, Cache: &Cache{Dir: t.TempDir()}}

	_, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.ErrorIs(t, err, ErrUpstream)
	_, err = Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
}

func TestCache_CorruptEntryIsAMiss(t *testing.T) {
	fakeClock(t)
	dir := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(dir, "B08G9PRS1K_us_book.json"), []byte("{garbage"), 0o644))
	client := &countingClient{}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client, Cache: &Cache{Dir: dir}}

	_, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	assert.Equal(t, 1, client.books)
}

func TestCache_UnsafeKeysAreSanitised(t *testing.T) {
	c := &Cache{Dir: t.TempDir()}
	assert.Equal(t, filepath.Join(c.Dir, "ETCPASSWD_us_book.json"), c.path(kindBook, "../../etc/passwd", "us"))
	assert.Equal(t, "", c.path(kindBook, "../", "us"), "nothing left: no caching")
	var nilCache *Cache
	assert.Equal(t, "", nilCache.path(kindBook, "B08G9PRS1K", "us"))
	assert.NoError(t, nilCache.put(kindBook, "B08G9PRS1K", "us", 200, []byte(`{}`)))
}

func TestCache_Clear(t *testing.T) {
	fakeClock(t)
	c := &Cache{Dir: filepath.Join(t.TempDir(), "audnexus")}
	require.NoError(t, c.put(kindBook, "B08G9PRS1K", "us", 200, []byte(`{}`)))
	require.NoError(t, c.Clear())
	assert.NoDirExists(t, c.Dir)
	assert.NoError(t, c.Clear(), "clearing an absent dir is fine")
}
