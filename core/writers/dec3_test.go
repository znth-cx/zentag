package writers

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/znth-cx/zentag/core/isobmff"
)

// bitWriter builds E-AC-3 headers for the tests.
type bitWriter struct {
	b []byte
	n int
}

func (w *bitWriter) put(nbits int, v uint32) {
	for i := nbits - 1; i >= 0; i-- {
		if w.n%8 == 0 {
			w.b = append(w.b, 0)
		}
		w.b[len(w.b)-1] |= byte(v>>uint(i)&1) << (7 - uint(w.n%8))
		w.n++
	}
}

// eac3Frame returns a 128-byte independent E-AC-3 frame header (5.1, 48 kHz, 6 blocks). ci < 0 omits addbsi;
// meta exercises the mixmdate and infomdate branches.
func eac3Frame(ci int, meta bool) []byte {
	w := &bitWriter{}
	w.put(16, 0x0B77)
	w.put(2, 0)   // strmtyp
	w.put(3, 0)   // substreamid
	w.put(11, 63) // frmsiz: 128 bytes
	w.put(2, 0)   // fscod 48 kHz
	w.put(2, 3)   // numblkscod: 6 blocks
	w.put(3, 7)   // acmod 3/2
	w.put(1, 1)   // lfeon
	w.put(5, 16)  // bsid
	w.put(5, 27)  // dialnorm
	w.put(1, 0)   // compre
	if meta {
		w.put(1, 1) // mixmdate
		w.put(2, 1) // dmixmod (acmod > 2)
		w.put(6, 0) // ltrtcmixlev, lorocmixlev (acmod odd, > 2)
		w.put(6, 0) // ltrtsurmixlev, lorosurmixlev (acmod & 4)
		w.put(1, 1) // lfemixlevcode
		w.put(5, 10)
		w.put(1, 0) // pgmscle
		w.put(1, 1) // extpgmscle
		w.put(6, 3)
		w.put(2, 3) // mixdef 3: mixdeflen 1 → 3 bytes
		w.put(5, 1)
		w.put(24, 0xABCDEF)
		w.put(1, 0) // frmmixcfginfoe
		w.put(1, 1) // infomdate
		w.put(5, 0) // bsmod, copyrightb, origbs
		w.put(2, 0) // dsurexmod (acmod >= 6)
		w.put(1, 1) // audprodie
		w.put(8, 0x55)
		w.put(1, 0) // sourcefscod
	} else {
		w.put(1, 0) // mixmdate
		w.put(1, 0) // infomdate
	}
	if ci < 0 {
		w.put(1, 0)
	} else {
		w.put(1, 1) // addbsie
		w.put(6, 1) // addbsil: 2 bytes
		w.put(8, 1) // flag_ec3_extension_type_a
		w.put(8, uint32(ci))
	}
	out := make([]byte, 128)
	copy(out, w.b)
	return out
}

func TestEAC3Atmos(t *testing.T) {
	for _, meta := range []bool{false, true} {
		if a, ci, ok := eac3Atmos(eac3Frame(16, meta)); !ok || !a || ci != 16 {
			t.Errorf("meta=%v: got atmos=%v ci=%d ok=%v, want true 16 true", meta, a, ci, ok)
		}
		if a, _, ok := eac3Atmos(eac3Frame(-1, meta)); !ok || a {
			t.Errorf("meta=%v without addbsi: atmos=%v ok=%v, want false true", meta, a, ok)
		}
	}
	if _, _, ok := eac3Atmos([]byte{0x0B, 0x77, 0}); ok {
		t.Error("a 3-byte frame decided")
	}
	ac3 := eac3Frame(16, false)
	ac3[5] = ac3[5]&^0xF8 | 8<<3 // bsid 8: AC-3
	if _, _, ok := eac3Atmos(ac3); ok {
		t.Error("an AC-3 frame decided")
	}
}

func TestParseDec3AndWithAtmos(t *testing.T) {
	base := []byte{0x18, 0x00, 0x20, 0x0f, 0x00}
	d, err := ParseDec3(base)
	if err != nil || d.BaseLen != 5 || d.HasExt || d.Atmos {
		t.Fatalf("ParseDec3(base) = %+v, %v", d, err)
	}
	if got := withAtmos(base, d, 16); !bytes.Equal(got, []byte{0x18, 0x00, 0x20, 0x0f, 0x00, 0x01, 0x10}) {
		t.Errorf("withAtmos = %x", got)
	}
	full := []byte{0x18, 0x00, 0x20, 0x0f, 0x00, 0x01, 0x10}
	if d, err := ParseDec3(full); err != nil || !d.Atmos || d.Complexity != 16 {
		t.Errorf("ParseDec3(full) = %+v, %v", d, err)
	}
	flag0 := []byte{0x18, 0x00, 0x20, 0x0f, 0x00, 0x00}
	d, _ = ParseDec3(flag0)
	if got := withAtmos(flag0, d, 9); !bytes.Equal(got, []byte{0x18, 0x00, 0x20, 0x0f, 0x00, 0x01, 0x09}) {
		t.Errorf("withAtmos(flag 0) = %x", got)
	}
	// One dependent substream adds chan_loc: 4 substream bytes.
	dep := []byte{0x18, 0x00, 0x20, 0x0f, 0x02, 0x00, 0x01, 0x10}
	if d, err := ParseDec3(dep); err != nil || d.BaseLen != 6 || !d.Atmos || d.Complexity != 16 {
		t.Errorf("ParseDec3(dep) = %+v, %v", d, err)
	}
}

// Box builders.
func be32b(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
func mbox(typ string, parts ...[]byte) []byte {
	body := bytes.Join(parts, nil)
	return append(append(be32b(uint32(8+len(body))), typ...), body...)
}
func fbox(typ string, parts ...[]byte) []byte {
	return mbox(typ, append([][]byte{be32b(0)}, parts...)...)
}

// ec3File writes an MP4 with one E-AC-3 track of n frames (one per sample, one sample per chunk) and returns its
// path. moovFirst puts moov before mdat.
func ec3File(t *testing.T, dec3 []byte, frames [][]byte, moovFirst bool) string {
	t.Helper()
	ftyp := mbox("ftyp", []byte("M4B "), be32b(0), []byte("M4B mp42isom"))
	entry := mbox("ec-3", make([]byte, 6), []byte{0, 1}, make([]byte, 8), []byte{0, 6, 0, 16, 0, 0, 0, 0}, be32b(48000<<16), mbox("dec3", dec3))
	var stsz, data []byte
	for _, fr := range frames {
		stsz = append(stsz, be32b(uint32(len(fr)))...)
		data = append(data, fr...)
	}
	n := uint32(len(frames))
	build := func(mdatAt uint32) []byte {
		var stco []byte
		off := mdatAt + 8
		for _, fr := range frames {
			stco = append(stco, be32b(off)...)
			off += uint32(len(fr))
		}
		stbl := mbox("stbl",
			fbox("stsd", be32b(1), entry),
			fbox("stts", be32b(1), be32b(n), be32b(1536)),
			fbox("stsc", be32b(1), be32b(1), be32b(1), be32b(1)),
			fbox("stsz", be32b(0), be32b(n), stsz),
			fbox("stco", be32b(n), stco))
		mdia := mbox("mdia",
			fbox("mdhd", be32b(0), be32b(0), be32b(48000), be32b(n*1536), []byte{0x15, 0xc7, 0, 0}),
			fbox("hdlr", be32b(0), []byte("soun"), make([]byte, 12), []byte("SoundHandler\x00")),
			mbox("minf", fbox("smhd", be32b(0)), stbl))
		trak := mbox("trak", fbox("tkhd", be32b(0), be32b(0), be32b(1), be32b(0), be32b(n*1536), make([]byte, 60)), mdia)
		return mbox("moov", fbox("mvhd", be32b(0), be32b(0), be32b(48000), be32b(n*1536), make([]byte, 80)), trak)
	}
	mdat := mbox("mdat", data)
	var file []byte
	if moovFirst {
		moovLen := len(build(0))
		file = bytes.Join([][]byte{ftyp, build(uint32(len(ftyp) + moovLen)), mdat}, nil)
	} else {
		file = bytes.Join([][]byte{ftyp, mdat, build(uint32(len(ftyp)))}, nil)
	}
	p := filepath.Join(t.TempDir(), "in.m4b")
	if err := os.WriteFile(p, file, 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func mustWalk(t *testing.T, p string) *isobmff.File {
	t.Helper()
	f, err := isobmff.Walk(p)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.Errors) > 0 {
		t.Fatalf("%s: walk errors %v", p, f.Errors)
	}
	return f
}

func TestCopyRepairingDec3(t *testing.T) {
	base := []byte{0x18, 0x00, 0x20, 0x0f, 0x00}
	var frames [][]byte
	for i := range 300 {
		frames = append(frames, eac3Frame(16, i%2 == 0))
	}
	for _, moovFirst := range []bool{true, false} {
		src := ec3File(t, base, frames, moovFirst)
		f := mustWalk(t, src)
		fix, err := PlanDec3Repair(f, f.FirstAudio())
		if err != nil || fix == nil {
			t.Fatalf("moovFirst=%v: PlanDec3Repair = %v, %v", moovFirst, fix, err)
		}
		if fix.Complexity != 16 || fix.Frames != AtmosProbes {
			t.Errorf("fix = %+v, want complexity 16 over %d frames", fix, AtmosProbes)
		}
		dst := filepath.Join(t.TempDir(), "out.m4b")
		if err := CopyRepairingDec3(f, dst, fix); err != nil {
			t.Fatal(err)
		}
		g := mustWalk(t, dst)
		entry, err := SampleEntry(g, g.FirstAudio())
		if err != nil {
			t.Fatal(err)
		}
		if got := EntryChild(entry, "dec3"); !bytes.Equal(got[8:], append(append([]byte(nil), base...), 1, 16)) {
			t.Errorf("moovFirst=%v: dec3 = %x", moovFirst, got)
		}
		s1, n1, err1 := f.SampleDigest(f.FirstAudio())
		s2, n2, err2 := g.SampleDigest(g.FirstAudio())
		if err1 != nil || err2 != nil || s1 != s2 || n1 != n2 || n1 != 300 {
			t.Errorf("moovFirst=%v: digest %x/%d (%v) vs %x/%d (%v)", moovFirst, s1, n1, err1, s2, n2, err2)
		}
		if fi, _ := os.Stat(dst); fi.Size() != f.Size+2 {
			t.Errorf("moovFirst=%v: size %d, want %d", moovFirst, fi.Size(), f.Size+2)
		}
		if again, _ := PlanDec3Repair(g, g.FirstAudio()); again != nil {
			t.Errorf("moovFirst=%v: repaired file still plans a repair", moovFirst)
		}
	}
}

func TestPlanDec3Repair_NoRepair(t *testing.T) {
	base := []byte{0x18, 0x00, 0x20, 0x0f, 0x00}
	mixed := [][]byte{eac3Frame(16, false), eac3Frame(-1, false), eac3Frame(16, false)}
	differ := [][]byte{eac3Frame(16, false), eac3Frame(12, false)}
	plain := [][]byte{eac3Frame(-1, false), eac3Frame(-1, false)}
	for name, c := range map[string]struct {
		dec3   []byte
		frames [][]byte
	}{
		"already flagged":        {[]byte{0x18, 0x00, 0x20, 0x0f, 0x00, 0x01, 0x10}, [][]byte{eac3Frame(16, false)}},
		"not every frame":        {base, mixed},
		"complexity differs":     {base, differ},
		"no Atmos in the stream": {base, plain},
	} {
		f := mustWalk(t, ec3File(t, c.dec3, c.frames, true))
		if fix, err := PlanDec3Repair(f, f.FirstAudio()); err != nil || fix != nil {
			t.Errorf("%s: PlanDec3Repair = %+v, %v; want nil, nil", name, fix, err)
		}
	}
}

// TestDec3AtmosDrop: --force-remux warns only when the remux weakens Atmos signalling in dec3, never when it gains the flag.
func TestDec3AtmosDrop(t *testing.T) {
	entry := func(dec3 []byte) []byte {
		e := append(make([]byte, 8+8+20), mbox("dec3", dec3)...)
		return mbox("ec-3", e[8:])
	}
	base := []byte{0x18, 0x00, 0x20, 0x0f, 0x00}
	atmos := func(ci byte) []byte { return append(append([]byte(nil), base...), 1, ci) }
	for _, c := range []struct {
		name          string
		before, after []byte
		lost          bool
	}{
		{"unchanged", entry(atmos(16)), entry(atmos(16)), false},
		{"flag gained (ffmpeg rebuilds it)", entry(base), entry(atmos(16)), false},
		{"no flag either side", entry(base), entry(append(append([]byte(nil), base...), 0)), false},
		{"complexity rose", entry(atmos(12)), entry(atmos(16)), false},
		{"flag dropped", entry(atmos(16)), entry(base), true},
		{"flag cleared", entry(atmos(16)), entry(append(append([]byte(nil), base...), 0, 16)), true},
		{"complexity dropped", entry(atmos(16)), entry(atmos(8)), true},
		{"dec3 gone", entry(atmos(16)), mbox("ec-3", make([]byte, 8+20)), true},
	} {
		if got := Dec3AtmosDrop(c.before, c.after); (got != "") != c.lost {
			t.Errorf("%s: Dec3AtmosDrop = %q, want lost=%v", c.name, got, c.lost)
		}
	}
}
