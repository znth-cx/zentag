package tagwrite

import (
	"bytes"
	"context"
	"fmt"
	"image"
	"slices"
	"strings"
	"time"

	"github.com/znth-cx/zentag/core/cover"
	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/internal/taglib"
)

// M4BItems builds zentag's ilst items for an M4B (M4BTable; MergeM4B adds the kept ones): text items in table order, disk for a
// "Disc N.m4b" file, ZENTAG, the extra tags, and covr when coverData is non-empty (see PrepareCover).
func M4BItems(in Input, coverData []byte, coverFormat taglib.CoverFormat) ([]taglib.MP4Item, error) {
	vals := Values(M4B, in)
	var items []taglib.MP4Item
	for _, r := range M4BTable {
		v := vals[r.Field]
		if v == "" {
			continue
		}
		if r.Location == "disk" {
			n, total := splitPair(v)
			items = append(items, taglib.MP4Item{Key: "disk", Type: taglib.MP4TypeIntPair, Values: []string{n, total}})
			continue
		}
		items = append(items, taglib.MP4Item{Key: r.Location, Type: taglib.MP4TypeText, Values: []string{v}})
	}
	extra, err := ParseExtra(M4B, in.Extra)
	if err != nil {
		return nil, err
	}
	for _, kv := range extra {
		items = append(items, taglib.MP4Item{Key: kv.Key, Type: taglib.MP4TypeText, Values: []string{kv.Value}})
	}
	if len(coverData) > 0 {
		items = append(items, taglib.MP4Item{Key: "covr", Type: taglib.MP4TypeCover,
			Covers: []taglib.MP4Cover{{Format: coverFormat, Data: coverData}}})
	}
	return items, nil
}

// MP3Frames builds zentag's ID3v2.4 frames for one MP3 track (MP3Table; MergeMP3 adds the kept ones): no APIC (the loose
// cover.jpg is the RULES location), COMM in the TLAN language with an empty description.
func MP3Frames(in Input) ([]taglib.ID3Frame, error) {
	vals := Values(MP3, in)
	var frames []taglib.ID3Frame
	for _, r := range MP3Table {
		v := vals[r.Field]
		if v == "" {
			continue
		}
		frames = append(frames, mp3Frame(r.Location, v, vals[metadata.FieldLanguage]))
	}
	extra, err := ParseExtra(MP3, in.Extra)
	if err != nil {
		return nil, err
	}
	for _, kv := range extra {
		frames = append(frames, mp3Frame(kv.Key, kv.Value, ""))
	}
	return frames, nil
}

// commLanguage is COMM's language when the book has none: ISO 639-2 "und" (ID3v2.4 §4.10 needs three letters).
const commLanguage = "und"

func mp3Frame(loc, v, language string) taglib.ID3Frame {
	if d, ok := strings.CutPrefix(loc, "TXXX:"); ok {
		return taglib.ID3Frame{ID: "TXXX", Description: d, Text: []string{v}, Encoding: taglib.ID3UTF8}
	}
	if loc == "COMM" {
		if language == "" {
			language = commLanguage
		}
		return taglib.ID3Frame{ID: "COMM", Language: language, Text: []string{v}, Encoding: taglib.ID3UTF8}
	}
	return taglib.ID3Frame{ID: loc, Text: []string{v}, Encoding: taglib.ID3UTF8}
}

// FLACFields builds zentag's Vorbis comment fields for one FLAC track (FLACTable; MergeFLAC adds the kept ones).
func FLACFields(in Input) (map[string][]string, error) {
	vals := Values(FLAC, in)
	out := map[string][]string{}
	for _, r := range FLACTable {
		v := vals[r.Field]
		if r.Field == FieldTrack || r.Field == FieldDisc {
			v = pairValue(r.Location, v)
		}
		if v != "" {
			out[r.Location] = []string{v}
		}
	}
	extra, err := ParseExtra(FLAC, in.Extra)
	if err != nil {
		return nil, err
	}
	for _, kv := range extra {
		out[strings.ToUpper(kv.Key)] = []string{kv.Value}
	}
	return out, nil
}

// MediaLanguage is the M4B mdhd code (ISO 639-2/T), "" when the book has no valid language.
func MediaLanguage(m *metadata.Metadata) string { return languageValue(M4B, m.Language) }

// maxNero and maxNeroTitle are chpl's u8 count and title-length limits.
const (
	maxNero      = 255
	maxNeroTitle = 255
)

// ChapterPlan is what the M4B engine writes for one track's chapters.
type ChapterPlan struct {
	QT   []taglib.Chapter // always written when the track has chapters
	Nero []taglib.Chapter // nil when there are more than 255 chapters (QT only)
	Note string           // why Nero was skipped, "" otherwise
}

// Chapters validates and normalises a track's chapters: the first starts at 0, starts strictly increase
// at millisecond precision and stay below duration (when known), titles are cleaned and an empty one becomes
// "Chapter N"; Nero titles are cut to 255 bytes on a code-point boundary. It returns the same values
// internal/taglib stores, so core/verify can compare the read-back exactly.
func Chapters(chs []metadata.Chapter, duration time.Duration) (ChapterPlan, error) {
	var p ChapterPlan
	prev := int64(-1)
	for i, c := range chs {
		ms := c.Start.Milliseconds()
		switch {
		case i == 0 && ms != 0:
			return ChapterPlan{}, fmt.Errorf("tagwrite: chapter 1 starts at %v, not 0", c.Start)
		case ms <= prev:
			return ChapterPlan{}, fmt.Errorf("tagwrite: chapter %d starts at %v, not after chapter %d", i+1, c.Start, i)
		case duration > 0 && c.Start >= duration:
			return ChapterPlan{}, fmt.Errorf("tagwrite: chapter %d starts at %v, past the %v duration", i+1, c.Start, duration)
		}
		prev = ms
		p.QT = append(p.QT, taglib.Chapter{Title: ChapterTitle(c.Title, i), Start: time.Duration(ms) * time.Millisecond})
	}
	if len(p.QT) == 0 {
		return p, nil
	}
	if len(p.QT) > maxNero {
		p.Note = fmt.Sprintf("%d chapters: Nero chpl holds at most %d, so only QuickTime chapters are written", len(p.QT), maxNero)
		return p, nil
	}
	for _, c := range p.QT {
		p.Nero = append(p.Nero, taglib.Chapter{Title: truncateUTF8(c.Title, maxNeroTitle), Start: c.Start})
	}
	return p, nil
}

// ChapterTitle is the title rule for chapter i (0-based): cleaned, whitespace runs collapsed, "Chapter N" if empty.
func ChapterTitle(title string, i int) string {
	t := strings.Join(strings.Fields(Clean(title)), " ")
	if t == "" {
		t = fmt.Sprintf("Chapter %d", i+1)
	}
	return t
}

// FFChapters converts a chapter plan into FFMETADATA marks for the R-C fallback: each chapter ends where the next
// starts, the last at duration (or one millisecond past its start when the duration is unknown).
func FFChapters(qt []taglib.Chapter, duration time.Duration) []metadata.Chapter {
	out := make([]metadata.Chapter, len(qt))
	for i, c := range qt {
		end := duration
		if i+1 < len(qt) {
			end = qt[i+1].Start
		}
		if end <= c.Start {
			end = c.Start + time.Millisecond
		}
		out[i] = metadata.Chapter{Title: c.Title, Start: c.Start, End: end}
	}
	return out
}

// truncateUTF8 cuts s to at most n bytes without splitting a code point.
func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}

// PrepareCover returns the image zentag embeds or writes: at most 3 MiB, never upscaled. For an
// M4B a decodable JPEG or PNG within the cap is kept as is (covr type 13/14); anything else, and every loose
// cover.jpg or MP3/FLAC picture, becomes a JPEG (quality 92, then downscaled).
func PrepareCover(ctx context.Context, img []byte, f Format) ([]byte, taglib.CoverFormat, error) {
	if len(img) == 0 {
		return nil, taglib.CoverUnknown, nil
	}
	if f == M4B && cover.IsPNG(img) && len(img) <= cover.ProduceMaxBytes {
		if _, _, err := image.DecodeConfig(bytes.NewReader(img)); err == nil {
			return img, taglib.CoverPNG, nil
		}
	}
	jpg, err := cover.ToJPEG(ctx, img)
	if err != nil {
		return nil, taglib.CoverUnknown, fmt.Errorf("tagwrite: cover: %w", err)
	}
	return jpg, taglib.CoverJPEG, nil
}

// Visible lists the RULES-required fields written for one track that MediaInfo must show (verify step 4), keyed
// by metadata.Field* with the exact value written. "cover" is "Yes" when an M4B embeds one.
func Visible(f Format, in Input, embeddedCover bool) map[string]string {
	vals := Values(f, in)
	out := map[string]string{}
	rows := slices.Clone(Table(f))
	if f == M4B {
		rows = append(rows, M4BSpecial...)
	}
	for _, r := range rows {
		if r.Required == Optional || r.Required == Always || r.Field == "chapters" {
			continue
		}
		if r.Field == metadata.FieldCover {
			if embeddedCover {
				out[metadata.FieldCover] = "Yes"
			}
			continue
		}
		if v := vals[r.Field]; v != "" {
			out[r.Field] = v
		}
	}
	return out
}
