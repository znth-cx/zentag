//go:build integration

package ItemEngine

import (
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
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
	"github.com/znth-cx/zentag/core/writers/M4BEngine"
	"github.com/znth-cx/zentag/core/writers/MergeEngine"
	"github.com/znth-cx/zentag/internal/taglib"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/corpus"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// These tests run the engines on the generated e2e corpus (E1–E8, E11–E17, E23, E24) and check every output
// twice: with core/verify (inside the engines) and with internal/testutil's independent checks.

func ffw(t *testing.T) *ffmpeg.Wrapper {
	t.Helper()
	tl := testutil.RequireTools(t, tools.FFmpeg, tools.FFprobe, tools.MediaInfo)
	return ffmpeg.New(tl[tools.FFmpeg], tl[tools.FFprobe])
}

func bookMeta(b corpus.Book) *metadata.Metadata {
	m := &metadata.Metadata{Author: b.Author, Title: b.Title, Subtitle: b.Subtitle, Year: b.Year, Narrator: b.Narrator,
		Language: b.Language, ISBN: b.ISBN, ASIN: b.ASIN, Publisher: b.Publisher, Genre: b.Genre, Description: b.Description}
	if b.Series != "" {
		m.Series = []metadata.SeriesEntry{{Name: b.Series, Part: b.SeriesPart}}
	}
	return m
}

func chapters(cs []corpus.Chapter) []metadata.Chapter {
	var out []metadata.Chapter
	for _, c := range cs {
		out = append(out, metadata.Chapter{Title: c.Title, Start: time.Duration(c.StartMs) * time.Millisecond, End: time.Duration(c.EndMs) * time.Millisecond})
	}
	return out
}

// item copies a corpus item and returns its input files (sorted, recursively) and its metadata with a cover.
func item(t *testing.T, id string, exts ...string) (*corpus.Item, []string, *metadata.Metadata) {
	t.Helper()
	res := testutil.Corpus(t, false)
	it := testutil.CorpusItem(t, res, id)
	_, input := testutil.CopyItem(t, it)
	var files []string
	require.NoError(t, filepath.WalkDir(input, func(p string, d os.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			for _, e := range exts {
				if strings.EqualFold(filepath.Ext(p), e) {
					files = append(files, p)
				}
			}
		}
		return err
	}))
	sort.Strings(files)
	require.NotEmpty(t, files)
	m := bookMeta(it.Book)
	for _, name := range []string{"cover-noise.png", "cover.jpg", "apic.jpg"} {
		if b, err := os.ReadFile(it.Asset(name)); err == nil {
			m.CoverImage = b
			break
		}
	}
	require.NotEmpty(t, m.CoverImage, "%s has a cover asset", id)
	return it, files, m
}

func staging(t *testing.T, m *metadata.Metadata, files []plan.File, cover bool) writers.Request {
	t.Helper()
	p := &plan.Plan{Root: "Item", Layout: plan.LayoutSingle, Files: files}
	for _, f := range files {
		if d := filepath.ToSlash(filepath.Dir(filepath.FromSlash(f.RelPath))); d != "." {
			p.Dirs = append(p.Dirs, d)
			p.Layout = plan.LayoutDiscDirs
		}
	}
	if cover {
		p.CoverFile = plan.CoverFileName
	}
	dir := filepath.Join(t.TempDir(), ".zentag-staging-test", "Item")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	return writers.Request{Meta: m, Plan: p, StagingDir: dir}
}

func logResult(t *testing.T, res *writers.Result) {
	t.Helper()
	if res == nil {
		return
	}
	for _, f := range res.Files {
		t.Logf("%s: recipe=%q reasons=%v notes=%v problems=%v", filepath.Base(f.Path), f.Recipe, f.Reasons, f.Notes, f.Problems)
	}
}

func noErrors(t *testing.T, res *writers.Result) {
	t.Helper()
	for _, p := range res.Problems() {
		assert.NotEqual(t, verify.Error, p.Severity, "%s", p)
	}
}

// m4bCase is one single-file M4B corpus item.
type m4bCase struct {
	id, ext     string
	codec       string
	opts        writers.Options
	wantRecipe  string
	wantReasons []isobmff.ReasonCode
	refused     bool
	noChapters  bool // the item's chapters are not part of what transform writes
}

func reasonCodes(rs []string) []isobmff.ReasonCode {
	var out []isobmff.ReasonCode
	for _, r := range rs {
		code, _, _ := strings.Cut(r, ":")
		out = append(out, isobmff.ReasonCode(code))
	}
	return out
}

// TestCorpus_M4B covers the M4B pipeline per corpus item, both chapter writers, and the Dolby rule.
func TestCorpus_M4B(t *testing.T) {
	ff := ffw(t)
	cases := []m4bCase{
		{id: "E1", codec: "AAC"},
		{id: "E1", codec: "AAC", opts: writers.Options{ChapterWriter: writers.ChapterWriterFFmpeg}, wantRecipe: "R-C"},
		{id: "E2", codec: "AAC"}, // chapters inside the audio mdat: edited in place by TagLib for every codec
		{id: "E2", codec: "AAC", opts: writers.Options{ChapterWriter: writers.ChapterWriterFFmpeg}, wantRecipe: "R-C", wantReasons: []isobmff.ReasonCode{isobmff.ReasonChaptersInAudio}},
		{id: "E3", ext: ".m4a", codec: "AAC", wantRecipe: "R-N", wantReasons: []isobmff.ReasonCode{isobmff.ReasonFragmented}},
		{id: "E4", ext: ".m4a", codec: "AAC", wantRecipe: "R-N", wantReasons: []isobmff.ReasonCode{isobmff.ReasonMdtaMetadata}},
		{id: "E5", codec: "AAC", wantRecipe: "R-N", wantReasons: []isobmff.ReasonCode{isobmff.ReasonMultipleAudio, isobmff.ReasonVideoTrack}},
		{id: "E6", codec: "USAC"},
		{id: "E7", codec: "EAC3"},
		{id: "E8", codec: "EAC3", refused: true, wantReasons: []isobmff.ReasonCode{isobmff.ReasonFragmented}},
		{id: "E8", codec: "EAC3", opts: writers.Options{ForceRemux: true}, wantRecipe: "R-N", wantReasons: []isobmff.ReasonCode{isobmff.ReasonFragmented}},
		{id: "E23", codec: "AAC"},
		{id: "E24", codec: "AAC"},
	}
	for _, tc := range cases {
		name := tc.id
		if tc.opts.ChapterWriter != "" {
			name += "/writer=" + tc.opts.ChapterWriter
		}
		if tc.opts.ForceRemux {
			name += "/force-remux"
		}
		t.Run(name, func(t *testing.T) {
			ext := tc.ext
			if ext == "" {
				ext = ".m4b"
			}
			it, files, m := item(t, tc.id, ext)
			src := files[0]
			before, err := testutil.FileSHA256(src)
			require.NoError(t, err)
			chs := it.Chapters
			if tc.id == "E23" || tc.id == "E7" {
				chs = corpusChapters3()
			}
			m.Tracks = []metadata.Track{{Path: src, Container: "M4B", Codec: tc.codec, Chapters: chapters(chs)}}
			opts := tc.opts
			opts.Deep = true
			req := staging(t, m, []plan.File{{Track: 0, RelPath: "Item.m4b"}}, false)
			res, err := Write(context.Background(), req, ff, opts)
			logResult(t, res)
			after, _ := testutil.FileSHA256(src)
			assert.Equal(t, before, after, "source never modified")
			if tc.refused {
				require.ErrorIs(t, err, writers.ErrRefused)
				assert.ErrorContains(t, err, "--force-remux")
				assert.NoFileExists(t, req.OutputPath(req.Plan.Files[0]))
				return
			}
			require.NoError(t, err)
			fr := res.Files[0]
			assert.Equal(t, tc.wantRecipe, fr.Recipe)
			for _, want := range tc.wantReasons {
				assert.Contains(t, reasonCodes(fr.Reasons), want)
			}
			noErrors(t, res)
			verifyM4B(t, fr.Path, testutil.M4BExpect{Book: it.Book, Chapters: chs}, src)
			if tc.codec == "EAC3" && !tc.opts.ForceRemux {
				assert.Empty(t, fr.Recipe, "Dolby takes the TagLib path, no remux")
				assert.True(t, sameDec3(t, src, fr.Path), "dec3 byte-identical")
			}
			if tc.opts.ForceRemux {
				assert.NotEmpty(t, fr.Notes, "dec3 comparison recorded")
			}
		})
	}
}

// TestChaptersInAudioInPlace is Audible's layout: moov first and the QT chapter text inside the audio mdat. TagLib edits
// it in place for every codec, so dec3 and the audio stay untouched and --force-remux is not needed. The AAC case also
// ends its edit list before the last frame, as a real book did: an ffmpeg remux dropped that frame and verify refused
// (2145126 vs 2145127 samples).
func TestChaptersInAudioInPlace(t *testing.T) {
	ff := ffw(t)
	for _, tc := range []struct {
		id, codec string
		trimElst  bool
	}{{"E7", "EAC3", false}, {"E1", "AAC", true}} {
		t.Run(tc.id+"/"+tc.codec, func(t *testing.T) {
			it, files, m := item(t, tc.id, ".m4b")
			src := filepath.Join(t.TempDir(), "audible.m4b")
			tl := testutil.RequireTools(t, tools.FFmpeg)
			out, err := exec.Command(tl[tools.FFmpeg], "-nostdin", "-v", "error", "-i", files[0], "-map", "0:a:0", "-map_chapters", "-1",
				"-c", "copy", "-movflags", "+faststart", "-f", "mp4", src).CombinedOutput()
			require.NoError(t, err, "%s", out)
			f, err := taglib.Open(src, taglib.OpenOptions{})
			require.NoError(t, err)
			require.NoError(t, f.MP4SetChapters(taglib.ChapterQT, []taglib.Chapter{{Title: "Old 1"}, {Title: "Old 2", Start: 10 * time.Second}}))
			require.NoError(t, f.Save())
			require.NoError(t, f.Close())

			// Merge the chapter mdat TagLib appended into the audio mdat by growing the latter over it.
			b := mustRead(t, src)
			w, err := isobmff.Walk(src)
			require.NoError(t, err)
			require.Len(t, w.Mdats, 2)
			first, last := w.Mdats[0], w.Mdats[1]
			require.Equal(t, first.Offset+first.Size, last.Offset, "adjacent mdats")
			require.EqualValues(t, len(b), last.Offset+last.Size)
			binary.BigEndian.PutUint32(b[first.Offset:], uint32(first.Size+last.Size))
			if tc.trimElst {
				trimFirstEditList(t, b)
			}
			require.NoError(t, os.WriteFile(src, b, 0o644))
			w, err = isobmff.Walk(src)
			require.NoError(t, err)
			require.Contains(t, reasonCodesOf(w.Preflight()), isobmff.ReasonChaptersInAudio)

			before, err := testutil.FileSHA256(src)
			require.NoError(t, err)
			m.Tracks = []metadata.Track{{Path: src, Container: "M4B", Codec: tc.codec, Chapters: chapters(corpusChapters3())}}
			req := staging(t, m, []plan.File{{Track: 0, RelPath: "Item.m4b"}}, false)
			res, err := Write(context.Background(), req, ff, writers.Options{Deep: true})
			logResult(t, res)
			require.NoError(t, err)
			noErrors(t, res)
			fr := res.Files[0]
			assert.Empty(t, fr.Recipe, "no remux")
			verifyM4B(t, fr.Path, testutil.M4BExpect{Book: it.Book, Chapters: corpusChapters3()}, src)
			if tc.codec == "EAC3" {
				assert.True(t, sameDec3(t, src, fr.Path), "dec3 byte-identical")
			}
			after, _ := testutil.FileSHA256(src)
			assert.Equal(t, before, after, "source never modified")
		})
	}
}

// trimFirstEditList shortens the first elst entry's segment_duration by a quarter second, so the last frames lie past the edit
// list (what ffmpeg's mov demuxer drops on a remux).
func trimFirstEditList(t *testing.T, b []byte) {
	t.Helper()
	mv := bytes.Index(b, []byte("mvhd"))
	require.Positive(t, mv)
	ts := binary.BigEndian.Uint32(b[mv+16:]) // version 0: size, type, ver/flags, ctime, mtime, timescale
	if b[mv+4] == 1 {
		ts = binary.BigEndian.Uint32(b[mv+24:])
	}
	e := bytes.Index(b, []byte("elst"))
	require.Positive(t, e, "the remuxed source has an edit list")
	entry := e + 4 + 4 + 4 // version/flags, entry_count
	cut := uint64(ts / 4)
	if b[e+4] == 1 {
		d := binary.BigEndian.Uint64(b[entry:])
		require.Greater(t, d, cut)
		binary.BigEndian.PutUint64(b[entry:], d-cut)
		return
	}
	d := binary.BigEndian.Uint32(b[entry:])
	require.Greater(t, uint64(d), cut)
	binary.BigEndian.PutUint32(b[entry:], d-uint32(cut))
}

func corpusChapters3() []corpus.Chapter {
	return []corpus.Chapter{{Title: "Chapter 1", StartMs: 0, EndMs: 10000}, {Title: "Chapter 2", StartMs: 10000, EndMs: 20000}, {Title: "Chapter 3", StartMs: 20000, EndMs: 30000}}
}

// TestCorpus_E11_Merge merges three split parts.
func TestCorpus_E11_Merge(t *testing.T) {
	ff := ffw(t)
	it, files, m := item(t, "E11", ".m4b")
	require.Len(t, files, 3)
	for k, f := range files {
		m.Tracks = append(m.Tracks, metadata.Track{Path: f, Container: "M4B", Codec: "AAC", PartNumber: k + 1, Chapters: []metadata.Chapter{
			{Title: fmt.Sprintf("Part %d Chapter 1", k+1), Start: 0, End: 6 * time.Second},
			{Title: fmt.Sprintf("Part %d Chapter 2", k+1), Start: 6 * time.Second, End: 12 * time.Second}}})
	}
	merged, parts, err := MergeEngine.Merged(m)
	require.NoError(t, err)
	require.Len(t, merged.Tracks[0].Chapters, 6)
	req := staging(t, merged, []plan.File{{Track: 0, RelPath: "Item.m4b"}}, false)
	res, err := Merge(context.Background(), req, files, ff, writers.Options{Deep: true})
	logResult(t, res)
	require.NoError(t, err)
	assert.Equal(t, "concat+R-N", res.Files[0].Recipe)
	noErrors(t, res)
	var want []corpus.Chapter
	var off int64
	for k, p := range parts {
		for _, c := range m.Tracks[k].Chapters {
			want = append(want, corpus.Chapter{Title: c.Title, StartMs: off + c.Start.Milliseconds()})
		}
		off += p.Duration.Milliseconds()
	}
	verifyM4B(t, res.Files[0].Path, testutil.M4BExpect{Book: it.Book, Chapters: want}, files...)
}

// TestCorpus_E12_DiscFiles: one M4B per disc with disk n/total.
func TestCorpus_E12_DiscFiles(t *testing.T) {
	ff := ffw(t)
	it, files, m := item(t, "E12", ".m4b")
	require.Len(t, files, 2)
	m.Discs, m.DiscLayout = 2, metadata.DiscLayoutFiles
	var pf []plan.File
	for k, f := range files {
		m.Tracks = append(m.Tracks, metadata.Track{Path: f, Container: "M4B", Codec: "AAC", Disc: k + 1, Chapters: []metadata.Chapter{
			{Title: fmt.Sprintf("Disc %d Chapter 1", k+1)}, {Title: fmt.Sprintf("Disc %d Chapter 2", k+1), Start: 7500 * time.Millisecond}}})
		pf = append(pf, plan.File{Track: k, RelPath: fmt.Sprintf("Disc %d.m4b", k+1)})
	}
	req := staging(t, m, pf, false)
	res, err := Write(context.Background(), req, ff, writers.Options{})
	logResult(t, res)
	require.NoError(t, err)
	noErrors(t, res)
	for k, fr := range res.Files {
		verifyM4B(t, fr.Path, testutil.M4BExpect{Book: it.Book, Disc: fmt.Sprintf("%d/2", k+1),
			Chapters: []corpus.Chapter{{Title: fmt.Sprintf("Disc %d Chapter 1", k+1)}, {Title: fmt.Sprintf("Disc %d Chapter 2", k+1), StartMs: 7500}}}, files[k])
	}
}

// TestCorpus_MP3 runs the MP3 pipeline on E13 (ID3v1 + APE + ID3v2.3 junk + APIC) and E14 (VBR).
func TestCorpus_MP3(t *testing.T) {
	ff := ffw(t)
	for _, id := range []string{"E13", "E14"} {
		t.Run(id, func(t *testing.T) {
			it, files, m := item(t, id, ".mp3")
			var pf []plan.File
			for k, f := range files {
				m.Tracks = append(m.Tracks, metadata.Track{Path: f, Codec: "MP3", PartNumber: k + 1})
				pf = append(pf, plan.File{Track: k, RelPath: fmt.Sprintf("%d. Part - The Test Book (2021).mp3", k+1)})
			}
			req := staging(t, m, pf, true)
			res, err := Write(context.Background(), req, ff, writers.Options{Deep: true})
			logResult(t, res)
			require.NoError(t, err)
			noErrors(t, res)
			for k, fr := range res.Files {
				testutil.VerifyMP3(t, fr.Path, files[k], it.Book, fmt.Sprintf("%d/%d", k+1, len(files)))
			}
			testutil.VerifyLooseCover(t, req.StagingDir)
		})
	}
}

// TestCorpus_FLAC runs the FLAC pipeline on E15 (seektable + padding), E16 (zero MD5) and E17 (Disc N/).
func TestCorpus_FLAC(t *testing.T) {
	ff := ffw(t)
	for _, id := range []string{"E15", "E16", "E17"} {
		t.Run(id, func(t *testing.T) {
			it, files, m := item(t, id, ".flac")
			var pf []plan.File
			for k, f := range files {
				tr := metadata.Track{Path: f, Codec: "FLAC", PartNumber: k + 1}
				rel := fmt.Sprintf("%d. Part.flac", k+1)
				if id == "E17" {
					tr.Disc, tr.PartNumber = k/2+1, k%2+1
					rel = fmt.Sprintf("Disc %d/%d. Part.flac", tr.Disc, tr.PartNumber)
					m.Discs, m.DiscLayout = 2, metadata.DiscLayoutDirs
				}
				m.Tracks = append(m.Tracks, tr)
				pf = append(pf, plan.File{Track: k, RelPath: rel})
			}
			req := staging(t, m, pf, true)
			res, err := Write(context.Background(), req, ff, writers.Options{Deep: true, FixFLACMD5: id == "E16"})
			logResult(t, res)
			require.NoError(t, err)
			noErrors(t, res)
			for k, fr := range res.Files {
				assert.Equal(t, id == "E16" && k == 0, fr.Reencoded, "only the zero-MD5 file is re-encoded")
				testutil.VerifyFLAC(t, fr.Path, files[k], it.Book, fr.Reencoded)
			}
			testutil.VerifyLooseCover(t, req.StagingDir)
		})
	}
}

// verifyM4B runs internal/testutil's independent checks, then compares the audio itself: the sample bytes in decode
// order and ffmpeg's per-packet MD5s. testutil.PacketHashes takes the last framemd5 column, which is the side-data
// hash when a packet carries skip-samples side data (the R-N/concat output's edit list), so the packet hash is
// compared here by its own column.
func verifyM4B(t *testing.T, out string, e testutil.M4BExpect, sources ...string) {
	t.Helper()
	if msg := decodeErrors(t, sources[0]); msg != "" {
		// testutil.VerifyM4B ends with a deep decode that must print nothing; ffmpeg 9.0.2 cannot decode this
		// source (E6 USAC: "Not yet implemented"), so the output cannot pass it either. core/verify already
		// downgraded that step to a warn after decoding the source; the audio checks below still run.
		t.Logf("skipping testutil.VerifyM4B: ffmpeg cannot decode the source: %s", msg)
	} else {
		if len(e.Sources) == 0 {
			e.Sources = sources // the first source is the base whose tags must be kept
		}
		testutil.VerifyM4B(t, out, e)
	}
	want, n, err := verify.SampleDigest(sources...)
	require.NoError(t, err)
	got, m, err := verify.SampleDigest(out)
	require.NoError(t, err)
	assert.Equal(t, n, m, "sample count = sum of sources")
	assert.Equal(t, want, got, "audio sample bytes identical")
	var wantP []string
	for _, s := range sources {
		wantP = append(wantP, packetHashes(t, s)...)
	}
	assert.Equal(t, wantP, packetHashes(t, out), "audio packets identical (ffmpeg framemd5 packet column)")
}

func packetHashes(t *testing.T, path string) []string {
	t.Helper()
	ff := testutil.RequireTools(t, tools.FFmpeg)[tools.FFmpeg]
	b, err := exec.Command(ff, "-v", "error", "-ignore_editlist", "1", "-i", path, "-map", "0:a:0", "-c", "copy", "-f", "framemd5", "-").Output()
	require.NoError(t, err)
	var out []string
	for _, line := range strings.Split(string(b), "\n") {
		f := strings.Split(strings.TrimSpace(line), ",")
		if len(f) >= 6 && !strings.HasPrefix(f[0], "#") {
			out = append(out, strings.TrimSpace(f[5]))
		}
	}
	return out
}

// decodeErrors is ffmpeg's error output for a full decode of path ("" = clean).
func decodeErrors(t *testing.T, path string) string {
	t.Helper()
	ff := testutil.RequireTools(t, tools.FFmpeg)[tools.FFmpeg]
	out, err := exec.Command(ff, "-v", "error", "-nostdin", "-i", path, "-map", "0:a:0", "-f", "null", "-").CombinedOutput()
	msg := strings.TrimSpace(string(out))
	if err != nil && msg == "" {
		msg = err.Error()
	}
	return msg
}

// TestPreflightTriggers_Generated covers the preflight triggers the corpus lacks, on files made here with ffmpeg and a
// few in-place box edits: mdat size 0, no ftyp, qt brand metadata, and the broken chapter-reference layouts, which
// TagLib's chapter replace resolves without a remux.
func TestPreflightTriggers_Generated(t *testing.T) {
	ff := ffw(t)
	bin := testutil.RequireTools(t, tools.FFmpeg)[tools.FFmpeg]
	dir := t.TempDir()
	p := func(n string) string { return filepath.Join(dir, n) }
	run := func(args ...string) {
		t.Helper()
		out, err := exec.Command(bin, append([]string{"-nostdin", "-v", "error", "-y"}, args...)...).CombinedOutput()
		require.NoError(t, err, "%s", out)
	}
	ch := ";FFMETADATA1\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=0\nEND=1500\ntitle=A\n\n[CHAPTER]\nTIMEBASE=1/1000\nSTART=1500\nEND=4000\ntitle=B\n"
	require.NoError(t, os.WriteFile(p("ch.txt"), []byte(ch), 0o644))
	enc := []string{"-f", "lavfi", "-i", "anoisesrc=d=4:c=pink:a=0.1:r=44100:seed=3", "-ac", "1", "-c:a", "aac", "-b:a", "32k", "-fflags", "+bitexact", "-flags:a", "+bitexact"}
	run(append(enc, "-f", "ipod", p("base.m4b"))...)
	run("-i", p("base.m4b"), "-i", p("ch.txt"), "-map", "0:a:0", "-map_metadata", "1", "-map_chapters", "1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", p("rc.m4b"))
	run("-i", p("rc.m4b"), "-map", "0:a:0", "-map_metadata", "-1", "-c", "copy", "-fflags", "+bitexact", "-f", "ipod", p("bad3.m4b"))
	require.NoError(t, writers.CopyFile(p("rc.m4b"), p("orphan.m4b")))
	retype(t, p("orphan.m4b"), "tref", "free")
	run("-i", p("base.m4b"), "-map", "0:a:0", "-c", "copy", "-movflags", "+faststart", "-f", "ipod", p("eof.m4b"))
	patchMdatToEOF(t, p("eof.m4b"))
	require.NoError(t, writers.CopyFile(p("base.m4b"), p("noftyp.m4b")))
	retype(t, p("noftyp.m4b"), "ftyp", "free")
	run("-i", p("base.m4b"), "-map", "0:a:0", "-c", "copy", "-metadata", "title=QuickTime", "-f", "mov", p("mov.m4b"))

	cases := []struct {
		file     string
		recipe   string
		reason   isobmff.ReasonCode
		deferred bool
	}{
		{"bad3.m4b", "", isobmff.ReasonBrokenChapterRef, true},
		{"orphan.m4b", "", isobmff.ReasonOrphanText, true},
		{"eof.m4b", "R-N", isobmff.ReasonMdatToEOF, false},
		{"noftyp.m4b", "R-N", isobmff.ReasonNoFtyp, false},
		{"mov.m4b", "R-N", isobmff.ReasonQuickTimeMeta, false},
	}
	book := corpus.Book{Author: []string{"Jane Doe"}, Title: "Trigger Book", Year: 2020, Narrator: []string{"John Smith"}, Language: "eng", ISBN: "9780306406157"}
	for _, tc := range cases {
		t.Run(tc.file, func(t *testing.T) {
			f, err := isobmff.Walk(p(tc.file))
			require.NoError(t, err)
			a := MergeAssess(f)
			if tc.deferred {
				assert.Contains(t, reasonCodesOf(a.Deferred), tc.reason)
			} else {
				assert.Contains(t, reasonCodesOf(a.Reasons), tc.reason)
			}
			m := bookMeta(book)
			m.CoverImage = mustRead(t, filepath.Join("..", "..", "..", "internal", "taglib", "testdata", "zt-cover.jpg"))
			m.Tracks = []metadata.Track{{Path: p(tc.file), Container: "M4B", Codec: "AAC",
				Chapters: []metadata.Chapter{{Title: "A"}, {Title: "B", Start: 1500 * time.Millisecond}}}}
			req := staging(t, m, []plan.File{{Track: 0, RelPath: "Item.m4b"}}, false)
			res, err := Write(context.Background(), req, ff, writers.Options{Deep: true})
			logResult(t, res)
			require.NoError(t, err)
			assert.Equal(t, tc.recipe, res.Files[0].Recipe)
			noErrors(t, res)
			verifyM4B(t, res.Files[0].Path, testutil.M4BExpect{Book: book, Chapters: []corpus.Chapter{{Title: "A"}, {Title: "B", StartMs: 1500}}}, p(tc.file))
		})
	}
}

// MergeAssess is M4BEngine.Assess with default options (the TagLib chapter writer).
func MergeAssess(f *isobmff.File) M4BEngine.Assessment {
	return M4BEngine.Assess(f, writers.Options{}, 0)
}

func reasonCodesOf(rs []isobmff.Reason) []isobmff.ReasonCode {
	var out []isobmff.ReasonCode
	for _, r := range rs {
		out = append(out, r.Code)
	}
	return out
}

func mustRead(t *testing.T, p string) []byte {
	t.Helper()
	b, err := os.ReadFile(p)
	require.NoError(t, err)
	return b
}

// retype renames every box of type from to "to" in place (4 bytes, nothing moves), as the corpus generator does.
func retype(t *testing.T, path, from, to string) {
	t.Helper()
	f, err := isobmff.Walk(path)
	require.NoError(t, err)
	fh, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer fh.Close()
	n := 0
	for _, b := range f.Boxes {
		if b.Type == from {
			_, err := fh.WriteAt([]byte(to), b.Offset+4)
			require.NoError(t, err)
			n++
		}
	}
	require.Positive(t, n, "no %s box in %s", from, path)
}

// patchMdatToEOF sets the size field of the last top-level box, an mdat, to 0 ("extends to the end").
func patchMdatToEOF(t *testing.T, path string) {
	t.Helper()
	f, err := isobmff.Walk(path)
	require.NoError(t, err)
	last := f.Top[len(f.Top)-1]
	require.Equal(t, "mdat", last.Type, "faststart puts mdat last")
	require.EqualValues(t, 8, last.Header)
	fh, err := os.OpenFile(path, os.O_RDWR, 0)
	require.NoError(t, err)
	defer fh.Close()
	_, err = fh.WriteAt([]byte{0, 0, 0, 0}, last.Offset)
	require.NoError(t, err)
}

func sameDec3(t *testing.T, a, b string) bool {
	t.Helper()
	entry := func(p string) []byte {
		f, err := isobmff.Walk(p)
		require.NoError(t, err)
		e, err := writers.SampleEntry(f, f.FirstAudio())
		require.NoError(t, err)
		require.NotNil(t, writers.EntryChild(e, "dec3"), "%s has dec3", p)
		return e
	}
	return writers.SameDec3(entry(a), entry(b))
}
