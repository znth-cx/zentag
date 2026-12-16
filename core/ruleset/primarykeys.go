package ruleset

import (
	"fmt"

	"github.com/znth-cx/zentag/core/isbn"
	"github.com/znth-cx/zentag/core/isbn/asin"
	"github.com/znth-cx/zentag/core/metadata"
)

// CheckPrimaryKeys checks RULES.md §2: needs ISBN or ASIN, each well-formed; ISBN-13 preferred (isbn_prefer_13);
// warns when the ISBN equals audnexus's, which may belong to the print edition (isbn_edition).
func CheckPrimaryKeys(meta *metadata.Metadata) []Violation {
	if meta == nil {
		return nil
	}

	var violations []Violation

	if meta.ISBN == "" && meta.ASIN == "" {
		violations = append(violations, newViolation(RulePrimaryKeys, SeverityTrumpable, "no ISBN or ASIN").
			withField(metadata.FieldISBN).
			withHint("add the audiobook's ISBN or ASIN (audnexus lookup by ASIN can fill it)"))
	}

	isbnOK := false
	if meta.ISBN != "" {
		if _, err := isbn.Normalize(meta.ISBN); err != nil {
			violations = append(violations, newViolation(RulePrimaryKeys, SeverityTrumpable, "ISBN checksum invalid").
				withField(metadata.FieldISBN).
				withHint(fmt.Sprintf("%q is not a valid ISBN-10/ISBN-13", meta.ISBN)))
		} else {
			isbnOK = true
		}
	}

	if meta.ASIN != "" && !asin.Valid(meta.ASIN) {
		violations = append(violations, newViolation(RulePrimaryKeys, SeverityTrumpable, fmt.Sprintf("ASIN %q has an invalid format", meta.ASIN)).
			withField(metadata.FieldASIN).
			withHint("an ASIN is B plus 9 letters/digits, or a 10-digit ISBN-10"))
	}

	if isbnOK && isbn.Is10(meta.ISBN) {
		to13, _ := isbn.To13(meta.ISBN)
		violations = append(violations, newViolation(RuleISBNPrefer13, SeverityWarn, "ISBN-10 present: ISBN-13 is preferred").
			withField(metadata.FieldISBN).
			withHint(fmt.Sprintf("write ISBN-13 %s", to13)))
	}

	violations = append(violations, checkISBNEdition(meta)...)
	return violations
}

// checkISBNEdition warns when the file's ISBN equals audnexus's isbn: audnexus often reports the print edition's ISBN (RULES §2).
func checkISBNEdition(meta *metadata.Metadata) []Violation {
	if meta.Audnexus == nil || meta.Audnexus.ISBN == "" || meta.ISBN == "" {
		return nil
	}
	a, errA := isbn.To13(meta.Audnexus.ISBN)
	b, errB := isbn.To13(meta.ISBN)
	if errA != nil || errB != nil || a != b {
		return nil
	}
	return []Violation{newViolation(RuleISBNEdition, SeverityWarn, fmt.Sprintf("ISBN %s is audnexus's ISBN, which may be the print edition's", meta.ISBN)).
		withField(metadata.FieldISBN).
		withHint("RULES §2 needs the audiobook edition's ISBN; verify it on the publisher's page")}
}
