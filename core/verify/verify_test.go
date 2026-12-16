package verify

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/internal/taglib"
)

// fixture copies one of internal/taglib's committed zt-* fixtures (ffmpeg 9.0.2, <= 100 KB) into a temp dir.
func fixture(t *testing.T, name string) (src, work string) {
	t.Helper()
	src = filepath.Join("..", "..", "internal", "taglib", "testdata", name)
	work = filepath.Join(t.TempDir(), name)
	in, err := os.Open(src)
	require.NoError(t, err)
	defer in.Close()
	out, err := os.Create(work)
	require.NoError(t, err)
	_, err = io.Copy(out, in)
	require.NoError(t, err)
	require.NoError(t, out.Close())
	return src, work
}

func book() *metadata.Metadata {
	return &metadata.Metadata{
		Author: []string{"Jane Doe"}, Title: "The Book", Year: 2021, Narrator: []string{"John Smith"},
		Language: "eng", ISBN: "9780306406157", Series: []metadata.SeriesEntry{{Name: "S", Part: "1"}},
		Description: "Synopsis.", Tracks: []metadata.Track{{Path: "x", PartNumber: 1}},
	}
}

func codes(ps []Problem) []string {
	var out []string
	for _, p := range ps {
		out = append(out, p.Code)
	}
	return out
}

func errorCodes(ps []Problem) []string { return codes(Errors(ps)) }

func edit(t *testing.T, path string, fn func(f *taglib.File)) {
	t.Helper()
	f, err := taglib.Open(path, taglib.OpenOptions{})
	require.NoError(t, err)
	fn(f)
	require.NoError(t, f.Save())
	require.NoError(t, f.Close())
}

// writeM4B tags work like the M4B engine and returns the expectation.
func writeM4B(t *testing.T, work string, coverData []byte) M4BExpect {
	t.Helper()
	in := tagwrite.Input{Meta: book(), Version: "test"}
	items, err := tagwrite.M4BItems(in, coverData, taglib.CoverJPEG)
	require.NoError(t, err)
	plan, err := tagwrite.Chapters([]metadata.Chapter{{Title: "One"}, {Title: "Two", Start: 2 * time.Second}}, 6*time.Second)
	require.NoError(t, err)
	edit(t, work, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems(items))
		require.NoError(t, f.MP4SetMediaLanguage("eng"))
		require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, plan.QT))
		require.NoError(t, f.MP4SetChapters(taglib.ChapterNero, plan.Nero))
	})
	return M4BExpect{Items: items, Language: "eng", Chapters: plan, Visible: tagwrite.Visible(tagwrite.M4B, in, len(coverData) > 0)}
}

func TestM4B_PassesAfterACleanWrite(t *testing.T) {
	src, work := fixture(t, "zt-aac.m4b")
	cov, err := os.ReadFile(filepath.Join(filepath.Dir(src), "zt-cover.jpg"))
	require.NoError(t, err)
	exp := writeM4B(t, work, cov)
	exp.Sources = []string{src}

	ps := M4B(context.Background(), work, exp, Options{})
	assert.Empty(t, errorCodes(ps), "%v", ps)
	for _, c := range codes(ps) {
		assert.Equal(t, "visibility_unavailable", c, "step 4 runs MediaInfo; only a missing mediainfo may warn")
	}
	assert.False(t, Failed(ps))
}

func TestM4B_DetectsReadBackAndStructureProblems(t *testing.T) {
	src, work := fixture(t, "zt-aac.m4b")
	exp := writeM4B(t, work, nil)
	exp.Sources = []string{src}

	wrong := exp
	wrong.Items = append([]taglib.MP4Item{}, exp.Items...)
	wrong.Items[0].Values = []string{"Someone Else"}
	wrong.Items = append(wrong.Items, taglib.MP4Item{Key: "©cmt", Type: taglib.MP4TypeText, Values: []string{"x"}})
	wrong.Items = wrong.Items[1:] // ©ART now unexpected
	wrong.Language = "deu"
	wrong.Chapters.QT = append([]taglib.Chapter{}, exp.Chapters.QT...)
	wrong.Chapters.QT[1].Title = "Zwei"
	wrong.Chapters.Nero = nil
	got := errorCodes(M4B(context.Background(), work, wrong, Options{}))
	for _, c := range []string{"item_unexpected", "item_missing", "language_mismatch", "mdhd_language", "chapter_mismatch", "chpl_count"} {
		assert.Contains(t, got, c)
	}
}

func TestM4B_DetectsAudioChange(t *testing.T) {
	src, work := fixture(t, "zt-aac.m4b")
	exp := writeM4B(t, work, nil)
	exp.Sources = []string{src}
	f, err := isobmff.Walk(work)
	require.NoError(t, err)
	ch := f.Tracks[f.FirstAudio()].Chunks[0]
	off := ch.Offset + ch.Size/2
	fh, err := os.OpenFile(work, os.O_RDWR, 0)
	require.NoError(t, err)
	b := make([]byte, 1)
	_, err = fh.ReadAt(b, off)
	require.NoError(t, err)
	_, err = fh.WriteAt([]byte{b[0] ^ 0xFF}, off)
	require.NoError(t, err)
	require.NoError(t, fh.Close())
	assert.Equal(t, []string{"audio_changed"}, errorCodes(M4B(context.Background(), work, exp, Options{})))
}

func TestSampleDigest_MatchesIsobmffAndConcatenates(t *testing.T) {
	src, _ := fixture(t, "zt-aac.m4b")
	want, n, err := isobmff.AudioSampleDigest(src, 0)
	require.NoError(t, err)
	got, m, err := SampleDigest(src)
	require.NoError(t, err)
	assert.Equal(t, want, got)
	assert.Equal(t, n, m)
	two, m2, err := SampleDigest(src, src)
	require.NoError(t, err)
	assert.Equal(t, 2*n, m2)
	assert.NotEqual(t, want, two)

	frag, _ := fixture(t, "zt-frag.m4a")
	fw, fn, err := isobmff.AudioSampleDigest(frag, 0)
	require.NoError(t, err)
	fg, fm, err := SampleDigest(frag)
	require.NoError(t, err)
	assert.Equal(t, fw, fg, "fragmented runs are hashed like isobmff does")
	assert.Equal(t, fn, fm)
}

func TestVisibilitySeam(t *testing.T) {
	src, work := fixture(t, "zt-aac.m4b")
	exp := writeM4B(t, work, nil)
	exp.Sources = []string{src}
	var gotWant map[string]string
	old := Visibility
	t.Cleanup(func() { Visibility = old })
	Visibility = func(_ context.Context, path string, want map[string]string) ([]Problem, error) {
		gotWant = want
		return []Problem{{Severity: Error, Code: "tag_visibility", Detail: "author not shown"}}, nil
	}
	ps := M4B(context.Background(), work, exp, Options{})
	require.Equal(t, []string{"tag_visibility"}, errorCodes(ps))
	assert.Equal(t, StepVisibility, ps[0].Step)
	assert.Equal(t, work, ps[0].Path)
	assert.Equal(t, "Jane Doe", gotWant[metadata.FieldAuthor])
	assert.Equal(t, "2", gotWant["chapters"])

	Visibility = func(context.Context, string, map[string]string) ([]Problem, error) {
		return nil, errors.New("no General track in output")
	}
	assert.Equal(t, []string{"visibility_unavailable"}, errorCodes(M4B(context.Background(), work, exp, Options{})), "MediaInfo cannot read the output: fail")
	Visibility = func(context.Context, string, map[string]string) ([]Problem, error) {
		return nil, fmt.Errorf("mediainfo: %w", exec.ErrNotFound)
	}
	ps = M4B(context.Background(), work, exp, Options{})
	assert.Equal(t, []string{"visibility_unavailable"}, codes(ps))
	assert.Empty(t, errorCodes(ps), "only a missing mediainfo binary may skip step 4")
}

func TestMP3_CleanSlateAndStrip(t *testing.T) {
	src, work := fixture(t, "zt.mp3")
	in := tagwrite.Input{Meta: book(), Version: "test"}
	frames, err := tagwrite.MP3Frames(in)
	require.NoError(t, err)
	exp := MP3Expect{Source: src, Frames: frames}

	edit(t, work, func(f *taglib.File) { require.NoError(t, f.ID3v2ReplaceFrames(frames)) })
	got := errorCodes(MP3(context.Background(), work, exp, Options{}))
	assert.Contains(t, got, "id3v1", "ID3v1 kept without MPEGStrip")
	assert.Contains(t, got, "ape")
	assert.NotContains(t, got, "audio_changed", "the payload hash ignores trailing tags")

	edit(t, work, func(f *taglib.File) { require.NoError(t, f.MPEGStrip(taglib.TagID3v1|taglib.TagAPE)) })
	assert.Empty(t, errorCodes(MP3(context.Background(), work, exp, Options{})))

	exp.Frames = exp.Frames[1:]
	exp.Picture = true
	got = errorCodes(MP3(context.Background(), work, exp, Options{}))
	assert.Contains(t, got, "frame_unexpected")
	assert.Contains(t, got, "picture_count")
}

func TestFLAC_FieldsMD5AndPictures(t *testing.T) {
	src, work := fixture(t, "zt.flac")
	in := tagwrite.Input{Meta: book(), Version: "test"}
	fields, err := tagwrite.FLACFields(in)
	require.NoError(t, err)
	exp := FLACExpect{Source: src, Fields: fields, BitDepth: 16}

	edit(t, work, func(f *taglib.File) { require.NoError(t, f.XiphReplaceFields(fields)) })
	assert.Equal(t, []string{"picture_count"}, errorCodes(FLAC(context.Background(), work, exp, Options{})), "zt.flac carries a picture")

	edit(t, work, func(f *taglib.File) { require.NoError(t, f.FLACRemovePictures()) })
	assert.Empty(t, errorCodes(FLAC(context.Background(), work, exp, Options{})))

	exp.Fields = map[string][]string{"TITLE": {"Other"}}
	got := errorCodes(FLAC(context.Background(), work, exp, Options{}))
	assert.Contains(t, got, "field_mismatch")
	assert.Contains(t, got, "field_unexpected")

	reenc := FLACExpect{Source: src, Fields: fields, Reencoded: true}
	assert.Contains(t, errorCodes(FLAC(context.Background(), work, reenc, Options{})), "reencode_unverified")
}

func TestProblemHelpers(t *testing.T) {
	ps := []Problem{{Step: 2, Severity: Error, Code: "audio_changed", Path: "a", Detail: "d"}, {Step: 4, Severity: Warn, Code: "w"}}
	assert.True(t, Failed(ps))
	assert.Len(t, Errors(ps), 1)
	assert.Equal(t, "step 2 audio_changed: d; step 4 w: ", Summary(ps))
	assert.Equal(t, "verify step 2 error audio_changed: d (a)", ps[0].String())
	assert.False(t, Failed(ps[1:]))
}
