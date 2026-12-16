package testutil

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Violation is one `check --json` entry. Field names match case-insensitively,
// so both the base {"Rule","Severity","Message"} and the optional
// (Field, Fixable, Hint) decode. Path is set for multi-path reports.
type Violation struct {
	Rule     string `json:"rule"`
	Severity string `json:"severity"`
	Message  string `json:"message"`
	Field    string `json:"field,omitempty"`
	Fixable  *bool  `json:"fixable,omitempty"`
	Hint     string `json:"hint,omitempty"`
	Path     string `json:"path,omitempty"`
}

func (v Violation) String() string {
	fix := ""
	if v.Fixable != nil && *v.Fixable {
		fix = " (fixable)"
	}
	field := ""
	if v.Field != "" {
		field = " field=" + v.Field
	}
	return fmt.Sprintf("[%s/%s%s] %s%s", v.Rule, v.Severity, field, v.Message, fix)
}

// IsFixableFailure reports a violation that transform should have fixed: the
// Fixable flag when present; otherwise (JSON without it) any trumpable one.
func (v Violation) IsFixableFailure() bool {
	if strings.EqualFold(v.Severity, "warn") {
		return false
	}
	if v.Fixable != nil {
		return *v.Fixable
	}
	return strings.EqualFold(v.Severity, "trumpable")
}

// ParseViolations decodes check --json output: a violation array, an object
// with a "violations" list, or (multi-path) a list of such objects.
// Text before the first '[' or '{' (stray log lines) is ignored.
func ParseViolations(out string) ([]Violation, error) {
	i := strings.IndexAny(out, "[{")
	if i < 0 {
		return nil, fmt.Errorf("no JSON in check output: %q", tail(out, 300))
	}
	dec := json.NewDecoder(strings.NewReader(out[i:]))
	var raw json.RawMessage
	if err := dec.Decode(&raw); err != nil {
		return nil, fmt.Errorf("check output is not JSON: %w: %q", err, tail(out, 300))
	}
	return parseRaw(raw, "")
}

type reportItem struct {
	Path       string            `json:"path"`
	Item       string            `json:"item"`
	Violations []json.RawMessage `json:"violations"`
	Items      []json.RawMessage `json:"items"`
	Reports    []json.RawMessage `json:"reports"`
}

func parseRaw(raw json.RawMessage, path string) ([]Violation, error) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	if raw[0] == '[' {
		var elems []json.RawMessage
		if err := json.Unmarshal(raw, &elems); err != nil {
			return nil, err
		}
		var out []Violation
		for _, e := range elems {
			vs, err := parseRaw(e, path)
			if err != nil {
				return nil, err
			}
			out = append(out, vs...)
		}
		return out, nil
	}
	var probe map[string]json.RawMessage
	if err := json.Unmarshal(raw, &probe); err != nil {
		return nil, err
	}
	if hasKey(probe, "rule") {
		var v Violation
		if err := json.Unmarshal(raw, &v); err != nil {
			return nil, err
		}
		if v.Path == "" {
			v.Path = path
		}
		return []Violation{v}, nil
	}
	var ri reportItem
	if err := json.Unmarshal(raw, &ri); err != nil {
		return nil, err
	}
	p := firstNonEmpty(ri.Path, ri.Item, path)
	var out []Violation
	for _, list := range [][]json.RawMessage{ri.Violations, ri.Items, ri.Reports} {
		for _, e := range list {
			vs, err := parseRaw(e, p)
			if err != nil {
				return nil, err
			}
			out = append(out, vs...)
		}
	}
	return out, nil
}

func hasKey(m map[string]json.RawMessage, k string) bool {
	for key := range m {
		if strings.EqualFold(key, k) {
			return true
		}
	}
	return false
}

func firstNonEmpty(s ...string) string {
	for _, x := range s {
		if x != "" {
			return x
		}
	}
	return ""
}

// RuleMatch selects violations: Rule is required; Field, Severity and
// MessageContains narrow it when set. Why documents the expectation.
type RuleMatch struct {
	Rule            string `json:"rule"`
	Field           string `json:"field,omitempty"`
	Severity        string `json:"severity,omitempty"`
	MessageContains string `json:"message_contains,omitempty"`
	Why             string `json:"why,omitempty"`
}

// Matches reports whether v satisfies m. Field also matches against the
// message, because output without Field still names it ("missing required tag: author").
// Rule and Field may list alternatives separated by "|", e.g. an unset mdhd
// reported as `language` or as `required_tags` with Field "language".
func (m RuleMatch) Matches(v Violation) bool {
	if !anyFold(m.Rule, func(r string) bool { return strings.EqualFold(r, v.Rule) }) {
		return false
	}
	if m.Severity != "" && !strings.EqualFold(m.Severity, v.Severity) {
		return false
	}
	if m.Field != "" && !anyFold(m.Field, func(f string) bool {
		return strings.EqualFold(f, v.Field) || (v.Field == "" && containsWordFold(v.Message, f))
	}) {
		return false
	}
	if m.MessageContains != "" && !containsFold(v.Message, m.MessageContains) {
		return false
	}
	return true
}

func (m RuleMatch) String() string {
	s := m.Rule
	if m.Field != "" {
		s += " field=" + m.Field
	}
	if m.Severity != "" {
		s += " severity=" + m.Severity
	}
	if m.MessageContains != "" {
		s += fmt.Sprintf(" message~%q", m.MessageContains)
	}
	return s
}

func containsFold(s, sub string) bool {
	return strings.Contains(strings.ToLower(s), strings.ToLower(sub))
}

// Expect is a golden expectation for one check report.
type Expect struct {
	// Must: each must match at least one violation (legitimately expected findings).
	Must []RuleMatch `json:"must,omitempty"`
	// MustNot: none may match (known false positives).
	MustNot []RuleMatch `json:"must_not,omitempty"`
	// NoFixable: no IsFixableFailure violation may remain, except ones matching Allow or Must.
	NoFixable bool        `json:"no_fixable,omitempty"`
	Allow     []RuleMatch `json:"allow,omitempty"`
}

// AssertViolations checks vs against e and reports every mismatch at once.
func AssertViolations(t testing.TB, vs []Violation, e Expect) bool {
	t.Helper()
	problems := e.Problems(vs)
	if len(problems) > 0 {
		t.Errorf("check report mismatch:\n  %s\nfull report:\n  %s", strings.Join(problems, "\n  "), joinViolations(vs))
		return false
	}
	return true
}

// Problems lists every way vs deviates from e (empty when it matches).
func (e Expect) Problems(vs []Violation) []string {
	var problems []string
	for _, m := range e.Must {
		if !anyMatch(vs, m) {
			problems = append(problems, fmt.Sprintf("expected violation %s not reported (%s)", m, m.Why))
		}
	}
	for _, v := range vs {
		for _, m := range e.MustNot {
			if m.Matches(v) {
				problems = append(problems, fmt.Sprintf("false violation %s (%s)", v, m.Why))
			}
		}
		if e.NoFixable && v.IsFixableFailure() && !matchesAny(v, e.Allow) && !matchesAny(v, e.Must) {
			problems = append(problems, fmt.Sprintf("fixable violation remains: %s", v))
		}
	}
	return problems
}

func anyMatch(vs []Violation, m RuleMatch) bool {
	for _, v := range vs {
		if m.Matches(v) {
			return true
		}
	}
	return false
}

func matchesAny(v Violation, ms []RuleMatch) bool {
	for _, m := range ms {
		if m.Matches(v) {
			return true
		}
	}
	return false
}

func joinViolations(vs []Violation) string {
	if len(vs) == 0 {
		return "(none)"
	}
	s := make([]string, len(vs))
	for i, v := range vs {
		s[i] = v.String()
	}
	return strings.Join(s, "\n  ")
}

// RuleSet returns the sorted, de-duplicated "rule/severity" keys of vs: a
// stable summary for golden files (messages and paths vary).
func RuleSet(vs []Violation) []string {
	seen := map[string]bool{}
	for _, v := range vs {
		seen[strings.ToLower(v.Rule+"/"+v.Severity)] = true
	}
	out := make([]string, 0, len(seen))
	for k := range seen {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// GoldenPath resolves a golden file under testdata/e2e/golden.
func GoldenPath(t testing.TB, name string) string {
	return filepath.Join(RepoRoot(t), "testdata", "e2e", "golden", filepath.FromSlash(name))
}

// LoadGolden decodes a JSON golden file into v.
func LoadGolden(t testing.TB, name string, v any) {
	t.Helper()
	data, err := os.ReadFile(GoldenPath(t, name))
	if err != nil {
		t.Fatalf("golden %s: %v", name, err)
	}
	if err := json.Unmarshal(data, v); err != nil {
		t.Fatalf("golden %s: %v", name, err)
	}
}

// AssertGolden compares got with the golden file; ZENTAG_UPDATE_GOLDEN=1 rewrites it.
func AssertGolden(t testing.TB, name string, got []byte) {
	t.Helper()
	p := GoldenPath(t, name)
	if os.Getenv("ZENTAG_UPDATE_GOLDEN") == "1" {
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, got, 0o644); err != nil {
			t.Fatal(err)
		}
		t.Logf("updated golden %s", p)
		return
	}
	want, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("golden %s: %v (run with ZENTAG_UPDATE_GOLDEN=1 to create it)", name, err)
	}
	if !bytes.Equal(bytes.ReplaceAll(want, []byte("\r\n"), []byte("\n")), got) {
		t.Errorf("golden %s mismatch\n--- want\n%s\n--- got\n%s", name, want, got)
	}
}

// anyFold applies fn to each "|"-separated alternative of s.
func anyFold(s string, fn func(string) bool) bool {
	for _, alt := range strings.Split(s, "|") {
		if fn(strings.TrimSpace(alt)) {
			return true
		}
	}
	return false
}

// containsWordFold finds word in s case-insensitively, delimited by anything
// but letters, digits, '_', '-' and '.', so "series" does not match "series-part".
func containsWordFold(s, word string) bool {
	ls, lw := strings.ToLower(s), strings.ToLower(word)
	isWord := func(c byte) bool {
		return c == '_' || c == '-' || c == '.' || c >= '0' && c <= '9' || c >= 'a' && c <= 'z' || c >= 0x80
	}
	for i := 0; ; {
		j := strings.Index(ls[i:], lw)
		if j < 0 {
			return false
		}
		start, end := i+j, i+j+len(lw)
		if (start == 0 || !isWord(ls[start-1])) && (end == len(ls) || !isWord(ls[end])) {
			return true
		}
		i = start + 1
	}
}
