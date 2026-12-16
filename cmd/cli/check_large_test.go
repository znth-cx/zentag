//go:build integration

package main

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/tagread"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// largeCheckBudget bounds check on a 4.5 GiB item: it must not read the audio (no --deep).
const largeCheckBudget = 10 * time.Second

// largeGap puts the mdat past 4.5 GiB, so every chunk offset needs co64.
const largeGap = 4<<30 + 512<<20

// TestCheckLargeSparseM4B proves check reads only the moov of a > 4 GiB M4B: a small real M4B (QT + Nero chapters) is rewritten as
// ftyp | moov (stco -> co64) | 4.5 GiB sparse free box | mdat, so its chunk offsets and chapter samples sit past 2^32. Reading the hole
// would cost seconds; the whole check must finish well inside the budget. Skips where the file system cannot make sparse files.
func TestCheckLargeSparseM4B(t *testing.T) {
	bins := testutil.RequireTools(t, tools.MediaInfo, tools.FFprobe, tools.FFmpeg)
	src, err := os.ReadFile(filepath.Join(testutil.RepoRoot(t), "internal", "taglib", "testdata", "zt-aac.m4b"))
	require.NoError(t, err)
	dir := filepath.Join(t.TempDir(), "Large Book")
	require.NoError(t, os.MkdirAll(dir, 0o755))
	path := filepath.Join(dir, "large.m4b")
	if err := writeLargeSparseM4B(path, src, largeGap); err != nil {
		t.Skipf("cannot make a sparse > 4 GiB file here: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	st, err := os.Stat(path)
	require.NoError(t, err)
	require.Greater(t, st.Size(), int64(4<<30)+int64(512<<20))

	ctx := context.Background()
	t0 := time.Now()
	_, err = tagread.Read(ctx, path, tagread.Options{})
	require.NoError(t, err)
	t1 := time.Now()
	_, err = mediainfo.New(bins[tools.MediaInfo]).Inspect(ctx, path)
	require.NoError(t, err)
	t.Logf("TagLib read %s, MediaInfo %s", t1.Sub(t0), time.Since(t1))

	cli := testutil.NewCLI(t)
	start := time.Now()
	res := cli.Run(t, "check", "--json", dir)
	took := time.Since(start)
	t.Logf("check on a %.2f GiB M4B took %s", float64(st.Size())/(1<<30), took)
	assert.Less(t, took, largeCheckBudget, "check must not read the audio payload")

	vs, err := testutil.ParseViolations(res.Stdout)
	require.NoError(t, err, res.String())
	testutil.AssertViolations(t, vs, testutil.Expect{MustNot: []testutil.RuleMatch{
		{Rule: "gather_error", Why: "a > 4 GiB M4B is read"},
		{Rule: "chapters_qt_missing|chapters", Why: "QT chapter samples past 2^32 are read through co64"},
		{Rule: "required_tags", Field: "title|author", Why: "ilst is read from the moov"},
	}})
}

// TestCheckZ6 times check on the real > 4 GiB fixture Z6 from the large-fixture directory, when present.
func TestCheckZ6(t *testing.T) {
	testutil.RequireTools(t, tools.MediaInfo, tools.FFprobe, tools.FFmpeg)
	large, err := tools.LargeDir() // ZENTAG_LARGE_DIR overrides the default location
	require.NoError(t, err)
	src := filepath.Join(large, "Z6.m4b")
	if _, err := os.Stat(src); err != nil {
		t.Skipf("Z6 absent: %v", err)
	}
	cli := testutil.NewCLI(t)
	start := time.Now()
	res := cli.Run(t, "check", "--json", src) // read-only: check never writes
	took := time.Since(start)
	t.Logf("check on Z6 took %s", took)
	assert.Less(t, took, largeCheckBudget)
	_, err = testutil.ParseViolations(res.Stdout)
	require.NoError(t, err, res.String())
}

// writeLargeSparseM4B rewrites src (ftyp, mdat, moov with stco) as ftyp, moov with co64, a sparse free box of gap bytes, mdat.
func writeLargeSparseM4B(path string, src []byte, gap int64) error {
	var ftyp, mdat, moov []byte
	var mdatStart int64
	for i := 0; i+8 <= len(src); {
		size := int(binary.BigEndian.Uint32(src[i:]))
		if size < 8 || i+size > len(src) {
			break
		}
		switch string(src[i+4 : i+8]) {
		case "ftyp":
			ftyp = src[i : i+size]
		case "mdat":
			mdat, mdatStart = src[i:i+size], int64(i)
		case "moov":
			moov = src[i : i+size]
		}
		i += size
	}
	if ftyp == nil || mdat == nil || moov == nil {
		return errNoLayout
	}
	// co64 sizes do not depend on the offsets, so one dry run gives the moov size
	newMoovLen := int64(len(toCo64(moov, 0)))
	newMdatStart := int64(len(ftyp)) + newMoovLen + gap
	newMoov := toCo64(moov, newMdatStart-mdatStart)

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := makeSparse(f); err != nil {
		return err
	}
	head := append(append([]byte{}, ftyp...), newMoov...)
	head = binary.BigEndian.AppendUint32(head, 1) // 64-bit size: the free box is larger than 4 GiB
	head = append(head, "free"...)
	head = binary.BigEndian.AppendUint64(head, uint64(gap))
	if _, err := f.Write(head); err != nil {
		return err
	}
	if _, err := f.WriteAt(mdat, newMdatStart); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return checkSparse(f, newMdatStart+int64(len(mdat)))
}

type layoutError string

func (e layoutError) Error() string { return string(e) }

const errNoLayout = layoutError("source is not ftyp/mdat/moov")

// toCo64 rebuilds a box tree, turning every stco into a co64 with offsets moved by delta (ISO 14496-12 §8.7.5) and fixing sizes.
func toCo64(box []byte, delta int64) []byte {
	typ := string(box[4:8])
	body := box[8:]
	switch typ {
	case "moov", "trak", "mdia", "minf", "stbl":
		var out []byte
		for i := 0; i+8 <= len(body); {
			size := int(binary.BigEndian.Uint32(body[i:]))
			if size < 8 || i+size > len(body) {
				break
			}
			out = append(out, toCo64(body[i:i+size], delta)...)
			i += size
		}
		return boxOf(typ, out)
	case "stco":
		n := int(binary.BigEndian.Uint32(body[4:]))
		out := append([]byte{}, body[:8]...) // version/flags, count
		for j := range n {
			off := int64(binary.BigEndian.Uint32(body[8+4*j:])) + delta
			out = binary.BigEndian.AppendUint64(out, uint64(off))
		}
		return boxOf("co64", out)
	case "co64":
		out := append([]byte{}, body...)
		n := int(binary.BigEndian.Uint32(out[4:]))
		for j := range n {
			at := out[8+8*j:]
			binary.BigEndian.PutUint64(at, uint64(int64(binary.BigEndian.Uint64(at))+delta))
		}
		return boxOf(typ, out)
	}
	return append([]byte{}, box...)
}

func boxOf(typ string, body []byte) []byte {
	out := binary.BigEndian.AppendUint32(nil, uint32(8+len(body)))
	return append(append(out, typ...), body...)
}
