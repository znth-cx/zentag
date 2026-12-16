package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
	"github.com/znth-cx/zentag/core/ruleset"
	"github.com/znth-cx/zentag/core/sources/audnexus"
	"github.com/znth-cx/zentag/internal/config"
)

// These tests use empty files: TagLib cannot read them, so gather falls back to MediaInfo's tags (fake JSON below) and to
// ffprobe/ffmpeg for chapters and the cover. The TagLib path itself is covered by core/tagread and the e2e tests.

func TestCheckCmd_RequiresAtLeastOneArg(t *testing.T) {
	assert.Error(t, checkCmd.Args(checkCmd, []string{}))
	assert.NoError(t, checkCmd.Args(checkCmd, []string{"one", "two"}))
	assert.NoError(t, checkCmd.Args(checkCmd, []string{"/path/to/item"}))
}

// fakeMediainfoRunner: mediainfo --Output=JSON stub keyed by path.
type fakeMediainfoRunner struct {
	responses map[string]string
}

func (f *fakeMediainfoRunner) Run(_ context.Context, _ string, args []string) ([]byte, error) {
	path := args[len(args)-1]
	resp, ok := f.responses[path]
	if !ok {
		return nil, errFake("no mediainfo response for " + path)
	}
	return []byte(resp), nil
}

// fakeFfmpegRunner: stub for ffprobe (-show_chapters) and ffmpeg
// (cover extraction) calls via ffmpeg.Wrapper.
type fakeFfmpegRunner struct {
	chaptersJSON string
	coverBytes   map[string][]byte
}

func (f *fakeFfmpegRunner) Run(_ context.Context, _ string, args []string) ([]byte, error) {
	for _, a := range args {
		if a == "-show_chapters" {
			return []byte(f.chaptersJSON), nil
		}
	}
	inputPath := args[2]
	outPath := args[len(args)-1]
	data, ok := f.coverBytes[inputPath]
	if !ok || data == nil {
		return nil, errFake("no cover")
	}
	if err := os.WriteFile(outPath, data, 0o644); err != nil {
		return nil, err
	}
	return nil, nil
}

type errFake string

func (e errFake) Error() string { return string(e) }

func pngBytes(t *testing.T, w, h int) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, w, h))
	img.Set(0, 0, color.White)
	var buf bytes.Buffer
	require.NoError(t, png.Encode(&buf, img))
	return buf.Bytes()
}

// mediainfoJSON is a minimal fake with tags only in zentag's extra keys, used by transform_test.go.
func mediainfoJSON(extra, format, profile string, bitrateKbps int) string {
	return `{"media":{"track":[
		{"@type":"General","Title":"Test Book","Genre":"Fantasy","extra":` + extra + `},
		{"@type":"Audio","Format":"` + format + `","Format_Profile":"` + profile + `","BitRate":"` + strconv.Itoa(bitrateKbps*1000) + `"}
	]}}`
}

// miJSON builds a MediaInfo 26.05-shaped report: general holds named General keys (Performer, Composer, …) and an optional
// "extra" object, as JSON object members without braces.
func miJSON(general, format, profile string, bitrateKbps int, audioLanguage string) string {
	container := map[string]string{"AAC": "MPEG-4", "MPEG Audio": "MPEG Audio", "FLAC": "FLAC"}[format]
	if general != "" {
		general = "," + general
	}
	return `{"creatingLibrary":{"version":"26.05"},"media":{"track":[
		{"@type":"General","Format":"` + container + `","Title":"Test Book","Genre":"Fantasy"` + general + `},
		{"@type":"Audio","Format":"` + format + `","Format_Profile":"` + profile + `","BitRate":"` + strconv.Itoa(bitrateKbps*1000) + `","Language":"` + audioLanguage + `"}
	]}}`
}

// swapWrappers points check.go's wrapper seams at fakes for the test's
// duration, restoring real ffmpeg.New/mediainfo.New after.
func swapWrappers(t *testing.T, fw *ffmpeg.Wrapper, mi *mediainfo.Wrapper) {
	t.Helper()
	oldFF, oldMI := newFFmpegWrapper, newMediaInfoWrapper
	newFFmpegWrapper = func(string, string) *ffmpeg.Wrapper { return fw }
	newMediaInfoWrapper = func(string) *mediainfo.Wrapper { return mi }
	t.Cleanup(func() {
		newFFmpegWrapper = oldFF
		newMediaInfoWrapper = oldMI
	})
}

func setJSONOutput(t *testing.T, v bool) {
	t.Helper()
	old := jsonOutput
	jsonOutput = v
	t.Cleanup(func() { jsonOutput = old })
}

// setTestConfig sets cfg, normally set by PersistentPreRunE (bypassed
// when tests call RunE directly). Values don't matter for fake-wrapper
// tests, only non-nil matters: RunE derefs cfg before Gather runs.
func setTestConfig(t *testing.T) {
	t.Helper()
	old := cfg
	cfg = &config.Config{FFmpegPath: "ffmpeg", FFprobePath: "ffprobe", MediaInfoPath: "mediainfo"}
	t.Cleanup(func() { cfg = old })
	t.Setenv(config.OfflineEnv, "1")
}

func runCheck(t *testing.T, args ...string) (string, error) {
	t.Helper()
	var out bytes.Buffer
	checkCmd.SetContext(context.Background())
	checkCmd.SetOut(&out)
	err := checkCmd.RunE(checkCmd, args)
	return out.String(), err
}

const cleanGeneral = `"Performer":"Test Author","Composer":"Test Narrator","Recorded_Date":"2020","ISBN":"9780765326355","Cover":"Yes"`

// cleanM4B lays out a compliant single-file M4B item and its fakes; it returns the item directory and the file.
func cleanM4B(t *testing.T, general string) (string, string) {
	t.Helper()
	meta := &metadata.Metadata{
		Author: []string{"Test Author"}, Title: "Test Book", Year: 2020, Narrator: []string{"Test Narrator"},
		Language: "eng", Source: metadata.ReleaseSourceWEB, Tracks: []metadata.Track{{Container: "M4B", Codec: "AAC", Bitrate: 64}},
	}
	dirName, err := naming.DirectoryName(context.Background(), meta)
	require.NoError(t, err)
	bookDir := filepath.Join(t.TempDir(), dirName)
	require.NoError(t, os.MkdirAll(bookDir, 0o755))
	file := filepath.Join(bookDir, dirName+".m4b")
	require.NoError(t, os.WriteFile(file, nil, 0o644))

	mi := &mediainfo.Wrapper{Runner: &fakeMediainfoRunner{responses: map[string]string{file: miJSON(general, "AAC", "", 64, "en")}}}
	fw := &ffmpeg.Wrapper{Runner: &fakeFfmpegRunner{
		chaptersJSON: `{"chapters":[{"start_time":"0.000000","end_time":"60.000000","tags":{"title":"Chapter 1"}}]}`,
		coverBytes:   map[string][]byte{file: pngBytes(t, 500, 500)},
	}}
	swapWrappers(t, fw, mi)
	return bookDir, file
}

func TestCheckCmd_RunE_CleanPassage(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, false)
	bookDir, _ := cleanM4B(t, cleanGeneral)

	out, err := runCheck(t, bookDir)
	assert.NoError(t, err, out)
	assert.Contains(t, out, "primary_keys")
	assert.Contains(t, out, "No rule violations found.")
	assert.NotContains(t, out, "✗")
}

// Warnings alone exit 0; the report still shows them.
func TestCheckCmd_RunE_WarningsOnlyExitZero(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, false)
	bookDir, _ := cleanM4B(t, cleanGeneral+`,"Publisher":"LibriVox"`)

	out, err := runCheck(t, bookDir)
	assert.NoError(t, err, out)
	assert.Contains(t, out, "WARN")
	assert.Contains(t, out, "public_domain")
}

// TestCheckCmd_RunE_MP3NoSourceFlagsViolations covers the upgradable/trumpable
// paths an MP3 release with no [Source] token legitimately trips: lossy slot
// not in M4B (upgradable) and empty source (trumpable).
func TestCheckCmd_RunE_MP3NoSourceFlagsViolations(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, false)

	meta := &metadata.Metadata{
		Author: []string{"Test Author"}, Title: "Test Book", Year: 2020, Narrator: []string{"Test Narrator"}, Language: "eng",
		Tracks: []metadata.Track{{PartNumber: 1, Codec: "MP3", Bitrate: 128}, {PartNumber: 2, Codec: "MP3", Bitrate: 128}},
	}
	ctx := context.Background()
	dirName, err := naming.DirectoryName(ctx, meta)
	require.NoError(t, err)
	track1Name, err := naming.TrackName(ctx, meta, 0)
	require.NoError(t, err)
	track2Name, err := naming.TrackName(ctx, meta, 1)
	require.NoError(t, err)

	bookDir := filepath.Join(t.TempDir(), dirName)
	require.NoError(t, os.MkdirAll(bookDir, 0o755))
	file1 := filepath.Join(bookDir, track1Name+".mp3")
	file2 := filepath.Join(bookDir, track2Name+".mp3")
	require.NoError(t, os.WriteFile(file1, nil, 0o644))
	require.NoError(t, os.WriteFile(file2, nil, 0o644))

	general := `"Performer":"Test Author","Composer":"Test Narrator","Recorded_Date":"2020","ISBN":"9780765326355"`
	mi := &mediainfo.Wrapper{Runner: &fakeMediainfoRunner{responses: map[string]string{
		file1: miJSON(general, "MPEG Audio", "Layer 3", 128, "en"),
		file2: miJSON("", "MPEG Audio", "Layer 3", 128, "en"),
	}}}
	fw := &ffmpeg.Wrapper{Runner: &fakeFfmpegRunner{
		chaptersJSON: `{"chapters":[{"start_time":"0.000000","end_time":"60.000000"}]}`,
		coverBytes:   map[string][]byte{file1: pngBytes(t, 100, 100)},
	}}
	swapWrappers(t, fw, mi)

	out, err := runCheck(t, bookDir)
	assert.Error(t, err)
	assert.Contains(t, out, "source: source field is empty")
	assert.Contains(t, out, `lossy_container: container "" with codec "MP3" should be M4B`)
	assert.Contains(t, out, "UPGRADABLE")
}

// dirtyFixture is a bare M4B (in a temp dir not named for the release) without ISBN/ASIN.
func dirtyFixture(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	filePath := filepath.Join(dir, "book.m4b")
	require.NoError(t, os.WriteFile(filePath, nil, 0o644))

	general := `"Performer":"Test Author","Composer":"Test Narrator","Recorded_Date":"2020"`
	mi := &mediainfo.Wrapper{Runner: &fakeMediainfoRunner{responses: map[string]string{filePath: miJSON(general, "AAC", "", 64, "en")}}}
	fw := &ffmpeg.Wrapper{Runner: &fakeFfmpegRunner{
		chaptersJSON: `{"chapters":[{"start_time":"0.000000","end_time":"60.000000"}]}`,
		coverBytes:   map[string][]byte{filePath: pngBytes(t, 100, 100)},
	}}
	swapWrappers(t, fw, mi)
	return filePath
}

func TestCheckCmd_RunE_ViolationsFound(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, false)
	out, err := runCheck(t, dirtyFixture(t))
	assert.Error(t, err)
	assert.Contains(t, out, "no ISBN or ASIN")
}

// check on a bare file treats the parent directory as the item; a parent not named for the release is one not_in_directory
// warning with the directory to create, never findings about the parent's other files.
func TestCheckCmd_RunE_BareFileNotInDirectory(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, true)
	file := dirtyFixture(t)
	require.NoError(t, os.WriteFile(filepath.Join(filepath.Dir(file), "unrelated.txt"), nil, 0o644))

	out, err := runCheck(t, file)
	assert.Error(t, err, "primary_keys still fails")
	var vs []ruleset.Violation
	require.NoError(t, json.Unmarshal([]byte(out), &vs), out)
	var nid []ruleset.Violation
	for _, v := range vs {
		assert.NotEqual(t, ruleset.RuleExtraFiles, v.Rule, "the parent's other files are not this item's")
		if v.Rule == ruleset.RuleNotInDirectory {
			nid = append(nid, v)
		}
	}
	require.Len(t, nid, 1, out)
	assert.Equal(t, ruleset.SeverityWarn, nid[0].Severity)
	assert.Contains(t, nid[0].Hint, `upload inside a directory named "Test Author - Test Book (2020) ENG {Test Narrator} [] M4B AAC 64kbps"`)
}

// A bare file whose parent is the item directory is checked as that item: no not_in_directory.
func TestCheckCmd_RunE_BareFileInItemDirectory(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, false)
	_, file := cleanM4B(t, cleanGeneral)
	out, err := runCheck(t, file)
	assert.NoError(t, err, out)
	assert.NotContains(t, out, "not_in_directory:")
}

func TestCheckCmd_RunE_JSONFlag(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, true)
	out, err := runCheck(t, dirtyFixture(t))
	assert.Error(t, err)

	var violations []ruleset.Violation
	require.NoError(t, json.Unmarshal([]byte(out), &violations))
	assert.NotEmpty(t, violations)
	var raw []map[string]any
	require.NoError(t, json.Unmarshal([]byte(out), &raw))
	assert.Contains(t, raw[0], "Fixable", "Fixable is in the JSON")
}

// Several paths: one report object per item, and the exit status reflects all of them.
func TestCheckCmd_RunE_MultiplePathsJSON(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, true)
	dirty := dirtyFixture(t)
	missing := filepath.Join(t.TempDir(), "gone")
	out, err := runCheck(t, dirty, missing)
	assert.Error(t, err)
	var items []checkReport
	require.NoError(t, json.Unmarshal([]byte(out), &items), out)
	require.Len(t, items, 2)
	assert.Equal(t, dirty, items[0].Path)
	require.Len(t, items[1].Violations, 1)
	assert.Equal(t, ruleGatherError, items[1].Violations[0].Rule)
}

// When gathering fails, --json still prints JSON, with a gather_error violation.
func TestCheckCmd_RunE_GatherErrorJSON(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, true)
	root := t.TempDir()
	require.NoError(t, os.WriteFile(filepath.Join(root, "intro.mp3"), nil, 0o644))
	require.NoError(t, os.WriteFile(filepath.Join(root, "outro.mp3"), nil, 0o644))

	out, err := runCheck(t, root)
	assert.ErrorIs(t, err, errViolationsFound)
	var vs []ruleset.Violation
	require.NoError(t, json.Unmarshal([]byte(out), &vs), out)
	require.Len(t, vs, 1)
	assert.Equal(t, ruleGatherError, vs[0].Rule)
	assert.Equal(t, severityError, vs[0].Severity)
	assert.Contains(t, vs[0].Hint, "part number")
}

func TestCheckCmd_RunE_GatherErrorText(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, false)
	missing := filepath.Join(t.TempDir(), "does-not-exist.m4b")
	out, err := runCheck(t, missing)
	assert.ErrorIs(t, err, errViolationsFound)
	assert.Contains(t, out, "gather_error")
}

// The audnexus lookup fills meta.Audnexus for the advisory rules; a failing lookup never fails check.
func TestCheckCmd_RunE_AudnexusLookup(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, false)
	t.Setenv(config.OfflineEnv, "")
	bookDir, _ := cleanM4B(t, cleanGeneral+`,"extra":{"ASIN":"B00TESTASI"}`)

	old := checkLookupAudnexus
	t.Cleanup(func() { checkLookupAudnexus = old })
	var asked string
	checkLookupAudnexus = func(_ context.Context, _ *audnexus.Wrapper, asin, _ string) (*audnexus.Result, error) {
		asked = asin
		return nil, audnexus.ErrUpstream
	}
	out, err := runCheck(t, bookDir)
	assert.NoError(t, err, out)
	assert.Equal(t, "B00TESTASI", asked)

	t.Setenv(config.OfflineEnv, "1")
	asked = ""
	_, err = runCheck(t, bookDir)
	assert.NoError(t, err)
	assert.Empty(t, asked, "ZENTAG_OFFLINE=1 skips audnexus")
}

// Goes through real dispatch (Run -> rootCmd.ExecuteContext), unlike
// the RunE tests above which skip PersistentPreRunE/SilenceUsage.
// Catches SilenceUsage regressions (cobra dumping Usage: alongside
// errViolationsFound).
func TestRun_Check_RealDispatch_ViolationsFound(t *testing.T) {
	t.Chdir(t.TempDir())
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", homeDir)
	cfgFile = ""
	verbose = false
	cfg = nil
	logger = nil

	setTestConfig(t) // overwritten below; swapWrappers is what matters
	setJSONOutput(t, false)
	filePath := dirtyFixture(t)

	// Earlier tests' SetOut/SetErr are never reset, so checkCmd may
	// still be pinned to a prior buffer; clear so it falls through to
	// rootCmd's writers via OutOrStdout/ErrOrStderr.
	checkCmd.SetOut(nil)
	checkCmd.SetErr(nil)

	var outBuf, errBuf bytes.Buffer
	rootCmd.SetOut(&outBuf)
	rootCmd.SetErr(&errBuf)
	t.Cleanup(func() {
		rootCmd.SetOut(nil)
		rootCmd.SetErr(nil)
	})

	rootCmd.SetArgs([]string{"check", filePath})
	defer rootCmd.SetArgs(nil)

	err := Run(context.Background())
	assert.True(t, errors.Is(err, errViolationsFound), "%v", err)
	assert.Contains(t, outBuf.String(), "no ISBN or ASIN")
	assert.NotContains(t, errBuf.String(), "Usage:")
}

func TestCheckCmd_RunE_ConfigOfflineSkipsAudnexus(t *testing.T) {
	setTestConfig(t)
	setJSONOutput(t, false)
	t.Setenv(config.OfflineEnv, "")
	cfg.Offline = true // config offline, not the env var: the same switch as transform
	bookDir, _ := cleanM4B(t, cleanGeneral+`,"extra":{"ASIN":"B00TESTASI"}`)
	old := checkLookupAudnexus
	t.Cleanup(func() { checkLookupAudnexus = old })
	checkLookupAudnexus = func(context.Context, *audnexus.Wrapper, string, string) (*audnexus.Result, error) {
		t.Fatal("offline check must not look up audnexus")
		return nil, nil
	}
	_, _ = runCheck(t, bookDir)
}
