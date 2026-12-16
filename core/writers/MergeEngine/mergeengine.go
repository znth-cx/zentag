// Package MergeEngine merges a split M4B/M4A item (parts that are not discs) into one M4B: the parts must
// match in codec, AAC object type/profile, sample rate and channel count; ffmpeg's concat demuxer joins them
// losslessly with the R-N flags, and the result goes through the M4B pipeline (TagLib session + verify),
// whose audio check compares the output's samples with the parts' samples concatenated.
//
// Use: merged, err := MergeEngine.Merged(meta) to get the one-track metadata (with merged chapters) that the plan is
// built from, then Engine.Write(ctx, req, parts) with that plan.
package MergeEngine

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"time"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/core/writers/M4BEngine"
	"github.com/znth-cx/zentag/internal/taglib"
)

const engineName = "MergeEngine"

// Seams for tests.
var (
	walk       = isobmff.Walk
	openTagLib = taglib.Open
)

// Part is one input part's audio facts.
type Part struct {
	Path        string
	Duration    time.Duration // first soun track mdhd duration
	SampleEntry string
	SampleRate  uint32
	Channels    uint16
	Timescale   uint32
	Config      []byte // AudioSpecificConfig (AAC: object type, rate, channels) or dec3/dac3 bytes
	Title       string // the part's ©nam, for the merged chapter titles
}

// Inspect reads the facts Merge compares.
func Inspect(path string) (Part, error) {
	f, err := walk(path)
	if err != nil {
		return Part{}, err
	}
	if f.DRM() {
		return Part{}, fmt.Errorf("%s %q: %w: DRM-protected audio", engineName, path, writers.ErrRefused)
	}
	i := f.FirstAudio()
	if i < 0 || f.Tracks[i].Mdhd == nil || f.Tracks[i].Mdhd.Timescale == 0 {
		return Part{}, fmt.Errorf("%s %q: no usable audio track", engineName, path)
	}
	t := f.Tracks[i]
	p := Part{Path: path, SampleEntry: t.SampleEntry, SampleRate: t.SampleRate, Channels: t.Channels, Timescale: t.Mdhd.Timescale,
		Duration: time.Duration(float64(t.Mdhd.Duration) / float64(t.Mdhd.Timescale) * float64(time.Second))}
	entry, err := writers.SampleEntry(f, i)
	if err != nil {
		return Part{}, fmt.Errorf("%s: %w", engineName, err)
	}
	switch {
	case writers.EntryChild(entry, "esds") != nil:
		p.Config = writers.AudioSpecificConfig(writers.EntryChild(entry, "esds"))
	case writers.EntryChild(entry, "dec3") != nil:
		p.Config = writers.EntryChild(entry, "dec3")
	case writers.EntryChild(entry, "dac3") != nil:
		p.Config = writers.EntryChild(entry, "dac3")
	}
	if tf, err := openTagLib(path, taglib.OpenOptions{ReadOnly: true}); err == nil {
		if items, err := tf.MP4Items(); err == nil {
			for _, it := range items {
				if it.Key == "©nam" && len(it.Values) > 0 {
					p.Title = it.Values[0]
				}
			}
		}
		tf.Close()
	}
	return p, nil
}

// Compatible reports why parts cannot be concatenated losslessly, or nil.
func Compatible(parts []Part) error {
	if len(parts) < 2 {
		return fmt.Errorf("%s: %w: need at least two parts, got %d", engineName, writers.ErrRefused, len(parts))
	}
	a := parts[0]
	for _, b := range parts[1:] {
		var why string
		switch {
		case b.SampleEntry != a.SampleEntry:
			why = fmt.Sprintf("codec %q vs %q", b.SampleEntry, a.SampleEntry)
		case !bytes.Equal(b.Config, a.Config):
			why = fmt.Sprintf("decoder configuration (object type/profile/rate/channels) %x vs %x", b.Config, a.Config)
		case b.SampleRate != a.SampleRate:
			why = fmt.Sprintf("sample rate %d vs %d", b.SampleRate, a.SampleRate)
		case b.Channels != a.Channels:
			why = fmt.Sprintf("%d vs %d channels", b.Channels, a.Channels)
		case b.Timescale != a.Timescale:
			why = fmt.Sprintf("media timescale %d vs %d", b.Timescale, a.Timescale)
		}
		if why != "" {
			return fmt.Errorf("%s: %w: %s does not match %s: %s; parts must match to merge losslessly", engineName, writers.ErrRefused, b.Path, a.Path, why)
		}
	}
	return nil
}

// Merged returns meta collapsed to one track for planning and writing. Each part keeps its own chapters,
// offset by the part's start; a part without chapters becomes one chapter titled from its ©nam tag, otherwise
// "Chapter N". The track keeps the first part's container/codec facts and sums durations and audio bytes.
func Merged(meta *metadata.Metadata) (*metadata.Metadata, []Part, error) {
	parts := make([]Part, len(meta.Tracks))
	for k, tr := range meta.Tracks {
		p, err := Inspect(tr.Path)
		if err != nil {
			return nil, nil, err
		}
		parts[k] = p
	}
	if err := Compatible(parts); err != nil {
		return nil, nil, err
	}
	out := *meta
	tr := meta.Tracks[0]
	tr.PartNumber, tr.Disc, tr.Chapters, tr.NeroChapters, tr.ChapterKinds = 0, 0, nil, nil, nil
	tr.ChapterSource = metadata.ChapterSourceFile
	var start time.Duration
	exact := true
	for k, p := range parts {
		chs := meta.Tracks[k].Chapters
		if len(chs) == 0 {
			title := p.Title
			if title == "" || title == meta.Title {
				title = fmt.Sprintf("Chapter %d", k+1)
			}
			chs = []metadata.Chapter{{Title: title, Start: 0, End: p.Duration}}
		}
		for _, c := range chs {
			c.Start += start
			c.End += start
			tr.Chapters = append(tr.Chapters, c)
		}
		start += p.Duration
		if meta.Tracks[k].AudioBytes <= 0 {
			exact = false
		}
	}
	tr.DurationMs = start.Milliseconds()
	tr.AudioBytes = 0
	if exact {
		for _, t := range meta.Tracks {
			tr.AudioBytes += t.AudioBytes
		}
	}
	out.Tracks = []metadata.Track{tr}
	out.Discs, out.DiscLayout = 0, metadata.DiscLayoutNone
	return &out, parts, nil
}

// Engine merges parts and writes the result through M4BEngine.
type Engine struct {
	FFmpeg  *ffmpeg.Wrapper
	Options writers.Options
}

// Write concatenates parts (in order) into req's single plan file, then tags and verifies it. req.Meta is the
// Merged metadata.
func (e *Engine) Write(ctx context.Context, req writers.Request, parts []string) (*writers.Result, error) {
	if err := req.Check(); err != nil {
		return nil, err
	}
	if len(req.Plan.Files) != 1 || len(req.Meta.Tracks) != 1 {
		return nil, fmt.Errorf("%s: a merge writes one file from one merged track, got %d files / %d tracks", engineName, len(req.Plan.Files), len(req.Meta.Tracks))
	}
	if e.FFmpeg == nil {
		return nil, fmt.Errorf("%s: needs ffmpeg for the concat", engineName)
	}
	infos := make([]Part, len(parts))
	for k, p := range parts {
		info, err := Inspect(p)
		if err != nil {
			return nil, err
		}
		infos[k] = info
	}
	if err := Compatible(infos); err != nil {
		return nil, err
	}
	entry := infos[0].SampleEntry
	if ffmpeg.IsDolby(entry) && !e.Options.ForceRemux {
		return nil, fmt.Errorf("%s: %w: merging Dolby audio (%s) needs an ffmpeg remux, which can damage dec3 (ffmpeg trac #9996); rerun with --force-remux", engineName, writers.ErrRefused, entry)
	}
	dst := req.OutputPath(req.Plan.Files[0])
	res := &writers.Result{}
	if err := e.FFmpeg.Concat(ctx, parts, dst, nil, "", entry); err != nil {
		return res, fmt.Errorf("%s: %w", engineName, err)
	}
	out, err := walk(dst)
	if err != nil {
		return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, err)
	}
	if v := ffmpeg.CheckOutput(out, ffmpeg.Contract{Recipe: ffmpeg.RecipeNormalise}); len(v) > 0 {
		return res, writers.Fail(ctx, engineName, dst, e.Options.KeepFailed, &ffmpeg.ContractError{Path: dst, Recipe: ffmpeg.RecipeNormalise, Violations: v})
	}
	slog.InfoContext(ctx, "MergeEngine: parts concatenated", "parts", len(parts), "output", dst)
	m4b := &M4BEngine.Engine{FFmpeg: e.FFmpeg, Options: e.Options}
	fr, err := m4b.WritePrepared(ctx, req.Meta, 0, dst, parts)
	if fr != nil {
		if fr.Recipe == "" {
			fr.Recipe = "concat+" + string(ffmpeg.RecipeNormalise)
		} else {
			fr.Recipe = "concat+" + string(ffmpeg.RecipeNormalise) + "+" + fr.Recipe
		}
		res.Files = append(res.Files, *fr)
	}
	return res, err
}
