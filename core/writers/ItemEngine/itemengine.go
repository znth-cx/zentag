// Package ItemEngine picks the writer engine for an item and runs it, so cmd/cli has one call per item.
package ItemEngine

import (
	"context"
	"fmt"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/core/writers/FLACEngine"
	"github.com/znth-cx/zentag/core/writers/M4BEngine"
	"github.com/znth-cx/zentag/core/writers/MP3Engine"
	"github.com/znth-cx/zentag/core/writers/MergeEngine"
)

// Engine is what every format engine implements.
type Engine interface {
	Write(ctx context.Context, req writers.Request) (*writers.Result, error)
}

// For returns the engine for req's first track by its RULES tokens (M4B container, MP3 or FLAC codec).
func For(req writers.Request, ff *ffmpeg.Wrapper, opts writers.Options) (Engine, error) {
	if req.Meta == nil || len(req.Meta.Tracks) == 0 {
		return nil, fmt.Errorf("ItemEngine: metadata has no tracks")
	}
	tr := req.Meta.Tracks[0]
	switch {
	case tr.Container == "M4B":
		return &M4BEngine.Engine{FFmpeg: ff, Options: opts}, nil
	case tr.Codec == "MP3":
		return &MP3Engine.Engine{FFmpeg: ff, Options: opts}, nil
	case tr.Codec == "FLAC":
		return &FLACEngine.Engine{FFmpeg: ff, Options: opts}, nil
	}
	return nil, fmt.Errorf("ItemEngine: unsupported container/codec %q/%q", tr.Container, tr.Codec)
}

// Write runs the engine For picks.
func Write(ctx context.Context, req writers.Request, ff *ffmpeg.Wrapper, opts writers.Options) (*writers.Result, error) {
	e, err := For(req, ff, opts)
	if err != nil {
		return nil, err
	}
	return e.Write(ctx, req)
}

// Merge losslessly merges the split M4B parts into req (whose Meta comes from MergeEngine.Merged).
func Merge(ctx context.Context, req writers.Request, parts []string, ff *ffmpeg.Wrapper, opts writers.Options) (*writers.Result, error) {
	return (&MergeEngine.Engine{FFmpeg: ff, Options: opts}).Write(ctx, req, parts)
}
