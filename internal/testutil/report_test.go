package testutil

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseViolations(t *testing.T) {
	yes := true
	tests := []struct {
		name string
		out  string
		want []Violation
	}{
		{"legacy array with log prefix", "time=… level=WARN msg=x\n[{\"Rule\":\"cover\",\"Severity\":\"trumpable\",\"Message\":\"missing cover\"}]\nviolations found",
			[]Violation{{Rule: "cover", Severity: "trumpable", Message: "missing cover"}}},
		{"empty array", "[]", nil},
		{"field, fixable and hint", `[{"Rule":"language","Severity":"trumpable","Message":"m","Field":"language","Fixable":true,"Hint":"h"}]`,
			[]Violation{{Rule: "language", Severity: "trumpable", Message: "m", Field: "language", Fixable: &yes, Hint: "h"}}},
		{"object with violations", `{"path":"/a","violations":[{"rule":"naming","severity":"trumpable","message":"n"}]}`,
			[]Violation{{Rule: "naming", Severity: "trumpable", Message: "n", Path: "/a"}}},
		{"multi-path list", `[{"path":"/a","violations":[]},{"path":"/b","violations":[{"Rule":"bitrate","Severity":"upgradable","Message":"b"}]}]`,
			[]Violation{{Rule: "bitrate", Severity: "upgradable", Message: "b", Path: "/b"}}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := ParseViolations(tt.out)
			require.NoError(t, err)
			assert.Equal(t, tt.want, got)
		})
	}
	_, err := ParseViolations("no json here")
	assert.Error(t, err)
}

func TestIsFixableFailure(t *testing.T) {
	yes, no := true, false
	assert.True(t, Violation{Severity: "trumpable"}.IsFixableFailure(), "without Fixable, trumpable counts")
	assert.False(t, Violation{Severity: "upgradable"}.IsFixableFailure())
	assert.False(t, Violation{Severity: "warn", Fixable: &yes}.IsFixableFailure(), "warns never fail")
	assert.False(t, Violation{Severity: "trumpable", Fixable: &no}.IsFixableFailure(), "Fixable flag wins")
	assert.True(t, Violation{Severity: "upgradable", Fixable: &yes}.IsFixableFailure())
}

func TestRuleMatch(t *testing.T) {
	v := Violation{Rule: "required_tags", Severity: "trumpable", Message: "missing required tag: series-part"}
	assert.True(t, RuleMatch{Rule: "language|required_tags", Field: "series-part"}.Matches(v))
	assert.False(t, RuleMatch{Rule: "required_tags", Field: "series"}.Matches(v), "series must not match series-part")
	assert.True(t, RuleMatch{Rule: "required_tags", Field: "author|series-part"}.Matches(v))
	assert.False(t, RuleMatch{Rule: "required_tags", Severity: "warn"}.Matches(v))
	assert.True(t, RuleMatch{Rule: "format_specific_tags", Field: ".ART"}.Matches(Violation{Rule: "format_specific_tags", Message: "M4B: missing required tag .ART (author)"}))
	assert.True(t, RuleMatch{Rule: "format_specific_tags", Field: "author"}.Matches(Violation{Rule: "format_specific_tags", Message: "M4B: missing required tag .ART (author)"}))
	withField := Violation{Rule: "required_tags", Field: "narrator", Message: "missing required tag: author"}
	assert.False(t, RuleMatch{Rule: "required_tags", Field: "author"}.Matches(withField), "an explicit Field is authoritative")
}

func TestExpectProblems(t *testing.T) {
	vs := []Violation{
		{Rule: "cover", Severity: "trumpable", Message: "missing cover"},
		{Rule: "cover_placement", Severity: "trumpable", Message: "M4B files must have embedded cover image"},
		{Rule: "chapters", Severity: "warn", Message: "no chapters"},
	}
	e := Expect{NoFixable: true, Must: []RuleMatch{{Rule: "cover"}}, Allow: []RuleMatch{{Rule: "cover_placement"}}}
	assert.Empty(t, e.Problems(vs))
	e.Allow = nil
	assert.Len(t, e.Problems(vs), 1, "cover_placement now remains fixable")
	e = Expect{Must: []RuleMatch{{Rule: "language"}}, MustNot: []RuleMatch{{Rule: "chapters"}}}
	assert.Len(t, e.Problems(vs), 2)
	assert.Equal(t, []string{"chapters/warn", "cover/trumpable", "cover_placement/trumpable"}, RuleSet(vs))
}

func TestJoinTags(t *testing.T) {
	assert.Equal(t, `Jane Doe\; Jr;Max Mustermann`, JoinTags([]string{"Jane Doe; Jr", "Max Mustermann"}))
	assert.Equal(t, `Back\\Slash Reader`, JoinTags([]string{`Back\Slash Reader`}))
}
