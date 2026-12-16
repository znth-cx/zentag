package audnexus

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// noSleep swaps the retry sleep for one that records the requested waits.
func noSleep(t *testing.T) *[]time.Duration {
	t.Helper()
	var waits []time.Duration
	old := sleep
	sleep = func(ctx context.Context, d time.Duration) error {
		waits = append(waits, d)
		return ctx.Err()
	}
	t.Cleanup(func() { sleep = old })
	return &waits
}

// statusSequence answers /books requests with the given statuses in order (last one repeats),
// and records each request's region.
type statusSequence struct {
	statuses []int
	regions  []string
}

func (s *statusSequence) Do(req *http.Request) (*http.Response, error) {
	if strings.Contains(req.URL.Path, "/chapters") {
		return jsonResponse(http.StatusNotFound, ""), nil
	}
	s.regions = append(s.regions, req.URL.Query().Get("region"))
	st := s.statuses[min(len(s.regions)-1, len(s.statuses)-1)]
	if st == http.StatusOK {
		return jsonResponse(st, minimalBookJSON), nil
	}
	return jsonResponse(st, `{"error":{"code":"X"}}`), nil
}

func TestRegionsFor(t *testing.T) {
	w := &Wrapper{}
	assert.Equal(t, Regions, w.regionsFor(""))
	assert.Equal(t, Regions, w.regionsFor("US"))
	assert.Equal(t, []string{"de", "us", "uk", "ca", "au", "fr", "es", "it", "in", "jp"}, w.regionsFor("de"))
	w.NoRegionFallback = true
	assert.Equal(t, []string{"uk"}, w.regionsFor("uk"))
}

func TestGather_RegionFallbackOn404(t *testing.T) {
	seq := &statusSequence{statuses: []int{404, 404, 200}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq}

	r, err := Lookup(context.Background(), w, "B08G9PRS1K", "")
	require.NoError(t, err)
	assert.Equal(t, "ca", r.Region)
	assert.Equal(t, []string{"us", "uk", "ca"}, seq.regions)
}

func TestGather_5xxRetriedOnceThenStopsWithoutFallback(t *testing.T) {
	waits := noSleep(t)
	seq := &statusSequence{statuses: []int{500}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq, RetryBackoff: time.Second}

	_, err := Gather(context.Background(), w, "B0BADBADBA", "us")
	require.ErrorIs(t, err, ErrUpstream)
	assert.False(t, errors.Is(err, ErrNotFound))
	assert.Equal(t, []string{"us", "us"}, seq.regions, "one retry, no region storm")
	assert.Equal(t, []time.Duration{time.Second}, *waits)
}

func TestGather_5xxThenSuccessOnRetry(t *testing.T) {
	noSleep(t)
	seq := &statusSequence{statuses: []int{503, 200}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq}

	got, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	assert.Equal(t, "Project Hail Mary", got.Title)
	assert.Equal(t, []string{"us", "us"}, seq.regions)
}

func TestGather_429Retried(t *testing.T) {
	noSleep(t)
	seq := &statusSequence{statuses: []int{429, 429}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq}

	_, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.ErrorIs(t, err, ErrUpstream)
	assert.Len(t, seq.regions, 2)
}

func TestGather_FallbackStopsAt5xx(t *testing.T) {
	noSleep(t)
	seq := &statusSequence{statuses: []int{404, 502}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq}

	_, err := Gather(context.Background(), w, "B08G9PRS1K", "us")
	require.ErrorIs(t, err, ErrUpstream)
	assert.Equal(t, []string{"us", "uk", "uk"}, seq.regions)
}

func TestGather_BadASINNoFallback(t *testing.T) {
	seq := &statusSequence{statuses: []int{400}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq}

	_, err := Gather(context.Background(), w, "BADASIN", "us")
	require.ErrorIs(t, err, ErrBadASIN)
	assert.Equal(t, []string{"us"}, seq.regions)
}

func TestGather_ContextCancelledDuringBackoff(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	seq := &statusSequence{statuses: []int{500}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq, RetryBackoff: time.Hour}

	_, err := Gather(ctx, w, "B08G9PRS1K", "us")
	require.ErrorIs(t, err, context.Canceled)
	assert.Len(t, seq.regions, 1)
}

func TestFetchBookJSON_UsesFallback(t *testing.T) {
	seq := &statusSequence{statuses: []int{404, 200}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq}

	body, err := FetchBookJSON(context.Background(), w, "B08G9PRS1K", "us")
	require.NoError(t, err)
	assert.JSONEq(t, minimalBookJSON, string(body))
}

func TestFetchBookJSON_NotFound(t *testing.T) {
	seq := &statusSequence{statuses: []int{404}}
	w := &Wrapper{BaseURL: "https://api.audnex.us", Client: seq, NoRegionFallback: true}

	_, err := FetchBookJSON(context.Background(), w, "B08G9PRS1K", "us")
	require.ErrorIs(t, err, ErrNotFound)
}

func TestEndpointURL(t *testing.T) {
	w := &Wrapper{BaseURL: "https://api.audnex.us"}
	got, err := w.endpointURL(kindBook, "B08G9PRS1K", "uk")
	require.NoError(t, err)
	assert.Equal(t, "https://api.audnex.us/books/B08G9PRS1K?region=uk", got)
	got, err = w.endpointURL(kindChapters, "B08G9PRS1K", "us")
	require.NoError(t, err)
	assert.Equal(t, "https://api.audnex.us/books/B08G9PRS1K/chapters?region=us", got)
}
