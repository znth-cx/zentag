package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/ruleset"
)

func TestFormatReport_EmptyText(t *testing.T) {
	got, err := formatReport(nil, false)
	require.NoError(t, err)
	assert.Equal(t, "No rule violations found.", got)
}

func TestFormatReport_EmptyJSON(t *testing.T) {
	got, err := formatReport(nil, true)
	require.NoError(t, err)
	assert.Equal(t, "[]", got)
}

func TestFormatReport_GroupsBySeverityWorstFirst(t *testing.T) {
	violations := []ruleset.Violation{
		{Rule: "chapters", Severity: ruleset.SeverityTrumpable, Message: "track missing chapters"},
		{Rule: "banned_content", Severity: ruleset.SeverityProhibited, Message: "author banned"},
		{Rule: "bitrate", Severity: ruleset.SeverityUpgradable, Message: "bitrate too low"},
	}
	got, err := formatReport(violations, false)
	require.NoError(t, err)
	want := "PROHIBITED (1)\n" +
		"- [banned_content] author banned\n" +
		"\n" +
		"UPGRADABLE (1)\n" +
		"- [bitrate] bitrate too low\n" +
		"\n" +
		"TRUMPABLE (1)\n" +
		"- [chapters] track missing chapters"
	assert.Equal(t, want, got)
}

func TestFormatReport_FixableAndHint(t *testing.T) {
	violations := []ruleset.Violation{
		{Rule: "primary_keys", Severity: ruleset.SeverityTrumpable, Message: "no ISBN or ASIN", Hint: "look it up"},
		{Rule: "naming", Severity: ruleset.SeverityTrumpable, Message: "bad name", Fixable: true},
	}
	got, err := formatReport(violations, false)
	require.NoError(t, err)
	assert.Equal(t, "TRUMPABLE (2)\n- [primary_keys] no ISBN or ASIN\n  Hint: look it up\n- [naming] bad name (zentag transform can fix)", got)
}

func TestFormatCheckReport_GroupsBySeverityWithHintsAndFixable(t *testing.T) {
	violations := []ruleset.Violation{
		{Rule: "cover_quality", Severity: ruleset.SeverityWarn, Message: "cover is small", Field: "cover"},
		{Rule: "naming", Severity: ruleset.SeverityTrumpable, Message: "bad directory name", Fixable: true, Hint: "rename it"},
		{Rule: "primary_keys", Severity: ruleset.SeverityTrumpable, Message: "no ISBN or ASIN"},
		{Rule: "mixed_format", Severity: ruleset.SeverityProhibited, Message: "mixed"},
	}
	got := formatCheckReport(violations)
	order := []string{"PROHIBITED (1)", "mixed_format: mixed", "TRUMPABLE (2)", "primary_keys: no ISBN or ASIN",
		"naming: bad directory name (zentag transform can fix)", "Hint: rename it", "WARN (1)", "cover_quality [cover]: cover is small",
		"no findings", "3 problem(s), 1 fixable by zentag transform; 1 warning(s)"}
	last := -1
	for _, s := range order {
		i := strings.Index(got, s)
		if assert.GreaterOrEqual(t, i, 0, "missing %q in\n%s", s, got) {
			assert.Greater(t, i, last, "%q out of order in\n%s", s, got)
			last = i
		}
	}
	assert.NotContains(t, got, "primary_keys: no ISBN or ASIN (zentag", "only Fixable findings get the note")
}

func TestFormatCheckReport_CleanListsEveryRule(t *testing.T) {
	got := formatCheckReport(nil)
	for _, rule := range ruleset.RuleIDs {
		assert.Contains(t, got, rule)
	}
	assert.Contains(t, got, "No rule violations found.")
}

// Rules the ruleset does not list (a future check, gather errors) still render, after the known ones.
func TestFormatCheckReport_UnknownRulesStillShow(t *testing.T) {
	violations := []ruleset.Violation{
		{Rule: "zzz_new_rule", Severity: ruleset.SeverityTrumpable, Message: "stray"},
		{Rule: "naming", Severity: ruleset.SeverityTrumpable, Message: "known"},
		{Rule: ruleGatherError, Severity: severityError, Message: "cannot read"},
	}
	got := formatCheckReport(violations)
	assert.Less(t, strings.Index(got, "ERROR (1)"), strings.Index(got, "TRUMPABLE (2)"))
	assert.Less(t, strings.Index(got, "naming: known"), strings.Index(got, "zzz_new_rule: stray"))
}

func TestFormatReport_JSONKeepsV1KeysAndAddsD23(t *testing.T) {
	violations := []ruleset.Violation{
		{Rule: "primary_keys", Severity: ruleset.SeverityTrumpable, Message: "no ISBN or ASIN", Field: "isbn", Fixable: false, Hint: "h"},
	}
	got, err := formatReport(violations, true)
	require.NoError(t, err)
	var raw []map[string]any
	require.NoError(t, json.Unmarshal([]byte(got), &raw))
	require.Len(t, raw, 1)
	for _, k := range []string{"Rule", "Severity", "Message", "Field", "Fixable", "Hint"} {
		assert.Contains(t, raw[0], k)
	}
}

func TestRenderCheck_Shapes(t *testing.T) {
	one := []checkReport{{Path: "a", Violations: []ruleset.Violation{{Rule: "naming", Severity: ruleset.SeverityTrumpable}}}}
	got, err := renderCheck(one, true, false)
	require.NoError(t, err)
	var arr []ruleset.Violation
	require.NoError(t, json.Unmarshal([]byte(got), &arr), "one item: plain array (v1 shape)")

	two := append(one, checkReport{Path: "b", Violations: []ruleset.Violation{}})
	got, err = renderCheck(two, true, true)
	require.NoError(t, err)
	var items []checkReport
	require.NoError(t, json.Unmarshal([]byte(got), &items))
	require.Len(t, items, 2)
	assert.Equal(t, "b", items[1].Path)
	assert.NotNil(t, items[1].Violations)

	text, err := renderCheck(two, false, true)
	require.NoError(t, err)
	assert.Contains(t, text, "a\n")
	assert.Contains(t, text, "b\n")
}
