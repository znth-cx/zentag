package main

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
	"github.com/znth-cx/zentag/core/ruleset"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/config"
	"github.com/znth-cx/zentag/internal/logging"
)

var updateGolden = flag.Bool("update", false, "rewrite cmd/cli/testdata golden files")

// tinyPNG is a fixed 1x1 PNG, so golden byte counts never depend on the Go image encoder.
var tinyPNG = []byte{
	0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a, 0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
	0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01, 0x08, 0x00, 0x00, 0x00, 0x00, 0x3a, 0x7e, 0x9b,
	0x55, 0x00, 0x00, 0x00, 0x0f, 0x49, 0x44, 0x41, 0x54, 0x78, 0x01, 0x00, 0x02, 0x00, 0xfd, 0xff,
	0x00, 0xff, 0x03, 0x00, 0x01, 0x01, 0x01, 0x00, 0x9e, 0x35, 0x53, 0x85, 0x00, 0x00, 0x00, 0x00,
	0x49, 0x45, 0x4e, 0x44, 0xae, 0x42, 0x60, 0x82,
}

// stubGather makes transform's gather return a copy of byPath[path] (an error for unknown paths).
func stubGather(t *testing.T, byPath map[string]*metadata.Metadata) {
	t.Helper()
	old := gatherGreedy
	gatherGreedy = func(_ context.Context, _ *ffmpeg.Wrapper, _ *mediainfo.Wrapper, path string, _ *regexp.Regexp) (*metadata.Metadata, error) {
		m, ok := byPath[path]
		if !ok {
			return nil, os.ErrNotExist
		}
		data, err := json.Marshal(m)
		require.NoError(t, err)
		var out metadata.Metadata
		require.NoError(t, json.Unmarshal(data, &out))
		return &out, nil
	}
	t.Cleanup(func() { gatherGreedy = old })
}

// stubPreflight replaces the isobmff walk + M4BEngine.Assess.
func stubPreflight(t *testing.T, fn func(path string) normaliseNote) {
	t.Helper()
	stubPreflightOpts(t, func(path string, _ writers.Options) normaliseNote { return fn(path) })
}

// stubPreflightOpts is stubPreflight for fakes that depend on the engine options (--force-remux).
func stubPreflightOpts(t *testing.T, fn func(path string, opts writers.Options) normaliseNote) {
	t.Helper()
	old := preflightM4B
	preflightM4B = fn
	t.Cleanup(func() { preflightM4B = old })
}

// mergedView is a file-free stand-in for MergeEngine.Merged: one track, each part's chapters offset by the part's start,
// "Chapter N" for parts without chapters.
func mergedView(meta *metadata.Metadata) *metadata.Metadata {
	out := *meta
	first := meta.Tracks[0]
	first.PartNumber, first.Disc, first.DurationMs, first.AudioBytes, first.Chapters = 0, 0, 0, 0, nil
	var offset time.Duration
	for i, tr := range meta.Tracks {
		first.AudioBytes += tr.AudioBytes
		first.DurationMs += tr.DurationMs
		d := time.Duration(tr.DurationMs) * time.Millisecond
		if len(tr.Chapters) > 0 {
			for _, ch := range tr.Chapters {
				first.Chapters = append(first.Chapters, metadata.Chapter{Title: ch.Title, Start: ch.Start + offset, End: ch.End + offset})
			}
		} else {
			first.Chapters = append(first.Chapters, metadata.Chapter{Title: fmt.Sprintf("Chapter %d", i+1), Start: offset, End: offset + d})
		}
		offset += d
	}
	first.ChapterSource = metadata.ChapterSourceFile
	out.Tracks = []metadata.Track{first}
	return &out
}

// stubMerged makes the merge view file-free.
func stubMerged(t *testing.T) {
	t.Helper()
	old := mergedMeta
	mergedMeta = func(m *metadata.Metadata) (*metadata.Metadata, error) { return mergedView(m), nil }
	t.Cleanup(func() { mergedMeta = old })
}

// runTransformCmd runs transform's RunE with stdin and returns stdout.
func runTransformCmd(t *testing.T, stdin string, args ...string) (string, error) {
	t.Helper()
	var out, errOut bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)
	transformCmd.SetErr(&errOut)
	transformCmd.SetIn(strings.NewReader(stdin))
	t.Cleanup(func() { transformCmd.SetErr(nil) })
	err := transformCmd.RunE(transformCmd, args)
	return out.String(), err
}

// touch creates a file with content and returns its path slash-separated, so messages that embed it are OS-independent.
func touch(t *testing.T, path, content string) string {
	t.Helper()
	require.NoError(t, os.MkdirAll(filepath.Dir(path), 0o755))
	require.NoError(t, os.WriteFile(path, []byte(content), 0o644))
	return filepath.ToSlash(path)
}

// goldenItems builds three inputs on disk with fixed gathered metadata: a single M4B (chapters, series, title needing a suggestion),
// a multi-file MP3 item, and a split M4B (refused without --merge). Disc releases are refused (TestTransform_DryRunDiscRelease).
func goldenItems(t *testing.T, root string) (m4b, mp3, split string, byPath map[string]*metadata.Metadata) {
	t.Helper()
	m4b = touch(t, filepath.Join(root, "in", "Kings", "book.m4b"), "m4b-bytes")
	mp3 = filepath.ToSlash(filepath.Join(root, "in", "Stories"))
	d1a := touch(t, filepath.Join(mp3, "01 Intro.mp3"), "a")
	d1b := touch(t, filepath.Join(mp3, "02 Night.mp3"), "bb")
	d2a := touch(t, filepath.Join(mp3, "03 Day.mp3"), "ccc")
	split = filepath.ToSlash(filepath.Join(root, "in", "Split"))
	p1 := touch(t, filepath.Join(split, "part1.m4b"), "p1")
	p2 := touch(t, filepath.Join(split, "part2.m4b"), "p2")

	ch := func(title string, from, to time.Duration) metadata.Chapter {
		return metadata.Chapter{Title: title, Start: from, End: to}
	}
	byPath = map[string]*metadata.Metadata{
		m4b: {
			OriginalPath: m4b, MetadataOrigin: metadata.OriginFileMetadata,
			Author: []string{"Brandon Sanderson"}, Title: "the way of kings: the stormlight archive", Year: 2010,
			Narrator: []string{"Michael Kramer", "Kate Reading"}, Language: "eng", ASIN: "B003P2WO5E",
			Series: []metadata.SeriesEntry{{Name: "The Stormlight Archive", Part: "1"}}, Publisher: []string{"Macmillan Audio"},
			Genre: []string{"Fantasy", "Epic"}, Description: "Roshar is a world of stone and storms.",
			CoverImage: tinyPNG, CoverMIME: "image/png",
			Tracks: []metadata.Track{{
				Path: m4b, Container: "M4B", Codec: "AAC", Bitrate: 64, DurationMs: 3_600_000, AudioBytes: 28_800_000,
				Chapters: []metadata.Chapter{ch("Prelude", 0, 30*time.Minute), ch("Chapter 1", 30*time.Minute, time.Hour)}, ChapterSource: metadata.ChapterSourceQT,
			}},
		},
		mp3: {
			OriginalPath: mp3, MetadataOrigin: metadata.OriginFileMetadata,
			Author: []string{"A. Writer"}, Title: "Short Stories", Year: 2001, Narrator: []string{"N. Reader"}, Language: "eng",
			ISBN: "9780306406157", CoverImage: tinyPNG, CoverMIME: "image/png",
			Tracks: []metadata.Track{
				{Path: d1a, PartNumber: 1, Codec: "MP3", Bitrate: 64, DurationMs: 60_000, AudioBytes: 480_000, Chapters: []metadata.Chapter{ch("Intro", 0, time.Minute)}},
				{Path: d1b, PartNumber: 2, Codec: "MP3", Bitrate: 64, DurationMs: 60_000, AudioBytes: 480_000, Chapters: []metadata.Chapter{ch("Night", 0, time.Minute)}},
				{Path: d2a, PartNumber: 3, Codec: "MP3", Bitrate: 64, DurationMs: 60_000, AudioBytes: 480_000, Chapters: []metadata.Chapter{ch("Day", 0, time.Minute)}},
			},
		},
		split: {
			OriginalPath: split, MetadataOrigin: metadata.OriginFileMetadata,
			Author: []string{"Jane Doe"}, Title: "Split Book", Year: 2020, Narrator: []string{"Joe Reader"}, Language: "eng",
			ASIN: "B000000001", CoverImage: tinyPNG, CoverMIME: "image/png",
			Tracks: []metadata.Track{
				{Path: p1, PartNumber: 1, Container: "M4B", Codec: "AAC", Bitrate: 64, DurationMs: 1_000, AudioBytes: 8_000},
				{Path: p2, PartNumber: 2, Container: "M4B", Codec: "AAC", Bitrate: 64, DurationMs: 1_000, AudioBytes: 8_000},
			},
		},
	}
	return m4b, mp3, split, byPath
}

// setupGolden wires config, fakes and the three items under one temp root.
func setupGolden(t *testing.T) (root, m4b, mp3, split string) {
	t.Helper()
	logger = logging.New(false)
	setTestConfig(t)
	root = t.TempDir()
	cfg.OutputDir = filepath.Join(root, "out")
	cfg.SessionDir = filepath.Join(root, "sessions")
	cfg.Offline = true
	m4b, mp3, split, byPath := goldenItems(t, root)
	stubGather(t, byPath)
	stubPreflight(t, func(path string) normaliseNote {
		n := normaliseNote{File: path}
		if filepath.Base(path) == "book.m4b" {
			n.Reasons = []string{"mdta_metadata: /moov/udta/meta handler \"mdta\", keys true"}
		}
		return n
	})
	return root, m4b, mp3, split
}

// normaliseGolden replaces the temp root so the document is stable across runs and OSes.
func normaliseGolden(out, root string) string {
	escaped, _ := json.Marshal(root) // a native path as it appears inside a JSON string
	out = strings.ReplaceAll(out, strings.Trim(string(escaped), `"`), "$TMP")
	return strings.ReplaceAll(out, filepath.ToSlash(root), "$TMP")
}

func TestTransform_DryRunJSON_Golden(t *testing.T) {
	root, m4b, mp3, split := setupGolden(t)
	setTransformFlag(t, "dry-run", "true")
	setTransformFlag(t, "json", "true")

	out, err := runTransformCmd(t, "", m4b, mp3, split)
	require.NoError(t, err, "a dry run exits 0 even when a real run would refuse")
	got := normaliseGolden(out, root)

	golden := filepath.Join("testdata", "transform", "dry-run.golden.json")
	if *updateGolden {
		require.NoError(t, os.MkdirAll(filepath.Dir(golden), 0o755))
		require.NoError(t, os.WriteFile(golden, []byte(got), 0o644))
	}
	want, err := os.ReadFile(golden)
	require.NoError(t, err, "run with -update to create %s", golden)
	assert.Equal(t, strings.ReplaceAll(string(want), "\r\n", "\n"), got, "dry-run JSON drifted; rerun with -update if intended")

	// stability: a second run is byte-identical
	out2, err := runTransformCmd(t, "", m4b, mp3, split)
	require.NoError(t, err)
	assert.Equal(t, got, normaliseGolden(out2, root))

	// and nothing was written anywhere
	assert.NoDirExists(t, cfg.OutputDir)
	assert.NoDirExists(t, cfg.SessionDir, "a dry run saves no session")
}

func TestTransform_DryRunJSON_Shape(t *testing.T) {
	_, m4b, mp3, split := setupGolden(t)
	setTransformFlag(t, "dry-run", "true")
	setTransformFlag(t, "json", "true")
	out, err := runTransformCmd(t, "", m4b, mp3, split)
	require.NoError(t, err)

	var rep transformReport
	require.NoError(t, json.Unmarshal([]byte(out), &rep))
	assert.Equal(t, transformReportVersion, rep.Version)
	assert.True(t, rep.DryRun)
	require.Len(t, rep.Items, 3)

	single := rep.Items[0]
	assert.Equal(t, statusPlanned, single.Status)
	require.NotNil(t, single.Plan)
	assert.Equal(t, "single", single.Plan.Layout)
	assert.True(t, single.Plan.CoverEmbedded)
	assert.Empty(t, single.Plan.CoverFile)
	assert.Contains(t, single.Plan.Root, "The Way of Kings (2010)", "title case + subtitle split applied")
	require.Len(t, single.Plan.Files, 1)
	assert.True(t, single.Plan.Files[0].Normalise)
	assert.Equal(t, single.Plan.Root+".m4b", single.Plan.Files[0].Path)
	keys := tagKeys(single.Tags)
	assert.Contains(t, keys, "©nam")
	assert.Contains(t, keys, "mdhd")
	assert.Contains(t, keys, "----:com.apple.iTunes:ZENTAG")
	assert.NotContains(t, keys, "----:com.apple.iTunes:SUBTITLE", "clean slate: no SUBTITLE freeform in M4B")
	assert.NotContains(t, keys, "©cmt")
	assert.Len(t, single.Plan.Chapters, 2)

	multi := rep.Items[1]
	require.NotNil(t, multi.Plan)
	assert.Equal(t, "multi", multi.Plan.Layout)
	assert.Empty(t, multi.Plan.Dirs)
	assert.Equal(t, "cover.jpg", multi.Plan.CoverFile, "the loose cover is always cover.jpg, even from a PNG")
	assert.False(t, multi.Plan.CoverEmbedded, "no embedded pictures in MP3 by default")
	require.Len(t, multi.Plan.Files, 3)
	assert.True(t, strings.HasPrefix(multi.Plan.Files[2].Path, "3. "), "PartNumber: %s", multi.Plan.Files[2].Path)
	assert.Equal(t, []plannedTag{{Field: "track", Key: "TRCK", Value: "3/3"}}, multi.Plan.Files[2].Tags)
	assert.NotContains(t, tagKeys(multi.Tags), "APIC")

	splitRep := rep.Items[2]
	assert.Equal(t, statusPlanned, splitRep.Status)
	assert.Contains(t, splitRep.Error, "--merge", "a real run would refuse; the dry run says why")
}

func tagKeys(tags []plannedTag) []string {
	var out []string
	for _, t := range tags {
		out = append(out, t.Key)
	}
	return out
}

// A disc release is refused; a dry run reports the refusal and exits 0, like every other refusal.
func TestTransform_DryRunDiscRelease(t *testing.T) {
	root, _, _, _ := setupGolden(t)
	disc := filepath.ToSlash(filepath.Join(root, "in", "Discs"))
	touch(t, filepath.Join(disc, "Disc 1.m4b"), "d1")
	touch(t, filepath.Join(disc, "Disc 2.m4b"), "d2")
	setTransformFlag(t, "dry-run", "true")
	setTransformFlag(t, "json", "true")

	out, err := runTransformCmd(t, "", disc)
	require.NoError(t, err)
	var rep transformReport
	require.NoError(t, json.Unmarshal([]byte(out), &rep))
	require.Len(t, rep.Items, 1)
	assert.Equal(t, statusPlanned, rep.Items[0].Status)
	assert.Nil(t, rep.Items[0].Plan)
	assert.Contains(t, rep.Items[0].Error, "does not support disc releases")
	assert.NoDirExists(t, cfg.OutputDir)
}

func TestTransform_DryRunText(t *testing.T) {
	_, m4b, _, _ := setupGolden(t)
	setTransformFlag(t, "dry-run", "true")
	out, err := runTransformCmd(t, "", m4b)
	require.NoError(t, err)
	for _, want := range []string{"Plan for ", "Layout:   single", "Files:", "Cover:    embedded", "Chapters: 2 (from qt)",
		"Normalise book.m4b: mdta_metadata", "©ART", "(required)", "Planned-output violations:", "Dry run: nothing written."} {
		assert.Contains(t, out, want)
	}
	assert.NoDirExists(t, cfg.OutputDir)
}

func TestTransform_MergeFlagPlansOneFile(t *testing.T) {
	_, _, _, split := setupGolden(t)
	stubMerged(t)
	setTransformFlag(t, "dry-run", "true")
	setTransformFlag(t, "json", "true")
	setTransformFlag(t, "merge", "true")
	out, err := runTransformCmd(t, "", split)
	require.NoError(t, err)
	var rep transformReport
	require.NoError(t, json.Unmarshal([]byte(out), &rep))
	it := rep.Items[0]
	assert.Empty(t, it.Error)
	require.NotNil(t, it.Plan)
	assert.True(t, it.Plan.Merge)
	assert.Equal(t, "single", it.Plan.Layout)
	require.Len(t, it.Plan.Files, 1)
	assert.Len(t, it.Plan.Files[0].Sources, 2)
	assert.Equal(t, []chapterReport{{Title: "Chapter 1", StartMs: 0, EndMs: 1000}, {Title: "Chapter 2", StartMs: 1000, EndMs: 2000}}, it.Plan.Chapters)
}

func TestTransform_YesRefusals(t *testing.T) {
	cases := map[string]struct {
		mutate func(m *metadata.Metadata)
		flags  map[string]string
		item   func(m4b, mp3, split string) string
		want   []string
	}{
		"split without --merge": {item: func(_, _, s string) string { return s }, want: []string{"--merge"}},
		"parts cannot merge":    {item: func(_, _, s string) string { return s }, flags: map[string]string{"merge": "true"}, want: []string{"cannot merge"}},
		"missing narrator":      {item: func(m, _, _ string) string { return m }, mutate: func(m *metadata.Metadata) { m.Narrator = nil }, want: []string{"narrator"}},
		"missing cover":         {item: func(_, d, _ string) string { return d }, mutate: func(m *metadata.Metadata) { m.CoverImage = nil }, want: []string{"cover (--cover)", "required fields are missing"}},
		"missing keys":          {item: func(_, d, _ string) string { return d }, mutate: func(m *metadata.Metadata) { m.ISBN = "" }, want: []string{"--isbn or --asin"}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root := t.TempDir()
			logger = logging.New(false)
			setTestConfig(t)
			cfg.OutputDir, cfg.SessionDir, cfg.Offline = filepath.Join(root, "out"), filepath.Join(root, "s"), true
			fakeFreeBytes(t, 1<<40, nil)
			m4b, mp3, split, byPath := goldenItems(t, root)
			item := tc.item(m4b, mp3, split)
			if tc.mutate != nil {
				tc.mutate(byPath[item])
			}
			stubGather(t, byPath)
			stubPreflight(t, func(p string) normaliseNote { return normaliseNote{File: p} })
			setTransformFlag(t, "yes", "true")
			for k, v := range tc.flags {
				setTransformFlag(t, k, v)
			}
			_, err := runTransformCmd(t, "", item)
			require.Error(t, err)
			for _, w := range tc.want {
				assert.Contains(t, err.Error(), w)
			}
			entries, _ := os.ReadDir(cfg.OutputDir)
			for _, e := range entries {
				assert.NotContains(t, e.Name(), "Book", "refused run writes nothing visible")
				assert.False(t, strings.HasPrefix(e.Name(), stagingPrefix), "no staging left: %s", e.Name())
			}
		})
	}
}

// TestTransform_DolbyNeedsForceRemux (E8): the refusal names --force-remux and writes nothing.
func TestTransform_DolbyNeedsForceRemux(t *testing.T) {
	_, m4b, _, _ := setupGolden(t)
	fakeFreeBytes(t, 1<<40, nil)
	stubWriteM4B(t)
	stubPreflightOpts(t, func(p string, o writers.Options) normaliseNote {
		n := normaliseNote{File: p, Dolby: true, Reasons: []string{"fragmented: moof present"}, Recipe: "R-N"}
		if !o.ForceRemux {
			n.refuse = fmt.Errorf("%w: Dolby audio needs normalisation; rerun with --force-remux to allow it", writers.ErrRefused)
		}
		return n
	})
	setTransformFlag(t, "yes", "true")

	_, err := runTransformCmd(t, "", m4b)
	require.ErrorIs(t, err, writers.ErrRefused)
	assert.Contains(t, err.Error(), "--force-remux")
	assert.NoDirExists(t, cfg.OutputDir, "refused before any staging")

	setTransformFlag(t, "force-remux", "true")
	out, err := runTransformCmd(t, "", m4b)
	require.NoError(t, err)
	assert.Contains(t, out, "Wrote")
}

func TestTransform_DRMRefusedEvenWithForce(t *testing.T) {
	_, m4b, _, _ := setupGolden(t)
	stubPreflight(t, func(p string) normaliseNote {
		return normaliseNote{File: p, DRM: true, refuse: fmt.Errorf("%w: DRM-protected audio", writers.ErrRefused)}
	})
	setTransformFlag(t, "yes", "true")
	setTransformFlag(t, "force-remux", "true")
	_, err := runTransformCmd(t, "", m4b)
	require.ErrorIs(t, err, writers.ErrRefused)
	assert.Contains(t, err.Error(), "DRM")
}

func TestTransform_YesWritesUnattendedViaStaging(t *testing.T) {
	_, m4b, mp3, _ := setupGolden(t)
	fakeFreeBytes(t, 1<<40, nil)
	calls := stubWriteM4B(t)
	stubPreflight(t, func(p string) normaliseNote { return normaliseNote{File: p} })
	setTransformFlag(t, "yes", "true")
	setTransformFlag(t, "json", "true")

	out, err := runTransformCmd(t, "", m4b, mp3) // stdin is empty: --yes must never read it
	require.NoError(t, err, out)
	var rep transformReport
	require.NoError(t, json.Unmarshal([]byte(out), &rep))
	require.Len(t, rep.Items, 2)
	for _, it := range rep.Items {
		assert.Equal(t, statusWritten, it.Status, it.Error)
		assert.DirExists(t, filepath.FromSlash(it.OutputDir))
		require.NotNil(t, it.Check, "the output was checked")
		assert.NotEmpty(t, it.Written)
	}
	require.Len(t, calls.requests, 2)
	for _, req := range calls.requests {
		assert.True(t, strings.HasPrefix(filepath.Base(filepath.Dir(req.StagingDir)), stagingPrefix), "engines write into staging: %s", req.StagingDir)
		assert.Equal(t, req.Plan.Root, filepath.Base(req.StagingDir))
	}
	multi := filepath.FromSlash(rep.Items[1].OutputDir)
	assert.FileExists(t, filepath.Join(multi, filepath.FromSlash(rep.Items[1].Plan.Files[2].Path)))
	assert.FileExists(t, filepath.Join(multi, "cover.jpg"))

	entries, err := os.ReadDir(cfg.OutputDir)
	require.NoError(t, err)
	assert.Len(t, entries, 2, "two items, no staging dirs")
	st, found, err := sessionLoadState(m4b)
	require.NoError(t, err)
	require.True(t, found)
	assert.Empty(t, st, "staging record cleared after the rename")
}

func TestTransform_FixableViolationAfterWriteFails(t *testing.T) {
	_, m4b, _, _ := setupGolden(t)
	fakeFreeBytes(t, 1<<40, nil)
	stubWriteM4B(t)
	postCheck = func(_ context.Context, _ *ffmpeg.Wrapper, _ *mediainfo.Wrapper, dir string) checkReport {
		return checkReport{Path: dir, Violations: []ruleset.Violation{
			{Rule: "required_tags", Severity: ruleset.SeverityTrumpable, Message: "narrator not visible", Fixable: true},
			{Rule: "cover_quality", Severity: ruleset.SeverityWarn, Message: "small"},
		}}
	}
	setTransformFlag(t, "yes", "true")
	out, err := runTransformCmd(t, "", m4b)
	require.ErrorIs(t, err, errFixableRemains, "exit nonzero while a fixable violation remains")
	assert.Contains(t, err.Error(), "required_tags")
	assert.NotContains(t, err.Error(), "cover_quality")
	assert.Contains(t, out, "Wrote")
	assert.Contains(t, out, "Check of the output:")
	assert.Contains(t, out, "narrator not visible")
}

func TestTransform_EngineVerifyFailureKeptOnlyWithKeepFailed(t *testing.T) {
	for _, keep := range []bool{false, true} {
		t.Run(fmt.Sprint(keep), func(t *testing.T) {
			_, m4b, _, _ := setupGolden(t)
			fakeFreeBytes(t, 1<<40, nil)
			stubWriteM4B(t)
			engineWrite = func(_ context.Context, req writers.Request, _ *ffmpeg.Wrapper, _ writers.Options) (*writers.Result, error) {
				p := req.OutputPath(req.Plan.Files[0])
				require.NoError(t, os.WriteFile(p, []byte("bad"), 0o644))
				return nil, &writers.VerifyError{Path: p}
			}
			setTransformFlag(t, "yes", "true")
			if keep {
				setTransformFlag(t, "keep-failed", "true")
			}
			_, err := runTransformCmd(t, "", m4b)
			var ve *writers.VerifyError
			require.ErrorAs(t, err, &ve)
			entries, _ := os.ReadDir(cfg.OutputDir)
			if keep {
				require.Len(t, entries, 1)
				assert.True(t, strings.HasPrefix(entries[0].Name(), stagingPrefix), "--keep-failed keeps the staging copy")
			} else {
				assert.Empty(t, entries)
			}
		})
	}
}

// sessionLoadState returns the recorded staging dir of path's session.
func sessionLoadState(path string) (string, bool, error) {
	data, err := os.ReadDir(cfg.SessionDir)
	if err != nil {
		return "", false, err
	}
	for _, e := range data {
		raw, err := os.ReadFile(filepath.Join(cfg.SessionDir, e.Name()))
		if err != nil {
			return "", false, err
		}
		var f struct {
			Path       string `json:"path"`
			StagingDir string `json:"staging_dir"`
		}
		if json.Unmarshal(raw, &f) == nil && f.Path == path {
			return f.StagingDir, true, nil
		}
	}
	return "", false, nil
}

func TestTransform_MultiplePathsContinueAfterFailure(t *testing.T) {
	root, m4b, _, _ := setupGolden(t)
	fakeFreeBytes(t, 1<<40, nil)
	stubWriteM4B(t)
	setTransformFlag(t, "yes", "true")
	missing := filepath.Join(root, "in", "nope")

	out, err := runTransformCmd(t, "", missing, m4b)
	require.ErrorIs(t, err, errTransformFailed)
	assert.Contains(t, err.Error(), "1 of 2 items")
	assert.Contains(t, out, "Wrote", "the second item still runs")
}

func TestTransform_JSONNeedsUnattendedOffTerminal(t *testing.T) {
	_, m4b, _, _ := setupGolden(t)
	setTransformFlag(t, "json", "true")
	_, err := runTransformCmd(t, "y\n", m4b)
	require.ErrorIs(t, err, errJSONNeedsUnattended)
}

func TestTransform_ExistingOutputNeedsOverwrite(t *testing.T) {
	_, m4b, _, _ := setupGolden(t)
	fakeFreeBytes(t, 1<<40, nil)
	stubWriteM4B(t)
	setTransformFlag(t, "yes", "true")
	_, err := runTransformCmd(t, "", m4b)
	require.NoError(t, err)

	_, err = runTransformCmd(t, "", m4b)
	require.ErrorIs(t, err, errTargetExists)

	setTransformFlag(t, "overwrite", "true")
	out, err := runTransformCmd(t, "", m4b)
	require.NoError(t, err)
	assert.Contains(t, out, "Previous version moved to")
}

func TestBuildItemPlan_TagTables(t *testing.T) {
	logger = logging.New(false)
	setTestConfig(t)
	stubPreflight(t, func(p string) normaliseNote { return normaliseNote{File: p} })
	base := func(codec, container string, n int) *metadata.Metadata {
		m := &metadata.Metadata{
			Author: []string{"A; B", "C"}, Title: "Title", Subtitle: "Sub", Year: 1999, Narrator: []string{"N"}, Language: "fra",
			ASIN: "B000000001", CoverImage: tinyPNG, CoverMIME: "image/png",
		}
		for i := range n {
			m.Tracks = append(m.Tracks, metadata.Track{Path: filepath.Join("in", strings.Repeat("x", i+1)+".f"), PartNumber: i + 1, Codec: codec, Container: container, Bitrate: 64,
				Chapters: []metadata.Chapter{{Title: "Ch", End: time.Minute}}})
		}
		return m
	}
	value := func(tags []plannedTag, key string) (string, bool) {
		i := slices.IndexFunc(tags, func(t plannedTag) bool { return t.Key == key })
		if i < 0 {
			return "", false
		}
		return tags[i].Value, true
	}

	m4b := buildItemPlan(context.Background(), base("AAC", "M4B", 1), transformOptions{})
	v, _ := value(m4b.Tags, "©ART")
	assert.Equal(t, `A\; B;C`, v, "RULES §4 multi-value join with escaping")
	v, _ = value(m4b.Tags, "mdhd")
	assert.Equal(t, "fra", v, "ISO 639-2/T")
	_, ok := value(m4b.Tags, "----:com.apple.iTunes:SUBTITLE")
	assert.False(t, ok)
	_, ok = value(m4b.Tags, "----:com.apple.iTunes:ISBN")
	assert.False(t, ok, "empty optional tags are not planned")
	v, _ = value(m4b.Tags, "----:com.apple.iTunes:ZENTAG")
	assert.Equal(t, "dev", v)
	assert.Nil(t, m4b.FileTags, "no trkn for single M4B")

	mp3 := buildItemPlan(context.Background(), base("MP3", "", 2), transformOptions{EmbedCoverMultifile: true})
	v, _ = value(mp3.Tags, "TIT3")
	assert.Equal(t, "Sub", v)
	_, ok = value(mp3.Tags, "APIC")
	assert.True(t, ok, "embed_cover_multifile re-enables APIC")
	assert.Equal(t, []plannedTag{{Field: "track", Key: "TRCK", Value: "2/2"}}, mp3.FileTags[1])

	flac := buildItemPlan(context.Background(), base("FLAC", "", 1), transformOptions{ExtraTags: tagwrite.ExtraTags{FLAC: []string{"COMMENT=kept on purpose"}}})
	v, _ = value(flac.Tags, "LANGUAGE")
	assert.Equal(t, "fra", v)
	v, _ = value(flac.Tags, "COMMENT")
	assert.Equal(t, "kept on purpose", v, "extra_tags appended")
	_, ok = value(flac.Tags, "PICTURE")
	assert.False(t, ok)
	for _, tg := range flac.Tags {
		if tg.Key == "AUTHOR" || tg.Key == "LANGUAGE" {
			assert.True(t, tg.Required, tg.Key)
		}
	}
}

func TestBuildItemPlan_FLACMD5Fix(t *testing.T) {
	logger = logging.New(false)
	setTestConfig(t)
	bad := false
	m := &metadata.Metadata{Author: []string{"A"}, Title: "T", Year: 2000, Narrator: []string{"N"}, Language: "eng", ASIN: "B000000001",
		Tracks: []metadata.Track{
			{Path: "1.flac", PartNumber: 1, Codec: "FLAC", FLACMD5: strings.Repeat("0", 32)},
			{Path: "2.flac", PartNumber: 2, Codec: "FLAC", FLACMD5: "0123456789abcdef0123456789abcdef"},
			{Path: "3.flac", PartNumber: 3, Codec: "FLAC", FLACMD5: "0123456789abcdef0123456789abcdef", FLACMD5Match: &bad},
		}}
	plain := buildItemPlan(context.Background(), m, transformOptions{})
	assert.Equal(t, []int{0, 2}, plain.FLACFix, "broken MD5s are always reported")
	assert.False(t, plain.ReencodeFLAC, "re-encoded only with --fix-flac-md5 or the prompt")
	assert.True(t, buildItemPlan(context.Background(), m, transformOptions{FixFLACMD5: true}).ReencodeFLAC)
}

func TestMissingRequired(t *testing.T) {
	full := &metadata.Metadata{Author: []string{"A"}, Title: "T", Year: 2000, Narrator: []string{"N"}, Language: "eng", ISBN: "9780306406157", CoverImage: tinyPNG}
	assert.Empty(t, missingRequired(full))
	assert.Equal(t, []string{"author", "title", "year", "narrator", "language", "isbn|asin", "cover"},
		missingRequired(&metadata.Metadata{Author: []string{" "}, Language: "und"}))
}

func TestMergedView_OffsetsChaptersAndSumsDurations(t *testing.T) {
	m := &metadata.Metadata{Tracks: []metadata.Track{
		{Path: "a.m4b", Container: "M4B", DurationMs: 60_000, AudioBytes: 10, Chapters: []metadata.Chapter{{Title: "A1", End: 30 * time.Second}, {Title: "A2", Start: 30 * time.Second, End: time.Minute}}},
		{Path: "b.m4b", Container: "M4B", DurationMs: 30_000, AudioBytes: 5},
	}}
	v := mergedView(m)
	require.Len(t, v.Tracks, 1)
	assert.Equal(t, int64(90_000), v.Tracks[0].DurationMs)
	assert.Equal(t, int64(15), v.Tracks[0].AudioBytes)
	assert.Equal(t, []metadata.Chapter{
		{Title: "A1", End: 30 * time.Second},
		{Title: "A2", Start: 30 * time.Second, End: time.Minute},
		{Title: "Chapter 2", Start: time.Minute, End: 90 * time.Second},
	}, v.Tracks[0].Chapters)
	assert.Len(t, m.Tracks, 2, "input untouched")
}

func TestVerifyPlannedFiles(t *testing.T) {
	dir := t.TempDir()
	ip := &itemPlan{Meta: &metadata.Metadata{CoverImage: tinyPNG}, Plan: &plan.Plan{Dirs: []string{"Disc 1"}, Files: []plan.File{{RelPath: "Disc 1/a.mp3"}}, CoverFile: "cover.jpg"}}
	assert.ErrorContains(t, verifyPlannedFiles(context.Background(), dir, ip), "missing Disc 1/a.mp3")
	touch(t, filepath.Join(dir, "Disc 1", "a.mp3"), "x")
	touch(t, filepath.Join(dir, "cover.jpg"), "")
	assert.ErrorContains(t, verifyPlannedFiles(context.Background(), dir, ip), "empty cover.jpg")
	touch(t, filepath.Join(dir, "cover.jpg"), "jpg")
	assert.NoError(t, verifyPlannedFiles(context.Background(), dir, ip))
	touch(t, filepath.Join(dir, "extra.nfo"), "x")
	assert.ErrorContains(t, verifyPlannedFiles(context.Background(), dir, ip), "unexpected extra.nfo")
}

func TestOptionsFromFlags(t *testing.T) {
	setTestConfig(t)
	cfg.Offline, cfg.VerifyDeep, cfg.M4BChapterWriter, cfg.EmbedCoverMultifile = true, true, config.ChapterWriterFFmpeg, true
	for _, f := range []string{"yes", "dry-run", "merge", "fix-flac-md5", "audnexus-chapters", "overwrite", "force-remux", "keep-failed", "refresh"} {
		setTransformFlag(t, f, "true")
	}
	setTransformFlag(t, "region", "uk")
	o, err := optionsFromFlags(transformCmd)
	require.NoError(t, err)
	assert.Equal(t, transformOptions{
		Yes: true, DryRun: true, Merge: true, FixFLACMD5: true, AudnexusChapters: true, Overwrite: true, ForceRemux: true,
		KeepFailed: true, Refresh: true, Deep: true, Region: "uk", Offline: true, ChapterWriter: "ffmpeg", EmbedCoverMultifile: true,
	}, o)
	assert.True(t, o.unattended())
	assert.False(t, o.interactive(transformCmd))
}

func TestPreWriteGate_MissingFieldsExplainAnUnplannableLayout(t *testing.T) {
	logger = logging.New(false)
	setTestConfig(t)
	stubPreflight(t, func(p string) normaliseNote { return normaliseNote{File: p} })
	m := &metadata.Metadata{Title: "T", Year: 2000, Narrator: []string{"N"}, Language: "eng", ASIN: "B000000001", CoverImage: tinyPNG,
		Tracks: []metadata.Track{{Path: "a.m4b", Container: "M4B", Codec: "AAC", Bitrate: 64}}}
	ip := buildItemPlan(context.Background(), m, transformOptions{})
	require.Error(t, ip.PlanErr)
	err := preWriteGate("item", ip, transformOptions{}) // not --yes: still names the flag instead of the naming error
	require.ErrorIs(t, err, errMissingRequired)
	assert.Contains(t, err.Error(), "author (--author)")

	m.Author = []string{"A"}
	ip = buildItemPlan(context.Background(), m, transformOptions{})
	assert.NoError(t, preWriteGate("item", ip, transformOptions{}))
	m.CoverImage = nil
	ip = buildItemPlan(context.Background(), m, transformOptions{})
	assert.NoError(t, preWriteGate("item", ip, transformOptions{}), "interactive/text runs may write with a gap the user accepted")
	assert.ErrorIs(t, preWriteGate("item", ip, transformOptions{Yes: true}), errMissingRequired)
}
