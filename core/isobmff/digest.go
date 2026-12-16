package isobmff

import (
	"crypto/sha256"
	"fmt"
	"io"
	"os"
)

// AudioSampleDigest returns the SHA-256 of every sample of Tracks[trackIndex] concatenated in decode order,
// and the sample count. Samples are located through stsz/stsc/stco (then any movie fragments), so the digest
// survives a remux that moves chunks and can be compared between source and output.
func AudioSampleDigest(path string, trackIndex int) ([32]byte, int64, error) {
	f, err := Walk(path)
	if err != nil {
		return [32]byte{}, 0, err
	}
	return f.SampleDigest(trackIndex)
}

// SampleDigest is AudioSampleDigest on an already walked file; it reopens f.Path to read the samples.
func (f *File) SampleDigest(trackIndex int) ([32]byte, int64, error) {
	if trackIndex < 0 || trackIndex >= len(f.Tracks) {
		return [32]byte{}, 0, fmt.Errorf("isobmff: %s: no track %d (file has %d)", f.Path, trackIndex, len(f.Tracks))
	}
	fh, err := os.Open(f.Path)
	if err != nil {
		return [32]byte{}, 0, fmt.Errorf("isobmff: open %s: %w", f.Path, err)
	}
	defer fh.Close()
	sum, n, err := f.Tracks[trackIndex].digest(fh, f.Size)
	if err != nil {
		return [32]byte{}, 0, fmt.Errorf("isobmff: %s track %d: %w", f.Path, trackIndex, err)
	}
	return sum, n, nil
}

// extent is a byte range of sample data.
type extent struct{ off, n int64 }

// extents lists the track's sample bytes in decode order, merging adjacent ranges.
func (t *Track) extents() ([]extent, int64, error) {
	var out []extent
	add := func(off, n int64) {
		if n <= 0 {
			return
		}
		if k := len(out) - 1; k >= 0 && out[k].off+out[k].n == off {
			out[k].n += n
			return
		}
		out = append(out, extent{off, n})
	}
	var samples int64
	if t.ChunkTable != "" || t.HasSizes {
		if !t.HasChunks {
			if t.SampleCount > 0 {
				return nil, 0, fmt.Errorf("incomplete sample tables (%s/%s/stsc)", t.ChunkTable, t.SizeTable)
			}
		} else {
			if t.Covered != int64(t.SampleCount) || t.sizes.count != int64(t.SampleCount) {
				return nil, 0, fmt.Errorf("chunk table covers %d of %d samples", t.Covered, t.SampleCount)
			}
			for _, c := range t.Chunks {
				add(c.Offset, c.Size)
			}
			samples = int64(t.SampleCount)
		}
	}
	for _, r := range t.Runs {
		add(r.Offset, r.Bytes)
		samples += r.Count
	}
	return out, samples, nil
}

func (t *Track) digest(r io.ReaderAt, size int64) ([32]byte, int64, error) {
	exts, samples, err := t.extents()
	if err != nil {
		return [32]byte{}, 0, err
	}
	h := sha256.New()
	buf := make([]byte, 1<<20)
	for _, e := range exts {
		if e.off < 0 || e.off+e.n > size {
			return [32]byte{}, 0, fmt.Errorf("sample data [%d, %d) outside the file (%d bytes)", e.off, e.off+e.n, size)
		}
		if _, err := io.CopyBuffer(h, io.NewSectionReader(r, e.off, e.n), buf); err != nil {
			return [32]byte{}, 0, fmt.Errorf("read samples at %d: %w", e.off, err)
		}
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, samples, nil
}
