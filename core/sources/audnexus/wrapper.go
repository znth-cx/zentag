// Package audnexus wraps the audnexus API (https://api.audnex.us) for looking up book metadata by ASIN.
package audnexus

import (
	"log/slog"
	"net/http"
	"time"
)

const defaultBaseURL = "https://api.audnex.us"

// defaultRetryBackoff spaces the single retry of a 5xx/429 so a flapping upstream gets a moment.
const defaultRetryBackoff = 750 * time.Millisecond

// HTTPClient is the subset of *http.Client Gather needs; injectable for test fakes.
type HTTPClient interface {
	Do(req *http.Request) (*http.Response, error)
}

// Wrapper calls the audnexus API and maps its responses to
// metadata.Metadata. The zero value (plus BaseURL and Client) is valid:
// no cache, region fallback on, immediate retry.
type Wrapper struct {
	BaseURL string
	Client  HTTPClient

	// Cache stores responses on disk; nil disables caching, which keeps literal Wrappers in tests off the user's cache dir.
	Cache *Cache
	// Refresh ignores cached entries but still stores fresh ones; the --refresh hook.
	Refresh bool
	// NoRegionFallback asks only the requested region; the inverse of config region_fallback.
	NoRegionFallback bool
	// RetryBackoff is the wait before the one retry of a 5xx or 429 response; zero retries at once.
	RetryBackoff time.Duration
}

// New returns a Wrapper for baseURL (default: public audnexus API), using a real *http.Client
// and the default 24 h on-disk cache. A cache dir that cannot be resolved only disables caching.
func New(baseURL string) *Wrapper {
	if baseURL == "" {
		baseURL = defaultBaseURL
	}
	cache, err := DefaultCache()
	if err != nil {
		slog.Debug("audnexus: no user cache dir, caching disabled", "error", err)
		cache = nil
	}
	return &Wrapper{
		BaseURL:      baseURL,
		Client:       &http.Client{Timeout: 30 * time.Second},
		Cache:        cache,
		RetryBackoff: defaultRetryBackoff,
	}
}
