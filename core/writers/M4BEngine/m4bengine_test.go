package M4BEngine

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/plan"
	"github.com/znth-cx/zentag/core/verify"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/internal/taglib"
)

// fixture copies a committed internal/taglib zt-* fixture (ffmpeg 9.0.2) into a fresh source directory.
func fixture(t *testing.T, name string) string {
	t.Helper()
	src := filepath.Join("..", "..", "..", "internal", "taglib", "testdata", name)
	dst := filepath.Join(t.TempDir(), "src", name)
	require.NoError(t, writers.CopyFile(src, dst))
	return dst
}

func coverJPEG(t *testing.T) []byte {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "..", "..", "internal", "taglib", "testdata", "zt-cover.jpg"))
	require.NoError(t, err)
	return b
}

func meta(t *testing.T, src string) *metadata.Metadata {
	return &metadata.Metadata{
		Author: []string{"Jane Doe"}, Title: "The Book", Year: 2021, Narrator: []string{"John Smith"},
		Language: "eng", ISBN: "9780306406157", Publisher: []string{"Pub"}, Description: "Synopsis.",
		CoverImage: coverJPEG(t), CoverMIME: "image/jpeg",
		Tracks: []metadata.Track{{Path: src, Container: "M4B", Codec: "AAC", Chapters: []metadata.Chapter{
			{Title: "Opening", Start: 0}, {Title: "Middle", Start: 2 * time.Second}, {Title: "Ünïcödé End", Start: 4 * time.Second},
		}}},
	}
}

func request(t *testing.T, m *metadata.Metadata) writers.Request {
	t.Helper()
	p := &plan.Plan{Root: "Item", Layout: plan.LayoutSingle}
	for i := range m.Tracks {
		p.Files = append(p.Files, plan.File{Track: i, RelPath: "Item " + string(rune('A'+i)) + ".m4b"})
	}
	dir := filepath.Join(t.TempDir(), "staging", "Item")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	return writers.Request{Meta: m, Plan: p, StagingDir: dir}
}

// fakeFFmpeg records every argv; act (optional) plays ffmpeg by writing the output.
type fakeFFmpeg struct {
	calls [][]string
	act   func(args []string) error
}

func (f *fakeFFmpeg) Run(_ context.Context, _ string, args []string) ([]byte, error) {
	f.calls = append(f.calls, slices.Clone(args))
	if f.act != nil {
		return nil, f.act(args)
	}
	return nil, nil
}

func sha(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	require.NoError(t, err)
	return b
}

func errorCodes(ps []verify.Problem) []string {
	var out []string
	for _, p := range verify.Errors(ps) {
		out = append(out, p.Code)
	}
	return out
}

// TestWrite_CleanAACTakesTheTagLibPath: moov-at-tail AAC with QT+Nero chapters needs no normalisation; the source
// is byte-copied, tagged in one TagLib session and verified.
func TestWrite_CleanAACTakesTheTagLibPath(t *testing.T) {
	src := fixture(t, "zt-aac.m4b")
	before := sha(t, src)
	m := meta(t, src)
	req := request(t, m)
	ff := &fakeFFmpeg{}
	res, err := (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}, Options: writers.Options{Version: "t"}}).Write(context.Background(), req)
	require.NoError(t, err)
	require.Len(t, res.Files, 1)
	fr := res.Files[0]
	assert.Empty(t, ff.calls, "no ffmpeg run on the TagLib path")
	assert.Empty(t, fr.Recipe)
	assert.Empty(t, fr.Reasons)
	assert.Empty(t, errorCodes(fr.Problems))
	assert.Equal(t, before, sha(t, src), "source untouched")

	f, err := taglib.Open(fr.Path, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	defer f.Close()
	items, err := f.MP4Items()
	require.NoError(t, err)
	keys := map[string][]string{}
	for _, it := range items {
		keys[it.Key] = it.Values
	}
	assert.Equal(t, []string{"Jane Doe"}, keys["©ART"])
	assert.Equal(t, []string{"t"}, keys["----:com.apple.iTunes:ZENTAG"])
	assert.Equal(t, []string{"Ripped by someone"}, keys["©cmt"], "an existing item zentag does not write is kept")
	qt, err := f.MP4Chapters(taglib.ChapterQT)
	require.NoError(t, err)
	assert.Equal(t, "Ünïcödé End", qt[2].Title)
	lang, err := f.MP4MediaLanguage()
	require.NoError(t, err)
	assert.Equal(t, "eng", lang)
}

// TestWrite_DolbyCleanTakesTheTagLibPath: E-AC-3 never goes through ffmpeg when it needs no normalisation.
func TestWrite_DolbyCleanTakesTheTagLibPath(t *testing.T) {
	src := fixture(t, "zt-eac3.m4b")
	m := meta(t, src)
	m.Tracks[0].Codec = "EAC3"
	m.Tracks[0].Chapters = []metadata.Chapter{{Title: "A"}, {Title: "B", Start: time.Second}}
	res, err := (&Engine{Options: writers.Options{ChapterWriter: writers.ChapterWriterFFmpeg}}).Write(context.Background(), request(t, m))
	require.NoError(t, err, "the ffmpeg chapter writer never applies to Dolby; no ffmpeg needed")
	assert.Empty(t, res.Files[0].Recipe)
	assert.Empty(t, errorCodes(res.Files[0].Problems))
}

// withReasons makes walk report a preflight trigger for src while keeping the real tracks.
func withReasons(t *testing.T, mutate func(f *isobmff.File)) {
	t.Helper()
	orig := walk
	walk = func(p string) (*isobmff.File, error) {
		f, err := orig(p)
		if err == nil && filepath.Base(filepath.Dir(p)) == "src" {
			mutate(f)
		}
		return f, err
	}
	t.Cleanup(func() { walk = orig })
}

func TestWrite_DolbyNeedingNormalisationIsRefused(t *testing.T) {
	withReasons(t, func(f *isobmff.File) { f.HasMoof = true })
	src := fixture(t, "zt-eac3.m4b")
	m := meta(t, src)
	m.Tracks[0].Chapters = nil
	req := request(t, m)
	ff := &fakeFFmpeg{}
	_, err := (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}}).Write(context.Background(), req)
	require.ErrorIs(t, err, writers.ErrRefused)
	assert.True(t, IsRefused(err))
	assert.ErrorContains(t, err, "--force-remux")
	assert.ErrorContains(t, err, "fragmented")
	assert.Empty(t, ff.calls)
	assert.NoFileExists(t, req.OutputPath(req.Plan.Files[0]))

	// --force-remux runs R-N with -f mp4; the fake output is the source copied, which still has the forced
	// trigger's file shape, so the ffmpeg output contract or the second preflight must stop it.
	ff.act = func(args []string) error { return writers.CopyFile(args[5], args[len(args)-1]) }
	_, err = (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}, Options: writers.Options{ForceRemux: true}}).Write(context.Background(), req)
	require.Len(t, ff.calls, 1)
	assert.Equal(t, ffmpeg.NormaliseArgs(src, req.OutputPath(req.Plan.Files[0]), "ec-3"), ff.calls[0])
	assert.Equal(t, "mp4", ff.calls[0][len(ff.calls[0])-2])
	assert.NoError(t, err, "the copied E-AC-3 file meets the R-N contract")
}

func TestWrite_TriggerNormalisesAndEnforcesTheContract(t *testing.T) {
	src := fixture(t, "zt-mdta.m4a") // mdta-keyed metadata: TagLib can't edit it in place
	m := meta(t, src)
	req := request(t, m)

	_, err := (&Engine{}).Write(context.Background(), req)
	assert.ErrorContains(t, err, "needs ffmpeg to normalise (mdta_metadata")

	ff := &fakeFFmpeg{act: func(args []string) error {
		// A "remux" that keeps the chapter track breaks R-N's contract (no text track, no tref, no chpl).
		return writers.CopyFile(filepath.Join("..", "..", "..", "internal", "taglib", "testdata", "zt-aac.m4b"), args[len(args)-1])
	}}
	_, err = (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}}).Write(context.Background(), req)
	var ce *ffmpeg.ContractError
	require.ErrorAs(t, err, &ce)
	assert.Equal(t, ffmpeg.RecipeNormalise, ce.Recipe)
	require.Len(t, ff.calls, 1)
	assert.Equal(t, ffmpeg.RecipeNormalise, ffmpeg.RecipeOf(ff.calls[0]))
	assert.NoFileExists(t, req.OutputPath(req.Plan.Files[0]), "failed output removed")
}

func TestWrite_FFmpegChapterWriterRunsRC(t *testing.T) {
	src := fixture(t, "zt-aac.m4b")
	m := meta(t, src)
	req := request(t, m)
	var chapters string
	ff := &fakeFFmpeg{act: func(args []string) error {
		b, err := os.ReadFile(args[7])
		chapters = string(b)
		if err != nil {
			return err
		}
		return writers.CopyFile(args[5], args[len(args)-1])
	}}
	_, err := (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}, Options: writers.Options{ChapterWriter: writers.ChapterWriterFFmpeg}}).Write(context.Background(), req)
	require.Len(t, ff.calls, 1)
	args := ff.calls[0]
	assert.Equal(t, ffmpeg.RecipeChapters, ffmpeg.RecipeOf(args))
	assert.Contains(t, args, "language=eng")
	assert.Contains(t, chapters, "title=Ünïcödé End")
	assert.Contains(t, chapters, "START=4000\nEND=6", "last chapter ends at the audio duration")
	var ce *ffmpeg.ContractError
	require.ErrorAs(t, err, &ce, "a copy of the tagged source is not a clean R-C output (its ilst is not empty)")
}

func TestWrite_RefusesDRM(t *testing.T) {
	withReasons(t, func(f *isobmff.File) { f.Tracks[f.FirstAudio()].SampleEntry = "drms" })
	src := fixture(t, "zt-aac.m4b")
	req := request(t, meta(t, src))
	_, err := (&Engine{}).Write(context.Background(), req)
	require.ErrorIs(t, err, writers.ErrRefused)
	assert.ErrorContains(t, err, "DRM")
}

func TestWrite_InvalidChaptersFailBeforeWriting(t *testing.T) {
	src := fixture(t, "zt-aac.m4b")
	m := meta(t, src)
	m.Tracks[0].Chapters[0].Start = time.Second
	req := request(t, m)
	_, err := (&Engine{}).Write(context.Background(), req)
	assert.ErrorContains(t, err, "not 0")
	assert.NoFileExists(t, req.OutputPath(req.Plan.Files[0]))
}

func TestWrite_VerifyFailureRemovesOrKeeps(t *testing.T) {
	orig := verifyM4B
	verifyM4B = func(context.Context, string, verify.M4BExpect, verify.Options) []verify.Problem {
		return []verify.Problem{{Step: 2, Severity: verify.Error, Code: "audio_changed", Detail: "x"}}
	}
	t.Cleanup(func() { verifyM4B = orig })
	src := fixture(t, "zt-aac.m4b")
	req := request(t, meta(t, src))
	out := req.OutputPath(req.Plan.Files[0])

	_, err := (&Engine{}).Write(context.Background(), req)
	var ve *writers.VerifyError
	require.ErrorAs(t, err, &ve)
	assert.Equal(t, out, ve.Path)
	assert.NoFileExists(t, out)

	res, err := (&Engine{Options: writers.Options{KeepFailed: true}}).Write(context.Background(), req)
	require.ErrorAs(t, err, &ve)
	assert.FileExists(t, out, "--keep-failed keeps the staging copy")
	assert.Equal(t, []string{"audio_changed"}, errorCodes(res.Files[0].Problems))
}

// TestWrite_DiscFilesRemoveEarlierOutputsOnFailure keeps writers.RemoveOutputs semantics: no partial item remains.
func TestWrite_DiscFilesRemoveEarlierOutputsOnFailure(t *testing.T) {
	src := fixture(t, "zt-aac.m4b")
	m := meta(t, src)
	m.Discs = 2
	m.Tracks[0].Disc = 1
	second := m.Tracks[0]
	second.Disc = 2
	second.Path = filepath.Join(filepath.Dir(src), "missing.m4b")
	m.Tracks = append(m.Tracks, second)
	req := request(t, m)
	res, err := (&Engine{}).Write(context.Background(), req)
	require.Error(t, err)
	assert.Len(t, res.Files, 2)
	assert.NoFileExists(t, req.OutputPath(req.Plan.Files[0]), "first disc removed after the second failed")

	m.Tracks[1].Path = src
	res, err = (&Engine{}).Write(context.Background(), req)
	require.NoError(t, err)
	f, err := taglib.Open(res.Files[1].Path, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err)
	defer f.Close()
	items, err := f.MP4Items()
	require.NoError(t, err)
	var disk []string
	for _, it := range items {
		if it.Key == "disk" {
			disk = it.Values
		}
	}
	assert.Equal(t, []string{"2", "2"}, disk, "disc M4B gets disk n/total")
}

func TestOptionsValidate(t *testing.T) {
	_, err := (&Engine{Options: writers.Options{ChapterWriter: "mp4box"}}).Write(context.Background(), request(t, meta(t, fixture(t, "zt-aac.m4b"))))
	assert.ErrorContains(t, err, "m4b_chapter_writer")
	assert.Equal(t, writers.ChapterWriterTagLib, writers.Options{}.Writer())
}
