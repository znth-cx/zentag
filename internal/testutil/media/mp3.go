package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
	"unicode/utf16"
)

// ID3Frame is one decoded ID3v2 frame. Values holds the text values (NUL-split
// for v2.4 multi-value text frames); Desc/Lang are set for TXXX and COMM.
type ID3Frame struct {
	ID       string
	Desc     string
	Lang     string
	Encoding byte
	Values   []string
	Raw      []byte
}

// MP3File is the tag layout of an MP3 plus the audio region between the tags.
type MP3File struct {
	Path       string
	Size       int64
	ID3Version int // 3 or 4 (major), 0 if no ID3v2 at the start
	ID3Size    int64
	Frames     []ID3Frame
	HasID3v1   bool
	HasAPE     bool
	AudioStart int64
	AudioEnd   int64
	Problems   []string
}

// ReadMP3 parses the leading ID3v2 tag and finds trailing ID3v1/APEv2 tags.
func ReadMP3(path string) (*MP3File, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read mp3 %s: %w", path, err)
	}
	m := &MP3File{Path: path, Size: int64(len(data))}
	start := int64(0)
	if len(data) >= 10 && string(data[:3]) == "ID3" {
		m.ID3Version = int(data[3])
		flags := data[5]
		size := int64(synchsafe(data[6:10]))
		total := 10 + size
		if flags&0x10 != 0 {
			total += 10
		}
		if total > int64(len(data)) {
			return nil, fmt.Errorf("read mp3 %s: ID3v2 size %d past EOF", path, total)
		}
		m.ID3Size = total
		body := data[10 : 10+size]
		if flags&0x80 != 0 && m.ID3Version < 4 {
			body = unsync(body)
		}
		if flags&0x40 != 0 && len(body) >= 4 {
			var ext int
			if m.ID3Version == 4 {
				ext = synchsafe(body[:4])
			} else {
				ext = int(binary.BigEndian.Uint32(body[:4])) + 4
			}
			if ext <= len(body) {
				body = body[ext:]
			}
		}
		m.Frames, m.Problems = parseFrames(body, m.ID3Version)
		start = total
	}
	end := int64(len(data))
	for changed := true; changed; {
		changed = false
		if end-start >= 128 && string(data[end-128:end-125]) == "TAG" {
			m.HasID3v1 = true
			end -= 128
			changed = true
		}
		if end-start >= 32 && string(data[end-32:end-24]) == "APETAGEX" {
			ft := data[end-32 : end]
			size := int64(binary.LittleEndian.Uint32(ft[12:16]))
			flags := binary.LittleEndian.Uint32(ft[20:24])
			tagLen := size
			if flags&(1<<31) != 0 {
				tagLen += 32
			}
			if tagLen <= end-start {
				m.HasAPE = true
				end -= tagLen
				changed = true
			}
		}
	}
	m.AudioStart, m.AudioEnd = start, end
	return m, nil
}

// AudioHash is SHA-256 over the bytes between the leading ID3v2 tag and the
// trailing ID3v1/APE tags: the MPEG frames, Xing/LAME frame included.
func (m *MP3File) AudioHash() (string, error) {
	f, err := os.Open(m.Path)
	if err != nil {
		return "", err
	}
	defer f.Close()
	b := make([]byte, m.AudioEnd-m.AudioStart)
	if _, err := f.ReadAt(b, m.AudioStart); err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

// Frame returns frames with this id (and, for TXXX/COMM, this desc when desc != "*").
func (m *MP3File) Frame(id, desc string) []ID3Frame {
	var out []ID3Frame
	for _, f := range m.Frames {
		if f.ID != id {
			continue
		}
		if (id == "TXXX" || id == "COMM") && desc != "*" && !strings.EqualFold(f.Desc, desc) {
			continue
		}
		out = append(out, f)
	}
	return out
}

func synchsafe(b []byte) int {
	return int(b[0]&0x7f)<<21 | int(b[1]&0x7f)<<14 | int(b[2]&0x7f)<<7 | int(b[3]&0x7f)
}

func unsync(b []byte) []byte {
	return bytes.ReplaceAll(b, []byte{0xff, 0x00}, []byte{0xff})
}

func parseFrames(body []byte, ver int) ([]ID3Frame, []string) {
	var frames []ID3Frame
	var problems []string
	for p := 0; p+10 <= len(body); {
		id := string(body[p : p+4])
		if body[p] == 0 {
			break // padding
		}
		var size int
		if ver == 4 {
			size = synchsafe(body[p+4 : p+8])
		} else {
			size = int(binary.BigEndian.Uint32(body[p+4 : p+8]))
		}
		flags := binary.BigEndian.Uint16(body[p+8 : p+10])
		p += 10
		if size < 0 || p+size > len(body) {
			problems = append(problems, fmt.Sprintf("frame %q size %d past tag end", id, size))
			break
		}
		raw := body[p : p+size]
		p += size
		if ver == 4 && flags&0x0002 != 0 {
			raw = unsync(raw)
		}
		if ver == 4 && flags&0x0001 != 0 && len(raw) >= 4 {
			raw = raw[4:] // data length indicator
		}
		frames = append(frames, decodeFrame(id, raw))
	}
	return frames, problems
}

func decodeFrame(id string, raw []byte) ID3Frame {
	f := ID3Frame{ID: id, Raw: raw}
	if len(raw) == 0 {
		return f
	}
	switch {
	case id == "TXXX":
		f.Encoding = raw[0]
		parts := splitText(raw[1:], raw[0])
		if len(parts) > 0 {
			f.Desc = parts[0]
			f.Values = parts[1:]
		}
	case id == "COMM" || id == "USLT":
		f.Encoding = raw[0]
		if len(raw) >= 4 {
			f.Lang = string(raw[1:4])
			parts := splitText(raw[4:], raw[0])
			if len(parts) > 0 {
				f.Desc = parts[0]
				f.Values = []string{strings.Join(parts[1:], "\x00")}
			}
		}
	case strings.HasPrefix(id, "T"):
		f.Encoding = raw[0]
		f.Values = splitText(raw[1:], raw[0])
	}
	return f
}

// splitText decodes an ID3 string list in encoding enc, split on its NUL terminator.
func splitText(b []byte, enc byte) []string {
	var parts []string
	if enc == 1 || enc == 2 {
		var cur []uint16
		bigEndian := enc == 2
		i := 0
		flush := func() {
			parts = append(parts, string(utf16.Decode(cur)))
			cur = cur[:0]
		}
		for i+1 < len(b) {
			if i == 0 || len(cur) == 0 {
				if b[i] == 0xff && b[i+1] == 0xfe {
					bigEndian = false
					i += 2
					continue
				}
				if b[i] == 0xfe && b[i+1] == 0xff {
					bigEndian = true
					i += 2
					continue
				}
			}
			var u uint16
			if bigEndian {
				u = binary.BigEndian.Uint16(b[i:])
			} else {
				u = binary.LittleEndian.Uint16(b[i:])
			}
			i += 2
			if u == 0 {
				flush()
				continue
			}
			cur = append(cur, u)
		}
		if len(cur) > 0 {
			flush()
		}
		return parts
	}
	for _, s := range bytes.Split(b, []byte{0}) {
		if enc == 0 {
			r := make([]rune, len(s))
			for i, c := range s {
				r[i] = rune(c)
			}
			parts = append(parts, string(r))
		} else {
			parts = append(parts, string(s))
		}
	}
	// a trailing terminator yields one empty element; drop it
	if len(parts) > 1 && parts[len(parts)-1] == "" {
		parts = parts[:len(parts)-1]
	}
	return parts
}
