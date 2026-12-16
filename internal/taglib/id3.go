package taglib

import (
	"fmt"
	"strings"
)

// ID3Encoding is the ID3v2 text encoding byte.
type ID3Encoding int

const (
	ID3Latin1  ID3Encoding = 0
	ID3UTF16   ID3Encoding = 1
	ID3UTF16BE ID3Encoding = 2
	ID3UTF8    ID3Encoding = 3
)

// ID3Frame is one ID3v2 frame. Description is set for TXXX and COMM, Language (ISO 639-2, three
// letters) for COMM. Text holds the frame's values. Frames other than text, TXXX and COMM come back
// with Raw (the rendered frame) and Text as TagLib's summary; they cannot be written.
type ID3Frame struct {
	ID          string
	Description string
	Language    string
	Text        []string
	Encoding    ID3Encoding
	Raw         []byte
}

// TagMask selects tags for MPEGStrip; values match MPEG::File::TagTypes.
type TagMask int

const (
	TagID3v1 TagMask = 1
	TagID3v2 TagMask = 2
	TagAPE   TagMask = 4
)

// ID3v2Frames returns the frames of the MPEG file's ID3v2 tag (none when it has no tag).
func (f *File) ID3v2Frames() ([]ID3Frame, error) {
	var frames []ID3Frame
	err := f.do("id3v2 frames", func() error {
		if err := f.needKind("id3v2 frames", KindMPEG); err != nil {
			return err
		}
		rs, err := f.buffer("id3v2 frames", "zt_id3v2_frames")
		if err != nil {
			return err
		}
		frames, err = decodeFrames(rs)
		return err
	})
	return frames, err
}

func decodeFrames(rs []record) ([]ID3Frame, error) {
	frames := []ID3Frame{}
	for _, r := range rs {
		if r.typ != tFrame {
			continue
		}
		fs, err := decodeTLV(r.data)
		if err != nil {
			return nil, err
		}
		var fr ID3Frame
		for _, x := range fs {
			switch x.typ {
			case tFrameID:
				fr.ID = x.text()
			case tDesc:
				fr.Description = x.text()
			case tLang:
				fr.Language = x.text()
			case tText:
				fr.Text = append(fr.Text, x.text())
			case tEncoding:
				v, err := x.int()
				if err != nil {
					return nil, err
				}
				fr.Encoding = ID3Encoding(v)
			case tRaw:
				fr.Raw = x.bytes()
			}
		}
		frames = append(frames, fr)
	}
	return frames, nil
}

// ID3v2ReplaceFrames replaces every ID3v2 frame on the next Save. Frames are written as UTF-8 and
// the tag as ID3v2.4 whatever Encoding says. Only text frames, TXXX and COMM can be written.
// Text is sanitised; a frame left without text is dropped. Nothing changes when any frame
// is invalid.
func (f *File) ID3v2ReplaceFrames(frames []ID3Frame) error {
	return f.ID3v2UpdateFrames(frames, nil)
}

// ID3v2UpdateFrames is ID3v2ReplaceFrames, except that the existing frames at the positions in keep
// (indexes into ID3v2Frames' result, read through this handle) stay exactly as TagLib holds them,
// raw frames such as APIC included; frames is added after them. Read and update through one
// handle, so the positions still name the same frames.
func (f *File) ID3v2UpdateFrames(frames []ID3Frame, keep []int) error {
	return f.do("id3v2 replace frames", func() error {
		if err := f.needKind("id3v2 replace frames", KindMPEG); err != nil {
			return err
		}
		w, err := encodeFrames(frames)
		if err != nil {
			return fmt.Errorf("taglib id3v2 replace frames %q: %w", f.path, err)
		}
		for _, i := range keep {
			if i < 0 {
				return fmt.Errorf("taglib id3v2 replace frames %q: %w: kept frame index %d", f.path, ErrInvalidValue, i)
			}
			w.int(tKeep, int64(i))
		}
		return f.payload("id3v2 replace frames", "zt_id3v2_replace_frames", w)
	})
}

func encodeFrames(frames []ID3Frame) (*tlvWriter, error) {
	var w tlvWriter
	seen := map[string]bool{}
	for _, fr := range frames {
		if !validFrameID(fr.ID) {
			return nil, fmt.Errorf("%w: frame id %q", ErrInvalidValue, fr.ID)
		}
		if fr.Raw != nil {
			return nil, fmt.Errorf("%w: raw frame %s cannot be written", ErrUnsupported, fr.ID)
		}
		desc := sanitize(fr.Description)
		lang := strings.ToLower(fr.Language)
		key := fr.ID
		switch {
		case fr.ID == "TXXX":
			key += "\x00" + strings.ToUpper(desc) // TXXX descriptions must be unique (ID3v2.4 §4.2.6)
		case fr.ID == "COMM":
			if len(lang) != 3 || strings.Trim(lang, "abcdefghijklmnopqrstuvwxyz") != "" {
				return nil, fmt.Errorf("%w: COMM language %q", ErrInvalidValue, fr.Language)
			}
			key += "\x00" + lang + "\x00" + desc
		case fr.ID[0] == 'T':
			if desc != "" || lang != "" {
				return nil, fmt.Errorf("%w: frame %s takes no description or language", ErrInvalidValue, fr.ID)
			}
		default:
			return nil, fmt.Errorf("%w: frame %s cannot be written", ErrUnsupported, fr.ID)
		}
		if seen[key] {
			return nil, fmt.Errorf("%w: duplicate frame %s %q", ErrInvalidValue, fr.ID, desc)
		}
		seen[key] = true
		text := sanitizeAll(fr.Text)
		if len(text) == 0 {
			continue
		}
		var x tlvWriter
		x.text(tFrameID, fr.ID)
		if fr.ID == "TXXX" || fr.ID == "COMM" {
			x.text(tDesc, desc)
		}
		if fr.ID == "COMM" {
			x.text(tLang, lang)
		}
		for _, t := range text {
			x.text(tText, t)
		}
		w.nested(tFrame, &x)
	}
	return &w, nil
}

func validFrameID(id string) bool {
	if len(id) != 4 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		if (c < 'A' || c > 'Z') && (c < '0' || c > '9') {
			return false
		}
	}
	return true
}

// MPEGStrip removes the selected tags on the next Save: ID3v1, APE and ID3v2 on MPEG files, ID3v1
// and ID3v2 on FLAC files (ID3 tags on a FLAC file are non-standard; APE is a no-op there).
func (f *File) MPEGStrip(tags TagMask) error {
	return f.do("strip", func() error {
		if f.kind != KindMPEG && f.kind != KindFLAC {
			return fmt.Errorf("taglib strip %q: %w: %s file", f.path, ErrWrongKind, f.kind)
		}
		return f.status("strip", "zt_mpeg_strip", wasmInt(tags))
	})
}
