package verify

import (
	"bytes"
	"context"
	"crypto/sha256"
	"fmt"
	"io"
	"os"
	"reflect"
	"strconv"
	"time"

	"github.com/znth-cx/zentag/core/isobmff"
	"github.com/znth-cx/zentag/core/tagwrite"
	"github.com/znth-cx/zentag/internal/taglib"
)

// M4BExpect is what one output M4B must contain.
type M4BExpect struct {
	// Sources are the inputs whose first soun track's samples, concatenated, must equal the output's (one file,
	// or the parts of a merge). Empty skips step 2.
	Sources []string
	// Items are the ilst items zentag wrote (tagwrite.M4BMerge.Written): they read back with exactly these values.
	Items []taglib.MP4Item
	// Kept are the existing items the merge left alone, as MP4Items read them from the input: they read back
	// identical. Nothing outside Items and Kept may appear.
	Kept []taglib.MP4Item
	// Language is the expected mdhd code of the first soun track; "" skips the check.
	Language string
	// Chapters is the chapter plan written; empty QT means "no chapters".
	Chapters tagwrite.ChapterPlan
	// Visible is the step 4 expectation (tagwrite.Visible).
	Visible map[string]string
}

// chapterTolerance is how far a chapter start may read back from the value written.
const chapterTolerance = time.Millisecond

// M4B verifies one written M4B.
func M4B(ctx context.Context, out string, exp M4BExpect, opts Options) []Problem {
	c := &collector{path: out}
	if len(exp.Sources) > 0 {
		c.source = exp.Sources[0]
	}
	f, err := isobmff.Walk(out)
	if err != nil {
		c.errf(StepStructure, "unreadable", "%v", err)
		return c.ps
	}
	c.m4bStructure(f, exp)
	if len(exp.Sources) > 0 {
		c.m4bAudio(f, exp.Sources)
	}
	c.m4bReadBack(exp)
	want := exp.Visible
	if len(exp.Chapters.QT) > 0 {
		want = cloneMap(want)
		want["chapters"] = strconv.Itoa(len(exp.Chapters.QT))
	}
	c.visibility(ctx, want)
	c.deep(ctx, opts)
	return c.ps
}

func cloneMap(m map[string]string) map[string]string {
	out := make(map[string]string, len(m)+1)
	for k, v := range m {
		out[k] = v
	}
	return out
}

// m4bStructure is step 1: the isobmff integrity checks plus the expectations (one QT chapter text track
// referenced by the audio, chpl count, mdhd language, one soun track, no video, no mdta, not fragmented).
func (c *collector) m4bStructure(f *isobmff.File, exp M4BExpect) {
	for _, p := range f.Integrity() {
		c.errf(StepStructure, "structure."+string(p.Code), "%s", p.Detail)
	}
	if f.Fragmented() {
		c.errf(StepStructure, "fragmented", "output has movie fragments")
	}
	for _, m := range f.Metas {
		if m.Handler == "mdta" || m.HasKeys {
			c.errf(StepStructure, "mdta", "%s is an mdta/keys meta", m.Box.Path)
		}
	}
	var soun, vide, text []*isobmff.Track
	for _, t := range f.Tracks {
		switch {
		case t.IsAudio():
			soun = append(soun, t)
		case t.Handler == "vide":
			vide = append(vide, t)
		case t.IsText():
			text = append(text, t)
		}
	}
	if len(soun) != 1 {
		c.errf(StepStructure, "soun_tracks", "%d soun tracks, want 1", len(soun))
	}
	if len(vide) > 0 {
		c.errf(StepStructure, "video_track", "%d vide track(s)", len(vide))
	}
	chTracks := f.ChapterTracks()
	n := len(exp.Chapters.QT)
	switch {
	case n > 0 && len(chTracks) != 1:
		c.errf(StepStructure, "chapter_track", "%d QT chapter text tracks, want exactly 1", len(chTracks))
	case n == 0 && len(chTracks) > 0:
		c.errf(StepStructure, "chapter_track", "%d QT chapter text track(s), but no chapters were written", len(chTracks))
	}
	if len(text) > len(chTracks) {
		c.errf(StepStructure, "orphan_text_track", "%d text track(s) not referenced by tref/chap", len(text)-len(chTracks))
	}
	if n > 0 && len(chTracks) == 1 && len(soun) == 1 {
		ids := soun[0].ChapterIDs()
		if len(ids) != 1 || ids[0] != chTracks[0].TrackID() {
			c.errf(StepStructure, "tref_chap", "audio tref/chap = %v, want [%d]", ids, chTracks[0].TrackID())
		}
		if got := len(chTracks[0].Chapters); got != n {
			c.errf(StepStructure, "chapter_count", "QT chapter track has %d samples, want %d", got, n)
		}
	}
	wantNero := len(exp.Chapters.Nero)
	gotNero := 0
	for _, ch := range f.Chpl {
		gotNero += ch.Count
	}
	if len(f.Chpl) > 1 || gotNero != wantNero {
		c.errf(StepStructure, "chpl_count", "%d chpl box(es) with %d chapter(s), want %d", len(f.Chpl), gotNero, wantNero)
	}
	if exp.Language != "" && len(soun) > 0 && soun[0].Language() != exp.Language {
		c.errf(StepStructure, "mdhd_language", "first soun track mdhd language %q, want %q", soun[0].Language(), exp.Language)
	}
	wantCover := false
	for _, it := range exp.Items {
		if it.Key == "covr" {
			wantCover = true
		}
	}
	if got := len(f.ItemsNamed("covr")); wantCover && got != 1 || !wantCover && got != 0 {
		c.errf(StepStructure, "cover_count", "%d covr item(s), want %d", got, map[bool]int{false: 0, true: 1}[wantCover])
	}
}

// m4bAudio is step 2: the first soun track's sample bytes, streamed in decode order through stsz/stsc/stco (and
// fragments), equal the sources' concatenated, whatever chunk offsets a remux or TagLib moved.
func (c *collector) m4bAudio(out *isobmff.File, sources []string) {
	want, wantN, err := SampleDigest(sources...)
	if err != nil {
		c.errf(StepAudio, "source_unreadable", "%v", err)
		return
	}
	got, gotN, err := SampleDigest(out.Path)
	if err != nil {
		c.errf(StepAudio, "unreadable", "%v", err)
		return
	}
	if gotN != wantN {
		c.errf(StepAudio, "sample_count", "%d audio samples, sources have %d", gotN, wantN)
	}
	if got != want {
		c.errf(StepAudio, "audio_changed", "audio sample bytes differ from the source (sha256 %x vs %x)", got[:6], want[:6])
	}
}

// SampleDigest returns the SHA-256 of the first soun track's samples of every path, concatenated in order, and
// the total sample count. For one path it equals isobmff.AudioSampleDigest.
func SampleDigest(paths ...string) ([32]byte, int64, error) {
	h := sha256.New()
	var total int64
	buf := make([]byte, 1<<20)
	for _, p := range paths {
		f, err := isobmff.Walk(p)
		if err != nil {
			return [32]byte{}, 0, err
		}
		i := f.FirstAudio()
		if i < 0 {
			return [32]byte{}, 0, fmt.Errorf("verify: %s has no audio track", p)
		}
		t := f.Tracks[i]
		if t.HasChunks && t.Covered != int64(t.SampleCount) {
			return [32]byte{}, 0, fmt.Errorf("verify: %s: chunk table covers %d of %d samples", p, t.Covered, t.SampleCount)
		}
		fh, err := os.Open(p)
		if err != nil {
			return [32]byte{}, 0, fmt.Errorf("verify: open %s: %w", p, err)
		}
		copyRange := func(off, n int64) error {
			if off < 0 || n < 0 || off+n > f.Size {
				return fmt.Errorf("verify: %s: sample data [%d, %d) outside the file", p, off, off+n)
			}
			_, err := io.CopyBuffer(h, io.NewSectionReader(fh, off, n), buf)
			return err
		}
		for _, ch := range t.Chunks {
			if err = copyRange(ch.Offset, ch.Size); err != nil {
				break
			}
		}
		if t.HasChunks {
			total += int64(t.SampleCount)
		}
		for _, r := range t.Runs {
			if err == nil {
				err = copyRange(r.Offset, r.Bytes)
			}
			total += r.Count
		}
		fh.Close()
		if err != nil {
			return [32]byte{}, 0, fmt.Errorf("verify: read samples of %s: %w", p, err)
		}
	}
	var sum [32]byte
	copy(sum[:], h.Sum(nil))
	return sum, total, nil
}

// m4bReadBack is step 3: a fresh read-only TagLib module returns exactly the items, chapters and language written.
func (c *collector) m4bReadBack(exp M4BExpect) {
	f, err := openTagLib(c.path, taglib.OpenOptions{ReadOnly: true})
	if err != nil {
		c.errf(StepReadBack, "unreadable", "TagLib cannot open the output: %v", err)
		return
	}
	defer f.Close()
	got, err := f.MP4Items()
	if err != nil {
		c.errf(StepReadBack, "items_unreadable", "%v", err)
	} else {
		c.compareItems(exp.Items, exp.Kept, got)
	}
	c.compareChapters(f, taglib.ChapterQT, exp.Chapters.QT)
	c.compareChapters(f, taglib.ChapterNero, exp.Chapters.Nero)
	if exp.Language != "" {
		if l, err := f.MP4MediaLanguage(); err != nil || l != exp.Language {
			c.errf(StepReadBack, "language_mismatch", "mdhd language reads back %q (err %v), want %q", l, err, exp.Language)
		}
	}
}

func (c *collector) compareItems(want, kept, got []taglib.MP4Item) {
	byKey := map[string]taglib.MP4Item{}
	for _, it := range got {
		if _, dup := byKey[it.Key]; dup {
			c.errf(StepReadBack, "item_duplicate", "item %q appears twice", it.Key)
		}
		byKey[it.Key] = it
	}
	for _, w := range want {
		g, ok := byKey[w.Key]
		if !ok {
			c.errf(StepReadBack, "item_missing", "item %q was written but does not read back", w.Key)
			continue
		}
		delete(byKey, w.Key)
		switch {
		case g.Unparsed:
			c.errf(StepReadBack, "item_unparsed", "item %q reads back unparsed", w.Key)
		case w.Type == taglib.MP4TypeCover:
			if len(g.Covers) != len(w.Covers) {
				c.errf(StepReadBack, "cover_mismatch", "covr has %d image(s), want %d", len(g.Covers), len(w.Covers))
				break
			}
			for i := range w.Covers {
				if g.Covers[i].Format != w.Covers[i].Format || !bytes.Equal(g.Covers[i].Data, w.Covers[i].Data) {
					c.errf(StepReadBack, "cover_mismatch", "covr image %d: type %d, %d bytes; want type %d, %d bytes",
						i+1, g.Covers[i].Format, len(g.Covers[i].Data), w.Covers[i].Format, len(w.Covers[i].Data))
				}
			}
		case !equalStrings(g.Values, w.Values):
			c.errf(StepReadBack, "item_mismatch", "item %q reads back %q, want %q", w.Key, g.Values, w.Values)
		}
	}
	for _, k := range kept {
		g, ok := byKey[k.Key]
		if !ok {
			c.errf(StepReadBack, "item_kept_missing", "existing item %q was kept but does not read back", k.Key)
			continue
		}
		delete(byKey, k.Key)
		if !reflect.DeepEqual(g, k) {
			c.errf(StepReadBack, "item_kept_changed", "existing item %q was kept but reads back changed (%s)", k.Key, itemSummary(g))
		}
	}
	for k := range byKey {
		c.errf(StepReadBack, "item_unexpected", "item %q is neither written nor a kept input item", k)
	}
}

// itemSummary describes an item for a problem message without dumping covers or atoms.
func itemSummary(it taglib.MP4Item) string {
	if it.Unparsed {
		return fmt.Sprintf("unparsed, %d bytes", len(it.Raw))
	}
	return fmt.Sprintf("type %d, data type %d, values %q, %d binary, %d covers", it.Type, it.DataType, it.Values, len(it.Data), len(it.Covers))
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func (c *collector) compareChapters(f *taglib.File, kind taglib.ChapterKind, want []taglib.Chapter) {
	got, err := f.MP4Chapters(kind)
	if err != nil {
		c.errf(StepReadBack, "chapters_unreadable", "%s chapters: %v", kind, err)
		return
	}
	if len(got) != len(want) {
		c.errf(StepReadBack, "chapter_mismatch", "%d %s chapters read back, want %d", len(got), kind, len(want))
		return
	}
	for i := range want {
		d := got[i].Start - want[i].Start
		if got[i].Title != want[i].Title || d > chapterTolerance || d < -chapterTolerance {
			c.errf(StepReadBack, "chapter_mismatch", "%s chapter %d reads back %q at %v, want %q at %v",
				kind, i+1, got[i].Title, got[i].Start, want[i].Title, want[i].Start)
		}
	}
}
