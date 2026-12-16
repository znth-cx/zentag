// Package verify checks every output file before the staging rename: (1) structure, (2) audio bytes
// unchanged, (3) read-back through a fresh internal/taglib module, (4) MediaInfo visibility, (5) optional deep
// decode. It returns structured problems that the CLI prints; any Error-severity problem fails the write.
package verify

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os/exec"
	"strings"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/internal/taglib"
)

// Severity of a problem: an Error fails the write (the staging copy is removed), a Warn is reported only.
type Severity string

const (
	Error Severity = "error"
	Warn  Severity = "warn"
)

// Verification steps, in run order.
const (
	StepStructure  = 1
	StepAudio      = 2
	StepReadBack   = 3
	StepVisibility = 4
	StepDeep       = 5
)

// Problem is one verification finding.
type Problem struct {
	Step     int
	Severity Severity
	Code     string // stable id, e.g. "audio_changed", "item_mismatch", "structure.chunk_outside"
	Path     string
	Detail   string
}

func (p Problem) String() string {
	return fmt.Sprintf("verify step %d %s %s: %s (%s)", p.Step, p.Severity, p.Code, p.Detail, p.Path)
}

// Failed reports whether any problem is an Error.
func Failed(ps []Problem) bool {
	for _, p := range ps {
		if p.Severity == Error {
			return true
		}
	}
	return false
}

// Errors keeps only the Error-severity problems.
func Errors(ps []Problem) []Problem {
	var out []Problem
	for _, p := range ps {
		if p.Severity == Error {
			out = append(out, p)
		}
	}
	return out
}

// Summary joins problems for an error message.
func Summary(ps []Problem) string {
	parts := make([]string, len(ps))
	for i, p := range ps {
		parts[i] = fmt.Sprintf("step %d %s: %s", p.Step, p.Code, p.Detail)
	}
	return strings.Join(parts, "; ")
}

// Options configure the optional steps.
type Options struct {
	// FFmpeg runs step 5 (and the FLAC re-encode PCM comparison); nil skips them with a warn.
	FFmpeg *ffmpeg.Wrapper
	// Deep enables step 5 (--deep / verify_deep).
	Deep bool
}

// Visibility is the step 4 seam, wired to core/mediainfo (MediaInfoVisibility). want maps metadata.Field* keys
// (plus "cover" = "Yes" and "chapters" = the QT chapter count) to the exact value written; it returns one problem
// per field MediaInfo does not show at its key. When nil, step 4 is skipped with a warn.
var Visibility func(ctx context.Context, path string, want map[string]string) ([]Problem, error)

// openTagLib is internal/taglib.Open; every call is a fresh wasm module, so the read-back never sees the
// writer's state.
var openTagLib = taglib.Open

// collector accumulates problems for one output path.
type collector struct {
	path   string
	source string // the (first) input, for telling decoder limits from damage in step 5
	ps     []Problem
}

func (c *collector) add(step int, sev Severity, code, format string, args ...any) {
	c.ps = append(c.ps, Problem{Step: step, Severity: sev, Code: code, Path: c.path, Detail: fmt.Sprintf(format, args...)})
}

func (c *collector) errf(step int, code, format string, args ...any) {
	c.add(step, Error, code, format, args...)
}

// visibility runs step 4 through the seam.
func (c *collector) visibility(ctx context.Context, want map[string]string) {
	if Visibility == nil {
		c.add(StepVisibility, Warn, "visibility_not_wired", "MediaInfo visibility check not wired into core/verify; step 4 skipped")
		return
	}
	ps, err := Visibility(ctx, c.path, want)
	if err != nil {
		// RULES §4 visibility is part of the output contract: only a missing mediainfo binary may skip it.
		sev := Error
		if errors.Is(err, exec.ErrNotFound) || errors.Is(err, fs.ErrNotExist) {
			sev = Warn
		}
		c.add(StepVisibility, sev, "visibility_unavailable", "MediaInfo visibility check failed to run: %v", err)
		return
	}
	for _, p := range ps {
		if p.Step == 0 {
			p.Step = StepVisibility
		}
		if p.Path == "" {
			p.Path = c.path
		}
		c.ps = append(c.ps, p)
	}
}

// deep runs step 5's full decode.
func (c *collector) deep(ctx context.Context, opts Options) {
	if !opts.Deep {
		return
	}
	if opts.FFmpeg == nil {
		c.add(StepDeep, Warn, "deep_unavailable", "no ffmpeg configured; deep decode skipped")
		return
	}
	msg, err := opts.FFmpeg.DeepDecode(ctx, c.path)
	if err == nil && msg == "" {
		return
	}
	// A decoder limit (e.g. ffmpeg 9.0.2's partial USAC support) fails the source the same way; that is not damage
	// done by the write, so it is reported as a warn.
	if c.source != "" {
		smsg, serr := opts.FFmpeg.DeepDecode(ctx, c.source)
		if serr != nil || smsg != "" {
			c.add(StepDeep, Warn, "decode_unsupported", "ffmpeg cannot fully decode the source either: %s", firstLine(smsg))
			return
		}
	}
	if err != nil {
		c.errf(StepDeep, "decode_failed", "%v: %s", err, msg)
		return
	}
	c.errf(StepDeep, "decode_errors", "ffmpeg reported: %s", msg)
}

func firstLine(s string) string {
	if i := strings.IndexByte(s, '\n'); i >= 0 {
		return s[:i]
	}
	return s
}
