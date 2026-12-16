package mediainfo

import (
	"context"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
)

// TechnicalInfo holds track technical facts from mediainfo.
type TechnicalInfo struct {
	Container string
	Codec     string
	Profile   string
	Bitrate   int // kbps
	// DurationMs is the Audio track duration; 0 = unknown. AudioBytes is its StreamSize (sample data only); 0 = unknown.
	DurationMs int64
	AudioBytes int64
	// Atmos is MediaInfo's bitstream finding of Dolby Atmos: E-AC-3 with JOC objects, or TrueHD with Atmos. It does not depend
	// on the dec3 flag, so a file whose dec3 lacks the flag is still Atmos here.
	Atmos bool
}

// Dump runs mediainfo against path with no special output flags and
// returns its default human-readable text report verbatim, for display
// rather than parsing.
func (w *Wrapper) Dump(ctx context.Context, path string) (string, error) {
	slog.DebugContext(ctx, "mediainfo dump starting", "path", path)

	out, err := w.Runner.Run(ctx, w.BinPath, []string{cliPath(path)})
	if err != nil {
		slog.ErrorContext(ctx, "mediainfo dump failed", "path", path, "error", err, "output", string(out))
		return "", fmt.Errorf("mediainfo dump %q: %w", path, err)
	}

	slog.DebugContext(ctx, "mediainfo dump succeeded", "path", path)
	return string(out), nil
}

// Probe queries mediainfo for container, codec, bitrate, duration and audio stream size.
func (w *Wrapper) Probe(ctx context.Context, path string) (TechnicalInfo, error) {
	slog.DebugContext(ctx, "mediainfo probe starting", "path", path)

	r, err := w.Inspect(ctx, path)
	if err != nil {
		return TechnicalInfo{}, fmt.Errorf("mediainfo probe: %w", err)
	}
	info := r.Technical()
	if info.Bitrate == 0 {
		slog.WarnContext(ctx, "mediainfo probe: no bitrate reported, defaulting to 0", "path", path)
	}
	slog.DebugContext(ctx, "mediainfo probe succeeded", "path", path, "info", info)
	return info, nil
}

// parseBitrateBps returns the first parseable bps value (int or float), or 0.
func parseBitrateBps(vals ...string) int {
	for _, v := range vals {
		v = strings.TrimSpace(v)
		if v == "" {
			continue
		}
		if n, err := strconv.Atoi(v); err == nil {
			return n
		}
		if f, err := strconv.ParseFloat(v, 64); err == nil {
			return int(f)
		}
	}
	return 0
}

// bitrateFromStreamSize derives bps from byte count and duration; 0 if either is unusable.
func bitrateFromStreamSize(streamSize, duration string) int {
	bytes, err := strconv.ParseFloat(strings.TrimSpace(streamSize), 64)
	if err != nil || bytes <= 0 {
		return 0
	}
	secs, err := strconv.ParseFloat(strings.TrimSpace(duration), 64)
	if err != nil || secs <= 0 {
		return 0
	}
	return int(bytes * 8 / secs)
}
