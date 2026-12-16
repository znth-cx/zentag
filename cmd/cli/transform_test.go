package main

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
	"github.com/znth-cx/zentag/core/plan"
	"github.com/znth-cx/zentag/core/ruleset"
	"github.com/znth-cx/zentag/core/session"
	"github.com/znth-cx/zentag/core/sources/audnexus"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/config"
	"github.com/znth-cx/zentag/internal/logging"
)

func TestTransformCmd_RequiresAtLeastOneArg(t *testing.T) {
	assert.Error(t, transformCmd.Args(transformCmd, []string{}))
	assert.NoError(t, transformCmd.Args(transformCmd, []string{"one", "two"}), "several paths, processed sequentially")
	assert.NoError(t, transformCmd.Args(transformCmd, []string{"/path/to/item"}))
}

// fakeEngineCalls records what the fake engines were asked to write.
type fakeEngineCalls struct {
	requests []writers.Request
	parts    [][]string
	opts     []writers.Options
}

// stubWriteM4B fakes the engines (ItemEngine.Write / Merge): every planned file gets placeholder bytes and the loose
// cover is written, inside the request's StagingDir, so routing/session/naming tests need no real media. It also makes the
// post-write check report a clean item.
func stubWriteM4B(t *testing.T) *fakeEngineCalls {
	t.Helper()
	calls := &fakeEngineCalls{}
	write := func(req writers.Request, opts writers.Options) (*writers.Result, error) {
		calls.requests = append(calls.requests, req)
		calls.opts = append(calls.opts, opts)
		if err := writers.MakeDirs(req); err != nil {
			return nil, err
		}
		res := &writers.Result{}
		for _, f := range req.Plan.Files {
			p := req.OutputPath(f)
			if err := os.WriteFile(p, []byte("fake-audio"), 0o644); err != nil {
				return nil, err
			}
			res.Files = append(res.Files, writers.FileResult{Track: f.Track, Path: p})
		}
		if req.Plan.CoverFile != "" && len(req.Meta.CoverImage) > 0 {
			p := filepath.Join(req.StagingDir, req.Plan.CoverFile)
			if err := os.WriteFile(p, []byte("jpg"), 0o644); err != nil {
				return nil, err
			}
			res.CoverPath = p
		}
		return res, nil
	}
	oldW, oldM, oldC := engineWrite, engineMerge, postCheck
	engineWrite = func(_ context.Context, req writers.Request, _ *ffmpeg.Wrapper, opts writers.Options) (*writers.Result, error) {
		return write(req, opts)
	}
	engineMerge = func(_ context.Context, req writers.Request, parts []string, _ *ffmpeg.Wrapper, opts writers.Options) (*writers.Result, error) {
		calls.parts = append(calls.parts, parts)
		return write(req, opts)
	}
	postCheck = func(_ context.Context, _ *ffmpeg.Wrapper, _ *mediainfo.Wrapper, dir string) checkReport {
		return checkReport{Path: dir, Violations: []ruleset.Violation{}}
	}
	t.Cleanup(func() { engineWrite, engineMerge, postCheck = oldW, oldM, oldC })
	return calls
}

func setTransformFlag(t *testing.T, name, value string) {
	t.Helper()
	require.NoError(t, transformCmd.Flags().Set(name, value))
	t.Cleanup(func() {
		f := transformCmd.Flags().Lookup(name)
		require.NoError(t, f.Value.Set(f.DefValue))
		f.Changed = false
	})
}

func TestUserArgsFromFlags_OnlyChangedFlagsPopulateFields(t *testing.T) {
	setTransformFlag(t, "title", "Custom Title")
	setTransformFlag(t, "year", "2019")

	got, err := userArgsFromFlags(context.Background(), transformCmd)
	require.NoError(t, err)
	assert.Equal(t, metadata.OriginUserArgs, got.MetadataOrigin)
	assert.Equal(t, "Custom Title", got.Title)
	assert.Equal(t, 2019, got.Year)
	assert.Empty(t, got.Author)
	assert.Empty(t, got.Narrator)
}

func TestUserArgsFromFlags_CSVFieldsSplitAndTrimmed(t *testing.T) {
	setTransformFlag(t, "author", "Brandon Sanderson, Co-Author")

	got, err := userArgsFromFlags(context.Background(), transformCmd)
	require.NoError(t, err)
	assert.Equal(t, []string{"Brandon Sanderson", "Co-Author"}, got.Author)
}

func TestUserArgsFromFlags_SeriesPairsNameAndPart(t *testing.T) {
	setTransformFlag(t, "series", "The Stormlight Archive")
	setTransformFlag(t, "series-part", "1")

	got, err := userArgsFromFlags(context.Background(), transformCmd)
	require.NoError(t, err)
	require.Len(t, got.Series, 1)
	assert.Equal(t, metadata.SeriesEntry{Name: "The Stormlight Archive", Part: "1"}, got.Series[0])
}

func TestUserArgsFromFlags_SeriesPartWithoutSeriesErrors(t *testing.T) {
	setTransformFlag(t, "series-part", "1")

	_, err := userArgsFromFlags(context.Background(), transformCmd)
	require.EqualError(t, err, "--series-part requires --series")
}

func TestUserArgsFromFlags_NoFlagsChangedReturnsEmptyMetadata(t *testing.T) {
	got, err := userArgsFromFlags(context.Background(), transformCmd)
	require.NoError(t, err)
	assert.Equal(t, metadata.OriginUserArgs, got.MetadataOrigin)
	assert.Equal(t, "", got.Title)
	assert.Nil(t, got.Author)
	assert.Equal(t, 0, got.Year)
}

func TestResolveASIN_FlagTakesPrecedenceOverFileMetadata(t *testing.T) {
	setTransformFlag(t, "asin", "B0FLAGASIN")
	fileMeta := &metadata.Metadata{ASIN: "B0FILEASIN"}

	assert.Equal(t, "B0FLAGASIN", resolveASIN(transformCmd, fileMeta))
}

func TestResolveASIN_FallsBackToFileMetadata(t *testing.T) {
	fileMeta := &metadata.Metadata{ASIN: "B0FILEASIN"}
	assert.Equal(t, "B0FILEASIN", resolveASIN(transformCmd, fileMeta))
}

func TestResolveASIN_EmptyWhenNeitherPresent(t *testing.T) {
	fileMeta := &metadata.Metadata{}
	assert.Equal(t, "", resolveASIN(transformCmd, fileMeta))
}

func TestSplitCSV_TrimsAndDropsEmpty(t *testing.T) {
	assert.Equal(t, []string{"A", "B"}, splitCSV(" A ,  , B"))
	assert.Nil(t, splitCSV(""))
}

func TestPromptConflicts_BlankInputUsesRecommended(t *testing.T) {
	conflicts := []metadata.Conflict{
		{Field: "Title", Values: []string{"User Title", "File Title"}, Origins: []metadata.MetadataOrigin{metadata.OriginUserArgs, metadata.OriginFileMetadata}, Recommended: 0},
	}
	in := bufio.NewScanner(strings.NewReader("\n"))
	var out bytes.Buffer

	choices, err := promptConflicts(in, &out, conflicts)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"Title": 0}, choices)
	assert.Contains(t, out.String(), "Field: Title")
	assert.Contains(t, out.String(), "(recommended)")
}

func TestPromptConflicts_ExplicitIndexChoice(t *testing.T) {
	conflicts := []metadata.Conflict{
		{Field: "Title", Values: []string{"User Title", "File Title"}, Origins: []metadata.MetadataOrigin{metadata.OriginUserArgs, metadata.OriginFileMetadata}, Recommended: 0},
	}
	in := bufio.NewScanner(strings.NewReader("1\n"))
	var out bytes.Buffer

	choices, err := promptConflicts(in, &out, conflicts)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"Title": 1}, choices)
}

func TestPromptConflicts_NegativeOneOmits(t *testing.T) {
	conflicts := []metadata.Conflict{
		{Field: "Title", Values: []string{"User Title", "File Title"}, Origins: []metadata.MetadataOrigin{metadata.OriginUserArgs, metadata.OriginFileMetadata}, Recommended: 0},
	}
	in := bufio.NewScanner(strings.NewReader("-1\n"))
	var out bytes.Buffer

	choices, err := promptConflicts(in, &out, conflicts)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"Title": -1}, choices)
}

func TestPromptConflicts_InvalidInputReprompts(t *testing.T) {
	conflicts := []metadata.Conflict{
		{Field: "Title", Values: []string{"User Title", "File Title"}, Origins: []metadata.MetadataOrigin{metadata.OriginUserArgs, metadata.OriginFileMetadata}, Recommended: 0},
	}
	in := bufio.NewScanner(strings.NewReader("not-a-number\n5\n1\n"))
	var out bytes.Buffer

	choices, err := promptConflicts(in, &out, conflicts)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"Title": 1}, choices)
	assert.Contains(t, out.String(), "invalid choice")
}

func TestPromptConflicts_MultipleConflictsEachPrompted(t *testing.T) {
	conflicts := []metadata.Conflict{
		{Field: "Title", Values: []string{"A", "B"}, Origins: []metadata.MetadataOrigin{metadata.OriginUserArgs, metadata.OriginFileMetadata}, Recommended: 0},
		{Field: "Year", Values: []string{"2010", "2011"}, Origins: []metadata.MetadataOrigin{metadata.OriginUserArgs, metadata.OriginFileMetadata}, Recommended: 0},
	}
	in := bufio.NewScanner(strings.NewReader("0\n1\n"))
	var out bytes.Buffer

	choices, err := promptConflicts(in, &out, conflicts)
	require.NoError(t, err)
	assert.Equal(t, map[string]int{"Title": 0, "Year": 1}, choices)
}

func TestConfirmProceed_YAnswersTrue(t *testing.T) {
	in := bufio.NewScanner(strings.NewReader("y\n"))
	var out bytes.Buffer

	proceed, err := confirmProceed(in, &out, "summary text")
	require.NoError(t, err)
	assert.True(t, proceed)
	assert.Contains(t, out.String(), "summary text")
	assert.Contains(t, out.String(), "Proceed?")
}

func TestConfirmProceed_YesAnswersTrue(t *testing.T) {
	in := bufio.NewScanner(strings.NewReader("yes\n"))
	var out bytes.Buffer

	proceed, err := confirmProceed(in, &out, "summary text")
	require.NoError(t, err)
	assert.True(t, proceed)
}

func TestConfirmProceed_NAnswersFalse(t *testing.T) {
	in := bufio.NewScanner(strings.NewReader("n\n"))
	var out bytes.Buffer

	proceed, err := confirmProceed(in, &out, "summary text")
	require.NoError(t, err)
	assert.False(t, proceed)
}

func TestConfirmProceed_BlankAnswersFalse(t *testing.T) {
	in := bufio.NewScanner(strings.NewReader("\n"))
	var out bytes.Buffer

	proceed, err := confirmProceed(in, &out, "summary text")
	require.NoError(t, err)
	assert.False(t, proceed)
}

func TestSummarizeMetadata_IncludesKeyFieldsAndViolations(t *testing.T) {
	meta := &metadata.Metadata{
		Author:   []string{"Brandon Sanderson"},
		Title:    "The Way of Kings",
		Year:     2010,
		Narrator: []string{"Michael Kramer"},
		Language: "en",
		Source:   metadata.ReleaseSourceWEB,
	}
	violations := []ruleset.Violation{{Rule: "primary_keys", Severity: ruleset.SeverityProhibited, Message: "no ISBN or ASIN"}}

	summary, err := summarizeMetadata(meta, violations)
	require.NoError(t, err)
	assert.Contains(t, summary, "Brandon Sanderson")
	assert.Contains(t, summary, "The Way of Kings")
	assert.Contains(t, summary, "2010")
	assert.Contains(t, summary, "Michael Kramer")
	assert.Contains(t, summary, "no ISBN or ASIN")
	assert.Contains(t, summary, "Cover: none")
}

func TestSummarizeMetadata_NoViolationsSaysSo(t *testing.T) {
	meta := &metadata.Metadata{Author: []string{"A"}, Title: "T", Narrator: []string{"N"}}
	summary, err := summarizeMetadata(meta, nil)
	require.NoError(t, err)
	assert.Contains(t, summary, "No rule violations found.")
}

func TestSummarizeMetadata_CoverPresentShowsMIMEAndSize(t *testing.T) {
	meta := &metadata.Metadata{
		Author:     []string{"A"},
		Title:      "T",
		Narrator:   []string{"N"},
		CoverImage: []byte{1, 2, 3, 4, 5},
		CoverMIME:  "image/jpeg",
	}
	summary, err := summarizeMetadata(meta, nil)
	require.NoError(t, err)
	assert.Contains(t, summary, "Cover: found (image/jpeg, 5 bytes)")
}

func TestWritePlanned_RoutesToItemEngineWithOptions(t *testing.T) {
	calls := stubWriteM4B(t)
	meta := &metadata.Metadata{Title: "Some Book", CoverImage: []byte{1}, Tracks: []metadata.Track{
		{Path: "a.mp3", Codec: "MP3", PartNumber: 1}, {Path: "b.mp3", Codec: "MP3", PartNumber: 2}}}
	p := &plan.Plan{Root: "R", Layout: plan.LayoutMulti, CoverFile: "cover.jpg",
		Files: []plan.File{{Track: 0, RelPath: "1. a.mp3"}, {Track: 1, RelPath: "2. b.mp3"}}}
	dir := t.TempDir()
	opts := transformOptions{ChapterWriter: "ffmpeg", EmbedCoverMultifile: true, ForceRemux: true, FixFLACMD5: true, KeepFailed: true, Deep: true,
		ExtraTags: tagwrite.ExtraTags{MP3: []string{"TXXX:NOTE=x"}}}

	res, err := writePlanned(context.Background(), nil, &itemPlan{Meta: meta, Plan: p, Sources: meta.Tracks}, dir, opts)
	require.NoError(t, err)
	require.Len(t, calls.requests, 1)
	assert.Equal(t, dir, calls.requests[0].StagingDir, "engines write into the staging item dir")
	assert.Same(t, p, calls.requests[0].Plan)
	assert.Equal(t, writers.Options{ChapterWriter: "ffmpeg", EmbedCoverMultifile: true, ForceRemux: true, FixFLACMD5: true, KeepFailed: true, Deep: true,
		ExtraTags: tagwrite.ExtraTags{MP3: []string{"TXXX:NOTE=x"}}}, calls.opts[0])
	assert.Empty(t, calls.parts)
	assert.Len(t, res.Files, 2)
	assert.FileExists(t, filepath.Join(dir, "cover.jpg"))
}

func TestWritePlanned_MergeSendsPartsInOrder(t *testing.T) {
	calls := stubWriteM4B(t)
	sources := []metadata.Track{{Path: "p1.m4b", Container: "M4B"}, {Path: "p2.m4b", Container: "M4B"}}
	merged := &metadata.Metadata{Tracks: []metadata.Track{{Path: "p1.m4b", Container: "M4B"}}}
	p := &plan.Plan{Root: "R", Layout: plan.LayoutSingle, Files: []plan.File{{Track: 0, RelPath: "R.m4b"}}}
	_, err := writePlanned(context.Background(), nil, &itemPlan{Meta: merged, Plan: p, Merge: true, Sources: sources}, t.TempDir(), transformOptions{})
	require.NoError(t, err)
	assert.Equal(t, [][]string{{"p1.m4b", "p2.m4b"}}, calls.parts)
}

func TestWritePlanned_InvalidChapterWriter(t *testing.T) {
	stubWriteM4B(t)
	p := &plan.Plan{Root: "R", Files: []plan.File{{RelPath: "R.m4b"}}}
	_, err := writePlanned(context.Background(), nil, &itemPlan{Meta: &metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B"}}}, Plan: p},
		t.TempDir(), transformOptions{ChapterWriter: "mp4box"})
	assert.Error(t, err)
}

func TestFixableFailures(t *testing.T) {
	vs := []ruleset.Violation{
		{Rule: "naming", Severity: ruleset.SeverityTrumpable, Fixable: true},
		{Rule: "naming", Severity: ruleset.SeverityTrumpable, Fixable: true},
		{Rule: "isbn_prefer_13", Severity: ruleset.SeverityWarn, Fixable: true},
		{Rule: "bitrate", Severity: ruleset.SeverityUpgradable, Fixable: false},
	}
	assert.Equal(t, []string{"naming"}, fixableFailures(vs), "only fixable non-warn findings fail transform")
	assert.Empty(t, fixableFailures(nil))
}

// fakeTransformFfmpegRunner: chapter calls return chaptersJSON; a
// cover-extraction output path (image ext, or ".img") serves from
// coverBytes keyed by input path; every other call writes placeholder
// bytes so callers can assert the file exists without real ffmpeg.
type fakeTransformFfmpegRunner struct {
	chaptersJSON string
	coverBytes   map[string][]byte
}

func (f *fakeTransformFfmpegRunner) Run(_ context.Context, _ string, args []string) ([]byte, error) {
	for _, a := range args {
		if a == "-show_chapters" {
			return []byte(f.chaptersJSON), nil
		}
	}
	outPath := args[len(args)-1]
	switch strings.ToLower(filepath.Ext(outPath)) {
	case ".jpg", ".jpeg", ".png", ".img":
		inputPath := args[2]
		data, ok := f.coverBytes[inputPath]
		if !ok || data == nil {
			return nil, errFake("no cover")
		}
		return nil, os.WriteFile(outPath, data, 0o644)
	default:
		if err := os.MkdirAll(filepath.Dir(outPath), 0o755); err != nil {
			return nil, err
		}
		return nil, os.WriteFile(outPath, []byte("fake-audio"), 0o644)
	}
}

func setTransformTestConfig(t *testing.T) {
	t.Helper()
	setTestConfig(t)
	cfg.OutputDir = t.TempDir()
	// isolate sessions per test: no cwd litter, no stray resume trigger.
	cfg.SessionDir = t.TempDir()
}

func swapAudnexusWrapper(t *testing.T, w *audnexus.Wrapper) {
	t.Helper()
	old := newAudnexusWrapper
	newAudnexusWrapper = func(string) *audnexus.Wrapper { return w }
	t.Cleanup(func() { newAudnexusWrapper = old })
}

// transformM4BFixture: clean single-file m4b fixture, mirrors
// check_test.go's dirtyFixture but with a clean tag set and a runner
// that writes real output files.
func transformM4BFixture(t *testing.T) (filePath string, cover []byte) {
	t.Helper()
	dir := t.TempDir()
	filePath = filepath.Join(dir, "book.m4b")
	require.NoError(t, os.WriteFile(filePath, nil, 0o644))

	extra := `{"author":"Test Author","narrator":"Test Narrator","isbn":"9780765326355","year":"2020","language":"eng"}`
	cover = pngBytes(t, 100, 100)

	mi := &mediainfo.Wrapper{Runner: &fakeMediainfoRunner{
		responses: map[string]string{filePath: mediainfoJSON(extra, "AAC", "", 64)},
	}}
	fw := &ffmpeg.Wrapper{Runner: &fakeTransformFfmpegRunner{
		chaptersJSON: `{"chapters":[{"start_time":"0.000000","end_time":"60.000000"}]}`,
		coverBytes:   map[string][]byte{filePath: cover},
	}}
	swapWrappers(t, fw, mi)
	stubWriteM4B(t)
	return filePath, cover
}

func expectedM4BMeta() *metadata.Metadata {
	return &metadata.Metadata{
		Author:   []string{"Test Author"},
		Title:    "Test Book",
		Year:     2020,
		Narrator: []string{"Test Narrator"},
		Language: "eng",
		Source:   metadata.ReleaseSourceWEB,
		Tracks:   []metadata.Track{{Container: "M4B", Codec: "AAC", Bitrate: 64}},
	}
}

func TestTransformCmd_RunE_HappyPath_ConfirmedWritesFile(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	filePath, _ := transformM4BFixture(t)

	var out bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)
	transformCmd.SetIn(strings.NewReader("y\n"))

	err := transformCmd.RunE(transformCmd, []string{filePath})
	require.NoError(t, err)
	assert.Contains(t, out.String(), "Wrote")

	dirName, err := naming.DirectoryName(context.Background(), expectedM4BMeta())
	require.NoError(t, err)
	trackName, err := naming.TrackName(context.Background(), expectedM4BMeta(), 0)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(cfg.OutputDir, dirName, trackName+".m4b"))
}

func TestTransformCmd_RunE_ResumesFromSession(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	filePath, _ := transformM4BFixture(t)

	// session must drive the run, not the file's own title "Test Book"
	sessMeta := expectedM4BMeta()
	sessMeta.Title = "Resumed Book"
	sessMeta.Tracks[0].Path = filePath
	require.NoError(t, session.Save(context.Background(), cfg.SessionDir, filePath, sessMeta))

	var out bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)
	transformCmd.SetIn(strings.NewReader("y\n"))

	err := transformCmd.RunE(transformCmd, []string{filePath})
	require.NoError(t, err)

	resumedDir, err := naming.DirectoryName(context.Background(), sessMeta)
	require.NoError(t, err)
	assert.DirExists(t, filepath.Join(cfg.OutputDir, resumedDir))

	fileDir, err := naming.DirectoryName(context.Background(), expectedM4BMeta())
	require.NoError(t, err)
	assert.NoDirExists(t, filepath.Join(cfg.OutputDir, fileDir), "must not use the file's gathered title")
}

func TestTransformCmd_RunE_CleanIgnoresSession(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	filePath, _ := transformM4BFixture(t)

	sessMeta := expectedM4BMeta()
	sessMeta.Title = "Resumed Book"
	sessMeta.Tracks[0].Path = filePath
	require.NoError(t, session.Save(context.Background(), cfg.SessionDir, filePath, sessMeta))

	cleanFlag = true
	t.Cleanup(func() { cleanFlag = false })

	var out bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)
	transformCmd.SetIn(strings.NewReader("y\n"))

	err := transformCmd.RunE(transformCmd, []string{filePath})
	require.NoError(t, err)

	// --clean discards the session, so the run re-gathers the file.
	fileDir, err := naming.DirectoryName(context.Background(), expectedM4BMeta())
	require.NoError(t, err)
	assert.DirExists(t, filepath.Join(cfg.OutputDir, fileDir))
}

func TestTransformCmd_RunE_ConflictPromptThenConfirm(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	filePath, _ := transformM4BFixture(t)
	setTransformFlag(t, "title", "Custom Title")

	var out bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)
	transformCmd.SetIn(strings.NewReader("\ny\n")) // accept recommended title, then confirm

	err := transformCmd.RunE(transformCmd, []string{filePath})
	require.NoError(t, err)

	want := expectedM4BMeta()
	want.Title = "Custom Title"
	dirName, err := naming.DirectoryName(context.Background(), want)
	require.NoError(t, err)
	trackName, err := naming.TrackName(context.Background(), want, 0)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(cfg.OutputDir, dirName, trackName+".m4b"))
}

func TestTransformCmd_RunE_DeclinedConfirmation_NoWrite(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	filePath, _ := transformM4BFixture(t)

	var out bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)
	transformCmd.SetIn(strings.NewReader("n\n"))

	err := transformCmd.RunE(transformCmd, []string{filePath})
	require.NoError(t, err)
	assert.Contains(t, out.String(), "Aborted")

	entries, err := os.ReadDir(cfg.OutputDir)
	require.NoError(t, err)
	assert.Empty(t, entries)
}

func TestTransformCmd_RunE_GatherErrorPropagates(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	missing := filepath.Join(t.TempDir(), "does-not-exist.m4b")

	var out bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)

	err := transformCmd.RunE(transformCmd, []string{missing})
	assert.Error(t, err)
}

// Disc releases are out of scope: transform refuses both layouts before gathering and writes nothing.
func TestTransformCmd_RunE_RefusesDiscReleases(t *testing.T) {
	logger = logging.New(false)
	for name, files := range map[string][]string{
		"disc files": {"Disc 1.m4b", "Disc 2.m4b"},
		"disc dirs":  {filepath.Join("Disc 1", "01.mp3"), filepath.Join("Disc 2", "01.mp3"), "cover.jpg"},
	} {
		t.Run(name, func(t *testing.T) {
			setTransformTestConfig(t)
			root := filepath.Join(t.TempDir(), "Book")
			for _, f := range files {
				require.NoError(t, os.MkdirAll(filepath.Dir(filepath.Join(root, f)), 0o755))
				require.NoError(t, os.WriteFile(filepath.Join(root, f), []byte("x"), 0o644))
			}
			var out bytes.Buffer
			transformCmd.SetContext(context.Background())
			transformCmd.SetOut(&out)
			transformCmd.SetIn(strings.NewReader("y\n"))

			err := transformCmd.RunE(transformCmd, []string{root})
			require.Error(t, err)
			assert.ErrorIs(t, err, errDiscRelease)
			entries, err := os.ReadDir(cfg.OutputDir)
			require.NoError(t, err)
			assert.Empty(t, entries, "a refused disc release writes nothing")
		})
	}
}

func TestTransformCmd_RunE_AudnexusMergeApplied(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	t.Setenv(config.OfflineEnv, "") // the shared test config sets it; this test needs the (fake) lookup
	filePath, _ := transformM4BFixture(t)
	setTransformFlag(t, "asin", "B0TESTASIN")

	bookJSON := `{"asin":"B0TESTASIN","title":"Audnexus Title","language":"english","formatType":"unabridged"}`
	swapAudnexusWrapper(t, &audnexus.Wrapper{BaseURL: "https://api.audnex.us", Client: &fakeAudnexusHTTPClient{
		do: func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(bookJSON))}, nil
		},
	}})

	var out bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)
	transformCmd.SetIn(strings.NewReader("\ny\n")) // Title conflict (audnexus vs file): accept recommended (audnexus, higher precedence), then confirm

	err := transformCmd.RunE(transformCmd, []string{filePath})
	require.NoError(t, err)

	want := expectedM4BMeta()
	want.Title = "Audnexus Title"
	want.ASIN = "B0TESTASIN"
	dirName, err := naming.DirectoryName(context.Background(), want)
	require.NoError(t, err)
	trackName, err := naming.TrackName(context.Background(), want, 0)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(cfg.OutputDir, dirName, trackName+".m4b"))
}

func TestTransformCmd_RunE_AudnexusLookupFailure_ContinuesWithFileOnly(t *testing.T) {
	logger = logging.New(false)
	setTransformTestConfig(t)
	filePath, _ := transformM4BFixture(t)
	setTransformFlag(t, "asin", "B0TESTASIN")

	swapAudnexusWrapper(t, &audnexus.Wrapper{BaseURL: "https://api.audnex.us", Client: &fakeAudnexusHTTPClient{
		do: func(req *http.Request) (*http.Response, error) {
			return &http.Response{StatusCode: http.StatusInternalServerError, Body: io.NopCloser(strings.NewReader("{}"))}, nil
		},
	}})

	var out bytes.Buffer
	transformCmd.SetContext(context.Background())
	transformCmd.SetOut(&out)
	transformCmd.SetIn(strings.NewReader("y\n"))

	err := transformCmd.RunE(transformCmd, []string{filePath})
	require.NoError(t, err)

	want := expectedM4BMeta()
	want.ASIN = "B0TESTASIN"
	dirName, err := naming.DirectoryName(context.Background(), want)
	require.NoError(t, err)
	trackName, err := naming.TrackName(context.Background(), want, 0)
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(cfg.OutputDir, dirName, trackName+".m4b"))
}

// fakeAudnexusHTTPClient: mirrors audnexus/gather_test.go's unexported
// fakeHTTPClient, redeclared since that one is package-private.
type fakeAudnexusHTTPClient struct {
	do func(req *http.Request) (*http.Response, error)
}

func (f *fakeAudnexusHTTPClient) Do(req *http.Request) (*http.Response, error) {
	return f.do(req)
}

func TestFolderEdition(t *testing.T) {
	meta := func() *metadata.Metadata { m := expectedM4BMeta(); m.Source = ""; return m }
	base := "Test Author - Test Book (2020) ENG%s {Test Narrator} [WEB] M4B AAC 64kbps"
	for _, tt := range []struct{ name, dir, want string }{
		{"edition in the folder name", fmt.Sprintf(base, " Full-Cast"), "Full-Cast"},
		{"no edition", fmt.Sprintf(base, ""), ""},
		{"unrelated folder", "rips", ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			dir := filepath.Join(t.TempDir(), tt.dir)
			require.NoError(t, os.MkdirAll(dir, 0o755))
			file := filepath.Join(dir, "book.m4b")
			require.NoError(t, os.WriteFile(file, nil, 0o644))
			assert.Equal(t, tt.want, folderEdition(context.Background(), meta(), dir))
			assert.Equal(t, tt.want, folderEdition(context.Background(), meta(), file), "a single file uses its folder")
		})
	}
}
