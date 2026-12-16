//go:build integration

package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/corpus"
	"github.com/znth-cx/zentag/internal/testutil/media"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

type rm = testutil.RuleMatch

// e2eCases are the per-item expectations. '|' lists alternative rule ids
// where more than one rule may report the problem.
var e2eCases = map[string]e2eCase{
	"E1": {codec: "AAC", pre: []rm{
		{Rule: "cover_size", Severity: "trumpable", Why: "embedded PNG cover is > 3 MiB"},
	}, preNot: []rm{
		{Rule: "advertisement", Why: "ads are not checked; the 'Ripped by X' ©cmt is kept"},
	}, verify: func(t *testing.T, r *e2eRun) {
		src := mediaFiles(t, r.input, ".m4b")[0]
		out := filepath.Join(r.outDir, filesWithExt(r.files, ".m4b")[0])
		in, err := media.ReadMP4(src)
		require.NoError(t, err)
		got, err := media.ReadMP4(out)
		require.NoError(t, err)
		junk := []string{"©cmt"}
		if strings.Contains(r.it.Feature("junk"), "too") {
			junk = append(junk, "©too", "CDEK")
		}
		for _, k := range junk {
			if assert.NotNil(t, in.Item(k), "input has %s", k) && assert.NotNil(t, got.Item(k), "junk %s kept", k) {
				assert.Equal(t, in.Item(k).Body, got.Item(k).Body, "%s byte-identical", k)
			}
		}
		assert.Len(t, got.Item("covr").Data, 1, "covr is still replaced by zentag's one cover")
	}},
	"E2": {codec: "AAC"},
	"E3": {codec: "AAC"},
	"E4": {codec: "AAC"},
	"E5": {codec: "AAC"},
	"E6": {codec: "USAC", verify: func(t *testing.T, r *e2eRun) {
		out := filepath.Join(r.outDir, filesWithExt(r.files, ".m4b")[0])
		a := testutil.ReadMediaInfo(t, out).Track("Audio")
		assert.Contains(t, a.Get("Format")+" "+a.Get("CodecID"), "USAC", "MediaInfo still sees USAC (no transcode)")
	}},
	"E7": {codec: "DDP", pre: []rm{{Rule: "chapters_qt_missing", Why: "input has Nero chapters only"}},
		verify: func(t *testing.T, r *e2eRun) {
			src := mediaFiles(t, r.input, ".m4b")[0]
			out := filepath.Join(r.outDir, filesWithExt(r.files, ".m4b")[0])
			assert.Equal(t, mp4Box(t, src, "dec3"), mp4Box(t, out, "dec3"), "dec3 box unchanged (Dolby: TagLib path, no remux)")
			assertMoovAtTail(t, out)
		}},
	"E8": {codec: "DDP", refuseUnless: []string{"--force-remux"}, verify: func(t *testing.T, r *e2eRun) {
		src := mediaFiles(t, r.input, ".m4b")[0]
		out := filepath.Join(r.outDir, filesWithExt(r.files, ".m4b")[0])
		if a, b := mp4Box(t, src, "dec3"), mp4Box(t, out, "dec3"); string(a) != string(b) {
			t.Logf("dec3 changed by the forced remux: %x -> %x", a, b)
		}
	}},
	"E11": {codec: "AAC", pre: []rm{{Rule: "m4b_split_file", Why: "three non-disc M4B parts"}}},
	"E12": {codec: "AAC", refused: "disc release", preNot: []rm{{Rule: "m4b_split_file", Why: "Disc N.m4b is a disc release, not a split M4B"}}},
	"E13": {codec: "MP3", preNot: []rm{{Rule: "advertisement", Why: "ads are not checked"}},
		verify: func(t *testing.T, r *e2eRun) {
			src := mediaFiles(t, r.input, ".mp3")
			outs := filesWithExt(r.files, ".mp3")
			require.Len(t, outs, len(src))
			for i, o := range outs {
				in, err := media.ReadMP3(src[i])
				require.NoError(t, err)
				got, err := media.ReadMP3(filepath.Join(r.outDir, filepath.FromSlash(o)))
				require.NoError(t, err)
				assert.True(t, in.HasID3v1, "input has ID3v1")
				assert.False(t, got.HasID3v1, "ID3v1 still stripped")
				assert.False(t, got.HasAPE, "APE still stripped")
				inPic, gotPic := in.Frame("APIC", "*"), got.Frame("APIC", "*")
				if assert.Len(t, inPic, 1, "input embeds an APIC") && assert.Len(t, gotPic, 1, "the embedded APIC is kept") {
					assert.Equal(t, inPic[0].Raw, gotPic[0].Raw, "APIC frame body byte-identical")
				}
				if enc := in.Frame("TENC", ""); assert.Len(t, enc, 1) && assert.Len(t, got.Frame("TENC", ""), 1, "TENC kept") {
					// TagLib's v2.4 save drops the v2.3 writer's trailing NUL terminator
					assert.Equal(t, strings.TrimRight(strings.Join(enc[0].Values, "\x00"), "\x00"), strings.Join(got.Frame("TENC", "")[0].Values, "\x00"))
				}
			}
		}},
	"E14": {codec: "MP3", verify: func(t *testing.T, r *e2eRun) {
		want := strings.Split(r.it.Feature("chapter_titles"), "|")
		pat := testutil.TrackNamePattern(r.it.Book, ".mp3")
		outs := filesWithExt(r.files, ".mp3")
		require.Len(t, outs, len(want))
		for i, o := range outs {
			m := pat.FindStringSubmatch(filepath.Base(o))
			if m == nil {
				continue // reported by verifyTracks
			}
			head, _, _ := strings.Cut(want[i], ":")
			assert.Contains(t, m[2], head, "ChapterName comes from the track title (RULES §3)")
		}
	}},
	"E15": {codec: "FLAC"},
	"E16": {codec: "FLAC", pre: []rm{{Rule: "flac_md5", Severity: "trumpable", Why: "STREAMINFO MD5 is all zero"}}},
	"E17": {codec: "FLAC", refused: "disc release"},
	"E18": {codec: "MP3", pre: []rm{{Rule: "not_in_directory", Why: "bare file whose parent is not an item directory"}}},
	"E19": {codec: "AAC", pre: []rm{
		{Rule: "title_case", Why: "lowercase title"},
		{Rule: "title_has_subtitle", Why: "title contains ': subtitle'"},
	}},
	"E20": {codec: "AAC", preNot: []rm{{Rule: "tag_separator_format", Why: `correctly escaped \; and \\ are valid`}}},
	"E21": {codec: "AAC", preNot: []rm{{Rule: "advertisement", Why: "ads are not checked; transform still cleans the description it writes"}},
		verify: func(t *testing.T, r *e2eRun) {
			m, err := media.ReadMP4(filepath.Join(r.outDir, filesWithExt(r.files, ".m4b")[0]))
			require.NoError(t, err)
			desc := strings.Join(m.Item("desc").Text(), "")
			assert.NotContains(t, desc, "<", "HTML stripped from the description")
			assert.NotContains(t, strings.ToLower(desc), "audible.com", "ad removed")
			assert.NotContains(t, strings.ToLower(desc), "listen to", "ad removed")
		}},
	"E22": {codec: "AAC", pre: []rm{
		{Rule: "extra_files", MessageContains: ".DS_Store", Why: "dotfiles end up in the torrent"},
		{Rule: "extra_files", MessageContains: ".nfo", Why: ".nfo is not a RULES file"},
	}},
	"E23": {codec: "AAC", pre: []rm{{Rule: "chapters_qt_missing", Why: "Nero chpl only (RULES §9)"}}},
	"E24": {codec: "AAC", pre: []rm{
		{Rule: "language|required_tags", Field: "language", Why: "mdhd is und; the freeform LANGUAGE does not count (RULES §4)"},
		{Rule: "legacy_tags", Why: "freeform ----:com.apple.iTunes:LANGUAGE is a zentag v0.3 legacy tag"},
		{Rule: "tag_visibility", Field: "series", Why: "MediaInfo joins ----:com.pilabor.tone:SERIES into the RULES SERIES value"},
	}, post: []rm{
		{Rule: "legacy_tags", Severity: "warn", Why: "the legacy freeform is kept at its key (rewritten), so the warn stays; not fixable"},
	}, verify: func(t *testing.T, r *e2eRun) {
		src := mediaFiles(t, r.input, ".m4b")[0]
		out := filepath.Join(r.outDir, filesWithExt(r.files, ".m4b")[0])
		in, err := media.ReadMP4(src)
		require.NoError(t, err)
		got, err := media.ReadMP4(out)
		require.NoError(t, err)
		const key = "----:com.apple.iTunes:LANGUAGE"
		assert.Equal(t, []string{"English"}, in.Item(key).Text())
		assert.Equal(t, []string{"eng"}, got.Item(key).Text(), "conflicting legacy freeform rewritten at its own key")
		const tone = "----:com.pilabor.tone:SERIES"
		assert.Equal(t, []string{"Other Series"}, in.Item(tone).Text())
		assert.Equal(t, []string{r.it.Book.Series}, got.Item(tone).Text(), "another tagger's SERIES conflicts by name and is rewritten")
	}},
}

// TestE2E runs every non-large corpus item as its own subtest (E1…E24).
func TestE2E(t *testing.T) {
	res := testutil.Corpus(t, false)
	for _, id := range corpus.IDs() {
		c, ok := e2eCases[id]
		if !ok {
			continue // E9/E10: -tags fixtures
		}
		t.Run(id, func(t *testing.T) {
			it := testutil.CorpusItem(t, res, id)
			t.Logf("%s: %s (tools %v, flags %v)", id, it.Summary, it.Tools, it.Flags)
			runE2E(t, it, c)
		})
	}
}

func assertMoovAtTail(t *testing.T, path string) {
	t.Helper()
	m, err := media.ReadMP4(path)
	require.NoError(t, err)
	top := m.TopTypes()
	moov := strings.Index(strings.Join(top, ","), "moov")
	mdat := strings.Index(strings.Join(top, ","), "mdat")
	assert.Greater(t, moov, mdat, "moov stays after mdat (no remux): %v", top)
}

// TestE2ELongPaths runs check and transform with input, staging and output paths past Windows' MAX_PATH: MediaInfo cannot open
// those unaided, and transform must not skip the RULES §4 visibility check because of it.
func TestE2ELongPaths(t *testing.T) {
	testutil.RequireTools(t, tools.FFmpeg, tools.FFprobe, tools.MediaInfo)
	it := testutil.CorpusItem(t, testutil.Corpus(t, false), "E7")
	cli := testutil.NewCLI(t)
	long := filepath.Join(t.TempDir(), strings.Repeat("a", 100), strings.Repeat("b", 100))
	src, _ := testutil.CopyItem(t, it)
	in := filepath.Join(long, "in")
	require.NoError(t, os.MkdirAll(in, 0o755))
	require.NoError(t, os.CopyFS(in, os.DirFS(src)))
	cli.OutputDir = filepath.Join(long, "out")
	require.NoError(t, os.MkdirAll(cli.OutputDir, 0o755))
	cli.WriteConfig(t, nil)

	book := filepath.Join(in, "E7 input")
	vs, err := testutil.ParseViolations(cli.Run(t, "check", "--json", book).Stdout)
	require.NoError(t, err)
	testutil.AssertViolations(t, vs, testutil.Expect{MustNot: []testutil.RuleMatch{{Rule: "gather_error", Why: "long paths are readable"}}})

	res := cli.Run(t, append(append([]string{"transform", "--yes"}, it.TransformFlags()...), book)...)
	require.Zero(t, res.ExitCode, "%s", res)
	assert.NotContains(t, res.Stdout+res.Stderr, "visibility_unavailable", "verify step 4 ran")
}
