package media

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"os"
	"strings"
)

// FLAC metadata block types (RFC 9639 §8.1).
const (
	FLACStreamInfo    = 0
	FLACPadding       = 1
	FLACApplication   = 2
	FLACSeekTable     = 3
	FLACVorbisComment = 4
	FLACCueSheet      = 5
	FLACPicture       = 6
)

// FLACBlock is one metadata block (header flag "last" is recomputed on write).
type FLACBlock struct {
	Type int
	Data []byte
}

// FLACFile is the metadata of a FLAC file plus where the frames start.
type FLACFile struct {
	Path        string
	Size        int64
	Leading     int64 // bytes before "fLaC" (an ID3v2 tag stuck on the front)
	Blocks      []FLACBlock
	AudioStart  int64
	AudioEnd    int64 // excludes a trailing ID3v1
	HasID3v1    bool
	Vendor      string
	Comments    []string // raw "KEY=value"
	SampleRate  int
	Channels    int
	BitsPerSamp int
	Samples     uint64
}

// ReadFLAC parses the metadata blocks of path.
func ReadFLAC(path string) (*FLACFile, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read flac %s: %w", path, err)
	}
	f := &FLACFile{Path: path, Size: int64(len(data))}
	p := 0
	if len(data) >= 10 && string(data[:3]) == "ID3" {
		p = 10 + synchsafe(data[6:10])
		f.Leading = int64(p)
	}
	if p+4 > len(data) || string(data[p:p+4]) != "fLaC" {
		return nil, fmt.Errorf("read flac %s: no fLaC marker", path)
	}
	p += 4
	for {
		if p+4 > len(data) {
			return nil, fmt.Errorf("read flac %s: truncated metadata", path)
		}
		h := data[p]
		n := int(data[p+1])<<16 | int(data[p+2])<<8 | int(data[p+3])
		p += 4
		if p+n > len(data) {
			return nil, fmt.Errorf("read flac %s: block %d length %d past EOF", path, h&0x7f, n)
		}
		f.Blocks = append(f.Blocks, FLACBlock{Type: int(h & 0x7f), Data: append([]byte(nil), data[p:p+n]...)})
		p += n
		if h&0x80 != 0 {
			break
		}
	}
	f.AudioStart = int64(p)
	f.AudioEnd = int64(len(data))
	if len(data)-p >= 128 && string(data[len(data)-128:len(data)-125]) == "TAG" {
		f.HasID3v1 = true
		f.AudioEnd -= 128
	}
	if si := f.Block(FLACStreamInfo); si != nil && len(si.Data) >= 34 {
		d := si.Data
		f.SampleRate = int(d[10])<<12 | int(d[11])<<4 | int(d[12])>>4
		f.Channels = int(d[12]>>1&0x07) + 1
		f.BitsPerSamp = (int(d[12]&1)<<4 | int(d[13])>>4) + 1
		f.Samples = uint64(d[13]&0x0f)<<32 | uint64(binary.BigEndian.Uint32(d[14:18]))
	}
	if vc := f.Block(FLACVorbisComment); vc != nil {
		f.Vendor, f.Comments = parseVorbis(vc.Data)
	}
	return f, nil
}

// Block returns the first block of type t.
func (f *FLACFile) Block(t int) *FLACBlock {
	for i := range f.Blocks {
		if f.Blocks[i].Type == t {
			return &f.Blocks[i]
		}
	}
	return nil
}

// Count returns how many blocks of type t exist.
func (f *FLACFile) Count(t int) int {
	n := 0
	for _, b := range f.Blocks {
		if b.Type == t {
			n++
		}
	}
	return n
}

// MD5 returns the STREAMINFO MD5 as hex (all zeros means "not set").
func (f *FLACFile) MD5() string {
	if si := f.Block(FLACStreamInfo); si != nil && len(si.Data) >= 34 {
		return hex.EncodeToString(si.Data[18:34])
	}
	return ""
}

// Field returns every value of the Vorbis comment key (case-insensitive).
func (f *FLACFile) Field(key string) []string {
	var out []string
	for _, c := range f.Comments {
		k, v, ok := strings.Cut(c, "=")
		if ok && strings.EqualFold(k, key) {
			out = append(out, v)
		}
	}
	return out
}

// Keys returns the upper-cased set of Vorbis comment keys.
func (f *FLACFile) Keys() map[string]int {
	out := map[string]int{}
	for _, c := range f.Comments {
		k, _, _ := strings.Cut(c, "=")
		out[strings.ToUpper(k)]++
	}
	return out
}

// AudioHash is SHA-256 over the frame bytes after the last metadata block.
func (f *FLACFile) AudioHash() (string, error) {
	fh, err := os.Open(f.Path)
	if err != nil {
		return "", err
	}
	defer fh.Close()
	b := make([]byte, f.AudioEnd-f.AudioStart)
	if _, err := fh.ReadAt(b, f.AudioStart); err != nil {
		return "", err
	}
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:]), nil
}

func parseVorbis(d []byte) (string, []string) {
	if len(d) < 8 {
		return "", nil
	}
	vl := int(binary.LittleEndian.Uint32(d))
	if 4+vl+4 > len(d) {
		return "", nil
	}
	vendor := string(d[4 : 4+vl])
	p := 4 + vl
	n := int(binary.LittleEndian.Uint32(d[p:]))
	p += 4
	var out []string
	for i := 0; i < n && p+4 <= len(d); i++ {
		l := int(binary.LittleEndian.Uint32(d[p:]))
		p += 4
		if p+l > len(d) {
			break
		}
		out = append(out, string(d[p:p+l]))
		p += l
	}
	return vendor, out
}

// VorbisComment builds a VORBIS_COMMENT block body.
func VorbisComment(vendor string, comments []string) []byte {
	var b bytes.Buffer
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(vendor)))
	b.WriteString(vendor)
	_ = binary.Write(&b, binary.LittleEndian, uint32(len(comments)))
	for _, c := range comments {
		_ = binary.Write(&b, binary.LittleEndian, uint32(len(c)))
		b.WriteString(c)
	}
	return b.Bytes()
}

// RewriteFLACMetadata replaces the metadata blocks of path with edit(blocks)
// and keeps the frames byte for byte. The corpus uses it to zero the MD5, add a
// SEEKTABLE and size the PADDING, since flac/metaflac are not required tools.
func RewriteFLACMetadata(path string, edit func([]FLACBlock) []FLACBlock) error {
	f, err := ReadFLAC(path)
	if err != nil {
		return err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	blocks := edit(f.Blocks)
	if len(blocks) == 0 || blocks[0].Type != FLACStreamInfo {
		return fmt.Errorf("rewrite flac %s: STREAMINFO must stay first", path)
	}
	var out bytes.Buffer
	out.WriteString("fLaC")
	for i, b := range blocks {
		if len(b.Data) >= 1<<24 {
			return fmt.Errorf("rewrite flac %s: block %d too large", path, b.Type)
		}
		h := byte(b.Type)
		if i == len(blocks)-1 {
			h |= 0x80
		}
		n := len(b.Data)
		out.Write([]byte{h, byte(n >> 16), byte(n >> 8), byte(n)})
		out.Write(b.Data)
	}
	out.Write(data[f.AudioStart:])
	return os.WriteFile(path, out.Bytes(), 0o644)
}
