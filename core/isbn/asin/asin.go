// Package asin validates Amazon Standard Identification Numbers (RULES §2).
package asin

import (
	"regexp"
	"strings"

	"github.com/znth-cx/zentag/core/isbn"
)

// audibleASIN is the B-prefixed form Audible uses for audiobooks.
var audibleASIN = regexp.MustCompile(`^B[0-9A-Z]{9}$`)

// isbnStyle is a book ASIN equal to an ISBN-10 (nine digits plus a digit or X check).
var isbnStyle = regexp.MustCompile(`^[0-9]{9}[0-9X]$`)

// Normalize trims s and upper-cases it, the form ASINs are compared and written in.
func Normalize(s string) string {
	return strings.ToUpper(strings.TrimSpace(s))
}

// Valid reports whether s (after Normalize) is a B-prefixed ASIN or a checksum-valid ISBN-10-style ASIN.
func Valid(s string) bool {
	n := Normalize(s)
	if audibleASIN.MatchString(n) {
		return true
	}
	if isbnStyle.MatchString(n) {
		ok, err := isbn.Validate(n)
		return err == nil && ok
	}
	return false
}
