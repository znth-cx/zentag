package ruleset

import (
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/znth-cx/zentag/core/metadata"
)

const (
	// chapterEndTolerance allows a chapter end slightly past the measured duration (container vs stream duration rounding).
	chapterEndTolerance = time.Second
	// qtNeroTolerance is the start-time difference accepted between QT and Nero lists (Nero uses 100 ns units, QT the text track timescale).
	qtNeroTolerance = time.Second
	// audnexusStartTolerance is how far a chapter start may differ from audnexus before audnexus_chapters warns.
	audnexusStartTolerance = 2 * time.Second
	// maxChapterProblemsPerTrack caps chapters_invalid findings per track so one broken list does not flood the report.
	maxChapterProblemsPerTrack = 5
)

// CheckChapters checks RULES.md §9: M4B tracks should have chapters. Warn only: chapters are required iff the retail source had them,
// which is unknowable from the file; when audnexus has chapters the hint says so. MP3/FLAC chapters are file names, not checked here.
func CheckChapters(meta *metadata.Metadata) []Violation {
	var violations []Violation
	axCount := audnexusChapterCount(meta)
	for _, tr := range meta.Tracks {
		if tr.Container != "M4B" || len(tr.Chapters) > 0 {
			continue
		}
		v := newViolation(RuleChapters, SeverityWarn, fmt.Sprintf("track %q has no chapters", tr.Path))
		if axCount > 0 {
			v = v.withHint(fmt.Sprintf("audnexus has %d chapters for this ASIN; zentag transform can offer them", axCount))
		} else {
			v = v.withHint("RULES §9: chapters are required if the retail source had them")
		}
		violations = append(violations, v)
	}
	return violations
}

// CheckChaptersQT checks RULES §9 "Chapters in M4B must be in the QuickTime format": an M4B whose only chapters are Nero (chpl) is trumpable.
// Needs Track.ChapterKinds (or ChapterSource) from a reader that tells the kinds apart; otherwise silent.
func CheckChaptersQT(meta *metadata.Metadata) []Violation {
	var violations []Violation
	for _, tr := range meta.Tracks {
		if tr.Container != "M4B" {
			continue
		}
		kinds := tr.ChapterKinds
		if kinds == nil && tr.ChapterSource != "" && len(tr.Chapters) > 0 {
			kinds = []metadata.ChapterSource{tr.ChapterSource}
		}
		if slices.Contains(kinds, metadata.ChapterSourceNero) && !slices.Contains(kinds, metadata.ChapterSourceQT) {
			violations = append(violations, newViolation(RuleChaptersQTMissing, SeverityTrumpable, fmt.Sprintf("track %q has Nero chapters only, QuickTime chapters are required", tr.Path)).
				withHint("zentag transform writes QuickTime chapters (and Nero for compatibility)"))
		}
	}
	return violations
}

// CheckChaptersInvalid checks RULES §9 "no defects" for every track's chapter list: titles, ordering, lengths, duration bounds, and QT vs Nero agreement.
func CheckChaptersInvalid(meta *metadata.Metadata) []Violation {
	var violations []Violation
	for _, tr := range meta.Tracks {
		dur := time.Duration(tr.DurationMs) * time.Millisecond
		problems := ChapterProblems(tr.Chapters, dur, false)
		if len(tr.NeroChapters) > 0 && len(tr.Chapters) > 0 && tr.ChapterSource != metadata.ChapterSourceNero {
			if p := compareChapterLists(tr.Chapters, tr.NeroChapters); p != "" {
				problems = append(problems, p)
			}
		}
		if len(problems) > maxChapterProblemsPerTrack {
			more := len(problems) - maxChapterProblemsPerTrack
			problems = append(problems[:maxChapterProblemsPerTrack], fmt.Sprintf("and %d more chapter problems", more))
		}
		for _, p := range problems {
			violations = append(violations, newViolation(RuleChaptersInvalid, SeverityTrumpable, fmt.Sprintf("track %q: %s", tr.Path, p)))
		}
	}
	return violations
}

// ChapterProblems lists chapter defects: empty or NUL-containing titles, starts not strictly increasing, zero-length chapters,
// chapters starting at or ending past duration (0 = unknown, bound skipped). requireZeroStart adds the write-time rule that the first chapter starts at 0.
func ChapterProblems(chapters []metadata.Chapter, duration time.Duration, requireZeroStart bool) []string {
	var problems []string
	for i, ch := range chapters {
		n := i + 1
		title := strings.TrimSpace(ch.Title)
		switch {
		case title == "":
			problems = append(problems, fmt.Sprintf("chapter %d has an empty title", n))
		case strings.ContainsRune(ch.Title, 0):
			problems = append(problems, fmt.Sprintf("chapter %d title contains a NUL character", n))
		}
		if i == 0 && requireZeroStart && ch.Start != 0 {
			problems = append(problems, fmt.Sprintf("chapter 1 starts at %s, not 0", ch.Start))
		}
		if i > 0 && ch.Start <= chapters[i-1].Start {
			problems = append(problems, fmt.Sprintf("chapter %d starts at %s, not after chapter %d (%s)", n, ch.Start, i, chapters[i-1].Start))
		}
		if ch.End > 0 && ch.End <= ch.Start {
			problems = append(problems, fmt.Sprintf("chapter %d is zero-length or ends before it starts (%s-%s)", n, ch.Start, ch.End))
		}
		if duration > 0 {
			if ch.Start >= duration {
				problems = append(problems, fmt.Sprintf("chapter %d starts at %s, at or past the audio end (%s)", n, ch.Start, duration))
			} else if ch.End > duration+chapterEndTolerance {
				problems = append(problems, fmt.Sprintf("chapter %d ends at %s, past the audio end (%s)", n, ch.End, duration))
			}
		}
	}
	return problems
}

// compareChapterLists reports a QT/Nero disagreement (count or a start beyond qtNeroTolerance); titles are not compared because Nero titles are truncated at 255 bytes.
func compareChapterLists(qt, nero []metadata.Chapter) string {
	if len(qt) != len(nero) {
		return fmt.Sprintf("QuickTime has %d chapters but Nero has %d", len(qt), len(nero))
	}
	for i := range qt {
		if d := qt[i].Start - nero[i].Start; d > qtNeroTolerance || d < -qtNeroTolerance {
			return fmt.Sprintf("chapter %d starts at %s in QuickTime but %s in Nero", i+1, qt[i].Start, nero[i].Start)
		}
	}
	return ""
}

// audnexusChapterCount prefers the full audnexus chapter list, falling back to the bare count.
func audnexusChapterCount(meta *metadata.Metadata) int {
	if meta.Audnexus != nil && len(meta.Audnexus.Chapters) > 0 {
		return len(meta.Audnexus.Chapters)
	}
	return meta.AudnexusChapterCount
}

// CheckAudnexusChapters compares audnexus's chapter count (and, for a single M4B, start times) against actual chapters/parts. Single-file MP3/FLAC skipped (no count to compare).
// Not a RULES.md rule (audnexus data can be wrong), so SeverityWarn, not a fixability category.
func CheckAudnexusChapters(meta *metadata.Metadata) []Violation {
	want := audnexusChapterCount(meta)
	if want <= 0 || len(meta.Tracks) == 0 {
		return nil
	}

	var have int
	if meta.Tracks[0].Container == "M4B" {
		for _, tr := range meta.Tracks {
			have += len(tr.Chapters)
		}
	} else if len(meta.Tracks) > 1 {
		have = len(meta.Tracks)
	} else {
		return nil
	}

	if have != want {
		return []Violation{newViolation(RuleAudnexusChapters, SeverityWarn, fmt.Sprintf("audnexus reports %d chapters, item has %d", want, have))}
	}

	if meta.Audnexus == nil || len(meta.Audnexus.Chapters) == 0 || len(meta.Tracks) != 1 || meta.Tracks[0].Container != "M4B" {
		return nil
	}
	for i, ch := range meta.Tracks[0].Chapters {
		ax := meta.Audnexus.Chapters[i]
		if d := ch.Start - ax.Start; d > audnexusStartTolerance || d < -audnexusStartTolerance {
			return []Violation{newViolation(RuleAudnexusChapters, SeverityWarn, fmt.Sprintf("chapter %d starts at %s, audnexus says %s", i+1, ch.Start, ax.Start))}
		}
	}
	return nil
}
