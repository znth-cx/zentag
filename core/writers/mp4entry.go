package writers

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"os"

	"github.com/znth-cx/zentag/core/isobmff"
)

// SampleEntry returns the first sample entry box (header included) of track i's stsd, read from the file.
// isobmff walks stsd as a leaf, so the entry's child boxes (esds, dec3, dac3, ...) are parsed here.
func SampleEntry(f *isobmff.File, i int) ([]byte, error) {
	if i < 0 || i >= len(f.Tracks) {
		return nil, fmt.Errorf("%s: no track %d", f.Path, i)
	}
	var stsd *isobmff.Box
	var find func(b *isobmff.Box)
	find = func(b *isobmff.Box) {
		for _, c := range b.Children {
			if stsd != nil {
				return
			}
			if c.Type == "stsd" {
				stsd = c
				return
			}
			find(c)
		}
	}
	find(f.Tracks[i].Box)
	if stsd == nil {
		return nil, fmt.Errorf("%s: track %d has no stsd", f.Path, i)
	}
	if stsd.Size > 1<<20 {
		return nil, fmt.Errorf("%s: stsd of %d bytes", f.Path, stsd.Size)
	}
	b := make([]byte, stsd.Size)
	fh, err := os.Open(f.Path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	if _, err := fh.ReadAt(b, stsd.Offset); err != nil {
		return nil, fmt.Errorf("%s: read stsd: %w", f.Path, err)
	}
	// stsd: header, version/flags (4), entry_count (4), then the entries (ISO 14496-12 8.5.2).
	p := b[stsd.Header:]
	if len(p) < 16 {
		return nil, fmt.Errorf("%s: short stsd", f.Path)
	}
	p = p[8:]
	n := int(binary.BigEndian.Uint32(p))
	if n < 16 || n > len(p) {
		return nil, fmt.Errorf("%s: bad sample entry size %d", f.Path, n)
	}
	return p[:n], nil
}

// EntryChild returns the child box typ (header included) of an audio sample entry, or nil. The children start
// after the SampleEntry fields (8 bytes) and the AudioSampleEntry fields: 20 bytes, plus 16 for a QuickTime
// version 1 entry or 36 for version 2 (QTFF "Sound sample descriptions").
func EntryChild(entry []byte, typ string) []byte {
	off, n := entryChildAt(entry, typ)
	if off < 0 {
		return nil
	}
	return entry[off : off+n]
}

// entryChildAt is EntryChild's offset and size within entry, or -1.
func entryChildAt(entry []byte, typ string) (off, n int) {
	if len(entry) < 36 {
		return -1, 0
	}
	off = 8 + 8 + 20
	switch binary.BigEndian.Uint16(entry[16:18]) {
	case 1:
		off += 16
	case 2:
		off += 36
	}
	for off+8 <= len(entry) {
		n = int(binary.BigEndian.Uint32(entry[off:]))
		if n < 8 || off+n > len(entry) {
			return -1, 0
		}
		if string(entry[off+4:off+8]) == typ {
			return off, n
		}
		off += n
	}
	return -1, 0
}

// AudioSpecificConfig returns the DecoderSpecificInfo bytes of an esds box (ISO 14496-1 ES_Descriptor →
// DecoderConfigDescriptor → DecSpecificInfo), which fix the AAC object type, sample rate and channels.
func AudioSpecificConfig(esds []byte) []byte {
	if len(esds) < 12 {
		return nil
	}
	p := esds[12:] // header + version/flags
	tag, body, _ := descriptor(p)
	if tag != 0x03 || len(body) < 3 {
		return nil
	}
	flags := body[2]
	body = body[3:]
	if flags&0x80 != 0 { // streamDependenceFlag
		body = skip(body, 2)
	}
	if flags&0x40 != 0 && len(body) > 0 { // URL_Flag
		body = skip(body, 1+int(body[0]))
	}
	if flags&0x20 != 0 { // OCRstreamFlag
		body = skip(body, 2)
	}
	tag, dcd, _ := descriptor(body)
	if tag != 0x04 || len(dcd) < 13 {
		return nil
	}
	tag, dsi, _ := descriptor(dcd[13:])
	if tag != 0x05 {
		return nil
	}
	return dsi
}

func skip(b []byte, n int) []byte {
	if n > len(b) {
		return nil
	}
	return b[n:]
}

// descriptor splits one MPEG-4 descriptor: tag, then a size of up to four 7-bit bytes.
func descriptor(b []byte) (tag byte, body, rest []byte) {
	if len(b) < 2 {
		return 0, nil, nil
	}
	tag = b[0]
	n, i := 0, 1
	for ; i < len(b) && i <= 4; i++ {
		n = n<<7 | int(b[i]&0x7F)
		if b[i]&0x80 == 0 {
			i++
			break
		}
	}
	if i+n > len(b) {
		return 0, nil, nil
	}
	return tag, b[i : i+n], b[i+n:]
}

// SameDec3 compares the dec3 (E-AC-3) or dac3 (AC-3) configuration boxes of two sample entries, the bytes an
// ffmpeg remux can damage (trac #9996: the JOC complexity index). It reports true when neither has one.
func SameDec3(a, b []byte) bool {
	for _, t := range []string{"dec3", "dac3"} {
		if !bytes.Equal(EntryChild(a, t), EntryChild(b, t)) {
			return false
		}
	}
	return true
}
