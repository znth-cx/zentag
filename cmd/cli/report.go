package main

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/charmbracelet/lipgloss"
	"github.com/znth-cx/zentag/core/ruleset"
)

// severityError marks an item check could not read (gathering failed). It is check-only, not a RULES §6 category, and always fails.
const severityError ruleset.Severity = "error"

// ruleGatherError is the rule id of severityError findings.
const ruleGatherError = "gather_error"

// fixableNote marks findings transform fixes automatically (Violation.Fixable).
const fixableNote = "(zentag transform can fix)"

// severityOrder: display order, worst first.
var severityOrder = []ruleset.Severity{
	severityError,
	ruleset.SeverityProhibited,
	ruleset.SeverityUpgradable,
	ruleset.SeverityTrumpable,
	ruleset.SeverityWarn,
}

var (
	checkPassStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("2")).Bold(true)
	checkFailStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("1")).Bold(true)
	checkWarnStyle = lipgloss.NewStyle().Foreground(lipgloss.Color("3")).Bold(true)
	checkMsgStyle  = lipgloss.NewStyle().Foreground(lipgloss.Color("8"))
	checkPathStyle = lipgloss.NewStyle().Bold(true)
)

// ruleRank orders rules by ruleset.RuleIDs; unknown rules sort after, alphabetically.
func ruleRank(rule string) int {
	if i := slices.Index(ruleset.RuleIDs, rule); i >= 0 {
		return i
	}
	return len(ruleset.RuleIDs)
}

// sortedForDisplay groups violations by severity (worst first), then by ruleset.RuleIDs order, keeping the ruleset's order within a rule.
func sortedForDisplay(violations []ruleset.Violation) map[ruleset.Severity][]ruleset.Violation {
	groups := map[ruleset.Severity][]ruleset.Violation{}
	for _, v := range violations {
		sev := v.Severity
		if !slices.Contains(severityOrder, sev) {
			sev = ruleset.SeverityTrumpable // unknown severities still show, as failures
		}
		groups[sev] = append(groups[sev], v)
	}
	for _, g := range groups {
		sort.SliceStable(g, func(i, j int) bool {
			ri, rj := ruleRank(g[i].Rule), ruleRank(g[j].Rule)
			if ri != rj {
				return ri < rj
			}
			return ri == len(ruleset.RuleIDs) && g[i].Rule < g[j].Rule
		})
	}
	return groups
}

// formatViolation renders one finding: rule, field, message, the fixable note, and the hint on its own line.
func formatViolation(b *strings.Builder, symbol string, v ruleset.Violation) {
	fmt.Fprintf(b, "  %s %s", symbol, v.Rule)
	if v.Field != "" {
		fmt.Fprintf(b, " [%s]", v.Field)
	}
	fmt.Fprintf(b, ": %s", v.Message)
	if v.Fixable && v.Severity != severityError {
		b.WriteString(" " + checkPassStyle.Render(fixableNote))
	}
	if v.Hint != "" {
		fmt.Fprintf(b, "\n      %s", checkMsgStyle.Render("Hint: "+v.Hint))
	}
	b.WriteString("\n")
}

// formatCheckReport renders `zentag check` text output: findings grouped by severity (worst first) with hints and the fixable note,
// then the rules with no findings, then a one-line summary.
func formatCheckReport(violations []ruleset.Violation) string {
	var b strings.Builder
	groups := sortedForDisplay(violations)
	for _, sev := range severityOrder {
		g := groups[sev]
		if len(g) == 0 {
			continue
		}
		symbol := checkFailStyle.Render("✗")
		if sev == ruleset.SeverityWarn {
			symbol = checkWarnStyle.Render("⚠")
		}
		fmt.Fprintf(&b, "%s %s (%d)\n", symbol, strings.ToUpper(string(sev)), len(g))
		for _, v := range g {
			formatViolation(&b, symbol, v)
		}
	}

	failed := map[string]bool{}
	for _, v := range violations {
		failed[v.Rule] = true
	}
	var passed []string
	for _, id := range ruleset.RuleIDs {
		if !failed[id] {
			passed = append(passed, id)
		}
	}
	if len(passed) > 0 {
		fmt.Fprintf(&b, "%s %s\n", checkPassStyle.Render("✓"), checkMsgStyle.Render(fmt.Sprintf("no findings (%d rules): %s", len(passed), strings.Join(passed, ", "))))
	}
	b.WriteString(summaryLine(violations))
	return b.String()
}

// summaryLine counts failing findings, how many transform fixes, and warnings.
func summaryLine(violations []ruleset.Violation) string {
	var fail, fixable, warn int
	for _, v := range violations {
		switch {
		case v.Severity == ruleset.SeverityWarn:
			warn++
		default:
			fail++
			if v.Fixable && v.Severity != severityError {
				fixable++
			}
		}
	}
	if fail == 0 && warn == 0 {
		return checkPassStyle.Render("No rule violations found.")
	}
	s := fmt.Sprintf("%d problem(s), %d fixable by zentag transform; %d warning(s)", fail, fixable, warn)
	if fail == 0 {
		return checkWarnStyle.Render(s)
	}
	return checkFailStyle.Render(s)
}

// formatReport renders violations as plain text grouped by severity (transform's summary), or indented JSON if asJSON.
// Empty: text says "No rule violations found.", JSON renders "[]" not "null".
func formatReport(violations []ruleset.Violation, asJSON bool) (string, error) {
	if asJSON {
		if violations == nil {
			violations = []ruleset.Violation{}
		}
		data, err := json.MarshalIndent(violations, "", "  ")
		if err != nil {
			return "", fmt.Errorf("format report: %w", err)
		}
		return string(data), nil
	}

	if len(violations) == 0 {
		return "No rule violations found.", nil
	}

	var b strings.Builder
	groups := sortedForDisplay(violations)
	for _, sev := range severityOrder {
		g := groups[sev]
		if len(g) == 0 {
			continue
		}
		if b.Len() > 0 {
			b.WriteString("\n")
		}
		fmt.Fprintf(&b, "%s (%d)\n", strings.ToUpper(string(sev)), len(g))
		for _, v := range g {
			fmt.Fprintf(&b, "- [%s] %s", v.Rule, v.Message)
			if v.Fixable && v.Severity != severityError {
				b.WriteString(" " + fixableNote)
			}
			b.WriteString("\n")
			if v.Hint != "" {
				fmt.Fprintf(&b, "  Hint: %s\n", v.Hint)
			}
		}
	}

	return strings.TrimRight(b.String(), "\n"), nil
}
