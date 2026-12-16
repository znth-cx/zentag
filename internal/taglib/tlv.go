package taglib

import (
	endian "encoding/binary"
	"errors"
	"fmt"
)

// Payloads cross the wasm boundary as records of u32 little-endian length, u8 type, then the
// bytes. That is binary-safe for covers and embedded NULs and needs no JSON in C++.
// Record types; keep in sync with shim/zentag.cpp.
const (
	tKey      uint8 = 1
	tType     uint8 = 2
	tDataType uint8 = 3
	tText     uint8 = 4
	tInt      uint8 = 5
	tBytes    uint8 = 6
	tCover    uint8 = 7
	tRaw      uint8 = 8
	tUnparsed uint8 = 9
	tKeep     uint8 = 10

	tItem    uint8 = 16
	tChapter uint8 = 32

	tFormat     uint8 = 48
	tCodec      uint8 = 49
	tLengthMS   uint8 = 50
	tChannels   uint8 = 51
	tSampleRate uint8 = 52
	tBitRate    uint8 = 53
	tBitDepth   uint8 = 54
	tEncrypted  uint8 = 55
	tImage      uint8 = 56
	tImageType  uint8 = 57
	tImageDesc  uint8 = 58
	tImageMIME  uint8 = 59

	tFragmented  uint8 = 64
	tMdta        uint8 = 65
	tMoovFirst   uint8 = 66
	tTrack       uint8 = 67
	tTrackID     uint8 = 68
	tHandler     uint8 = 69
	tSampleEntry uint8 = 70
	tChunkTable  uint8 = 71
	tChapRef     uint8 = 72
	tNero        uint8 = 73
	tIlst        uint8 = 74

	tFrame    uint8 = 80
	tFrameID  uint8 = 81
	tDesc     uint8 = 82
	tLang     uint8 = 83
	tEncoding uint8 = 84

	tField uint8 = 96
)

const tlvHeader = 5

var errTLV = errors.New("malformed TLV payload")

type record struct {
	typ  uint8
	data []byte
}

// int decodes an 8-byte little-endian integer record.
func (r record) int() (int64, error) {
	if len(r.data) != 8 {
		return 0, fmt.Errorf("%w: integer record of %d bytes", errTLV, len(r.data))
	}
	return int64(endian.LittleEndian.Uint64(r.data)), nil
}

func (r record) text() string { return string(r.data) }

// bytes copies the record data so callers never alias the decode buffer.
func (r record) bytes() []byte { return append([]byte{}, r.data...) }

// decodeTLV splits b into records. It never panics, whatever b holds (FuzzTLV).
func decodeTLV(b []byte) ([]record, error) {
	var out []record
	for len(b) > 0 {
		if len(b) < tlvHeader {
			return nil, fmt.Errorf("%w: %d trailing bytes", errTLV, len(b))
		}
		n := endian.LittleEndian.Uint32(b)
		t := b[4]
		b = b[tlvHeader:]
		if uint64(n) > uint64(len(b)) {
			return nil, fmt.Errorf("%w: record of %d bytes with %d left", errTLV, n, len(b))
		}
		out = append(out, record{typ: t, data: b[:n:n]})
		b = b[n:]
	}
	return out, nil
}

type tlvWriter struct{ b []byte }

func (w *tlvWriter) rec(t uint8, p []byte) {
	w.b = endian.LittleEndian.AppendUint32(w.b, uint32(len(p)))
	w.b = append(w.b, t)
	w.b = append(w.b, p...)
}

func (w *tlvWriter) text(t uint8, s string) { w.rec(t, []byte(s)) }

func (w *tlvWriter) int(t uint8, v int64) {
	w.rec(t, endian.LittleEndian.AppendUint64(nil, uint64(v)))
}

func (w *tlvWriter) nested(t uint8, n *tlvWriter) { w.rec(t, n.b) }

// encodeTLV is the inverse of decodeTLV.
func encodeTLV(rs []record) []byte {
	var w tlvWriter
	for _, r := range rs {
		w.rec(r.typ, r.data)
	}
	return w.b
}
