package isobmff

import (
	"fmt"
	"strings"
)

// ReasonCode names one preflight trigger.
type ReasonCode string

// Preflight triggers. Each means TagLib must not edit the file in place; it is normalised first (recipe R-N).
const (
	ReasonFragmented        ReasonCode = "fragmented"         // moof/mfra present
	ReasonMdtaMetadata      ReasonCode = "mdta_metadata"      // moov meta with an mdta handler or a keys table
	ReasonMultipleAudio     ReasonCode = "multiple_audio"     // more than one soun track
	ReasonVideoTrack        ReasonCode = "video_track"        // a vide track, e.g. an MJPEG cover
	ReasonOrphanText        ReasonCode = "orphan_text_track"  // a text/sbtl track no tref/chap points at
	ReasonBrokenChapterRef  ReasonCode = "broken_chapter_ref" // tref/chap to a missing or non-text track
	ReasonChaptersInAudio   ReasonCode = "chapters_in_audio"  // chapter samples inside the audio mdat with moov before it
	ReasonStcoOverflow      ReasonCode = "stco_overflow"      // moov at head, 32-bit stco, offsets near 2^32
	ReasonQuickTimeMeta     ReasonCode = "quicktime_meta"     // qt brand with QuickTime-style metadata
	ReasonMdatToEOF         ReasonCode = "mdat_to_eof"        // mdat size field 0
	ReasonNoFtyp            ReasonCode = "no_ftyp"            // no ftyp box
	ReasonNoAudio           ReasonCode = "no_audio"           // no soun track at all
	ReasonInvalidProperties ReasonCode = "invalid_properties" // zero timescale, duration or sample rate
	ReasonStructure         ReasonCode = "structure"          // the walk found structural errors
)

// Reason is one preflight finding with a human-readable detail.
type Reason struct {
	Code   ReasonCode
	Detail string
}

func (r Reason) String() string {
	return fmt.Sprintf("%s: %s", r.Code, r.Detail)
}

// DefaultGrowth is how many bytes a zentag tag write may add in front of the audio when moov is at the head:
// a cover of up to 3 MiB, the other ilst items, the chapter track tables and the Nero list.
const DefaultGrowth = 8 << 20

// Preflight returns the normalisation triggers for f, assuming DefaultGrowth. An empty result means
// TagLib may edit the file in place.
func (f *File) Preflight() []Reason { return f.PreflightGrowth(DefaultGrowth) }

// PreflightGrowth is Preflight with an explicit estimate of the moov growth, for the stco overflow check.
func (f *File) PreflightGrowth(growth int64) []Reason {
	var out []Reason
	add := func(c ReasonCode, format string, args ...any) {
		out = append(out, Reason{Code: c, Detail: fmt.Sprintf(format, args...)})
	}

	if len(f.Errors) > 0 {
		add(ReasonStructure, "%d structural error(s), first: %s", len(f.Errors), f.Errors[0])
	}
	if f.Fragmented() {
		var parts []string
		if f.HasMoof {
			parts = append(parts, "moof")
		}
		if f.HasMfra {
			parts = append(parts, "mfra")
		}
		add(ReasonFragmented, "%s present", strings.Join(parts, "+"))
	}
	for _, m := range f.Metas {
		if strings.HasPrefix(m.Box.Path, "/moov/") && (m.Handler == "mdta" || m.HasKeys) {
			add(ReasonMdtaMetadata, "%s handler %q, keys %v", m.Box.Path, m.Handler, m.HasKeys)
		}
	}
	f.preflightTracks(add)
	f.preflightChapters(add)
	if g, ok := f.stcoOverflow(growth); ok {
		add(ReasonStcoOverflow, "moov before the audio with 32-bit stco; last chunk offset %d + growth %d >= 2^32", g, growth)
	}
	if f.Ftyp != nil && f.Ftyp.Major == "qt  " {
		if why := f.quickTimeMeta(); why != "" {
			add(ReasonQuickTimeMeta, "brand qt with %s", why)
		}
	}
	for _, m := range f.Mdats {
		if m.SizeField == 0 {
			add(ReasonMdatToEOF, "mdat at %d has size field 0 (extends to EOF)", m.Offset)
		}
	}
	hasFtyp := false
	for _, b := range f.Top {
		if b.Type == "ftyp" {
			hasFtyp = true
		}
	}
	if !hasFtyp {
		add(ReasonNoFtyp, "no top-level ftyp")
	}
	return out
}

func (f *File) preflightTracks(add func(ReasonCode, string, ...any)) {
	var audio, video int
	for _, t := range f.Tracks {
		switch t.Handler {
		case "soun":
			audio++
		case "vide":
			video++
		}
	}
	if audio == 0 {
		add(ReasonNoAudio, "no soun track")
	}
	if audio > 1 {
		add(ReasonMultipleAudio, "%d soun tracks", audio)
	}
	if video > 0 {
		add(ReasonVideoTrack, "%d vide track(s)", video)
	}
	if i := f.FirstAudio(); i >= 0 {
		t := f.Tracks[i]
		switch {
		case t.Mdhd == nil || t.Mdhd.Timescale == 0:
			add(ReasonInvalidProperties, "first soun track has no media timescale")
		case t.Mdhd.Duration == 0 && !f.Fragmented():
			add(ReasonInvalidProperties, "first soun track has zero duration")
		case t.SampleRate == 0 && strings.HasPrefix(t.SampleEntry, "mp4a"):
			add(ReasonInvalidProperties, "first soun track has sample rate 0")
		}
	}
}

func (f *File) preflightChapters(add func(ReasonCode, string, ...any)) {
	referenced := map[uint32]bool{}
	for _, t := range f.Tracks {
		for _, id := range t.ChapterIDs() {
			referenced[id] = true
			target := f.TrackByID(id)
			switch {
			case id == 0 || target == nil:
				add(ReasonBrokenChapterRef, "track %d tref/chap points at missing track %d", t.TrackID(), id)
			case !target.IsText():
				add(ReasonBrokenChapterRef, "track %d tref/chap points at %q track %d", t.TrackID(), target.Handler, id)
			}
		}
	}
	moov := f.Moov()
	for _, t := range f.Tracks {
		if !t.IsText() {
			continue
		}
		if !referenced[t.TrackID()] {
			add(ReasonOrphanText, "%s track %d is not referenced by any tref/chap", t.Handler, t.TrackID())
			continue
		}
		if moov == nil {
			continue
		}
		for _, m := range f.Mdats {
			if m.Offset < moov.Offset || !f.holdsAudio(m) || !holdsTrack(t, m) {
				continue
			}
			add(ReasonChaptersInAudio, "chapter track %d has samples inside the audio mdat at %d, after the moov", t.TrackID(), m.Offset)
			break
		}
	}
}

// holdsAudio reports whether any chunk of a soun track lies in m.
func (f *File) holdsAudio(m *Box) bool {
	for _, t := range f.Tracks {
		if t.IsAudio() && holdsTrack(t, m) {
			return true
		}
	}
	return false
}

func holdsTrack(t *Track, m *Box) bool {
	for _, c := range t.Chunks {
		if c.Offset >= m.PayloadOffset() && c.Offset < m.End() {
			return true
		}
	}
	return false
}

// stcoOverflow reports the largest 32-bit chunk offset located after the moov when offset + growth would no
// longer fit in 32 bits.
func (f *File) stcoOverflow(growth int64) (int64, bool) {
	moov := f.Moov()
	if moov == nil {
		return 0, false
	}
	var last int64 = -1
	for _, t := range f.Tracks {
		if t.ChunkTable != "stco" {
			continue
		}
		for _, o := range t.ChunkOffsets {
			if int64(o) > moov.Offset && int64(o) > last {
				last = int64(o)
			}
		}
	}
	if last < 0 || last+growth < 1<<32 {
		return last, false
	}
	return last, true
}

// quickTimeMeta explains why a qt-branded file's metadata would stay invisible after a TagLib write: a meta
// without the full-box header, or QuickTime user-data text atoms (moov/udta/©xxx) that readers prefer.
func (f *File) quickTimeMeta() string {
	for _, m := range f.Metas {
		if strings.HasPrefix(m.Box.Path, "/moov/") && !m.Box.FullBox {
			return m.Box.Path + " without the full-box header"
		}
	}
	for _, b := range f.Top {
		if b.Type != "moov" {
			continue
		}
		for _, u := range b.Children {
			if u.Type != "udta" {
				continue
			}
			for _, c := range u.Children {
				if len(c.Type) == 4 && c.Type[0] == 0xA9 {
					return "QuickTime user-data atom " + c.Path
				}
			}
		}
	}
	return ""
}
