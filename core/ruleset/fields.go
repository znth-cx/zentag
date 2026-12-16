package ruleset

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
)

// CheckTitle checks RULES §3 title rules: APA title case (title_case) and no subtitle in the title (title_has_subtitle, heuristic).
func CheckTitle(meta *metadata.Metadata) []Violation {
	if meta == nil || meta.Title == "" {
		return nil
	}
	var violations []Violation
	if want := naming.TitleCase(meta.Title, meta.Language); want != meta.Title {
		violations = append(violations, newViolation(RuleTitleCase, SeverityTrumpable, fmt.Sprintf("title not in APA title case, expected %q", want)).
			withField(metadata.FieldTitle).
			withHint("zentag transform suggests the title-cased form (editable)"))
	}
	violations = append(violations, checkTitleSubtitle(meta)...)
	return violations
}

// checkTitleSubtitle warns when the title ends with the known subtitle, or carries a "Title: Subtitle" tail (RULES §3/§4: no subtitle in the title).
func checkTitleSubtitle(meta *metadata.Metadata) []Violation {
	title := strings.TrimSpace(meta.Title)
	sub := strings.TrimSpace(meta.Subtitle)
	lt, ls := strings.ToLower(title), strings.ToLower(sub)
	if sub != "" && lt != ls && strings.HasSuffix(lt, ls) {
		stripped := strings.TrimRight(strings.TrimSpace(title[:len(title)-len(sub)]), ":-–— ")
		return []Violation{newViolation(RuleTitleHasSubtitle, SeverityWarn, fmt.Sprintf("title ends with the subtitle %q", sub)).
			withField(metadata.FieldTitle).
			withHint(fmt.Sprintf("use title %q and keep the subtitle in the subtitle tag", stripped))}
	}
	if i := strings.Index(title, ": "); i > 0 {
		return []Violation{newViolation(RuleTitleHasSubtitle, SeverityWarn, fmt.Sprintf("title may contain a subtitle after ':': %q", title[i+2:])).
			withField(metadata.FieldTitle).
			withHint(fmt.Sprintf("if it is the subtitle, use title %q", title[:i]))}
	}
	return nil
}

// multiplePeople matches separators that mean a name field holds several people (RULES §3: only the primary author/narrator in names).
// A ";" is not one: values are already split on unescaped ";", so a decoded ";" came from an escaped "\;" inside one name (RULES §4).
var multiplePeople = regexp.MustCompile(`(?i) & | and `)

// CheckPrimaryOnly flags a primary author/narrator value that holds several people, which would put them all in the directory name (RULES §3).
func CheckPrimaryOnly(meta *metadata.Metadata) []Violation {
	var violations []Violation
	check := func(field string, values []string) {
		if len(values) == 0 || !multiplePeople.MatchString(values[0]) {
			return
		}
		violations = append(violations, newViolation(RulePrimaryOnly, SeverityTrumpable, fmt.Sprintf("primary %s %q looks like several people", field, values[0])).
			withField(field).
			withHint("store each person as a separate value; only the first is used in names"))
	}
	check(metadata.FieldAuthor, meta.Author)
	check(metadata.FieldNarrator, meta.Narrator)
	return violations
}

// CheckYear checks RULES §3/§4: a 4-digit year (YYYY); warns when audnexus reports a different release year.
// A missing year is CheckRequiredTags's violation.
func CheckYear(meta *metadata.Metadata) []Violation {
	if meta.Year == 0 {
		return nil
	}
	if meta.Year < 1000 || meta.Year > metadata.MaxYear {
		return []Violation{newViolation(RuleYear, SeverityTrumpable, fmt.Sprintf("year %d is not a 4-digit year", meta.Year)).
			withField(metadata.FieldYear)}
	}
	if meta.Audnexus != nil && meta.Audnexus.ReleaseYear != 0 && meta.Audnexus.ReleaseYear != meta.Year {
		return []Violation{newViolation(RuleYear, SeverityWarn, fmt.Sprintf("year %d differs from audnexus release year %d", meta.Year, meta.Audnexus.ReleaseYear)).
			withField(metadata.FieldYear).
			withHint("RULES §3: use the year the audiobook was released, not the book")}
	}
	return nil
}

// CheckEdition gives RULES §3 Edition hints (warn only, judgement call): audnexus edition, GraphicAudio publisher, full-cast narration.
func CheckEdition(meta *metadata.Metadata) []Violation {
	var violations []Violation
	edition := strings.ToLower(meta.Edition)
	suggest := func(want, why string) {
		if strings.Contains(edition, strings.ToLower(want)) {
			return
		}
		violations = append(violations, newViolation(RuleEdition, SeverityWarn, fmt.Sprintf("edition may be %q: %s", want, why)).
			withHint("RULES §3: set Edition when the release differs from the base edition"))
	}
	if meta.Audnexus != nil && meta.Audnexus.Edition != "" {
		suggest(meta.Audnexus.Edition, "audnexus reports it")
	}
	for _, p := range meta.Publisher {
		if strings.Contains(strings.ToLower(p), "graphicaudio") || strings.Contains(strings.ToLower(p), "graphic audio") {
			suggest("GraphicAudio", fmt.Sprintf("publisher is %q", p))
			break
		}
	}
	fullCast := len(meta.Narrator) >= 5
	for _, n := range meta.Narrator {
		if strings.Contains(strings.ToLower(n), "full cast") {
			fullCast = true
		}
	}
	if fullCast {
		suggest("Full-Cast", "full-cast narration")
	}
	if strings.Contains(strings.ToLower(meta.Title), "abridged") && !strings.Contains(strings.ToLower(meta.Title), "unabridged") {
		suggest("Abridged", "the title says abridged")
	}
	return violations
}

// publicDomainMarkers identify public-domain recordings (site rule 6.1.1).
var publicDomainMarkers = []string{"librivox", "public domain", "project gutenberg"}

// CheckPublicDomain warns when the publisher, author or narrator names a public-domain recording source (site rule 6.1.1).
func CheckPublicDomain(meta *metadata.Metadata) []Violation {
	values := append(append(append([]string{}, meta.Publisher...), meta.Author...), meta.Narrator...)
	for _, v := range values {
		lv := strings.ToLower(v)
		for _, m := range publicDomainMarkers {
			if strings.Contains(lv, m) {
				return []Violation{newViolation(RulePublicDomain, SeverityWarn, fmt.Sprintf("%q suggests a public-domain recording", v)).
					withHint("check the site's public-domain rules before uploading")}
			}
		}
	}
	return nil
}
