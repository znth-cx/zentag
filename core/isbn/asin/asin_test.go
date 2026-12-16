package asin

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestValid(t *testing.T) {
	tests := []struct {
		in   string
		want bool
	}{
		{"B002V0QK4C", true},
		{"b002v0qk4c", true},
		{"  B00ABCDEFG ", true},
		{"0306406152", true},  // ISBN-10-style ASIN
		{"097522980X", true},  // X check digit
		{"0306406151", false}, // bad checksum
		{"B002V0QK4", false},  // too short
		{"B002V0QK4CX", false},
		{"A002V0QK4C", false},
		{"B002V0-K4C", false},
		{"", false},
		{"9780306406157", false}, // ISBN-13 is not an ASIN
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.want, Valid(tt.in))
		})
	}
}

func TestNormalize(t *testing.T) {
	assert.Equal(t, "B002V0QK4C", Normalize(" b002v0qk4c\n"))
}
