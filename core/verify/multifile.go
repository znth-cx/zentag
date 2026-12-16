package verify

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"

	"github.com/znth-cx/zentag/core/audiohash"
	"github.com/znth-cx/zentag/internal/taglib"
)

// MP3Expect is what one output MP3 must contain.
type MP3Expect struct {
	Source string            // input file; its audio between the tags must be byte-identical
	Frames []taglib.ID3Frame // frames zentag wrote (tagwrite.MP3Merge.Written): read back exactly, as UTF-8
	// Kept are the input frames the merge left in place, as ID3v2Frames read them: they read back identical (a raw
	// frame such as APIC by its body; the header changes with the ID3v2.4 save). Nothing else may appear.
	Kept    []taglib.ID3Frame
	Picture bool // embed_cover_multifile: one APIC frame is expected besides Frames and Kept
	Visible map[string]string
}

// MP3 verifies one written MP3: ID3v2.4 only, audio bytes unchanged (Xing/LAME frame included), frames
// read back exactly.
func MP3(ctx context.Context, out string, exp MP3Expect, opts Options) []Problem {
	c := &collector{path: out, source: exp.Source}
	c.mp3Structure()
	if exp.Source != "" {
		c.sameHash(audiohash.MP3Payload, exp.Source, "MP3 audio frames")
	}
	c.mp3ReadBack(exp)
	c.visibility(ctx, exp.Visible)
	c.deep(ctx, opts)
	return c.ps
}

// mp3Structure is step 1 for MP3: an ID3v2.4 tag at the start, no ID3v1, no APEv2.
func (c *collector) mp3Structure() {
	b, size, err := headTail(c.path, 10, 160)
	if err != nil {
		c.errf(StepStructure, "unreadable", "%v", err)
		return
	}
	head, tail := b[0], b[1]
	if string(head[:3]) != "ID3" || head[3] != 4 {
		c.errf(StepStructure, "id3v2_version", "file does not start with an ID3v2.4 tag (got %q v%d)", head[:3], head[3])
	}
	if size >= 128 && string(tail[len(tail)-128:len(tail)-125]) == "TAG" {
		c.errf(StepStructure, "id3v1", "ID3v1 tag at the end (zentag strips it)")
	}
	if bytes.Contains(tail, []byte("APETAGEX")) {
		c.errf(StepStructure, "ape", "APEv2 tag at the end (zentag strips it)")
	}
}

// headTail reads the first h and last t bytes of path.
func headTail(path string, h, t int64) ([2][]byte, int64, error) {
	fh, err := os.Open(path)
	if err != nil {
		return [2][]byte{}, 0, err
	}
	defer fh.Close()
	st, err := fh.Stat()
	if err != nil {
		return [2][]byte{}, 0, err
	}
	size := st.Size()
	head := make([]byte, min(h, size))
	if _, err := fh.ReadAt(head, 0); err != nil {
		return [2][]byte{}, 0, err
	}
	head = append(head, make([]byte, int(h)-len(head))...)
	t = min(t, size)
	tail := make([]byte, t)
	if _, err := fh.ReadAt(tail, size-t); err != nil && err != io.EOF {
		return [2][]byte{}, 0, err
	}
	return [2][]byte{head, tail}, size, nil
}

// sameHash is step 2 for MP3/FLAC: the audiohash of source and output agree.
func (c *collector) sameHash(hash func(string) ([32]byte, int64, error), source, what string) {
	want, wantN, err := hash(source)
	if err != nil {
		c.errf(StepAudio, "source_unreadable", "%v", err)
		return
	}
	got, gotN, err := hash(c.path)
	if err != nil {
		c.errf(StepAudio, "unreadable", "%v", err)
		return
	}
	if got != want || gotN != wantN {
		c.errf(StepAudio, "audio_changed", "%s differ from the source (%d vs %d bytes, sha256 %x vs %x)", what, gotN, wantN, got[:6], want[:6])
	}
}

func (c *collector) mp3ReadBack(exp MP3Expect) {
	f, err := openTagLib(c.path, taglib.OpenOptions{ReadOnly: true})
	if err != nil {
		c.errf(StepReadBack, "unreadable", "TagLib cannot open the output: %v", err)
		return
	}
	defer f.Close()
	got, err := f.ID3v2Frames()
	if err != nil {
		c.errf(StepReadBack, "frames_unreadable", "%v", err)
		return
	}
	key := func(fr taglib.ID3Frame) string {
		switch fr.ID {
		case "TXXX":
			return "TXXX:" + strings.ToUpper(fr.Description)
		case "COMM":
			return "COMM:" + fr.Language + ":" + fr.Description
		}
		return fr.ID
	}
	used := make([]bool, len(got))
	find := func(match func(taglib.ID3Frame) bool) (taglib.ID3Frame, bool) {
		for i, g := range got {
			if !used[i] && match(g) {
				used[i] = true
				return g, true
			}
		}
		return taglib.ID3Frame{}, false
	}
	for _, w := range exp.Frames {
		k := key(w)
		g, ok := find(func(g taglib.ID3Frame) bool { return key(g) == k })
		if !ok {
			c.errf(StepReadBack, "frame_missing", "frame %s was written but does not read back", k)
			continue
		}
		if !slices.Equal(g.Text, w.Text) {
			c.errf(StepReadBack, "frame_mismatch", "frame %s reads back %q, want %q", k, g.Text, w.Text)
		}
		if g.Encoding != taglib.ID3UTF8 {
			c.errf(StepReadBack, "frame_encoding", "frame %s has text encoding %d, want UTF-8", k, g.Encoding)
		}
	}
	for _, k := range exp.Kept {
		if _, ok := find(func(g taglib.ID3Frame) bool { return SameFrame(g, k) }); !ok {
			c.errf(StepReadBack, "frame_kept_changed", "existing frame %s was kept but is missing or changed", key(k))
		}
	}
	pictures := 0
	for i, g := range got {
		switch {
		case used[i]:
		case g.ID == "APIC":
			pictures++
		default:
			c.errf(StepReadBack, "frame_unexpected", "frame %s is neither written nor a kept input frame", key(g))
		}
	}
	switch {
	case exp.Picture && pictures != 1:
		c.errf(StepReadBack, "picture_count", "%d APIC frames besides the kept ones, want 1 (embed_cover_multifile)", pictures)
	case !exp.Picture && pictures > 0:
		c.errf(StepReadBack, "picture_count", "%d APIC frame(s) besides the kept ones; zentag embeds none without embed_cover_multifile", pictures)
	}
}

// SameFrame reports whether a read-back frame is the kept input frame: same id, description, language, text and
// encoding, and for a raw frame the same body. The 10-byte frame header is skipped, because the ID3v2.4 save
// re-encodes the size (syncsafe) and flags of a frame that came from an ID3v2.3 tag.
func SameFrame(a, b taglib.ID3Frame) bool {
	if a.ID != b.ID || a.Description != b.Description || a.Language != b.Language || a.Encoding != b.Encoding || !slices.Equal(a.Text, b.Text) {
		return false
	}
	if (a.Raw == nil) != (b.Raw == nil) {
		return false
	}
	return a.Raw == nil || bytes.Equal(frameBody(a.Raw), frameBody(b.Raw))
}

func frameBody(raw []byte) []byte {
	if len(raw) < 10 {
		return raw
	}
	return raw[10:]
}

// FLACExpect is what one output FLAC must contain.
type FLACExpect struct {
	Source string              // input file
	Fields map[string][]string // fields zentag wrote (tagwrite.FLACMerge.Written): read back exactly
	// Kept are the input fields the merge left alone (tagwrite.FLACMerge.Kept): read back verbatim. Nothing else
	// may appear.
	Kept map[string][]string
	// Picture: embed_cover_multifile, one PICTURE block is expected and the input's are gone.
	Picture bool
	// KeptPictures are the image data of the input's PICTURE blocks, which stay (in order) without Picture.
	KeptPictures [][]byte
	// Reencoded: the --fix-flac-md5 re-encode changed the frames by design; the decoded PCM must equal the
	// source's and STREAMINFO MD5 must equal the decoded MD5 instead. BitDepth selects the PCM format.
	Reencoded bool
	BitDepth  uint
	Visible   map[string]string
}

// FLAC verifies one written FLAC.
func FLAC(ctx context.Context, out string, exp FLACExpect, opts Options) []Problem {
	c := &collector{path: out, source: exp.Source}
	c.flacStructure(exp)
	if exp.Source != "" {
		if exp.Reencoded {
			c.flacReencoded(ctx, exp, opts)
		} else {
			c.sameHash(audiohash.FLACFrames, exp.Source, "FLAC frames")
			c.sameMD5(exp.Source)
		}
	}
	c.flacReadBack(exp)
	c.visibility(ctx, exp.Visible)
	c.deep(ctx, opts)
	if opts.Deep && opts.FFmpeg != nil && !exp.Reencoded {
		c.md5MatchesAudio(ctx, exp.BitDepth, opts)
	}
	return c.ps
}

// flacBlock is one metadata block header.
type flacBlock struct {
	typ  byte
	size int
}

// flacStructure is step 1 for FLAC: fLaC at offset 0 (no ID3v2 in front), STREAMINFO first, no ID3v1 after the
// frames, and PICTURE blocks only with embed_cover_multifile.
func (c *collector) flacStructure(exp FLACExpect) {
	blocks, err := flacBlocks(c.path)
	if err != nil {
		c.errf(StepStructure, "flac_structure", "%v", err)
		return
	}
	if len(blocks) == 0 || blocks[0].typ != 0 {
		c.errf(StepStructure, "streaminfo", "first metadata block is not STREAMINFO")
	}
	pictures := 0
	for _, b := range blocks {
		if b.typ == 6 {
			pictures++
		}
	}
	switch {
	case exp.Picture && pictures != 1:
		c.errf(StepStructure, "picture_count", "%d PICTURE blocks, want 1 (embed_cover_multifile)", pictures)
	case !exp.Picture && pictures != len(exp.KeptPictures):
		c.errf(StepStructure, "picture_count", "%d PICTURE block(s), want the input's %d (kept; zentag embeds none)", pictures, len(exp.KeptPictures))
	case !exp.Picture && len(exp.KeptPictures) > 0:
		got, err := FLACPictures(c.path)
		if err != nil {
			c.errf(StepStructure, "flac_structure", "%v", err)
			break
		}
		for i := range got {
			if i < len(exp.KeptPictures) && !bytes.Equal(got[i], exp.KeptPictures[i]) {
				c.errf(StepStructure, "picture_kept_changed", "PICTURE block %d: %d image bytes, the input's has %d", i+1, len(got[i]), len(exp.KeptPictures[i]))
			}
		}
	}
	b, size, err := headTail(c.path, 4, 128)
	if err == nil && size >= 128 && string(b[1][:3]) == "TAG" {
		c.errf(StepStructure, "id3v1", "ID3v1 tag after the FLAC frames (zentag strips it)")
	}
}

// flacBlocks lists the metadata blocks of a FLAC file that starts with fLaC (FLAC format, METADATA_BLOCK_HEADER).
func flacBlocks(path string) ([]flacBlock, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	var magic [4]byte
	if _, err := io.ReadFull(fh, magic[:]); err != nil || string(magic[:]) != "fLaC" {
		return nil, fmt.Errorf("file does not start with fLaC (an ID3v2 tag in front, or not FLAC)")
	}
	var out []flacBlock
	for {
		var h [4]byte
		if _, err := io.ReadFull(fh, h[:]); err != nil {
			return nil, fmt.Errorf("metadata block header: %w", err)
		}
		n := int(binary.BigEndian.Uint32(h[:]) & 0xFFFFFF)
		out = append(out, flacBlock{typ: h[0] & 0x7F, size: n})
		if _, err := fh.Seek(int64(n), io.SeekCurrent); err != nil {
			return nil, err
		}
		if h[0]&0x80 != 0 || len(out) > 1<<16 {
			return out, nil
		}
	}
}

// FLACPictures returns the image data of every PICTURE block of a FLAC file, in file order (FLAC format,
// METADATA_BLOCK_PICTURE: type, MIME, description, width, height, depth, colours, then the length-prefixed data).
func FLACPictures(path string) ([][]byte, error) {
	fh, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer fh.Close()
	var magic [4]byte
	if _, err := io.ReadFull(fh, magic[:]); err != nil || string(magic[:]) != "fLaC" {
		return nil, fmt.Errorf("%s does not start with fLaC", path)
	}
	var out [][]byte
	for range 1 << 16 {
		var h [4]byte
		if _, err := io.ReadFull(fh, h[:]); err != nil {
			return nil, fmt.Errorf("%s: metadata block header: %w", path, err)
		}
		n := int64(binary.BigEndian.Uint32(h[:]) & 0xFFFFFF)
		if h[0]&0x7F == 6 {
			b := make([]byte, n)
			if _, err := io.ReadFull(fh, b); err != nil {
				return nil, fmt.Errorf("%s: PICTURE block: %w", path, err)
			}
			data, ok := pictureData(b)
			if !ok {
				return nil, fmt.Errorf("%s: malformed PICTURE block", path)
			}
			out = append(out, data)
		} else if _, err := fh.Seek(n, io.SeekCurrent); err != nil {
			return nil, err
		}
		if h[0]&0x80 != 0 {
			break
		}
	}
	return out, nil
}

// pictureData extracts the image bytes of a PICTURE block body.
func pictureData(b []byte) ([]byte, bool) {
	i := 4        // picture type
	for range 2 { // MIME type, description
		if i+4 > len(b) {
			return nil, false
		}
		i += 4 + int(binary.BigEndian.Uint32(b[i:]))
	}
	i += 16 // width, height, depth, colours
	if i+4 > len(b) {
		return nil, false
	}
	n := int(binary.BigEndian.Uint32(b[i:]))
	i += 4
	if n < 0 || i+n > len(b) {
		return nil, false
	}
	return b[i : i+n], true
}

// sameMD5 is step 2's "STREAMINFO MD5 equal to the source's".
func (c *collector) sameMD5(source string) {
	want, err := audiohash.FLACStreamMD5(source)
	if err != nil {
		c.errf(StepAudio, "source_unreadable", "%v", err)
		return
	}
	got, err := audiohash.FLACStreamMD5(c.path)
	if err != nil {
		c.errf(StepAudio, "unreadable", "%v", err)
		return
	}
	if got != want {
		c.errf(StepAudio, "md5_changed", "STREAMINFO MD5 %x, source has %x", got, want)
	}
}

// flacReencoded is step 2 after the --fix-flac-md5 re-encode: decoded PCM equal, and STREAMINFO MD5 = decoded MD5 (non-zero).
func (c *collector) flacReencoded(ctx context.Context, exp FLACExpect, opts Options) {
	if opts.FFmpeg == nil {
		c.errf(StepAudio, "reencode_unverified", "re-encoded FLAC needs ffmpeg to compare the decoded audio")
		return
	}
	src, err := opts.FFmpeg.DecodedMD5(ctx, exp.Source, exp.BitDepth)
	if err != nil {
		c.errf(StepAudio, "source_unreadable", "%v", err)
		return
	}
	got, err := opts.FFmpeg.DecodedMD5(ctx, c.path, exp.BitDepth)
	if err != nil {
		c.errf(StepAudio, "decode_failed", "%v", err)
		return
	}
	if got != src {
		c.errf(StepAudio, "audio_changed", "re-encoded PCM MD5 %s, source PCM %s (the re-encode must be lossless)", got, src)
	}
	sum, err := audiohash.FLACStreamMD5(c.path)
	if err != nil {
		c.errf(StepAudio, "unreadable", "%v", err)
		return
	}
	if hex.EncodeToString(sum[:]) != got {
		c.errf(StepAudio, "md5_mismatch", "STREAMINFO MD5 %x does not match the decoded audio %s", sum, got)
	}
}

// md5MatchesAudio is step 5's "FLAC decoded MD5 equals STREAMINFO".
func (c *collector) md5MatchesAudio(ctx context.Context, bits uint, opts Options) {
	sum, err := audiohash.FLACStreamMD5(c.path)
	if err != nil {
		c.errf(StepDeep, "unreadable", "%v", err)
		return
	}
	if sum == [16]byte{} {
		c.add(StepDeep, Warn, "md5_unset", "STREAMINFO MD5 is all zero (check: flac_md5; transform --fix-flac-md5)")
		return
	}
	got, err := opts.FFmpeg.DecodedMD5(ctx, c.path, bits)
	if err != nil {
		c.errf(StepDeep, "decode_failed", "%v", err)
		return
	}
	if hex.EncodeToString(sum[:]) != got {
		c.errf(StepDeep, "md5_mismatch", "STREAMINFO MD5 %x does not match the decoded audio %s", sum, got)
	}
}

func (c *collector) flacReadBack(exp FLACExpect) {
	f, err := openTagLib(c.path, taglib.OpenOptions{ReadOnly: true})
	if err != nil {
		c.errf(StepReadBack, "unreadable", "TagLib cannot open the output: %v", err)
		return
	}
	defer f.Close()
	got, err := f.XiphFields()
	if err != nil {
		c.errf(StepReadBack, "fields_unreadable", "%v", err)
		return
	}
	for k, w := range exp.Fields {
		k = strings.ToUpper(k)
		g, ok := got[k]
		if !ok {
			c.errf(StepReadBack, "field_missing", "field %s was written but does not read back", k)
			continue
		}
		delete(got, k)
		if !slices.Equal(g, w) {
			c.errf(StepReadBack, "field_mismatch", "field %s reads back %q, want %q", k, g, w)
		}
	}
	for k, w := range exp.Kept {
		k = strings.ToUpper(k)
		g, ok := got[k]
		if !ok {
			c.errf(StepReadBack, "field_kept_missing", "existing field %s was kept but does not read back", k)
			continue
		}
		delete(got, k)
		if !slices.Equal(g, w) {
			c.errf(StepReadBack, "field_kept_changed", "existing field %s was kept but reads back %q, want %q", k, g, w)
		}
	}
	for k := range got {
		c.errf(StepReadBack, "field_unexpected", "field %s is neither written nor a kept input field", k)
	}
}
