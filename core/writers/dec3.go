package writers

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"

	"github.com/znth-cx/zentag/core/isobmff"
)

// Dolby Atmos in E-AC-3 (DD+ JOC) is signalled twice: in every independent frame's addbsi (ETSI TS 103 420,
// FFmpeg eac3dec: flag_ec3_extension_type_a + complexity_index_type_a) and in the container's dec3 box (ETSI
// TS 102 366 F.6: a byte after the substream fields). An ffmpeg remux can drop the dec3 copy (trac #9996) while
// the frames keep it; players that read only the container then miss Atmos. transform adds the dec3 flag back
// when the stream itself carries Atmos.

// AtmosProbes is how many chunks, spread evenly over the track, Dec3Repair reads to decide.
const AtmosProbes = 256

// Dec3Info is a parsed dec3 payload (the bytes after the box header).
type Dec3Info struct {
	BaseLen    int  // bytes of data_rate, num_ind_sub and the substream fields
	HasExt     bool // a byte follows the substream fields
	Atmos      bool // flag_ec3_extension_type_a
	Complexity byte // complexity_index_type_a (0 when absent)
}

// ParseDec3 parses a dec3 payload.
func ParseDec3(p []byte) (Dec3Info, error) {
	if len(p) < 2 {
		return Dec3Info{}, fmt.Errorf("dec3: %d bytes", len(p))
	}
	numInd := int(p[1]&7) + 1
	off := 2
	for range numInd {
		// fscod 2, bsid 5, reserved 1, asvc 1, bsmod 3, acmod 3, lfeon 1, reserved 3, num_dep_sub 4, then
		// chan_loc 9 or reserved 1: 3 bytes without dependent substreams, 4 with.
		if off+3 > len(p) {
			return Dec3Info{}, fmt.Errorf("dec3: short substream at byte %d", off)
		}
		numDep := (p[off+2] >> 1) & 0xF
		off += 3
		if numDep > 0 {
			off++
		}
	}
	if off > len(p) {
		return Dec3Info{}, fmt.Errorf("dec3: short substream at byte %d", off)
	}
	d := Dec3Info{BaseLen: off, HasExt: len(p) > off}
	if d.HasExt {
		d.Atmos = p[off]&1 != 0
		if d.Atmos && len(p) > off+1 {
			d.Complexity = p[off+1]
		}
	}
	return d, nil
}

// withAtmos returns the dec3 payload p with flag_ec3_extension_type_a set and complexity ci, keeping the
// reserved bits and any bytes after the extension.
func withAtmos(p []byte, d Dec3Info, ci byte) []byte {
	out := append([]byte(nil), p[:d.BaseLen]...)
	ext := byte(1)
	rest := p[d.BaseLen:]
	if d.HasExt {
		ext |= p[d.BaseLen] &^ 1
		rest = p[d.BaseLen+1:]
	}
	out = append(out, ext, ci)
	return append(out, rest...)
}

// bitReader reads big-endian bit fields; reads past the end return zeros and set short.
type bitReader struct {
	b     []byte
	pos   int
	short bool
}

func (r *bitReader) get(n int) uint32 {
	var v uint32
	for range n {
		i := r.pos >> 3
		if i >= len(r.b) {
			r.short = true
			v <<= 1
			r.pos++
			continue
		}
		v = v<<1 | uint32(r.b[i]>>(7-uint(r.pos&7))&1)
		r.pos++
	}
	return v
}

func (r *bitReader) skip(n int) { r.pos += n }

// eac3Atmos parses the bit stream information of the E-AC-3 frame starting at fr (ETSI TS 102 366 E.1.2.2) and
// returns whether its addbsi carries flag_ec3_extension_type_a, with the complexity index. ok is false when fr
// is not an independent E-AC-3 frame or is too short to decide.
func eac3Atmos(fr []byte) (atmos bool, ci byte, ok bool) {
	r := &bitReader{b: fr}
	if r.get(16) != 0x0B77 {
		return false, 0, false
	}
	strmtyp := r.get(2)
	r.skip(3 + 11) // substreamid, frmsiz
	fscod := r.get(2)
	numblkscod := uint32(3)
	if fscod == 3 {
		r.skip(2) // fscod2
	} else {
		numblkscod = r.get(2)
	}
	acmod := r.get(3)
	lfeon := r.get(1)
	if bsid := r.get(5); bsid <= 10 || bsid > 16 {
		return false, 0, false // AC-3, or not E-AC-3
	}
	if strmtyp != 0 {
		return false, 0, false // dependent or AC-3-convertible substream: Atmos is signalled in the independent one
	}
	r.skip(5) // dialnorm
	if r.get(1) == 1 {
		r.skip(8) // compr
	}
	if acmod == 0 {
		r.skip(5)
		if r.get(1) == 1 {
			r.skip(8)
		}
	}
	if r.get(1) == 1 { // mixmdate
		if acmod > 2 {
			r.skip(2) // dmixmod
		}
		if acmod&1 == 1 && acmod > 2 {
			r.skip(6) // ltrtcmixlev, lorocmixlev
		}
		if acmod&4 != 0 {
			r.skip(6) // ltrtsurmixlev, lorosurmixlev
		}
		if lfeon == 1 && r.get(1) == 1 {
			r.skip(5) // lfemixlevcod
		}
		if r.get(1) == 1 {
			r.skip(6) // pgmscl
		}
		if acmod == 0 && r.get(1) == 1 {
			r.skip(6) // pgmscl2
		}
		if r.get(1) == 1 {
			r.skip(6) // extpgmscl
		}
		switch r.get(2) { // mixdef
		case 1:
			r.skip(5)
		case 2:
			r.skip(12)
		case 3:
			r.skip(8 * (int(r.get(5)) + 2))
		}
		if acmod < 2 {
			if r.get(1) == 1 {
				r.skip(14) // panmean, paninfo
			}
			if acmod == 0 && r.get(1) == 1 {
				r.skip(14)
			}
		}
		if r.get(1) == 1 { // frmmixcfginfoe
			if numblkscod == 0 {
				r.skip(5)
			} else {
				for range [4]int{1, 2, 3, 6}[numblkscod] {
					if r.get(1) == 1 {
						r.skip(5)
					}
				}
			}
		}
	}
	if r.get(1) == 1 { // infomdate
		r.skip(3 + 1 + 1) // bsmod, copyrightb, origbs
		if acmod == 2 {
			r.skip(4)
		}
		if acmod >= 6 {
			r.skip(2)
		}
		if r.get(1) == 1 {
			r.skip(8)
		}
		if acmod == 0 && r.get(1) == 1 {
			r.skip(8)
		}
		if fscod < 3 {
			r.skip(1)
		}
	}
	if numblkscod != 3 {
		r.skip(1) // convsync
	}
	if r.get(1) == 0 { // addbsie
		return false, 0, !r.short
	}
	addbsil := r.get(6)
	first := r.get(8)
	if first&1 == 0 {
		return false, 0, !r.short
	}
	if addbsil < 1 {
		return false, 0, false // the flag without its complexity byte
	}
	ci = byte(r.get(8))
	return true, ci, !r.short
}

// ProbeAtmos reads the first frame of up to probes chunks of track ai, spread evenly, and returns the complexity
// index when every probed frame carries the Atmos flag with the same value. ok is false otherwise; seen is the
// number of frames read.
func ProbeAtmos(f *isobmff.File, ai, probes int) (ci byte, seen int, ok bool, err error) {
	if ai < 0 || ai >= len(f.Tracks) {
		return 0, 0, false, fmt.Errorf("%s: no track %d", f.Path, ai)
	}
	chunks := f.Tracks[ai].Chunks
	if len(chunks) == 0 || probes < 1 {
		return 0, 0, false, nil
	}
	fh, err := os.Open(f.Path)
	if err != nil {
		return 0, 0, false, err
	}
	defer fh.Close()
	n := min(probes, len(chunks))
	buf := make([]byte, 256)
	for k := range n {
		c := chunks[k*(len(chunks)-1)/max(n-1, 1)]
		m := min(int64(len(buf)), c.Size)
		if _, err := fh.ReadAt(buf[:m], c.Offset); err != nil && !errors.Is(err, io.EOF) {
			return 0, seen, false, fmt.Errorf("%s: read frame at %d: %w", f.Path, c.Offset, err)
		}
		seen++
		atmos, v, good := eac3Atmos(buf[:m])
		if !good || !atmos || v == 0 || (k > 0 && v != ci) {
			return 0, seen, false, nil
		}
		ci = v
	}
	return ci, seen, true, nil
}

// Dec3Repair is a planned dec3 fix for track Track of a walked file.
type Dec3Repair struct {
	Track      int
	Complexity byte
	Frames     int // frames probed, all carrying Atmos
}

// PlanDec3Repair decides whether track ai's dec3 lacks the Atmos flag while its frames carry it. It returns nil
// (and no error) when there is nothing to repair.
func PlanDec3Repair(f *isobmff.File, ai int) (*Dec3Repair, error) {
	if ai < 0 || ai >= len(f.Tracks) || f.Tracks[ai].SampleEntry != "ec-3" || f.Fragmented() {
		return nil, nil
	}
	entry, err := SampleEntry(f, ai)
	if err != nil {
		return nil, err
	}
	box := EntryChild(entry, "dec3")
	if len(box) < 8 {
		return nil, nil
	}
	d, err := ParseDec3(box[8:])
	if err != nil {
		return nil, err
	}
	if d.Atmos {
		return nil, nil
	}
	ci, seen, ok, err := ProbeAtmos(f, ai, AtmosProbes)
	if err != nil || !ok {
		return nil, err
	}
	return &Dec3Repair{Track: ai, Complexity: ci, Frames: seen}, nil
}

// String describes the repair for result notes.
func (r *Dec3Repair) String() string {
	return fmt.Sprintf("dec3: added the missing Dolby Atmos (JOC) flag, complexity index %d, as carried by all %d probed frames", r.Complexity, r.Frames)
}

// CopyRepairingDec3 copies f to dst with track r.Track's dec3 rewritten to carry the Atmos flag. Only moov
// changes: the box sizes on the path to dec3 grow, and when moov precedes the media data every stco/co64 offset
// past it moves by the same amount. The sample bytes are copied unchanged.
func CopyRepairingDec3(f *isobmff.File, dst string, r *Dec3Repair) (err error) {
	moov := f.Moov()
	if moov == nil || moov.SizeField == 0 {
		return fmt.Errorf("dec3 repair: %s: no sized moov", f.Path)
	}
	if moov.Size > 256<<20 {
		return fmt.Errorf("dec3 repair: %s: moov of %d bytes", f.Path, moov.Size)
	}
	in, err := os.Open(f.Path)
	if err != nil {
		return fmt.Errorf("dec3 repair: %w", err)
	}
	defer in.Close()
	mb := make([]byte, moov.Size)
	if _, err := in.ReadAt(mb, moov.Offset); err != nil {
		return fmt.Errorf("dec3 repair: read moov: %w", err)
	}
	newMoov, err := repairMoov(f, mb, r)
	if err != nil {
		return fmt.Errorf("dec3 repair: %s: %w", f.Path, err)
	}

	sa, err := filepath.Abs(f.Path)
	if err != nil {
		return err
	}
	da, err := filepath.Abs(dst)
	if err != nil {
		return err
	}
	if SamePath(sa, da) {
		return fmt.Errorf("dec3 repair %q: destination is the source, refusing to overwrite it", f.Path)
	}
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("dec3 repair: %w", err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("dec3 repair %q: %w", dst, cerr)
		}
	}()
	buf := make([]byte, 1<<20)
	if _, err := io.CopyBuffer(out, io.NewSectionReader(in, 0, moov.Offset), buf); err != nil {
		return fmt.Errorf("dec3 repair %q: %w", dst, err)
	}
	if _, err := out.Write(newMoov); err != nil {
		return fmt.Errorf("dec3 repair %q: %w", dst, err)
	}
	if _, err := io.CopyBuffer(out, io.NewSectionReader(in, moov.End(), f.Size-moov.End()), buf); err != nil {
		return fmt.Errorf("dec3 repair %q: %w", dst, err)
	}
	return nil
}

// repairMoov returns moov (mb, read from f) with the dec3 of track r.Track rewritten, the sizes of its
// ancestors grown, and the chunk offsets after moov shifted.
func repairMoov(f *isobmff.File, mb []byte, r *Dec3Repair) ([]byte, error) {
	moov := f.Moov()
	rel := func(abs int64) int { return int(abs - moov.Offset) }

	var stsd *isobmff.Box
	var chunkTables []*isobmff.Box
	var find func(b *isobmff.Box, inTrack bool)
	find = func(b *isobmff.Box, inTrack bool) {
		for _, c := range b.Children {
			switch {
			case c.Type == "stco" || c.Type == "co64":
				chunkTables = append(chunkTables, c)
			case c.Type == "stsd" && inTrack && stsd == nil:
				stsd = c
			}
			find(c, inTrack || c == f.Tracks[r.Track].Box)
		}
	}
	find(moov, false)
	if stsd == nil {
		return nil, fmt.Errorf("track %d has no stsd", r.Track)
	}

	// Locate the first sample entry and its dec3 inside moov.
	entryOff := rel(stsd.PayloadOffset()) + 8
	if entryOff+36 > len(mb) {
		return nil, errors.New("short stsd")
	}
	entrySize := int(binary.BigEndian.Uint32(mb[entryOff:]))
	if entrySize < 36 || entryOff+entrySize > rel(stsd.End()) {
		return nil, fmt.Errorf("bad sample entry size %d", entrySize)
	}
	entry := mb[entryOff : entryOff+entrySize]
	co, cn := entryChildAt(entry, "dec3")
	if co < 0 {
		return nil, errors.New("no dec3 box")
	}
	child := entry[co : co+cn]
	dec3Off := entryOff + co
	d, err := ParseDec3(child[8:])
	if err != nil {
		return nil, err
	}
	newPayload := withAtmos(child[8:], d, r.Complexity)
	delta := int64(len(newPayload) - (len(child) - 8))

	// Grow the size fields: dec3, the sample entry, then stsd and every ancestor up to moov.
	grow32 := func(off int) error {
		v := int64(binary.BigEndian.Uint32(mb[off:])) + delta
		if v > math.MaxUint32 {
			return errors.New("box size overflows 32 bits")
		}
		binary.BigEndian.PutUint32(mb[off:], uint32(v))
		return nil
	}
	if err := grow32(entryOff); err != nil {
		return nil, err
	}
	for b := stsd; b != nil; b = b.Parent {
		switch b.SizeField {
		case 0:
			return nil, fmt.Errorf("%s has size 0", b.Path)
		case 1:
			o := rel(b.Offset) + 8
			binary.BigEndian.PutUint64(mb[o:], binary.BigEndian.Uint64(mb[o:])+uint64(delta))
		default:
			if err := grow32(rel(b.Offset)); err != nil {
				return nil, err
			}
		}
		if b == moov {
			break
		}
	}

	// Shift chunk offsets that point past moov (the media data moves by delta).
	if moovEnd := uint64(moov.End()); delta != 0 {
		for _, t := range chunkTables {
			p := rel(t.PayloadOffset())
			if p+8 > len(mb) {
				return nil, fmt.Errorf("short %s", t.Type)
			}
			n := int(binary.BigEndian.Uint32(mb[p+4:]))
			p += 8
			width := 4
			if t.Type == "co64" {
				width = 8
			}
			if p+n*width > rel(t.End()) {
				return nil, fmt.Errorf("%s holds %d entries in %d bytes", t.Type, n, t.Size)
			}
			for i := range n {
				o := p + i*width
				if width == 4 {
					v := uint64(binary.BigEndian.Uint32(mb[o:]))
					if v < moovEnd {
						continue
					}
					if v+uint64(delta) > math.MaxUint32 {
						return nil, errors.New("a 32-bit chunk offset would overflow")
					}
					binary.BigEndian.PutUint32(mb[o:], uint32(v+uint64(delta)))
				} else if v := binary.BigEndian.Uint64(mb[o:]); v >= moovEnd {
					binary.BigEndian.PutUint64(mb[o:], v+uint64(delta))
				}
			}
		}
	}

	// Splice the new dec3 box in.
	newDec3 := binary.BigEndian.AppendUint32(nil, uint32(8+len(newPayload)))
	newDec3 = append(append(newDec3, "dec3"...), newPayload...)
	out := make([]byte, 0, len(mb)+int(delta))
	out = append(out, mb[:dec3Off]...)
	out = append(out, newDec3...)
	return append(out, mb[dec3Off+len(child):]...), nil
}

// Dec3AtmosDrop compares the Atmos signalling in the dec3 boxes of two audio sample entries, before and after a
// remux, and returns why it is weaker after: the flag_ec3_extension_type_a gone, or a lower complexity index.
// It returns "" when nothing was lost, including when the remux gained the flag (ffmpeg rebuilds it from the
// bitstream) or the source had none: only a loss is worth a warning.
func Dec3AtmosDrop(before, after []byte) string {
	a := EntryChild(before, "dec3")
	if len(a) < 8 {
		return ""
	}
	da, err := ParseDec3(a[8:])
	if err != nil || !da.Atmos {
		return ""
	}
	b := EntryChild(after, "dec3")
	if len(b) < 8 {
		return fmt.Sprintf("the dec3 box with the Atmos flag (complexity %d) is gone", da.Complexity)
	}
	db, err := ParseDec3(b[8:])
	switch {
	case err != nil:
		return fmt.Sprintf("the dec3 box no longer parses (%v); it had the Atmos flag (complexity %d)", err, da.Complexity)
	case !db.Atmos:
		return fmt.Sprintf("the Atmos flag (flag_ec3_extension_type_a, complexity %d) was dropped", da.Complexity)
	case db.Complexity < da.Complexity:
		return fmt.Sprintf("the Atmos complexity index dropped from %d to %d", da.Complexity, db.Complexity)
	}
	return ""
}
