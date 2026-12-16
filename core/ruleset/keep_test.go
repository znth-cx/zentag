package ruleset

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/metadata"
)

// TestCheckLegacyTags_NotFixable: legacy items are kept (or rewritten at their key), so the warn is report-only.
func TestCheckLegacyTags_NotFixable(t *testing.T) {
	vs := CheckLegacyTags(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B"}}, FileTags: []metadata.TagItem{{Key: "----:com.apple.iTunes:LANGUAGE", Value: "English"}}})
	require.Len(t, vs, 1)
	assert.False(t, vs[0].Fixable)
	assert.Equal(t, SeverityWarn, vs[0].Severity)
	assert.Contains(t, vs[0].Hint, "remove them manually")
}

// TestCheckCoverCount_MultiFileKeepsPictures: MP3/FLAC pictures are kept, so several are not fixable there.
func TestCheckCoverCount_MultiFileKeepsPictures(t *testing.T) {
	m4b := CheckCoverCount(&metadata.Metadata{CoverCount: 2, Tracks: []metadata.Track{{Container: "M4B"}}})
	require.Len(t, m4b, 1)
	assert.True(t, m4b[0].Fixable)
	mp3 := CheckCoverCount(&metadata.Metadata{CoverCount: 2, Tracks: []metadata.Track{{Codec: "MP3"}}})
	require.Len(t, mp3, 1)
	assert.False(t, mp3[0].Fixable)
}

// TestValidatePlan_IncludesKeptItems: the planned output keeps the input items zentag does not write, so their legacy tags
// are reported (not fixable). Advertisements are not checked.
func TestValidatePlan_IncludesKeptItems(t *testing.T) {
	meta := fullMeta()
	meta.Tracks = []metadata.Track{{Container: "M4B", Codec: "AAC"}}
	meta.FileTags = []metadata.TagItem{
		{Key: "©too", Value: "Ripped by X"},
		{Key: "desc", Value: "Ripped by Y"},
		{Key: "----:com.apple.iTunes:NARRATOR", Value: "Someone"},
	}
	meta.Provenance = map[string]metadata.FieldSource{metadata.FieldDescription: {Location: "©cmt"}}
	vs := ValidatePlan(context.Background(), meta, nil)
	assert.NotContains(t, rulesOf(vs), "advertisement", "ads are not checked")
	assert.True(t, rulesOf(vs)[RuleLegacyTags], "a kept legacy freeform is still there after transform")
}

// TestCheckRequiredTags_TonePartHint: a missing series part names tone's PART tag when the file has one.
func TestCheckRequiredTags_TonePartHint(t *testing.T) {
	m := fullMeta()
	m.Series = []metadata.SeriesEntry{{Name: "Ruins of the Earth"}}
	m.FileTags = []metadata.TagItem{{Key: "----:com.pilabor.tone:PART", Value: "6"}}
	var hint string
	for _, v := range CheckRequiredTags(m) {
		if v.Field == metadata.FieldSeriesPart {
			hint = v.Hint
		}
	}
	assert.Contains(t, hint, `"6"`)
	assert.Contains(t, hint, "--tone-part")
}
