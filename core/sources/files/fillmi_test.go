package files

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/znth-cx/zentag/core/mediainfo"
	"github.com/znth-cx/zentag/core/metadata"
)

func TestFillFromMediaInfo_OnlyEmptyFieldsFromTagsAndExtras(t *testing.T) {
	m := &metadata.Metadata{Title: "Kept", Language: "eng"}
	fillFromMediaInfo(m, mediainfo.TagSet{
		Title: "Other", Genre: []string{"Fiction"}, ISBN: "9780306406157", Language: "en",
		Extra: map[string]string{"artist": "Jane Doe", "composer": "John Smith", "date": "2021-03-04"},
	})
	assert.Equal(t, "Kept", m.Title, "TagLib's value wins")
	assert.Equal(t, []string{"Jane Doe"}, m.Author, "mdta artist")
	assert.Equal(t, []string{"John Smith"}, m.Narrator, "mdta composer")
	assert.Equal(t, 2021, m.Year)
	assert.Equal(t, []string{"Fiction"}, m.Genre)
	assert.Equal(t, "9780306406157", m.ISBN)
	assert.Equal(t, "eng", m.Language)

	empty := &metadata.Metadata{}
	fillFromMediaInfo(empty, mediainfo.TagSet{Extra: map[string]string{"date": "abcd"}})
	assert.Zero(t, empty.Year)
}
