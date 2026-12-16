package audnexus

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// recordedClient serves testdata/<ASIN>_<region>_{book,chapters}.json, recorded from
// api.audnex.us, and answers anything else with the real 404 body. Covers 404.
type recordedClient struct {
	t     *testing.T
	mu    sync.Mutex
	calls []string // "<path>?region=<r>"
}

func (c *recordedClient) Do(req *http.Request) (*http.Response, error) {
	c.mu.Lock()
	c.calls = append(c.calls, req.URL.Path+"?region="+req.URL.Query().Get("region"))
	c.mu.Unlock()

	parts := strings.Split(strings.Trim(req.URL.Path, "/"), "/")
	if len(parts) < 2 || parts[0] != "books" {
		return respond(http.StatusNotFound, ""), nil // cover URLs and anything else
	}
	kind := kindBook
	if len(parts) == 3 && parts[2] == "chapters" {
		kind = kindChapters
	}
	name := fmt.Sprintf("%s_%s_%s.json", parts[1], req.URL.Query().Get("region"), kind)
	data, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		notFound, rerr := os.ReadFile(filepath.Join("testdata", "B0FR5DVQJP_us_404.json"))
		require.NoError(c.t, rerr)
		return respond(http.StatusNotFound, string(notFound)), nil
	}
	return respond(http.StatusOK, string(data)), nil
}

func (c *recordedClient) bookCalls() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []string
	for _, call := range c.calls {
		if strings.HasPrefix(call, "/books/") && !strings.Contains(call, "/chapters") {
			out = append(out, call)
		}
	}
	return out
}

func respond(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body))}
}

func TestLookup_RecordedProjectHailMary(t *testing.T) {
	client := &recordedClient{t: t}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client}

	r, err := Lookup(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	m := r.Metadata

	assert.Equal(t, "us", r.Region)
	assert.Equal(t, "Project Hail Mary", m.Title)
	assert.Equal(t, []string{"Andy Weir"}, m.Author)
	assert.Equal(t, []string{"Ray Porter"}, m.Narrator)
	assert.Equal(t, "eng", m.Language)
	assert.Equal(t, 2021, m.Year)
	assert.Equal(t, 2021, r.ReleaseYear())
	assert.Equal(t, "", m.Edition)
	assert.Equal(t, "fiction", r.LiteratureType)
	assert.Equal(t, "unabridged", r.FormatType)
	assert.Equal(t, 970, r.RuntimeLengthMin)
	assert.Equal(t, "9781603935470", r.ISBN)

	// HTML gone, film tie-in removed, plot kept
	assert.NotContains(t, m.Description, "<")
	assert.NotContains(t, m.Description, "motion picture")
	assert.Contains(t, m.Description, "Ryland Grace is the sole survivor")
	assert.Contains(t, r.DescriptionPlain, "Now a major motion picture")
	require.NotEmpty(t, r.DescriptionRemoved)
	for _, s := range r.DescriptionRemoved {
		assert.Equal(t, s.Text, r.DescriptionPlain[s.Start:s.End])
	}

	require.NotNil(t, r.Chapters)
	ch := r.Chapters
	assert.True(t, ch.Accurate)
	assert.Equal(t, int64(58244201), ch.RuntimeLengthMs)
	assert.Equal(t, int64(0), ch.BrandIntroDurationMs)
	assert.Len(t, ch.Chapters, 33)
	assert.Equal(t, 33, m.AudnexusChapterCount)
	assert.Equal(t, Chapter{Title: "Opening Credits", StartOffsetMs: 0, LengthMs: 11264}, ch.Chapters[0])
	last := ch.Chapters[len(ch.Chapters)-1]
	assert.Equal(t, "End Credits", last.Title)
	assert.Equal(t, ch.Runtime(), last.End(), "last chapter ends at runtime")

	mc := ch.Metadata()
	require.Len(t, mc, 33)
	assert.Equal(t, "Dedication", mc[1].Title)
	assert.Equal(t, 11264*time.Millisecond, mc[1].Start)
	assert.Equal(t, (11264+5909)*time.Millisecond, mc[1].End)
	for i := 1; i < len(mc); i++ {
		assert.Equal(t, mc[i-1].End, mc[i].Start, "chapters are contiguous at %d", i)
	}
}

func TestLookup_RecordedAbridgedSeries(t *testing.T) {
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: &recordedClient{t: t}}

	r, err := Lookup(context.Background(), w, "B0032N8H5C", "")
	require.NoError(t, err)
	m := r.Metadata

	assert.Equal(t, "Abridged", m.Edition)
	assert.Equal(t, "abridged", r.FormatType)
	require.Len(t, m.Series, 1)
	assert.Equal(t, "The Edge Chronicles (abridged)", m.Series[0].Name)
	assert.Equal(t, "1", m.Series[0].Part)
	assert.Equal(t, 2008, r.ReleaseYear())
	assert.True(t, r.YearMismatch(2001))
	assert.False(t, r.YearMismatch(2008))
	assert.False(t, r.YearMismatch(0))

	// "Brought to you by Penguin." is promo boilerplate; the copyright line stays
	assert.False(t, strings.HasPrefix(m.Description, "Brought to you"), m.Description)
	assert.True(t, strings.HasPrefix(m.Description, "Fourteen-year-old Quint Verginix"), m.Description)
	assert.True(t, strings.HasSuffix(m.Description, "© Chris Riddell & Paul Stewart 2001 (P) Penguin Audio 2008"), m.Description)
	require.Len(t, r.DescriptionRemoved, 1)
	assert.Equal(t, "brought_to_you", r.DescriptionRemoved[0].Pattern)

	require.NotNil(t, r.Chapters)
	assert.Equal(t, int64(1532), r.Chapters.BrandIntroDurationMs)
	assert.Equal(t, int64(3204), r.Chapters.BrandOutroDurationMs)
	assert.Equal(t, int64(12542620), r.Chapters.RuntimeLengthMs)
	assert.Len(t, r.Chapters.Chapters, 20)
}

func TestLookup_RecordedRegionFallback(t *testing.T) {
	// B0FR5DVQJP is only sold on audible.de: us and uk answer 404 REGION_UNAVAILABLE
	client := &recordedClient{t: t}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client}

	r, err := Lookup(context.Background(), w, "B0FR5DVQJP", "us")
	require.NoError(t, err)

	assert.Equal(t, "de", r.Region)
	assert.Equal(t, []string{
		"/books/B0FR5DVQJP?region=us",
		"/books/B0FR5DVQJP?region=uk",
		"/books/B0FR5DVQJP?region=ca",
		"/books/B0FR5DVQJP?region=au",
		"/books/B0FR5DVQJP?region=de",
	}, client.bookCalls())
	assert.Contains(t, client.calls, "/books/B0FR5DVQJP/chapters?region=de", "chapters come from the answering region")

	m := r.Metadata
	assert.Equal(t, "deu", m.Language)
	assert.Equal(t, "4", m.Series[0].Part)
	assert.Equal(t, "nonfiction", r.LiteratureType)
	assert.Equal(t, "", m.ISBN)
	assert.Contains(t, m.Description, "Please note: This audiobook is in German.")
	assert.Empty(t, r.DescriptionRemoved)
	require.NotNil(t, r.Chapters)
	assert.Equal(t, "de", r.Chapters.Region)
	assert.Equal(t, int64(4179), r.Chapters.BrandIntroDurationMs)
	assert.Equal(t, int64(2693), r.Chapters.BrandOutroDurationMs)
	assert.Len(t, r.Chapters.Chapters, 32)
	assert.Equal(t, "Die Mitternachtslieferung", r.Chapters.Chapters[1].Title)
}

func TestLookup_RecordedNoFallbackWhenDisabled(t *testing.T) {
	client := &recordedClient{t: t}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client, NoRegionFallback: true}

	_, err := Lookup(context.Background(), w, "B0FR5DVQJP", "us")
	require.ErrorIs(t, err, ErrNotFound)
	assert.Equal(t, []string{"/books/B0FR5DVQJP?region=us"}, client.bookCalls())
}

func TestLookup_RecordedUnknownTriesEveryRegionOnce(t *testing.T) {
	client := &recordedClient{t: t}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client}

	_, err := Lookup(context.Background(), w, "B000000000", "uk")
	require.ErrorIs(t, err, ErrNotFound)
	calls := client.bookCalls()
	require.Len(t, calls, len(Regions))
	assert.Equal(t, "/books/B000000000?region=uk", calls[0], "requested region first")
	assert.Equal(t, "/books/B000000000?region=us", calls[1])
	assert.Contains(t, err.Error(), "uk,us,ca,au,de,fr,es,it,in,jp")
}

func TestLookup_RecordedFallbackIsCached(t *testing.T) {
	client := &recordedClient{t: t}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: client, Cache: &Cache{Dir: t.TempDir()}}

	_, err := Lookup(context.Background(), w, "B0FR5DVQJP", "us")
	require.NoError(t, err)
	first := len(client.calls)

	r, err := Lookup(context.Background(), w, "B0FR5DVQJP", "us")
	require.NoError(t, err)
	assert.Equal(t, "de", r.Region)
	assert.Equal(t, first+1, len(client.calls), "second lookup only refetches the cover; 404s and both bodies are cached")
}
