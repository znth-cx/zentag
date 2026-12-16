package audnexus

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// DefaultCacheTTL is how long a stored response is trusted.
const DefaultCacheTTL = 24 * time.Hour

// userCacheDir and now are seams so tests use t.TempDir() and a fake clock.
var (
	userCacheDir = os.UserCacheDir
	now          = time.Now
)

// Cache keeps audnexus responses on disk, one file per ASIN, region and endpoint.
// Not-found answers are stored too, so a region fallback does not re-ask every region.
type Cache struct {
	Dir string
	TTL time.Duration // <= 0 means DefaultCacheTTL
}

// DefaultCache is os.UserCacheDir()/zentag/audnexus with the default TTL.
func DefaultCache() (*Cache, error) {
	base, err := userCacheDir()
	if err != nil {
		return nil, fmt.Errorf("audnexus cache: %w", err)
	}
	return &Cache{Dir: filepath.Join(base, "zentag", "audnexus"), TTL: DefaultCacheTTL}, nil
}

// cacheEntry: Body is the raw JSON of a 200; empty for a stored 404.
type cacheEntry struct {
	FetchedAt time.Time       `json:"fetchedAt"`
	Status    int             `json:"status"`
	Body      json.RawMessage `json:"body,omitempty"`
}

// path returns "" for keys that cannot be a safe file name, which turns caching off for that lookup.
func (c *Cache) path(kind, asin, region string) string {
	a := cleanKey(strings.ToUpper(asin))
	r := cleanKey(strings.ToLower(region))
	if c == nil || c.Dir == "" || a == "" || r == "" {
		return ""
	}
	return filepath.Join(c.Dir, a+"_"+r+"_"+kind+".json")
}

// cleanKey keeps [A-Za-z0-9] only, so a typed ASIN can never escape the cache dir.
func cleanKey(s string) string {
	return strings.Map(func(r rune) rune {
		if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			return r
		}
		return -1
	}, s)
}

func (c *Cache) ttl() time.Duration {
	if c.TTL <= 0 {
		return DefaultCacheTTL
	}
	return c.TTL
}

// get returns a fresh entry; a missing, unreadable or expired file is a miss.
func (c *Cache) get(ctx context.Context, kind, asin, region string) (cacheEntry, bool) {
	p := c.path(kind, asin, region)
	if p == "" {
		return cacheEntry{}, false
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return cacheEntry{}, false
	}
	var e cacheEntry
	if err := json.Unmarshal(data, &e); err != nil {
		slog.DebugContext(ctx, "audnexus cache: unreadable entry, ignoring", "path", p, "error", err)
		return cacheEntry{}, false
	}
	age := now().Sub(e.FetchedAt)
	if age < 0 || age > c.ttl() {
		return cacheEntry{}, false
	}
	return e, true
}

// put stores an entry via a temp file and rename, so a crash never leaves half a file.
func (c *Cache) put(kind, asin, region string, status int, body []byte) error {
	p := c.path(kind, asin, region)
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(c.Dir, 0o755); err != nil {
		return fmt.Errorf("audnexus cache %s: %w", c.Dir, err)
	}
	data, err := json.Marshal(cacheEntry{FetchedAt: now().UTC(), Status: status, Body: body})
	if err != nil {
		return fmt.Errorf("audnexus cache %s: %w", p, err)
	}
	tmp, err := os.CreateTemp(c.Dir, ".tmp-*")
	if err != nil {
		return fmt.Errorf("audnexus cache %s: %w", c.Dir, err)
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		os.Remove(tmp.Name())
		return fmt.Errorf("audnexus cache %s: %w", tmp.Name(), err)
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("audnexus cache %s: %w", tmp.Name(), err)
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return fmt.Errorf("audnexus cache %s: %w", p, err)
	}
	return nil
}

// Clear removes every stored response; an absent dir is not an error.
func (c *Cache) Clear() error {
	if c == nil || c.Dir == "" {
		return nil
	}
	if err := os.RemoveAll(c.Dir); err != nil {
		return fmt.Errorf("audnexus cache %s: %w", c.Dir, err)
	}
	return nil
}
