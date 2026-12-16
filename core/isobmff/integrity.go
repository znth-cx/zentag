package isobmff

import "fmt"

// ProblemCode names one structural check of a written M4B.
type ProblemCode string

// Integrity problems. Checks that need the expected values (language, chapter titles) are left to core/verify.
const (
	ProblemWalk            ProblemCode = "walk"             // a structural walk error
	ProblemChunkOutside    ProblemCode = "chunk_outside"    // a stco/co64 chunk not inside an mdat payload
	ProblemNoMoov          ProblemCode = "no_moov"          // zero or several top-level moov boxes
	ProblemTrackHeader     ProblemCode = "track_header"     // a trak without tkhd, mdhd or hdlr
	ProblemSampleTable     ProblemCode = "sample_table"     // stsc/stco/stts do not cover stsz's sample count
	ProblemChapterTracks   ProblemCode = "chapter_tracks"   // more than one QT chapter text track
	ProblemChapterRef      ProblemCode = "chapter_ref"      // tref/chap to a missing or non-text track, or a 0 id
	ProblemChapterDuration ProblemCode = "chapter_duration" // chapter tkhd duration > mvhd duration + 1
	ProblemChplCount       ProblemCode = "chpl_count"       // Nero count != min(QT count, 255)
	ProblemCover           ProblemCode = "cover"            // covr is not exactly one JPEG/PNG data child
)

// Problem is one integrity failure.
type Problem struct {
	Code   ProblemCode
	Detail string
}

func (p Problem) String() string { return string(p.Code) + ": " + p.Detail }

// Integrity runs the expectation-free structure checks on a written M4B. An empty result means
// the structure is sound; core/verify adds the checks that compare against what was written.
func (f *File) Integrity() []Problem {
	var out []Problem
	add := func(c ProblemCode, format string, args ...any) {
		out = append(out, Problem{Code: c, Detail: fmt.Sprintf(format, args...)})
	}
	for _, e := range f.Errors {
		if e.Msg == "chunk outside mdat" {
			add(ProblemChunkOutside, "track %d chunk [%d, %d) is not inside an mdat payload", e.Track, e.At, e.At+e.Size)
			continue
		}
		add(ProblemWalk, "%s", e)
	}
	moovs := 0
	for _, b := range f.Top {
		if b.Type == "moov" {
			moovs++
		}
	}
	if moovs != 1 {
		add(ProblemNoMoov, "%d top-level moov boxes", moovs)
	}
	for _, t := range f.Tracks {
		if t.Tkhd == nil || t.Mdhd == nil || !t.HasHandler {
			add(ProblemTrackHeader, "track %d lacks tkhd, mdhd or hdlr", t.Index)
		}
		f.checkSampleTables(t, add)
	}
	f.checkChapters(add)
	for _, it := range f.MoovItems() {
		if it.Name != "covr" {
			continue
		}
		if len(f.ItemsNamed("covr")) != 1 || len(it.Data) != 1 || (it.Data[0].Type != 13 && it.Data[0].Type != 14) {
			add(ProblemCover, "%d covr item(s); this one has %d data child(ren)%s", len(f.ItemsNamed("covr")), len(it.Data), dataTypes(it))
		}
	}
	return out
}

func dataTypes(it *Item) string {
	s := ""
	for i, d := range it.Data {
		if i == 0 {
			s = " of type "
		} else {
			s += ","
		}
		s += fmt.Sprint(d.Type)
	}
	return s
}

func (f *File) checkSampleTables(t *Track, add func(ProblemCode, string, ...any)) {
	if t.SampleCount == 0 {
		return
	}
	if !t.HasChunks {
		add(ProblemSampleTable, "track %d has %d samples but no complete stco/stsz/stsc", t.TrackID(), t.SampleCount)
		return
	}
	if t.Covered != int64(t.SampleCount) {
		add(ProblemSampleTable, "track %d: chunks cover %d of %d samples", t.TrackID(), t.Covered, t.SampleCount)
	}
	var stts int64
	for _, e := range t.Stts {
		stts += int64(e.Count)
	}
	if stts != int64(t.SampleCount) {
		add(ProblemSampleTable, "track %d: stts has %d samples, stsz %d", t.TrackID(), stts, t.SampleCount)
	}
}

func (f *File) checkChapters(add func(ProblemCode, string, ...any)) {
	for _, t := range f.Tracks {
		for _, id := range t.ChapterIDs() {
			target := f.TrackByID(id)
			if id == 0 || target == nil || !target.IsText() {
				add(ProblemChapterRef, "track %d tref/chap -> %d does not name a text track", t.TrackID(), id)
			}
		}
	}
	ch := f.ChapterTracks()
	if len(ch) > 1 {
		add(ProblemChapterTracks, "%d chapter text tracks", len(ch))
	}
	for _, t := range ch {
		if f.Mvhd != nil && t.Tkhd != nil && t.Tkhd.Duration > f.Mvhd.Duration+1 {
			add(ProblemChapterDuration, "chapter track %d tkhd duration %d > mvhd duration %d", t.TrackID(), t.Tkhd.Duration, f.Mvhd.Duration)
		}
	}
	if len(ch) == 1 {
		qt := len(ch[0].Chapters)
		for _, c := range f.Chpl {
			want := min(qt, 255)
			if c.Count != want || len(c.Chapters) != c.Count {
				add(ProblemChplCount, "%s has %d chapter(s), QT track has %d", c.Path, c.Count, qt)
			}
		}
	}
}
