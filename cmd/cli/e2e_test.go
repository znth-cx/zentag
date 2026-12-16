//go:build integration || fixtures

package main

// End-to-end harness: drive the real zentag
// binary over the generated corpus, then verify the output independently
// (internal/testutil). Run with:
//
//	go test -tags integration ./cmd/cli -run TestE2E -v
//	go test -tags fixtures    ./cmd/cli -run 'TestE2EThirdParty|TestE2ELarge' -v

import (
	"bytes"
	"math"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/corpus"
	"github.com/znth-cx/zentag/internal/testutil/media"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

func TestMain(m *testing.M) { testutil.Main(m) }

// e2eCase is the per-item expectation table entry.
type e2eCase struct {
	// pre: rule ids check must report on the untouched input (broken-input goldens).
	pre []testutil.RuleMatch
	// preNot: false positives check must not report on the input.
	preNot []testutil.RuleMatch
	// post: rule ids check must still report on the output, each not Fixable: findings in input tags transform keeps
	// as they are, so they do not fail transform's post-write check.
	post []testutil.RuleMatch
	// refuseUnless: transform must refuse without these args, then succeed with them (E8).
	refuseUnless []string
	// refused: transform must always refuse the item, with a message containing this text, and write nothing (disc releases).
	refused string
	codec   string // RULES §3 codec token of the output ("" = do not check the name)
	// inPlace uses the item's input tree directly instead of a copy (E10: a
	// 4.8 GB private copy already).
	inPlace bool
	// verify adds item-specific assertions after the generic ones.
	verify func(t *testing.T, r *e2eRun)
}

// e2eRun is the state of one item's run.
type e2eRun struct {
	it      *corpus.Item
	srcRoot string // copy of the item's input tree
	input   string // path passed to transform/check
	cli     *testutil.CLI
	outDir  string // the single item directory transform produced
	files   []string
}

// runE2E is the common pipeline: copy, pre-check, transform --yes, locate the
// output, check it (zero fixable violations), verify by kind, cross-read.
func runE2E(t *testing.T, it *corpus.Item, c e2eCase) {
	testutil.RequireTools(t, tools.FFmpeg, tools.FFprobe, tools.MediaInfo)
	r := &e2eRun{it: it, cli: testutil.NewCLI(t)}
	if c.inPlace {
		r.srcRoot, r.input = it.InputRoot(), it.InputPath()
	} else {
		r.srcRoot, r.input = testutil.CopyItem(t, it)
	}
	before := testutil.TreeHash(t, r.srcRoot)

	if len(c.pre) > 0 || len(c.preNot) > 0 {
		t.Run("precheck", func(t *testing.T) {
			res := r.cli.Run(t, "check", "--json", r.input)
			vs, err := testutil.ParseViolations(res.Stdout)
			require.NoError(t, err, res.String())
			testutil.AssertViolations(t, vs, testutil.Expect{Must: c.pre, MustNot: c.preNot})
		})
	}

	args := append([]string{"transform", "--yes"}, it.TransformFlags()...)
	if c.refused != "" {
		res := r.cli.Run(t, append(args, r.input)...)
		assert.NotZero(t, res.ExitCode, "transform must refuse\n%s", res)
		assert.Contains(t, strings.ToLower(res.Stdout+res.Stderr), c.refused, "refusal says why")
		assert.Empty(t, visibleEntries(t, r.cli.OutputDir), "refused transform writes nothing")
		assert.Equal(t, before, testutil.TreeHash(t, r.srcRoot), "source files are never modified")
		return
	}
	if len(c.refuseUnless) > 0 {
		res := r.cli.Run(t, append(args, r.input)...)
		assert.NotZero(t, res.ExitCode, "transform must refuse without %v\n%s", c.refuseUnless, res)
		assert.Contains(t, strings.ToLower(res.Stdout+res.Stderr), strings.TrimLeft(c.refuseUnless[0], "-"),
			"refusal names the override flag")
		assert.Empty(t, visibleEntries(t, r.cli.OutputDir), "refused transform writes nothing")
		args = append(args, c.refuseUnless...)
	}
	res := r.cli.Run(t, append(args, r.input)...)
	require.Zero(t, res.ExitCode, "transform --yes failed\n%s", res)
	assert.Equal(t, before, testutil.TreeHash(t, r.srcRoot), "source files are never modified")

	entries := visibleEntries(t, r.cli.OutputDir)
	for _, e := range listAll(t, r.cli.OutputDir) {
		assert.False(t, strings.HasPrefix(e, ".zentag-staging-"), "staging dir left behind: %s", e)
	}
	require.Len(t, entries, 1, "transform writes exactly one item directory into output_dir: %v", entries)
	r.outDir = filepath.Join(r.cli.OutputDir, entries[0])
	r.files = testutil.ListTree(t, r.outDir)
	t.Logf("output %s: %v", entries[0], r.files)

	t.Run("check_output", func(t *testing.T) {
		cr := r.cli.Run(t, "check", "--json", r.outDir)
		vs, err := testutil.ParseViolations(cr.Stdout)
		require.NoError(t, err, cr.String())
		testutil.AssertViolations(t, vs, testutil.Expect{NoFixable: true, Must: c.post, MustNot: []testutil.RuleMatch{
			{Rule: "naming", Severity: "trumpable", Why: "transform names the output itself"},
		}})
		for _, v := range vs {
			for _, m := range c.post {
				if m.Matches(v) {
					assert.False(t, v.IsFixableFailure(), "%s is in a kept input tag, so it is not fixable", v)
				}
			}
		}
	})

	t.Run("verify", func(t *testing.T) {
		verifyByKind(t, r, c)
		if c.verify != nil {
			c.verify(t, r)
		}
	})
}

func verifyByKind(t *testing.T, r *e2eRun, c e2eCase) {
	b := r.it.Book
	switch r.it.Kind {
	case "m4b":
		src := mediaFiles(t, r.input, ".m4b", ".m4a", ".mp4")
		require.Len(t, src, 1)
		outs := filesWithExt(r.files, ".m4b")
		require.Len(t, outs, 1, "one M4B in the output: %v", r.files)
		assert.Len(t, r.files, 1, "nothing but the M4B in the output (RULES §6 extra files, §8 no loose cover): %v", r.files)
		assert.Equal(t, filepath.Base(r.outDir)+".m4b", outs[0], "single-file track name = directory name (RULES §3)")
		out := filepath.Join(r.outDir, outs[0])
		testutil.VerifyM4B(t, out, testutil.M4BExpect{Book: b, Sources: src, Chapters: r.it.Chapters})
		assertDirName(t, r, "M4B", c.codec)
		testutil.CrossRead(t, out, b.Title)
	case "m4b-split":
		src := mediaFiles(t, r.input, ".m4b")
		outs := filesWithExt(r.files, ".m4b")
		require.Len(t, outs, 1, "split parts merged into one M4B: %v", r.files)
		assert.Len(t, r.files, 1, "nothing but the M4B: %v", r.files)
		out := filepath.Join(r.outDir, outs[0])
		testutil.VerifyM4B(t, out, testutil.M4BExpect{Book: b, Sources: src, ChapterCounts: []int{len(src), 2 * len(src)}})
		assertDirName(t, r, "M4B", c.codec)
	case "m4b-disc":
		src := mediaFiles(t, r.input, ".m4b")
		outs := filesWithExt(r.files, ".m4b")
		require.Len(t, outs, len(src), "one M4B per disc: %v", r.files)
		for i, o := range outs {
			n := strconv.Itoa(i + 1)
			assert.Contains(t, o, "Disc "+n, "disc file name")
			testutil.VerifyM4B(t, filepath.Join(r.outDir, o), testutil.M4BExpect{Book: b, Sources: src[i : i+1],
				ChapterCounts: []int{2}, Disc: n + "/" + strconv.Itoa(len(src))})
		}
		assertDirName(t, r, "M4B", c.codec)
	case "mp3", "flac":
		ext := "." + r.it.Kind
		src := mediaFiles(t, r.input, ext)
		verifyTracks(t, r, "", src, ext)
		testutil.VerifyLooseCover(t, r.outDir)
		assertOnlyFiles(t, r.files, ext, "cover.jpg")
		assertDirName(t, r, "", c.codec)
	case "flac-disc":
		for d := 1; d <= 2; d++ {
			disc := "Disc " + strconv.Itoa(d)
			src := mediaFiles(t, filepath.Join(r.input, disc), ".flac")
			verifyTracks(t, r, disc, src, ".flac")
		}
		testutil.VerifyLooseCover(t, r.outDir)
		assertDirName(t, r, "", c.codec)
	default:
		t.Fatalf("unknown kind %q", r.it.Kind)
	}
}

// verifyTracks pairs sorted outputs (in sub, "" or "Disc N") with sorted sources.
func verifyTracks(t *testing.T, r *e2eRun, sub string, src []string, ext string) {
	t.Helper()
	var outs []string
	for _, f := range filesWithExt(r.files, ext) {
		if filepath.ToSlash(filepath.Dir(filepath.FromSlash(f))) == firstNonEmpty(sub, ".") {
			outs = append(outs, f)
		}
	}
	require.Len(t, outs, len(src), "one output track per source in %q: %v", sub, r.files)
	pat := testutil.TrackNamePattern(r.it.Book, ext)
	width := len(strconv.Itoa(len(src)))
	for i, o := range outs {
		if len(src) == 1 && sub == "" {
			// RULES §3: a single-file track is named like its directory (E18)
			assert.Equal(t, filepath.Base(r.outDir)+ext, filepath.Base(o), "single-file track name = directory name (RULES §3)")
		} else if m := pat.FindStringSubmatch(filepath.Base(o)); assert.NotNil(t, m, "track name %q matches `PartNumber. ChapterName - Title (Year)`", o) {
			assert.Len(t, m[1], width, "PartNumber padded to %d digits (RULES §3)", width)
			n, _ := strconv.Atoi(m[1])
			assert.Equal(t, i+1, n, "PartNumber order")
		}
		out := filepath.Join(r.outDir, filepath.FromSlash(o))
		track := strconv.Itoa(i+1) + "/" + strconv.Itoa(len(src))
		if ext == ".mp3" {
			testutil.VerifyMP3(t, out, src[i], r.it.Book, track)
		} else {
			fixed := r.it.Feature("zero_md5") == filepath.Base(src[i])
			testutil.VerifyFLAC(t, out, src[i], r.it.Book, fixed)
		}
	}
}

// assertDirName checks the RULES §3 directory name and the bitrate token (audio stream size over duration)
// against an independent duration-weighted average from MediaInfo.
func assertDirName(t *testing.T, r *e2eRun, container, codec string) {
	t.Helper()
	b := r.it.Book
	name := filepath.Base(r.outDir)
	if codec == "" || strings.ContainsAny(b.Author[0]+b.Narrator[0], `;\/:*?"<>|`) {
		assert.Contains(t, name, b.Title, "directory name contains the title")
		return
	}
	m := testutil.DirNamePattern(b, container, codec).FindStringSubmatch(name)
	if !assert.NotNil(t, m, "directory name %q matches RULES §3 for %s %s", name, container, codec) {
		return
	}
	got, _ := strconv.Atoi(m[1])
	want := weightedKbps(t, r)
	assert.InDelta(t, want, got, 2, "bitrate token = duration-weighted average audio bitrate")
}

func weightedKbps(t *testing.T, r *e2eRun) int {
	var bits, secs float64
	for _, f := range r.files {
		switch strings.ToLower(filepath.Ext(f)) {
		case ".m4b", ".mp3", ".flac":
		default:
			continue
		}
		a := testutil.ReadMediaInfo(t, filepath.Join(r.outDir, filepath.FromSlash(f))).Track("Audio")
		size, _ := strconv.ParseFloat(a.Get("StreamSize"), 64)
		dur, _ := strconv.ParseFloat(a.Get("Duration"), 64)
		bits += size * 8
		secs += dur
	}
	if secs == 0 {
		return 0
	}
	return int(math.Round(bits / secs / 1000))
}

// mp4Box returns the raw bytes of the first box of type typ inside moov (e.g. dec3).
func mp4Box(t *testing.T, path, typ string) []byte {
	t.Helper()
	m, err := media.ReadMP4(path)
	require.NoError(t, err)
	moov := m.Box("moov")
	require.NotNil(t, moov)
	p := moov.Payload()
	i := bytes.Index(p, []byte(typ))
	if i < 4 {
		return nil
	}
	size := int(uint32(p[i-4])<<24 | uint32(p[i-3])<<16 | uint32(p[i-2])<<8 | uint32(p[i-1]))
	if i-4+size > len(p) || size < 8 {
		return nil
	}
	return p[i-4 : i-4+size]
}

func mediaFiles(t *testing.T, input string, exts ...string) []string {
	t.Helper()
	fi, err := os.Stat(input)
	require.NoError(t, err)
	if !fi.IsDir() {
		return []string{input}
	}
	entries, err := os.ReadDir(input)
	require.NoError(t, err)
	var out []string
	for _, e := range entries {
		for _, x := range exts {
			if !e.IsDir() && strings.EqualFold(filepath.Ext(e.Name()), x) {
				out = append(out, filepath.Join(input, e.Name()))
			}
		}
	}
	sort.Strings(out)
	return out
}

func filesWithExt(files []string, ext string) []string {
	var out []string
	for _, f := range files {
		if strings.EqualFold(filepath.Ext(f), ext) {
			out = append(out, f)
		}
	}
	sort.Strings(out)
	return out
}

func assertOnlyFiles(t *testing.T, files []string, ext string, extra ...string) {
	t.Helper()
	for _, f := range files {
		if strings.HasSuffix(f, "/") || strings.EqualFold(filepath.Ext(f), ext) {
			continue
		}
		ok := false
		for _, x := range extra {
			ok = ok || f == x
		}
		assert.True(t, ok, "unexpected file in output: %s (RULES §6 extra files)", f)
	}
}

func visibleEntries(t *testing.T, dir string) []string {
	var out []string
	for _, e := range listAll(t, dir) {
		if !strings.HasPrefix(e, ".") {
			out = append(out, e)
		}
	}
	return out
}

func listAll(t *testing.T, dir string) []string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	out := make([]string, 0, len(entries))
	for _, e := range entries {
		out = append(out, e.Name())
	}
	return out
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}
