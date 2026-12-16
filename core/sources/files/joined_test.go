package files

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestJoinedWith(t *testing.T) {
	for _, tt := range []struct {
		shown, raw string
		want       bool
	}{
		{"HP", "HP", false},
		{"HP / HP2", "HP", true},
		{"HP / HP2", "HP2", true},
		{"A / HP / B", "HP", true},
		{"Harry / Harry Potter", "Harry", true},
		{"Either / Or", "Either / Or", false},
		{"Harry Potter", "Harry", false},
		{"2021-05-01", "2021", false},
		{"x", "", false},
	} {
		assert.Equal(t, tt.want, joinedWith(tt.shown, tt.raw), "%q vs %q", tt.shown, tt.raw)
	}
}
