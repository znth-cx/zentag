package isobmff

import (
	"encoding/binary"
	"io"
)

// maxWindow caps how much of one top-level container is held in memory; larger boxes are read piecewise.
const maxWindow = 512 << 20

// maxRead caps a single body read, so a corrupt size field cannot make us allocate gigabytes.
const maxRead = 256 << 20

// source serves reads from an in-memory window over the current top-level container, falling back to the file.
type source struct {
	r      io.ReaderAt
	size   int64
	win    []byte
	winOff int64
}

// read returns up to n bytes at off; it is short at EOF, like a Python file read.
func (s *source) read(off, n int64) []byte {
	if off < 0 || n <= 0 || off >= s.size {
		return nil
	}
	if n > s.size-off {
		n = s.size - off
	}
	if s.win != nil && off >= s.winOff && off+n <= s.winOff+int64(len(s.win)) {
		return s.win[off-s.winOff : off-s.winOff+n]
	}
	if n > maxRead {
		n = maxRead
	}
	buf := make([]byte, n)
	m, _ := s.r.ReadAt(buf, off)
	return buf[:m]
}

// setWindow loads [off, off+n) into memory for the walk of one top-level container.
func (s *source) setWindow(off, n int64) {
	s.win = nil
	if n <= 0 || n > maxWindow {
		return
	}
	s.win = s.read(off, n)
	s.winOff = off
}

func be16(b []byte) uint16 { return binary.BigEndian.Uint16(b) }
func be32(b []byte) uint32 { return binary.BigEndian.Uint32(b) }
func be64(b []byte) uint64 { return binary.BigEndian.Uint64(b) }

// u32at returns the big-endian uint32 at b[i:], or 0 and false when b is too short.
func u32at(b []byte, i int) (uint32, bool) {
	if i < 0 || i+4 > len(b) {
		return 0, false
	}
	return be32(b[i:]), true
}

// u64at returns the big-endian uint64 at b[i:], or 0 and false when b is too short.
func u64at(b []byte, i int) (uint64, bool) {
	if i < 0 || i+8 > len(b) {
		return 0, false
	}
	return be64(b[i:]), true
}

// sub returns b[i:j] clamped to b, like a Python slice.
func sub(b []byte, i, j int) []byte {
	if i < 0 {
		i = 0
	}
	if j > len(b) {
		j = len(b)
	}
	if i >= j {
		return nil
	}
	return b[i:j]
}
