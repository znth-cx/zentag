package ruleset

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/metadata"
)

// TestCheckTagSeparators_DecodedValuesNeverFlagged: a correctly escaped "\;" in a name decodes to ";", which must not be flagged
// as an unescaped semicolon (--author "Jane Doe; Jr"). Without provenance the JoinTags form is checked, which is valid.
func TestCheckTagSeparators_DecodedValuesNeverFlagged(t *testing.T) {
	for _, format := range []string{"M4B", "MP3", "FLAC"} {
		meta := &metadata.Metadata{
			Tracks:    []metadata.Track{{Container: format}},
			Author:    []string{"Jane Doe; Jr", `Back\Slash`},
			Narrator:  []string{"Narrator;One"},
			Genre:     []string{`Fiction\`},
			Publisher: []string{"P"},
			Series:    []metadata.SeriesEntry{{Name: "Series;One", Part: "1"}},
		}
		assert.Empty(t, CheckTagSeparators(meta), format)
	}
}

func TestCheckTagSeparators_RawProvenance(t *testing.T) {
	tests := []struct {
		name  string
		raw   string
		want  int
		sev   Severity
		inMsg string
	}{
		{"single value", "Author Name", 0, "", ""},
		{"two values", "Author One;Author Two", 0, "", ""},
		{"escaped semicolon", `Jane Doe\; Jr;John Roe`, 0, "", ""},
		{"escaped backslash", `Back\\Slash`, 0, "", ""},
		{"escaped backslash before separator", `A\\;B`, 0, "", ""},
		{"unescaped backslash", `Author\Test`, 1, SeverityTrumpable, "unescaped backslash before 'T'"},
		{"backslash at end", `Author\`, 1, SeverityTrumpable, "backslash at end"},
		{"two bad escapes", `A\x;B\y`, 2, SeverityTrumpable, "unescaped backslash"},
		{"empty value", "A;;B", 1, SeverityTrumpable, "empty value"},
		{"trailing separator", "A;", 1, SeverityTrumpable, "empty value"},
		{"spaces around separator", "A; B", 1, SeverityWarn, "spaces around"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			meta := &metadata.Metadata{
				Tracks:     []metadata.Track{{Container: "M4B"}},
				Author:     []string{"decoded value is ignored when raw exists"},
				Provenance: map[string]metadata.FieldSource{metadata.FieldAuthor: {Location: "©ART", Raw: []string{tt.raw}}},
			}
			got := CheckTagSeparators(meta)
			require.Len(t, got, tt.want)
			for _, v := range got {
				assert.Equal(t, RuleTagSeparatorFormat, v.Rule)
				assert.Equal(t, tt.sev, v.Severity)
				assert.Equal(t, metadata.FieldAuthor, v.Field)
				assert.True(t, v.Fixable)
				assert.Contains(t, v.Message, tt.inMsg)
			}
		})
	}
}

func TestValidateRawMultiValue(t *testing.T) {
	assert.Empty(t, ValidateRawMultiValue("genre", ""))
	assert.Empty(t, ValidateRawMultiValue("genre", metadata.JoinTags([]string{`a;b`, `c\d`, "e"})))
	got := ValidateRawMultiValue("genre", `Sci\Fi`)
	require.Len(t, got, 1)
	assert.Equal(t, "genre", got[0].Field)
}

func TestCheckTagSeparators_NilAndNoTracks(t *testing.T) {
	assert.Nil(t, CheckTagSeparators(nil))
	assert.Nil(t, CheckTagSeparators(&metadata.Metadata{Author: []string{`A\B`}}))
	assert.Nil(t, CheckTagSeparators(&metadata.Metadata{Tracks: []metadata.Track{{Container: "UNKNOWN"}}}))
}

func TestParseMultiFieldTag(t *testing.T) {
	tests := []struct {
		name     string
		value    string
		expected []string
	}{
		{
			name:     "Single value",
			value:    "Author Name",
			expected: []string{"Author Name"},
		},
		{
			name:     "Multiple values",
			value:    "Author One;Author Two",
			expected: []string{"Author One", "Author Two"},
		},
		{
			name:     "Value with escaped semicolon",
			value:    "Author\\;With;Semicolon",
			expected: []string{"Author;With", "Semicolon"},
		},
		{
			name:     "Value with escaped backslash",
			value:    "Author\\\\Backslash",
			expected: []string{"Author\\Backslash"},
		},
		{
			name:     "Multiple values with escapes",
			value:    "Author\\;One;Author\\\\Two",
			expected: []string{"Author;One", "Author\\Two"},
		},
		{
			name:     "Empty string",
			value:    "",
			expected: []string{},
		},
		{
			name:     "Trailing semicolon",
			value:    "Author One;",
			expected: []string{"Author One", ""},
		},
		{
			name:     "Leading semicolon",
			value:    ";Author Two",
			expected: []string{"", "Author Two"},
		},
		{
			name:     "Consecutive semicolons",
			value:    "Author One;;Author Two",
			expected: []string{"Author One", "", "Author Two"},
		},
		{
			name:     "Only semicolon",
			value:    ";",
			expected: []string{"", ""},
		},
		{
			name:     "Escaped backslash before semicolon",
			value:    "Author\\\\;Author Two",
			expected: []string{"Author\\", "Author Two"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := parseMultiFieldTag(tt.value)

			if len(result) != len(tt.expected) {
				t.Errorf("parseMultiFieldTag() result length = %v, want %v", len(result), len(tt.expected))
				t.Logf("  Got:      %v", result)
				t.Logf("  Expected: %v", tt.expected)
				return
			}

			for i, val := range result {
				if val != tt.expected[i] {
					t.Errorf("parseMultiFieldTag() result[%d] = %v, want %v", i, val, tt.expected[i])
				}
			}
		})
	}
}
