package isobmff

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// FuzzWalk feeds arbitrary bytes through the walker, preflight, integrity and the sample digest. It must never
// panic, and every box must stay inside the file and inside its parent. CI runs it for 30 s:
// go test -run=^$ -fuzz=FuzzWalk -fuzztime=30s ./core/isobmff
func FuzzWalk(f *testing.F) {
	for _, s := range seedSpecs() {
		f.Add(s.build())
	}
	for _, mode := range []string{"moof", "implicit", "explicit", "continue", "trex"} {
		f.Add(fragmentedFile(mode))
	}
	f.Add([]byte{})
	f.Add(cat(u32(1), []byte("mdat"), u64(8)))
	f.Add(cat(u32(0), []byte("moov")))
	// Small corrupt fixtures from a sibling fixture tree, when present, make good seeds.
	if ents, err := os.ReadDir(filepath.Join("..", "..", "..", "TAGLIB_TESTING", "fixtures", "gen", "corrupt")); err == nil {
		for _, e := range ents {
			if b, err := os.ReadFile(filepath.Join("..", "..", "..", "TAGLIB_TESTING", "fixtures", "gen", "corrupt", e.Name())); err == nil && len(b) < 64<<10 {
				f.Add(b)
			}
		}
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		r := bytes.NewReader(data)
		file := Parse(r, int64(len(data)))
		for _, b := range file.Boxes {
			if b.Offset < 0 || b.Size < b.Header || b.End() > file.Size {
				t.Fatalf("box %q [%d,+%d) outside file of %d", b.Path, b.Offset, b.Size, file.Size)
			}
			if p := b.Parent; p != nil && (b.Offset < p.PayloadOffset() || b.End() > p.End()) {
				t.Fatalf("box %q escapes parent %q", b.Path, p.Path)
			}
		}
		_ = file.Preflight()
		_ = file.Integrity()
		_ = file.ChapterTracks()
		for _, tr := range file.Tracks {
			_, _, _ = tr.digest(r, int64(len(data)))
		}
	})
}

// seedSpecs are small well-formed layouts covering the decoders.
func seedSpecs() []fileSpec {
	a := audioTrack(1, 6)
	a.chap = []uint32{2}
	ch := chapterTrack(2, "One", "Two")
	co := audioTrack(1, 5)
	co.co64, co.v1, co.stz2 = true, true, 8
	keys := fullBox("meta", 0, 0, fullBox("hdlr", 0, 0, u32(0), []byte("mdta"), zeros(12)),
		fullBox("keys", 0, 0, u32(1), box("mdta", []byte("title"))), box("ilst", box("\x00\x00\x00\x01", dataAtom(1, []byte("T")))))
	return []fileSpec{
		basicSpec(),
		{tracks: []trackSpec{a, ch}, interleave: true, moovFirst: true, mdatLarge: true},
		{tracks: []trackSpec{co}, mvhdV1: true, udta: [][]byte{keys, chplBox(0, "A")}},
		{tracks: []trackSpec{audioTrack(1, 3)}, mdatZero: true, brand: "qt  ", udta: [][]byte{box("\xa9nam", u16(1), u16(0), []byte("T"))}},
	}
}
