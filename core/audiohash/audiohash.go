// Package audiohash hashes the audio payload of MP3 and FLAC files, excluding every tag, so verification can
// prove a tag rewrite left the audio bytes untouched.
package audiohash

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
)

// Range is the byte extent of the audio payload inside a file.
type Range struct {
	Offset int64
	Length int64
}

// ErrNotFLAC means the file has no fLaC stream marker after any leading ID3v2 tags.
var ErrNotFLAC = errors.New("not a FLAC stream")

// MP3Payload returns the SHA-256 of an MP3's audio bytes and their length: everything after the leading ID3v2
// tag(s) (footer included) and before the trailing ID3v1, Enhanced TAG, APEv2, Lyrics3 and appended ID3v2 tags.
// The Xing/LAME info frame is audio-frame data that taggers do not touch, so it stays in.
func MP3Payload(path string) ([32]byte, int64, error) {
	return hashRange(path, MP3PayloadRange)
}

// FLACFrames returns the SHA-256 of a FLAC file's audio frames and their length: everything after the fLaC
// marker and its metadata blocks (and any ID3v2 tag stuck in front), up to a trailing ID3v1 or APEv2 tag.
func FLACFrames(path string) ([32]byte, int64, error) {
	return hashRange(path, FLACFramesRange)
}

// FLACStreamMD5 returns the MD5 of the unencoded audio stored in STREAMINFO; all zeros means it was not set.
func FLACStreamMD5(path string) ([16]byte, error) {
	var sum [16]byte
	fh, err := os.Open(path)
	if err != nil {
		return sum, fmt.Errorf("audiohash: open %s: %w", path, err)
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return sum, fmt.Errorf("audiohash: stat %s: %w", path, err)
	}
	start, err := flacStart(fh, st.Size())
	if err != nil {
		return sum, fmt.Errorf("audiohash: %s: %w", path, err)
	}
	// METADATA_BLOCK_HEADER (4) then STREAMINFO: the MD5 is its last 16 of 34 bytes.
	var blk [4 + 34]byte
	if _, err := fh.ReadAt(blk[:], start+4); err != nil {
		return sum, fmt.Errorf("audiohash: %s: read STREAMINFO: %w", path, err)
	}
	if blk[0]&0x7F != 0 || int(blk[1])<<16|int(blk[2])<<8|int(blk[3]) != 34 {
		return sum, fmt.Errorf("audiohash: %s: first metadata block is not STREAMINFO", path)
	}
	copy(sum[:], blk[4+18:])
	return sum, nil
}

func hashRange(path string, locate func(io.ReaderAt, int64) (Range, error)) ([32]byte, int64, error) {
	fh, err := os.Open(path)
	if err != nil {
		return [32]byte{}, 0, fmt.Errorf("audiohash: open %s: %w", path, err)
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return [32]byte{}, 0, fmt.Errorf("audiohash: stat %s: %w", path, err)
	}
	r, err := locate(fh, st.Size())
	if err != nil {
		return [32]byte{}, 0, fmt.Errorf("audiohash: %s: %w", path, err)
	}
	h := sha256.New()
	if _, err := io.CopyBuffer(h, io.NewSectionReader(fh, r.Offset, r.Length), make([]byte, 1<<20)); err != nil {
		return [32]byte{}, 0, fmt.Errorf("audiohash: read %s: %w", path, err)
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, r.Length, nil
}

// MP3PayloadRange locates the audio between the tags of an MP3.
func MP3PayloadRange(r io.ReaderAt, size int64) (Range, error) {
	start := skipID3v2(r, size, 0)
	end := trimTrailingTags(r, start, size, true)
	return Range{Offset: start, Length: end - start}, nil
}

// FLACFramesRange locates the audio frames of a FLAC stream.
func FLACFramesRange(r io.ReaderAt, size int64) (Range, error) {
	start, err := flacStart(r, size)
	if err != nil {
		return Range{}, err
	}
	off := start + 4
	for {
		var h [4]byte
		if _, err := r.ReadAt(h[:], off); err != nil {
			return Range{}, fmt.Errorf("metadata block header at %d: %w", off, err)
		}
		n := int64(h[1])<<16 | int64(h[2])<<8 | int64(h[3])
		off += 4 + n
		if off > size {
			return Range{}, fmt.Errorf("metadata block at %d runs past the end", off-4-n)
		}
		if h[0]&0x80 != 0 {
			break
		}
	}
	end := trimTrailingTags(r, off, size, false)
	return Range{Offset: off, Length: end - off}, nil
}

// flacStart returns the offset of the fLaC marker, after any ID3v2 tags.
func flacStart(r io.ReaderAt, size int64) (int64, error) {
	off := skipID3v2(r, size, 0)
	var m [4]byte
	if _, err := r.ReadAt(m[:], off); err != nil || string(m[:]) != "fLaC" {
		return 0, ErrNotFLAC
	}
	return off, nil
}

// skipID3v2 skips consecutive ID3v2 tags at off (ID3v2.4 section 3.1: 10-byte header, synchsafe size,
// a 10-byte footer when flag bit 4 is set).
func skipID3v2(r io.ReaderAt, size, off int64) int64 {
	for off+10 <= size {
		var h [10]byte
		if _, err := r.ReadAt(h[:], off); err != nil {
			break
		}
		n, ok := id3Header(h[:], "ID3")
		if !ok || off+n > size {
			break
		}
		off += n
	}
	return off
}

// id3Header validates an ID3v2 header or footer and returns the whole tag length.
func id3Header(h []byte, magic string) (int64, bool) {
	if string(h[:3]) != magic || h[3] == 0xFF || h[4] == 0xFF || h[6]|h[7]|h[8]|h[9] >= 0x80 {
		return 0, false
	}
	n := int64(h[6])<<21 | int64(h[7])<<14 | int64(h[8])<<7 | int64(h[9])
	n += 10
	if h[3] >= 4 && h[5]&0x10 != 0 {
		n += 10
	}
	return n, true
}

// trimTrailingTags strips trailing tags from [start, end) until none is found. MP3 also allows Lyrics3 and an
// appended ID3v2 (with footer); FLAC files only pick up ID3v1 and APEv2 from misbehaving taggers.
func trimTrailingTags(r io.ReaderAt, start, end int64, mp3 bool) int64 {
	read := func(off, n int64) []byte {
		if off < start || n <= 0 || off+n > end {
			return nil
		}
		b := make([]byte, n)
		if _, err := r.ReadAt(b, off); err != nil {
			return nil
		}
		return b
	}
	for {
		switch {
		case bytes.HasPrefix(read(end-128, 3), []byte("TAG")):
			end -= 128
			// Enhanced TAG ("TAG+", 227 bytes) sits right before ID3v1.
			if bytes.HasPrefix(read(end-227, 4), []byte("TAG+")) {
				end -= 227
			}
		case bytes.HasPrefix(read(end-32, 8), []byte("APETAGEX")):
			// APEv2 footer: size counts items + footer; flags bit 31 means a 32-byte header precedes them.
			f := read(end-32, 32)
			n := int64(binary.LittleEndian.Uint32(f[12:]))
			if binary.LittleEndian.Uint32(f[20:])&(1<<31) != 0 {
				n += 32
			}
			if n < 32 || end-n < start {
				return end
			}
			end -= n
		case mp3 && bytes.Equal(read(end-9, 9), []byte("LYRICS200")):
			// Lyrics3 v2: 6-digit size of the tag before the size field, then "LYRICS200".
			n, err := strconv.ParseInt(string(read(end-15, 6)), 10, 64)
			if err != nil || !bytes.Equal(read(end-15-n, 11), []byte("LYRICSBEGIN")) {
				return end
			}
			end -= n + 15
		case mp3 && bytes.Equal(read(end-9, 9), []byte("LYRICSEND")):
			// Lyrics3 v1: at most 5100 bytes of lyrics between "LYRICSBEGIN" and "LYRICSEND".
			win := min(end-start, 5100+11+9)
			b := read(end-win, win)
			i := bytes.LastIndex(b, []byte("LYRICSBEGIN"))
			if i < 0 {
				return end
			}
			end = end - win + int64(i)
		case mp3 && bytes.HasPrefix(read(end-10, 3), []byte("3DI")):
			n, ok := id3Header(read(end-10, 10), "3DI")
			if !ok || end-n < start || !bytes.HasPrefix(read(end-n, 3), []byte("ID3")) {
				return end
			}
			end -= n
		default:
			return end
		}
	}
}
