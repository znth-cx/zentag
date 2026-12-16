// Package isbn validates and normalizes ISBN-10 and ISBN-13 (RULES §2).
package isbn

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
)

// Validate strips hyphens/spaces and checks ISBN-10 or ISBN-13 checksum.
func Validate(isbn string) (bool, error) {
	cleaned := strings.ReplaceAll(strings.ReplaceAll(isbn, "-", ""), " ", "")

	switch len(cleaned) {
	case 10:
		return validateISBN10(cleaned)
	case 13:
		return validateISBN13(cleaned)
	default:
		return false, fmt.Errorf("isbn: %q is not a valid length (want 10 or 13 digits, got %d)", isbn, len(cleaned))
	}
}

func validateISBN10(s string) (bool, error) {
	sum := 0
	for i := 0; i < 10; i++ {
		var digit int
		switch {
		case i == 9 && (s[i] == 'X' || s[i] == 'x'):
			digit = 10
		case s[i] >= '0' && s[i] <= '9':
			digit = int(s[i] - '0')
		default:
			return false, fmt.Errorf("isbn: %q contains a non-digit character at position %d", s, i+1)
		}
		sum += digit * (10 - i)
	}
	return sum%11 == 0, nil
}

func validateISBN13(s string) (bool, error) {
	sum := 0
	for i := 0; i < 13; i++ {
		if s[i] < '0' || s[i] > '9' {
			return false, fmt.Errorf("isbn: %q contains a non-digit character at position %d", s, i+1)
		}
		digit := int(s[i] - '0')
		weight := 1
		if i%2 == 1 {
			weight = 3
		}
		sum += digit * weight
	}
	return sum%10 == 0, nil
}

// ErrInvalid reports an ISBN with a bad length, character or checksum.
var ErrInvalid = errors.New("isbn: invalid")

// clean strips hyphens and spaces and upper-cases an ISBN-10 'x' check digit.
func clean(s string) string {
	s = strings.TrimSpace(s)
	s = strings.NewReplacer("-", "", " ", "", "\u2010", "", "\u2011", "", "\u2013", "").Replace(s)
	return strings.ToUpper(s)
}

// Normalize returns s without hyphens/spaces if it is a checksum-valid ISBN-10 or ISBN-13, else an error wrapping ErrInvalid.
func Normalize(s string) (string, error) {
	c := clean(s)
	ok, err := Validate(c)
	if err != nil {
		return "", fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if !ok {
		return "", fmt.Errorf("%w: %q checksum mismatch", ErrInvalid, s)
	}
	return c, nil
}

// Is10 reports whether s normalizes to a valid ISBN-10 (RULES §2 prefers ISBN-13).
func Is10(s string) bool {
	n, err := Normalize(s)
	return err == nil && len(n) == 10
}

// To13 normalizes s and converts a valid ISBN-10 to its 978-prefixed ISBN-13; a valid ISBN-13 (978/979) is returned as is.
func To13(s string) (string, error) {
	n, err := Normalize(s)
	if err != nil {
		return "", err
	}
	if len(n) == 13 {
		return n, nil
	}
	body := "978" + n[:9]
	sum := 0
	for i := 0; i < 12; i++ {
		d := int(body[i] - '0')
		if i%2 == 1 {
			d *= 3
		}
		sum += d
	}
	return body + strconv.Itoa((10-sum%10)%10), nil
}
