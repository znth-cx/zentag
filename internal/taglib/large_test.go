package taglib_test

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/internal/taglib"
)

// largeGap pushes mdat and moov past 2 GiB but keeps chunk offsets below 2^32, so stco still fits.
const largeGap = 2<<30 + 512<<20

// TestLargeSparseFile: a file past 2 GiB (moov at ~2.5 GiB) opens, reads and saves under WASI.
// It needs the fork's 64-bit file offsets (fseeko/ftello). The file is sparse, so it costs almost no disk.
func TestLargeSparseFile(t *testing.T) {
	if testing.Short() {
		t.Skip("large sparse file skipped under -short")
	}
	t.Parallel()
	src, err := os.ReadFile(filepath.Join("testdata", "zt-aac.m4b"))
	require.NoError(t, err)
	path := filepath.Join(t.TempDir(), "large.m4b")
	if err := writeSparseShifted(path, src, largeGap); err != nil {
		t.Skipf("cannot make a sparse file here: %v", err)
	}
	t.Cleanup(func() { _ = os.Remove(path) })
	st, err := os.Stat(path)
	require.NoError(t, err)
	require.Greater(t, st.Size(), int64(2<<30))

	f, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
	require.NoError(t, err, "needs the fork's 64-bit fseeko/ftello fix")
	p := must(f.Properties())
	assert.InDelta(t, 6, p.Length.Seconds(), 0.1)
	assert.Equal(t, "aac", p.InnerCodec)
	assert.Equal(t, []string{"Junk Title"}, itemMap(must(f.MP4Items()))["©nam"].Values)
	want := []taglib.Chapter{{"Opening", 0}, {"Middle", 2 * time.Second}, {"End", 4 * time.Second}}
	assert.Equal(t, want, must(f.MP4Chapters(taglib.ChapterQT)), "chapter text samples sit past 2 GiB")
	require.NoError(t, f.Close())

	edit(t, path, func(f *taglib.File) {
		require.NoError(t, f.MP4ReplaceItems([]taglib.MP4Item{{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"Large"}}}))
		require.NoError(t, f.MP4SetMediaLanguage("eng"))
	})
	g := open(t, path, true)
	assert.Equal(t, []string{"Large"}, itemMap(must(g.MP4Items()))["©nam"].Values)
	assert.Equal(t, "eng", must(g.MP4MediaLanguage()))
	assert.Equal(t, want, must(g.MP4Chapters(taglib.ChapterQT)))
	assert.InDelta(t, 6, must(g.Properties()).Length.Seconds(), 0.1)
}

// writeSparseShifted writes src's ftyp, then a free box of gap bytes as a hole, then the rest of src
// with every stco/co64 entry moved by gap.
func writeSparseShifted(path string, src []byte, gap int64) error {
	ftypLen := int(binary.BigEndian.Uint32(src))
	rest := append([]byte{}, src[ftypLen:]...)
	shiftChunkOffsets(rest, gap)

	f, err := os.Create(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if err := makeSparse(f); err != nil {
		return err
	}
	head := append([]byte{}, src[:ftypLen]...)
	head = binary.BigEndian.AppendUint32(head, uint32(gap))
	head = append(head, "free"...)
	if _, err := f.Write(head); err != nil {
		return err
	}
	if _, err := f.WriteAt(rest, int64(ftypLen)+gap); err != nil {
		return err
	}
	if err := f.Sync(); err != nil {
		return err
	}
	return checkSparse(f, int64(ftypLen)+gap+int64(len(rest)))
}

// shiftChunkOffsets walks the containers down to stbl and adds delta to each chunk offset (ISO 14496-12 §8.7.5).
func shiftChunkOffsets(b []byte, delta int64) {
	for i := 0; i+8 <= len(b); {
		size := int(binary.BigEndian.Uint32(b[i:]))
		if size < 8 || i+size > len(b) {
			return
		}
		body := b[i+8 : i+size]
		switch string(b[i+4 : i+8]) {
		case "moov", "trak", "mdia", "minf", "stbl":
			shiftChunkOffsets(body, delta)
		case "stco":
			n := int(binary.BigEndian.Uint32(body[4:]))
			for j := range n {
				at := body[8+4*j:]
				binary.BigEndian.PutUint32(at, uint32(int64(binary.BigEndian.Uint32(at))+delta))
			}
		case "co64":
			n := int(binary.BigEndian.Uint32(body[4:]))
			for j := range n {
				at := body[8+8*j:]
				binary.BigEndian.PutUint64(at, uint64(int64(binary.BigEndian.Uint64(at))+delta))
			}
		}
		i += size
	}
}
