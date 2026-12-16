package main

import (
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/tagwrite"
)

// TestPlannedTags_ExistingTagsRow: the plan shows what the merge does with the first source file's tags (keep
// existing tags, rewrite only conflicts), and the text confirmation repeats it.
func TestPlannedTags_ExistingTagsRow(t *testing.T) {
	old := existingTagDecisions
	t.Cleanup(func() { existingTagDecisions = old })
	var gotPath string
	existingTagDecisions = func(path string, f tagwrite.Format, in tagwrite.Input, embed bool) ([]tagwrite.Decision, error) {
		gotPath = path
		assert.Equal(t, tagwrite.M4B, f)
		return []tagwrite.Decision{
			{Key: "©too", Action: tagwrite.ActionKeep},
			{Key: "CDEK", Action: tagwrite.ActionKeep},
			{Key: "----:com.apple.iTunes:LANGUAGE", Action: tagwrite.ActionRewrite},
			{Key: "©nam", Action: tagwrite.ActionReplace},
		}, nil
	}
	meta := &metadata.Metadata{Author: []string{"A"}, Title: "T", Year: 2020, Narrator: []string{"N"}, Language: "eng",
		Tracks: []metadata.Track{{Path: "in/book.m4b", Container: "M4B", Codec: "AAC"}}}
	tags, _, err := plannedTagsFromTagwrite(meta, nil, transformOptions{})
	require.NoError(t, err)
	assert.Equal(t, "in/book.m4b", gotPath)
	last := tags[len(tags)-1]
	assert.Equal(t, plannedTag{Field: "existing", Key: "existing tags",
		Value: "kept 2 existing items, rewrote 1 conflicting (----:com.apple.iTunes:LANGUAGE), replaced 1 at zentag's keys"}, last)
	assert.Equal(t, "Existing tags: "+last.Value+"\n", existingTagsLine(&itemPlan{Tags: tags}))

	meta.Tracks = append(meta.Tracks, metadata.Track{Path: "in/two.m4b", Container: "M4B", Codec: "AAC"})
	tags, _, err = plannedTagsFromTagwrite(meta, nil, transformOptions{})
	require.NoError(t, err)
	assert.Contains(t, tags[len(tags)-1].Value, "in book.m4b (each file is merged the same way)")

	existingTagDecisions = func(string, tagwrite.Format, tagwrite.Input, bool) ([]tagwrite.Decision, error) {
		return nil, errors.New("unreadable")
	}
	tags, _, err = plannedTagsFromTagwrite(meta, nil, transformOptions{})
	require.NoError(t, err)
	assert.NotEqual(t, "existing", tags[len(tags)-1].Field, "an unreadable file just has no row")
	assert.Empty(t, existingTagsLine(&itemPlan{Tags: tags}))
}
