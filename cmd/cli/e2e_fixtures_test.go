//go:build fixtures

package main

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/verify"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// thirdPartyGolden is testdata/e2e/golden/thirdparty.json.
type thirdPartyGolden struct {
	Fixtures []struct {
		Fixture string          `json:"fixture"`
		Writer  string          `json:"writer"`
		Dir     string          `json:"dir"`
		Expect  testutil.Expect `json:"expect"`
	} `json:"fixtures"`
}

// TestE2EThirdParty: RULES-tagged fixtures written by
// mutagen, AtomicParsley and ffmpeg, copied into correctly named directories,
// must pass check with no false violations. The golden lists the
// findings that are legitimately expected for these fixtures.
func TestE2EThirdParty(t *testing.T) {
	testutil.RequireTools(t, tools.MediaInfo, tools.FFprobe, tools.FFmpeg)
	var g thirdPartyGolden
	testutil.LoadGolden(t, "thirdparty.json", &g)
	require.NotEmpty(t, g.Fixtures)
	for _, f := range g.Fixtures {
		id := strings.TrimSuffix(strings.TrimPrefix(f.Fixture, "C1-L1-Z1-"), ".m4b")
		t.Run(id, func(t *testing.T) {
			copied := testutil.CopyFixture(t, f.Fixture, f.Dir+"/"+f.Dir+".m4b")
			before := testutil.TreeHash(t, filepath.Dir(copied))
			cli := testutil.NewCLI(t)
			res := cli.Run(t, "check", "--json", filepath.Dir(copied))
			vs, err := testutil.ParseViolations(res.Stdout)
			require.NoError(t, err, res.String())
			t.Logf("%s (%s): %v", f.Fixture, f.Writer, testutil.RuleSet(vs))
			testutil.AssertViolations(t, vs, f.Expect)
			require.Equal(t, before, testutil.TreeHash(t, filepath.Dir(copied)), "check never writes")
		})
	}
}

// TestE2ELarge covers E9 (30 h, 120 chapters, mvhd timescale 44100) and
// E10 (> 4 GiB AAC, 165 h built by concat: co64 chapter track past 2^32).
func TestE2ELarge(t *testing.T) {
	testutil.RequireTools(t, tools.FFmpeg, tools.FFprobe, tools.MediaInfo)
	t.Run("E9", func(t *testing.T) {
		testutil.RequireFreeSpace(t, os.TempDir(), 3<<30) // corpus ~0.45 GB + copy + output + staging
		res := testutil.Corpus(t, true)
		it := testutil.CorpusItem(t, res, "E9")
		runE2E(t, it, e2eCase{codec: "AAC"})
	})
	t.Run("E10", func(t *testing.T) {
		res := testutil.Corpus(t, true)
		it := testutil.CorpusItem(t, res, "E10")
		size, _ := strconv.ParseInt(it.Feature("bytes"), 10, 64)
		// the item is used in place (no copy): transform's staging copy, plus slack for the TagLib save and the logs
		testutil.RequireFreeSpace(t, os.TempDir(), uint64(size)*2+1<<30)
		t.Logf("E10: %s, %d bytes (%.2f GiB)", it.InputPath(), size, float64(size)/(1<<30))
		runE2E(t, it, e2eCase{codec: "AAC", inPlace: true, verify: verifyE10})
	})
}

// verifyE10 checks E10 on top of VerifyM4B: the output is > 4 GiB, every chunk table is co64, the one QT
// chapter track holds all chapters past 2^32, the audio tref/chap names exactly that track, and the audio
// samples hash the same as the source's.
func verifyE10(t *testing.T, r *e2eRun) {
	src := mediaFiles(t, r.input, ".m4b")[0]
	out := filepath.Join(r.outDir, filesWithExt(r.files, ".m4b")[0])
	fi, err := os.Stat(out)
	require.NoError(t, err)
	assert.Greater(t, fi.Size(), int64(1)<<32, "output above 4 GiB")

	f, err := isobmff.Walk(out)
	require.NoError(t, err)
	assert.Empty(t, f.Errors, "structure")
	ai := f.FirstAudio()
	require.GreaterOrEqual(t, ai, 0)
	audio := f.Tracks[ai]
	assert.Equal(t, "co64", audio.ChunkTable, "audio chunk table")
	chs := f.ChapterTracks()
	require.Len(t, chs, 1, "exactly one QT chapter track")
	ch := chs[0]
	assert.Equal(t, []uint32{ch.TrackID()}, audio.ChapterIDs(), "tref/chap names the chapter track")
	assert.Equal(t, "co64", ch.ChunkTable, "chapter chunk table")
	require.NotEmpty(t, ch.ChunkOffsets)
	assert.Greater(t, ch.ChunkOffsets[0], uint64(1)<<32, "chapter samples past 2^32")
	for _, c := range ch.Chunks {
		assert.True(t, c.InMdat, "chapter chunk at %d lies inside an mdat", c.Offset)
	}
	assert.Len(t, ch.Chapters, len(r.it.Chapters), "chapter count")

	ds, ns, err := verify.SampleDigest(src)
	require.NoError(t, err)
	do, no, err := verify.SampleDigest(out)
	require.NoError(t, err)
	assert.Equal(t, ns, no, "audio sample count")
	assert.Equal(t, ds, do, "audio sample bytes identical")
}
