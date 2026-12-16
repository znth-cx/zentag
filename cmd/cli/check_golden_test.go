//go:build integration

package main

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/corpus"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// checkInputsGolden is testdata/e2e/golden/check-inputs.json: per corpus item, the sorted rule/severity set check reports on the
// untouched input. It pins every finding (not only the rule ids TestE2E's precheck asserts), so a reader change that adds or drops a
// finding shows up. Regenerate with ZENTAG_UPDATE_GOLDEN=1 after reviewing the diff.
const checkInputsGolden = "check-inputs.json"

func TestCheckCorpusInputsGolden(t *testing.T) {
	testutil.RequireTools(t, tools.FFmpeg, tools.FFprobe, tools.MediaInfo)
	res := testutil.Corpus(t, false)
	cli := testutil.NewCLI(t)
	got := map[string][]string{}
	for _, id := range corpus.IDs() {
		it, ok := res.Items[id]
		if !ok || it.Err != "" || it.Skip != "" {
			continue
		}
		before := testutil.TreeHash(t, it.InputRoot())
		r := cli.Run(t, "check", "--json", it.InputPath())
		vs, err := testutil.ParseViolations(r.Stdout)
		if !assert.NoError(t, err, "%s: %s", id, r) {
			continue
		}
		got[id] = testutil.RuleSet(vs)
		assert.Equal(t, before, testutil.TreeHash(t, it.InputRoot()), "%s: check never writes", id)
	}

	if os.Getenv("ZENTAG_UPDATE_GOLDEN") == "1" {
		data, _ := json.MarshalIndent(got, "", "  ")
		testutil.AssertGolden(t, checkInputsGolden, append(data, '\n'))
		return
	}
	var want map[string][]string
	testutil.LoadGolden(t, checkInputsGolden, &want)
	for id, rules := range got {
		w, ok := want[id]
		if !ok {
			t.Errorf("%s missing from %s (run with ZENTAG_UPDATE_GOLDEN=1)", id, checkInputsGolden)
			continue
		}
		assert.Equal(t, w, rules, "%s: check findings on the input changed", id)
	}
}
