package taglib

import (
	"fmt"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
)

// Two writable TagLib handles to one file corrupt it, since each saves its own stale view.
// Writable opens register the canonical path here, and a second one fails with ErrBusy.
var (
	writersMu sync.Mutex
	writers   = map[string]struct{}{}
)

// lockKey canonicalises abs so different spellings of one file share a key.
func lockKey(abs string) string {
	if p, err := filepath.EvalSymlinks(abs); err == nil {
		abs = p
	}
	abs = filepath.Clean(abs)
	if runtime.GOOS == "windows" || runtime.GOOS == "darwin" {
		abs = strings.ToLower(abs) // default filesystems there are case-insensitive
	}
	return abs
}

// lockWriter claims abs for one writable handle and returns its release func.
func lockWriter(abs string) (func(), error) {
	key := lockKey(abs)
	writersMu.Lock()
	defer writersMu.Unlock()
	if _, busy := writers[key]; busy {
		return nil, fmt.Errorf("taglib open %q: %w", abs, ErrBusy)
	}
	writers[key] = struct{}{}
	var once sync.Once
	return func() {
		once.Do(func() {
			writersMu.Lock()
			delete(writers, key)
			writersMu.Unlock()
		})
	}, nil
}
