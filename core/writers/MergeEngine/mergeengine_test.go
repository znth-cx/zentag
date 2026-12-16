package MergeEngine

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/writers"
	et "github.com/znth-cx/zentag/core/writers/internal/enginetest"
)

func TestInspectAndCompatible(t *testing.T) {
	a := et.Fixture(t, "zt-aac.m4b", "")
	p, err := Inspect(a)
	require.NoError(t, err)
	assert.Equal(t, "mp4a", p.SampleEntry)
	assert.NotEmpty(t, p.Config, "AudioSpecificConfig read from esds")
	assert.InDelta(t, 6, p.Duration.Seconds(), 0.1)
	assert.Equal(t, "Junk Title", p.Title)

	e, err := Inspect(et.Fixture(t, "zt-eac3.m4b", ""))
	require.NoError(t, err)
	assert.Equal(t, "ec-3", e.SampleEntry)
	assert.NotEmpty(t, e.Config, "dec3 bytes")

	assert.NoError(t, Compatible([]Part{p, p}))
	assert.ErrorIs(t, Compatible([]Part{p}), writers.ErrRefused)
	err = Compatible([]Part{p, e})
	assert.ErrorIs(t, err, writers.ErrRefused)
	assert.ErrorContains(t, err, "codec")
	q := p
	q.Config = append([]byte{}, p.Config...)
	q.Config[0] ^= 0x08
	assert.ErrorContains(t, Compatible([]Part{p, q}), "decoder configuration")
	r := p
	r.Channels = 2
	assert.ErrorContains(t, Compatible([]Part{p, r}), "channels")
}

func TestMerged_ChaptersPerPart(t *testing.T) {
	a := et.Fixture(t, "zt-aac.m4b", "a.m4b")
	b := et.Fixture(t, "zt-aac.m4b", "b.m4b")
	m := et.Book(t, a, b)
	m.Title = "Junk Title" // equals part b's ©nam, so its chapter falls back to "Chapter 2"
	m.Tracks[0].Chapters = []metadata.Chapter{{Title: "One", Start: 0, End: 2 * time.Second}, {Title: "Two", Start: 2 * time.Second, End: 6 * time.Second}}
	m.Tracks[0].AudioBytes, m.Tracks[1].AudioBytes = 100, 200
	merged, parts, err := Merged(m)
	require.NoError(t, err)
	require.Len(t, parts, 2)
	require.Len(t, merged.Tracks, 1)
	tr := merged.Tracks[0]
	require.Len(t, tr.Chapters, 3)
	assert.Equal(t, "Two", tr.Chapters[1].Title)
	assert.Equal(t, "Chapter 2", tr.Chapters[2].Title)
	assert.Equal(t, parts[0].Duration, tr.Chapters[2].Start, "part 2 starts where part 1 ends")
	assert.Equal(t, (parts[0].Duration + parts[1].Duration).Milliseconds(), tr.DurationMs)
	assert.EqualValues(t, 300, tr.AudioBytes)
	assert.Len(t, m.Tracks, 2, "input metadata untouched")

	m.Title = "Book"
	merged, _, err = Merged(m)
	require.NoError(t, err)
	assert.Equal(t, "Junk Title", merged.Tracks[0].Chapters[2].Title, "a part without chapters is titled from its ©nam")
}

func TestWrite_RefusalsAndConcatArgv(t *testing.T) {
	a := et.Fixture(t, "zt-aac.m4b", "a.m4b")
	b := et.Fixture(t, "zt-aac.m4b", "b.m4b")
	merged, _, err := Merged(et.Book(t, a, b))
	require.NoError(t, err)
	req := et.Request(t, merged, ".m4b", false)

	_, err = (&Engine{}).Write(context.Background(), req, []string{a, b})
	assert.ErrorContains(t, err, "needs ffmpeg")

	ff := &et.FakeFFmpeg{} // writes nothing: the walk of the "output" must fail
	_, err = (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}}).Write(context.Background(), req, []string{a, b})
	require.Error(t, err)
	require.Len(t, ff.Calls, 1)
	args := ff.Calls[0]
	assert.Equal(t, []string{"-f", "concat", "-safe", "0"}, args[4:8])
	assert.Equal(t, ffmpeg.RecipeNormalise, ffmpeg.RecipeOf(args))
	require.NoError(t, ffmpeg.CheckMP4Argv(args))

	d1 := et.Fixture(t, "zt-eac3.m4b", "d1.m4b")
	d2 := et.Fixture(t, "zt-eac3.m4b", "d2.m4b")
	dm, _, err := Merged(et.Book(t, d1, d2))
	require.NoError(t, err)
	_, err = (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}}).Write(context.Background(), et.Request(t, dm, ".m4b", false), []string{d1, d2})
	assert.ErrorIs(t, err, writers.ErrRefused, "Dolby merge needs --force-remux")

	_, err = (&Engine{FFmpeg: &ffmpeg.Wrapper{BinPath: "ffmpeg", Runner: ff}}).Write(context.Background(), et.Request(t, et.Book(t, a, b), ".m4b", false), []string{a, b})
	assert.ErrorContains(t, err, "one merged track")
}
