package ffmpeg

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/metadata"
)

// TestNormaliseArgs_Pinned pins recipe R-N exactly.
func TestNormaliseArgs_Pinned(t *testing.T) {
	assert.Equal(t, []string{"-nostdin", "-v", "error", "-y", "-i", "in.m4b",
		"-map", "0:a:0", "-map_metadata", "-1", "-map_chapters", "-1", "-c", "copy", "-fflags", "+bitexact",
		"-f", "ipod", "out.m4b"}, NormaliseArgs("in.m4b", "out.m4b", "mp4a"))
	assert.Equal(t, "mp4", NormaliseArgs("in", "out", "ec-3")[17], "Dolby uses -f mp4 (ipod refuses E-AC-3)")
	require.NoError(t, CheckMP4Argv(NormaliseArgs("in", "out", "mp4a")))
	assert.Equal(t, RecipeNormalise, RecipeOf(NormaliseArgs("in", "out", "mp4a")))
}

// TestChapterRemuxArgs_Pinned pins recipe R-C exactly.
func TestChapterRemuxArgs_Pinned(t *testing.T) {
	args, err := ChapterRemuxArgs("in.m4b", "ch.txt", "out.m4b", "eng", "mp4a")
	require.NoError(t, err)
	assert.Equal(t, []string{"-nostdin", "-v", "error", "-y", "-i", "in.m4b", "-i", "ch.txt",
		"-map", "0:a:0", "-map_metadata", "1", "-map_chapters", "1", "-metadata:s:a:0", "language=eng",
		"-c", "copy", "-fflags", "+bitexact", "-f", "ipod", "out.m4b"}, args)
	require.NoError(t, CheckMP4Argv(args))
	assert.Equal(t, RecipeChapters, RecipeOf(args))

	noLang, err := ChapterRemuxArgs("in.m4b", "ch.txt", "out.m4b", "", "alac")
	require.NoError(t, err)
	assert.NotContains(t, noLang, "-metadata:s:a:0")
	assert.Equal(t, "ipod", noLang[len(noLang)-2])
}

// TestChapterRemuxArgs_RefusesDolby: ffmpeg 9.0.2 cannot write a valid QT chapter track for Dolby (ipod refuses
// E-AC-3; mp4 leaves tref/chap -> 0), so Dolby stays on the TagLib path.
func TestChapterRemuxArgs_RefusesDolby(t *testing.T) {
	for _, se := range []string{"ec-3", "ac-3", "mlpa", "ac-4"} {
		_, err := ChapterRemuxArgs("in", "ch", "out", "eng", se)
		assert.ErrorIs(t, err, ErrDolby, se)
		_, err = ConcatArgs("list", "ch", "out", "eng", se)
		assert.ErrorIs(t, err, ErrDolby, se)
	}
	args, err := ConcatArgs("list", "", "out", "", "ec-3")
	require.NoError(t, err, "R-N concat is allowed (--force-remux decides)")
	require.NoError(t, CheckMP4Argv(args))
}

func TestConcatArgs_EndsInRecipeFlags(t *testing.T) {
	rn, err := ConcatArgs("list.txt", "", "out.m4b", "", "mp4a")
	require.NoError(t, err)
	assert.Equal(t, []string{"-nostdin", "-v", "error", "-y", "-f", "concat", "-safe", "0", "-i", "list.txt"}, rn[:10])
	assert.Equal(t, normaliseTail("out.m4b", "mp4a"), rn[10:])
	require.NoError(t, CheckMP4Argv(rn))

	rc, err := ConcatArgs("list.txt", "ch.txt", "out.m4b", "deu", "mp4a")
	require.NoError(t, err)
	assert.Equal(t, append([]string{"-i", "ch.txt"}, chaptersTail("out.m4b", "deu", "mp4a")...), rc[10:])
	require.NoError(t, CheckMP4Argv(rc))
}

// TestCheckMP4Argv_Forbidden asserts the forbidden flags are rejected, including the bad 1–3 runs.
func TestCheckMP4Argv_Forbidden(t *testing.T) {
	rn := NormaliseArgs("in.m4b", "out.m4b", "mp4a")
	insert := func(extra ...string) []string {
		out := slices.Clone(rn[:len(rn)-1])
		return append(append(out, extra...), rn[len(rn)-1])
	}
	replace := func(old, new string) []string {
		out := slices.Clone(rn)
		for i := range out {
			if out[i] == old {
				out[i] = new
				break
			}
		}
		return out
	}
	tests := map[string][]string{
		"use_metadata_tags":    insert("-movflags", "+use_metadata_tags"),
		"global -metadata":     insert("-metadata", "series=X"),
		"-metadata:g":          insert("-metadata:g", "title=X"),
		"-map_metadata 0":      {"-i", "in", "-map", "0:a:0", "-map_metadata", "0", "-map_chapters", "-1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", "out"},
		"faststart":            insert("-movflags", "+faststart"),
		"write_tmcd":           insert("-write_tmcd", "0"),
		"no map":               {"-i", "in", "-map_metadata", "-1", "-map_chapters", "-1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", "out"},
		"map all audio":        replace("0:a:0", "0:a"),
		"two maps":             insert("-map", "0:v"),
		"re-encode":            replace("copy", "aac"),
		"no bitexact":          replace("+bitexact", "+genpts"),
		"bad 3 (no chapters)":  {"-i", "in", "-map", "0:a:0", "-map_metadata", "-1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", "out"},
		"mixed recipe":         replace("-map_chapters", "-map_chapters"), // placeholder replaced below
		"format mov":           replace("ipod", "mov"),
		"bad 1 (mdta)":         {"-i", "in", "-map", "0:a:0", "-c", "copy", "-movflags", "+use_metadata_tags", "-metadata", "series=X", "-f", "mp4", "out"},
		"bad 2 (global tags)":  {"-i", "in", "-map", "0:a:0", "-c", "copy", "-metadata", "series=X", "-metadata", "isbn=Y", "-f", "ipod", "out"},
		"chapters, no meta 1":  {"-i", "in", "-i", "ch", "-map", "0:a:0", "-map_metadata", "-1", "-map_chapters", "1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", "out"},
		"metadata 1, no chaps": {"-i", "in", "-i", "ch", "-map", "0:a:0", "-map_metadata", "1", "-map_chapters", "-1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", "out"},
	}
	tests["mixed recipe"] = append(slices.Clone(rn[:len(rn)-1]), "-map_metadata", "1", "-map_chapters", "1", "out")
	for name, args := range tests {
		t.Run(name, func(t *testing.T) {
			assert.ErrorIs(t, CheckMP4Argv(args), ErrForbiddenArgv, "%q", args)
		})
	}
}

// TestRunMP4_ChecksBeforeRunning: a forbidden argv never reaches ffmpeg, and a failed run removes the output.
func TestRunMP4_ChecksBeforeRunning(t *testing.T) {
	fr := &fakeRunner{}
	w := &Wrapper{BinPath: "ffmpeg", Runner: fr}
	err := w.RunMP4(context.Background(), []string{"-i", "in", "-map", "0:a:0", "-metadata", "x=y", "out.m4b"})
	assert.ErrorIs(t, err, ErrForbiddenArgv)
	assert.Nil(t, fr.gotArgs)

	err = w.RunMP4(context.Background(), NormaliseArgs("same.m4b", "same.m4b", "mp4a"))
	assert.ErrorContains(t, err, "refusing to overwrite source")
	assert.Nil(t, fr.gotArgs)

	out := filepath.Join(t.TempDir(), "out.m4b")
	require.NoError(t, os.WriteFile(out, []byte("partial"), 0o644))
	fr.returnErr = errors.New("exit status 1")
	fr.returnOut = []byte("Invalid data")
	err = w.Normalise(context.Background(), "in.m4b", out, "mp4a")
	assert.ErrorContains(t, err, "Invalid data")
	assert.NoFileExists(t, out)
}

// recordingRunner keeps every argv and the content of chapter/list files when they are read.
type recordingRunner struct {
	calls [][]string
	files map[string]string
}

func (r *recordingRunner) Run(_ context.Context, _ string, args []string) ([]byte, error) {
	r.calls = append(r.calls, args)
	if r.files == nil {
		r.files = map[string]string{}
	}
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-i" {
			if b, err := os.ReadFile(args[i+1]); err == nil {
				r.files[args[i+1]] = string(b)
			}
		}
	}
	return nil, nil
}

func TestChapterRemuxAndConcat_WriteInputs(t *testing.T) {
	rr := &recordingRunner{}
	w := &Wrapper{BinPath: "ffmpeg", Runner: rr}
	ch := []metadata.Chapter{{Title: "One", Start: 0, End: time.Second}, {Title: "Two; = #", Start: time.Second, End: 3 * time.Second}}
	dir := t.TempDir()
	require.NoError(t, w.ChapterRemux(context.Background(), "in.m4b", filepath.Join(dir, "out.m4b"), ch, "eng", "mp4a"))
	require.Len(t, rr.calls, 1)
	assert.Equal(t, RecipeChapters, RecipeOf(rr.calls[0]))
	chFile := rr.calls[0][7]
	assert.Equal(t, chapterMetadataContent(ch), rr.files[chFile])
	assert.NotContains(t, rr.files[chFile], "title=Two;", "FFMETADATA escapes")
	assert.NoFileExists(t, chFile, "chapter file removed after the run")

	_, err := os.Stat(filepath.Join(dir, "out.m4b"))
	assert.True(t, os.IsNotExist(err))
	require.ErrorIs(t, w.ChapterRemux(context.Background(), "in.m4b", "out.m4b", ch, "eng", "ec-3"), ErrDolby)

	parts := []string{filepath.Join(dir, "a'b.m4b"), filepath.Join(dir, "c.m4b")}
	require.NoError(t, w.Concat(context.Background(), parts, filepath.Join(dir, "merged.m4b"), nil, "", "mp4a"))
	call := rr.calls[len(rr.calls)-1]
	assert.Equal(t, RecipeNormalise, RecipeOf(call))
	list := rr.files[call[9]]
	assert.Contains(t, list, `a'\''b.m4b'`)
	assert.Equal(t, 2, strings.Count(list, "file '"))
}

func TestMuxerFor(t *testing.T) {
	assert.Equal(t, "ipod", MuxerFor("mp4a"))
	assert.Equal(t, "ipod", MuxerFor("alac"))
	for _, se := range []string{"ec-3", "ac-3", "mlpa", "fLaC", "Opus"} {
		assert.Equal(t, "mp4", MuxerFor(se), se)
	}
}

// contract fixtures: a minimal walked file built from isobmff's exported fields.
func track(id uint32, handler string, enabled bool, refs ...uint32) *isobmff.Track {
	flags := uint32(0)
	if enabled {
		flags = 1
	}
	t := &isobmff.Track{Handler: handler, Tkhd: &isobmff.Tkhd{TrackID: id, Flags: flags}, Mdhd: &isobmff.Mdhd{Language: "eng"}}
	if len(refs) > 0 {
		t.Refs = []isobmff.Ref{{Type: "chap", IDs: refs}}
		t.Trefs = 1
	}
	return t
}

func TestCheckOutput(t *testing.T) {
	meta := &isobmff.Meta{Box: &isobmff.Box{Path: "/moov/udta/meta"}, Handler: "mdir"}
	rnClean := &isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true)}, Metas: []*isobmff.Meta{meta}}
	assert.Empty(t, CheckOutput(rnClean, Contract{Recipe: RecipeNormalise}))

	rc := func() *isobmff.File {
		txt := track(2, "text", false)
		txt.Chapters = []isobmff.TextSample{{Title: "One"}, {Title: "Two"}}
		return &isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true, 2), txt}, Metas: []*isobmff.Meta{meta},
			Chpl: []isobmff.Chpl{{Count: 2}}}
	}
	want := Contract{Recipe: RecipeChapters, Chapters: []string{"One", "Two"}, Language: "eng"}
	assert.Empty(t, CheckOutput(rc(), want))

	items := func(vs []Violation) []string {
		var out []string
		for _, v := range vs {
			out = append(out, v.Item)
		}
		return out
	}
	tests := map[string]struct {
		f    *isobmff.File
		c    Contract
		want []string
	}{
		"bad 1 mdta": {&isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true)}, Keys: []isobmff.Keys{{Path: "/moov/udta/meta/keys"}},
			Metas: []*isobmff.Meta{{Box: &isobmff.Box{Path: "/moov/udta/meta"}, Handler: "mdta"}},
			Items: []*isobmff.Item{{Name: "\x00\x00\x00\x01", ILST: isobmff.MoovILST}}},
			Contract{Recipe: RecipeNormalise}, []string{"keys", "meta_handler", "ilst"}},
		"bad 2 tags kept": {&isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true)}, Metas: []*isobmff.Meta{meta},
			Items: []*isobmff.Item{{Name: "\xa9too", ILST: isobmff.MoovILST}, {Name: "\xa9nam", ILST: isobmff.MoovILST}}},
			Contract{Recipe: RecipeNormalise}, []string{"ilst"}},
		"bad 3 tref 0": {&isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true, 0)}, Chpl: []isobmff.Chpl{{Count: 2}}},
			Contract{Recipe: RecipeNormalise}, []string{"tref", "chpl"}},
		"bad 3 as R-C": {&isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true, 0)}, Chpl: []isobmff.Chpl{{Count: 2}}},
			want, []string{"text_track"}},
		"video and two audio": {&isobmff.File{Tracks: []*isobmff.Track{track(1, "vide", true), track(2, "soun", true), track(3, "soun", true)}},
			Contract{Recipe: RecipeNormalise}, []string{"soun_tracks", "vide"}},
		"R-N kept text track": {&isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true), track(2, "text", false)}},
			Contract{Recipe: RecipeNormalise}, []string{"text_track"}},
		"fragmented":    {&isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true)}, HasMoof: true}, Contract{Recipe: RecipeNormalise}, []string{"fragmented"}},
		"walk error":    {&isobmff.File{Tracks: []*isobmff.Track{track(1, "soun", true)}, Errors: []isobmff.WalkError{{Msg: "bad"}}}, Contract{Recipe: RecipeNormalise}, []string{"walk"}},
		"enabled text":  {func() *isobmff.File { f := rc(); f.Tracks[1].Tkhd.Flags = 1; return f }(), want, []string{"text_enabled"}},
		"tref to other": {func() *isobmff.File { f := rc(); f.Tracks[0].Refs[0].IDs = []uint32{2, 3}; return f }(), want, []string{"tref_chap"}},
		"chpl count":    {func() *isobmff.File { f := rc(); f.Chpl[0].Count = 1; return f }(), want, []string{"chpl_count"}},
		"no chpl":       {func() *isobmff.File { f := rc(); f.Chpl = nil; return f }(), want, []string{"chpl"}},
		"title":         {func() *isobmff.File { f := rc(); f.Tracks[1].Chapters[1].Title = "Zwei"; return f }(), want, []string{"chapter_titles"}},
		"count":         {func() *isobmff.File { f := rc(); f.Tracks[1].Chapters = f.Tracks[1].Chapters[:1]; return f }(), want, []string{"chapter_titles"}},
		"language":      {func() *isobmff.File { f := rc(); f.Tracks[0].Mdhd.Language = "und"; return f }(), want, []string{"mdhd_language"}},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			assert.Equal(t, tc.want, items(CheckOutput(tc.f, tc.c)))
		})
	}
	err := &ContractError{Path: "x.m4b", Recipe: RecipeNormalise, Violations: []Violation{{Item: "keys", Detail: "1 keys table(s)"}}}
	assert.Equal(t, `ffmpeg R-N output "x.m4b" breaks the remux contract: keys: 1 keys table(s)`, err.Error())
}

func TestDecodeArgs(t *testing.T) {
	args, err := DecodedMD5Args("a.flac", 24)
	require.NoError(t, err)
	assert.Equal(t, []string{"-nostdin", "-v", "error", "-i", "a.flac", "-map", "0:a:0", "-c:a", "pcm_s24le", "-f", "md5", "-"}, args)
	_, err = DecodedMD5Args("a.flac", 12)
	assert.Error(t, err)
	assert.Equal(t, "flac", FLACReencodeArgs("a.flac", "b.flac")[len(FLACReencodeArgs("a.flac", "b.flac"))-2])
	assert.Contains(t, FLACReencodeArgs("a", "b"), "-compression_level")
	assert.Equal(t, []string{"-nostdin", "-v", "error", "-i", "x", "-map", "0:a:0", "-f", "null", "-"}, DeepDecodeArgs("x"))
}

func TestDecodedMD5_ParsesOutput(t *testing.T) {
	fr := &fakeRunner{returnOut: []byte("MD5=0123456789ABCDEF0123456789abcdef\n")}
	w := &Wrapper{BinPath: "ffmpeg", Runner: fr}
	got, err := w.DecodedMD5(context.Background(), "a.flac", 16)
	require.NoError(t, err)
	assert.Equal(t, "0123456789abcdef0123456789abcdef", got)
	fr.returnOut = []byte("garbage")
	_, err = w.DecodedMD5(context.Background(), "a.flac", 16)
	assert.Error(t, err)
}
