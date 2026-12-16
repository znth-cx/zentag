package audnexus

import (
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"time"
)

var (
	// ErrNotFound indicates audnexus has no book for the given ASIN (in any region tried).
	ErrNotFound = errors.New("audnexus: book not found")
	// ErrBadASIN is audnexus's 400 "Bad ASIN": the format is invalid, so no region can help.
	ErrBadASIN = errors.New("audnexus: bad ASIN")
	// ErrUpstream is a 5xx or 429 that persisted through the one retry.
	ErrUpstream = errors.New("audnexus: upstream error")
)

// Regions is the region fallback order; the requested region is tried first, then these.
var Regions = []string{"us", "uk", "ca", "au", "de", "fr", "es", "it", "in", "jp"}

// sleep is a seam so retry tests do not wait.
var sleep = func(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

const (
	kindBook     = "book"
	kindChapters = "chapters"
)

// regionsFor lists the regions to ask, requested first, without duplicates.
func (w *Wrapper) regionsFor(region string) []string {
	region = strings.ToLower(strings.TrimSpace(region))
	if region == "" {
		region = "us"
	}
	if w.NoRegionFallback {
		return []string{region}
	}
	out := []string{region}
	for _, r := range Regions {
		if r != region {
			out = append(out, r)
		}
	}
	return out
}

// endpointURL builds /books/{ASIN} or /books/{ASIN}/chapters with ?region=.
func (w *Wrapper) endpointURL(kind, asin, region string) (string, error) {
	path := "/books/" + url.PathEscape(asin)
	if kind == kindChapters {
		path += "/chapters"
	}
	u, err := url.Parse(w.BaseURL + path)
	if err != nil {
		return "", fmt.Errorf("audnexus %s: %w", asin, err)
	}
	q := u.Query()
	q.Set("region", region)
	u.RawQuery = q.Encode()
	return u.String(), nil
}

// get fetches one endpoint in one region, through the cache. It returns 200 with the body or
// 404 with none. 400 is ErrBadASIN. A 5xx/429 is retried once after RetryBackoff and then is
// ErrUpstream: the fallback stops there, because a struggling upstream (which can answer 500 for an
// unknown ASIN) would otherwise turn one lookup into twenty failing requests.
func (w *Wrapper) get(ctx context.Context, kind, asin, region string) (int, []byte, error) {
	if !w.Refresh {
		if e, ok := w.Cache.get(ctx, kind, asin, region); ok {
			slog.DebugContext(ctx, "audnexus cache hit", "asin", asin, "region", region, "endpoint", kind, "status", e.Status)
			return e.Status, e.Body, nil
		}
	}

	reqURL, err := w.endpointURL(kind, asin, region)
	if err != nil {
		return 0, nil, err
	}

	var status int
	var body []byte
	for attempt := 0; attempt < 2; attempt++ {
		if attempt > 0 {
			slog.WarnContext(ctx, "audnexus: retrying after upstream error", "asin", asin, "region", region, "endpoint", kind, "status", status)
			if err := sleep(ctx, w.RetryBackoff); err != nil {
				return 0, nil, fmt.Errorf("audnexus %s %s (%s): %w", kind, asin, region, err)
			}
		}
		status, body, err = w.do(ctx, reqURL)
		if err != nil {
			return 0, nil, fmt.Errorf("audnexus %s %s (%s): %w", kind, asin, region, err)
		}
		if status < 500 && status != http.StatusTooManyRequests {
			break
		}
	}

	switch {
	case status == http.StatusOK:
		w.store(ctx, kind, asin, region, status, body)
		return status, body, nil
	case status == http.StatusNotFound:
		w.store(ctx, kind, asin, region, status, nil)
		return status, nil, nil
	case status == http.StatusBadRequest:
		return status, nil, fmt.Errorf("audnexus %s %s (%s): %w", kind, asin, region, ErrBadASIN)
	case status >= 500 || status == http.StatusTooManyRequests:
		return status, nil, fmt.Errorf("audnexus %s %s (%s): status %d: %w", kind, asin, region, status, ErrUpstream)
	default:
		return status, nil, fmt.Errorf("audnexus %s %s (%s): unexpected status %d", kind, asin, region, status)
	}
}

// do sends one GET and reads the whole body, so the connection can be reused.
func (w *Wrapper) do(ctx context.Context, reqURL string) (int, []byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, reqURL, nil)
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := w.Client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("reading response: %w", err)
	}
	return resp.StatusCode, body, nil
}

// store writes to the cache; a cache failure never fails the lookup.
func (w *Wrapper) store(ctx context.Context, kind, asin, region string, status int, body []byte) {
	if err := w.Cache.put(kind, asin, region, status, body); err != nil {
		slog.WarnContext(ctx, "audnexus: cache write failed", "asin", asin, "region", region, "endpoint", kind, "error", err)
	}
}

// fetchBook returns the /books body and the region that had it, trying regions on 404.
func (w *Wrapper) fetchBook(ctx context.Context, asin, region string) ([]byte, string, error) {
	regions := w.regionsFor(region)
	for _, r := range regions {
		status, body, err := w.get(ctx, kindBook, asin, r)
		if err != nil {
			return nil, "", err
		}
		if status == http.StatusOK {
			if r != regions[0] {
				slog.InfoContext(ctx, "audnexus: book found in fallback region", "asin", asin, "requested", regions[0], "region", r)
			}
			return body, r, nil
		}
		slog.DebugContext(ctx, "audnexus: not in region", "asin", asin, "region", r)
	}
	return nil, "", fmt.Errorf("audnexus %s (regions %s): %w", asin, strings.Join(regions, ","), ErrNotFound)
}

// fetchChapters returns the /chapters body for one region; (nil, nil) when audnexus has none.
func (w *Wrapper) fetchChapters(ctx context.Context, asin, region string) ([]byte, error) {
	status, body, err := w.get(ctx, kindChapters, asin, region)
	if err != nil {
		return nil, err
	}
	if status == http.StatusNotFound {
		return nil, nil
	}
	return body, nil
}
