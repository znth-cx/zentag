package tagwrite

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/internal/taglib"
)

// TestDecide covers every merge rule and exclusion per format.
func TestDecide(t *testing.T) {
	full := fullMeta()
	noPub := fullMeta()
	noPub.Publisher = nil
	tests := []struct {
		name   string
		f      Format
		meta   *metadata.Metadata
		extra  []string
		embed  bool
		it     existing
		action Action
		field  string
	}{
		// (c) items zentag neither writes nor reads as a field
		{"m4b unknown ©too", M4B, full, nil, false, existing{key: "©too", values: []string{"Encoded by RipperX"}}, ActionKeep, ""},
		{"m4b unknown freeform", M4B, full, nil, false, existing{key: "----:com.example:FOO", values: []string{"x"}}, ActionKeep, ""},
		{"m4b SUBTITLE not written", M4B, full, nil, false, existing{key: freeform + "SUBTITLE", values: []string{"Other"}}, ActionKeep, ""},
		// exclusions from (b)
		{"m4b CDEK greedy", M4B, full, nil, false, existing{key: "CDEK", values: []string{"B00JUNK123"}}, ActionKeep, ""},
		{"m4b AUDIBLE_ASIN greedy", M4B, full, nil, false, existing{key: freeform + "AUDIBLE_ASIN", values: []string{"B0"}}, ActionKeep, ""},
		{"m4b ©cmt description fallback", M4B, full, nil, false, existing{key: "©cmt", values: []string{"Ripped by X"}}, ActionKeep, ""},
		{"mp3 TXXX:AUDIBLE_ASIN greedy", MP3, full, nil, false, existing{key: "TXXX:AUDIBLE_ASIN", values: []string{"B0"}}, ActionKeep, ""},
		{"flac COMMENT description fallback", FLAC, full, nil, false, existing{key: "COMMENT", values: []string{"Ripped by X"}}, ActionKeep, ""},
		{"flac AUDIBLE_ASIN greedy", FLAC, full, nil, false, existing{key: "AUDIBLE_ASIN", values: []string{"B0"}}, ActionKeep, ""},
		{"no zentag value", M4B, noPub, nil, false, existing{key: "©pub", values: []string{"Other Pub"}}, ActionKeep, metadata.FieldPublisher},
		{"raw source item", M4B, full, nil, false, existing{key: freeform + "AUTHOR", raw: true}, ActionKeep, metadata.FieldAuthor},
		// (a) zentag's own keys
		{"m4b ©nam", M4B, full, nil, false, existing{key: "©nam", values: []string{"Old"}}, ActionReplace, metadata.FieldTitle},
		{"m4b freeform case folds", M4B, full, nil, false, existing{key: "----:com.apple.iTunes:series", values: []string{"x"}}, ActionReplace, metadata.FieldSeries},
		{"m4b raw ©day", M4B, full, nil, false, existing{key: "©day", raw: true}, ActionReplace, metadata.FieldYear},
		{"m4b covr", M4B, full, nil, false, existing{key: "covr", raw: true}, ActionReplace, metadata.FieldCover},
		{"m4b disk kept: zentag does not handle discs", M4B, full, nil, false, existing{key: "disk", raw: true}, ActionKeep, FieldDisc},
		{"mp3 TPOS kept", MP3, full, nil, false, existing{key: "TPOS", values: []string{"1/2"}}, ActionKeep, FieldDisc},
		{"m4b extra tag key", M4B, full, []string{"©too=x"}, false, existing{key: "©too", values: []string{"y"}}, ActionReplace, ""},
		{"mp3 COMM", MP3, full, nil, false, existing{key: "COMM", values: []string{"Ripped by X"}}, ActionReplace, metadata.FieldDescription},
		{"mp3 TXXX case folds", MP3, full, nil, false, existing{key: "TXXX:Series", values: []string{"x"}}, ActionReplace, metadata.FieldSeries},
		{"mp3 APIC with embed", MP3, full, nil, true, existing{key: "APIC", raw: true}, ActionReplace, metadata.FieldCover},
		{"flac ARTIST", FLAC, full, nil, false, existing{key: "ARTIST", values: []string{"x"}}, ActionReplace, metadata.FieldAuthor},
		{"flac DATE", FLAC, full, nil, false, existing{key: "DATE", values: []string{"2019-05-01"}}, ActionReplace, metadata.FieldYear},
		// (b) another tagger's freeforms compete by name (MediaInfo ignores the mean)
		{"m4b tone SERIES differs", M4B, full, nil, false, existing{key: "----:com.pilabor.tone:SERIES", values: []string{"Other"}}, ActionRewrite, metadata.FieldSeries},
		{"m4b tone LANGUAGE differs", M4B, full, nil, false, existing{key: "----:com.pilabor.tone:LANGUAGE", values: []string{"English"}}, ActionRewrite, metadata.FieldLanguage},
		{"m4b tone AUTHOR equal", M4B, full, nil, false, existing{key: "----:com.pilabor.tone:AUTHOR", values: []string{wantAuthor}}, ActionKeep, metadata.FieldAuthor},
		{"m4b Title freeform shows as title", M4B, full, nil, false, existing{key: "----:com.pilabor.tone:Title", values: []string{"Other"}}, ActionRewrite, metadata.FieldTitle},
		{"m4b PERFORMER freeform shows as author", M4B, full, nil, false, existing{key: "----:com.x:PERFORMER", values: []string{"Other"}}, ActionRewrite, metadata.FieldAuthor},
		{"m4b tone AUDIBLE_ASIN greedy", M4B, full, nil, false, existing{key: "----:com.pilabor.tone:AUDIBLE_ASIN", values: []string{"B0"}}, ActionKeep, ""},
		{"m4b tone PART is not SERIES-PART", M4B, full, nil, false, existing{key: "----:com.pilabor.tone:PART", values: []string{"9"}}, ActionKeep, ""},
		{"m4b tone PUBLISHER, no zentag value", M4B, noPub, nil, false, existing{key: "----:com.pilabor.tone:PUBLISHER", values: []string{"Other"}}, ActionKeep, metadata.FieldPublisher},
		// (b) other locations of written fields
		{"m4b legacy AUTHOR equal", M4B, full, nil, false, existing{key: freeform + "AUTHOR", values: []string{wantAuthor}}, ActionKeep, metadata.FieldAuthor},
		{"m4b legacy AUTHOR equal after grammar", M4B, full, nil, false, existing{key: freeform + "AUTHOR", values: []string{` Jane Doe\; Jr ; Max \\ Mustermann `}}, ActionKeep, metadata.FieldAuthor},
		{"m4b legacy AUTHOR split over data children", M4B, full, nil, false, existing{key: freeform + "AUTHOR", values: []string{`Jane Doe\; Jr`, `Max \\ Mustermann`}}, ActionKeep, metadata.FieldAuthor},
		{"m4b legacy Author differs", M4B, full, nil, false, existing{key: "----:com.apple.iTunes:Author", values: []string{"Someone"}}, ActionRewrite, metadata.FieldAuthor},
		{"m4b legacy author order differs", M4B, full, nil, false, existing{key: freeform + "AUTHOR", values: []string{`Max \\ Mustermann;Jane Doe\; Jr`}}, ActionRewrite, metadata.FieldAuthor},
		{"m4b legacy NARRATOR differs", M4B, full, nil, false, existing{key: freeform + "NARRATOR", values: []string{"Other"}}, ActionRewrite, metadata.FieldNarrator},
		{"m4b legacy LANGUAGE differs", M4B, full, nil, false, existing{key: freeform + "LANGUAGE", values: []string{"French"}}, ActionRewrite, metadata.FieldLanguage},
		{"m4b legacy LANGUAGE equal", M4B, full, nil, false, existing{key: freeform + "LANGUAGE", values: []string{"fra"}}, ActionKeep, metadata.FieldLanguage},
		{"m4b ©pub differs", M4B, full, nil, false, existing{key: "©pub", values: []string{"Other Pub"}}, ActionRewrite, metadata.FieldPublisher},
		{"m4b ©pub equal", M4B, full, nil, false, existing{key: "©pub", values: []string{" Pub House "}}, ActionKeep, metadata.FieldPublisher},
		{"m4b ldes differs", M4B, full, nil, false, existing{key: "ldes", values: []string{"Something else"}}, ActionRewrite, metadata.FieldDescription},
		{"m4b ldes equal after hygiene", M4B, full, nil, false, existing{key: "ldes", values: []string{"Line one.\r\nLine two."}}, ActionKeep, metadata.FieldDescription},
		{"mp3 TXXX:AUTHOR differs", MP3, full, nil, false, existing{key: "TXXX:AUTHOR", values: []string{"Someone"}}, ActionRewrite, metadata.FieldAuthor},
		{"mp3 TXXX:PUBLISHER equal", MP3, full, nil, false, existing{key: "TXXX:PUBLISHER", values: []string{"Pub House"}}, ActionKeep, metadata.FieldPublisher},
		{"mp3 TXXX:LANGUAGE differs", MP3, full, nil, false, existing{key: "TXXX:LANGUAGE", values: []string{"eng"}}, ActionRewrite, metadata.FieldLanguage},
		{"mp3 TYER same year", MP3, full, nil, false, existing{key: "TYER", values: []string{"2019"}}, ActionKeep, metadata.FieldYear},
		{"mp3 TYER other year", MP3, full, nil, false, existing{key: "TYER", values: []string{"2018"}}, ActionRewrite, metadata.FieldYear},
		{"mp3 TXXX:DESCRIPTION differs", MP3, full, nil, false, existing{key: "TXXX:DESCRIPTION", values: []string{"x"}}, ActionRewrite, metadata.FieldDescription},
		{"mp3 described COMM", MP3, full, nil, false, existing{key: "COMM:ID3v1 Comment", values: []string{"Ripped by X"}}, ActionKeep, ""},
		{"mp3 APIC kept", MP3, full, nil, false, existing{key: "APIC", raw: true}, ActionKeep, ""},
		{"mp3 PRIV kept", MP3, full, nil, false, existing{key: "PRIV", raw: true}, ActionKeep, ""},
		{"flac PERFORMER differs", FLAC, full, nil, false, existing{key: "PERFORMER", values: []string{"Other"}}, ActionRewrite, metadata.FieldNarrator},
		{"flac PERFORMER equal", FLAC, full, nil, false, existing{key: "PERFORMER", values: []string{"John Smith;Kate Reading"}}, ActionKeep, metadata.FieldNarrator},
		{"flac ORGANIZATION differs", FLAC, full, nil, false, existing{key: "ORGANIZATION", values: []string{"X"}}, ActionRewrite, metadata.FieldPublisher},
		{"flac ENCODER kept", FLAC, full, nil, false, existing{key: "ENCODER", values: []string{"Lavf"}}, ActionKeep, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			vals := Values(tt.f, Input{Meta: tt.meta, Extra: tt.extra})
			d := decide(tt.f, vals, tt.extra, tt.embed, tt.it)
			assert.Equal(t, tt.action, d.Action, d.Reason)
			assert.Equal(t, tt.field, d.Field, d.Reason)
			assert.Equal(t, tt.it.key, d.Key)
			assert.NotEmpty(t, d.Reason)
		})
	}
}

// TestSameValue: the RULES §4 multi-value grammar, trimming and year matching.
func TestSameValue(t *testing.T) {
	tests := []struct {
		field  string
		stored []string
		want   string
		same   bool
	}{
		{metadata.FieldAuthor, []string{"A;B"}, "A;B", true},
		{metadata.FieldAuthor, []string{" A ; B "}, "A;B", true},
		{metadata.FieldAuthor, []string{"A", "B"}, "A;B", true},
		{metadata.FieldAuthor, []string{`A\;B`}, "A;B", false},
		{metadata.FieldAuthor, []string{`A\\B`}, `A\\B`, true},
		{metadata.FieldAuthor, []string{"A;;B"}, "A;B", true},
		{metadata.FieldAuthor, []string{"B;A"}, "A;B", false},
		{metadata.FieldYear, []string{"2019-05-01"}, "2019", true},
		{metadata.FieldYear, []string{"2019"}, "2019", true},
		{metadata.FieldYear, []string{"2018"}, "2019", false},
		{metadata.FieldYear, []string{"soon"}, "2019", false},
		{metadata.FieldTitle, []string{" T "}, "T", true},
		{metadata.FieldTitle, []string{"T", "T"}, "T", false},
		{metadata.FieldTitle, []string{"t"}, "T", false},
		{metadata.FieldLanguage, []string{"English"}, "eng", false},
	}
	for _, tt := range tests {
		assert.Equal(t, tt.same, sameValue(tt.field, tt.stored, tt.want), "%s %q vs %q", tt.field, tt.stored, tt.want)
	}
}

// atom builds a whole ilst child atom with one UTF-8 data child.
func atom(name, text string) []byte {
	data := append([]byte{0, 0, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0}, text...)
	data = append([]byte{0, 0, 0, byte(8 + len(data)), 'd', 'a', 't', 'a'}, data...)
	return append(append([]byte{0, 0, 0, byte(8 + len(data))}, name...), data...)
}

// TestMergeM4B: written items, rewritten conflicts, kept items carried as their atoms (raw ones byte-exact), and an
// unparsed item reported twice riding along with its atom.
func TestMergeM4B(t *testing.T) {
	in := Input{Meta: fullMeta(), Version: "v"}
	written, err := M4BItems(in, []byte{0xff, 0xd8, 0xff}, taglib.CoverJPEG)
	require.NoError(t, err)
	rawNameless := []byte{0, 0, 0, 12, '-', '-', '-', '-', 0, 0, 0, 0}
	rawNUL := []byte{0, 0, 0, 8, 0, 'a', 'b', 'c'}
	existingItems := []taglib.MP4Item{
		{Key: "©nam", Type: taglib.MP4TypeText, Values: []string{"Old"}},
		{Key: "©too", Type: taglib.MP4TypeText, Values: []string{"  Encoder "}},
		{Key: "tmpo", Type: taglib.MP4TypeInt, Values: []string{"120"}},
		{Key: freeform + "NARRATOR", Type: taglib.MP4TypeText, Values: []string{"Someone"}},
		{Key: freeform + "AUTHOR", Type: taglib.MP4TypeText, Values: []string{wantAuthor}},
		{Key: "covr", Type: taglib.MP4TypeCover, Covers: []taglib.MP4Cover{{Format: taglib.CoverPNG, Data: []byte{1}}}},
		{Key: "----:com.apple.iTunes:", Type: taglib.MP4TypeVoid, Unparsed: true, Raw: rawNameless},
		{Key: "raw:00616263", Type: taglib.MP4TypeVoid, Unparsed: true, Raw: rawNUL},
		{Key: "\x00abc", Type: taglib.MP4TypeVoid, Unparsed: true, Raw: rawNUL},
		{Key: "huge", Type: taglib.MP4TypeVoid, Unparsed: true},
	}
	atoms := map[string][]byte{
		"©nam": atom("©nam", "Old"), "©too": atom("©too", "  Encoder "), "tmpo": {0, 0, 0, 8, 't', 'm', 'p', 'o'},
		freeform + "NARRATOR": {1}, freeform + "AUTHOR": {2}, "covr": {3},
		"----:com.apple.iTunes:": rawNameless, "raw:00616263": rawNUL,
	}
	m := MergeM4B(in, written, existingItems, atoms)

	keys := func(items []taglib.MP4Item) []string {
		var out []string
		for _, it := range items {
			out = append(out, it.Key)
		}
		return out
	}
	assert.Equal(t, []string{"©too", "tmpo", freeform + "AUTHOR", "----:com.apple.iTunes:", "raw:00616263", "\x00abc"}, keys(m.Kept))
	assert.Equal(t, []string{"©too", "tmpo", freeform + "AUTHOR", "----:com.apple.iTunes:", "raw:00616263"}, keys(m.Carry))
	for _, c := range m.Carry {
		assert.Equal(t, atoms[c.Key], c.Raw, c.Key)
		assert.Equal(t, taglib.MP4ItemType(0), c.Type, "carried as a raw atom")
	}
	require.Len(t, m.Written, len(written)+1)
	last := m.Written[len(m.Written)-1]
	assert.Equal(t, taglib.MP4Item{Key: freeform + "NARRATOR", Type: taglib.MP4TypeText, Values: []string{wantNarrator}}, last, "rewritten at its own key")
	assert.Len(t, m.Items(), len(m.Written)+len(m.Carry))

	actions := map[string]Action{}
	for _, d := range m.Decisions {
		actions[d.Key] = d.Action
	}
	assert.Equal(t, map[string]Action{
		"©nam": ActionReplace, "©too": ActionKeep, "tmpo": ActionKeep, freeform + "NARRATOR": ActionRewrite,
		freeform + "AUTHOR": ActionKeep, "covr": ActionReplace, "----:com.apple.iTunes:": ActionKeep,
		"raw:00616263": ActionKeep, "huge": ActionRemove,
	}, actions)
	s := Summarize(m.Decisions)
	assert.Equal(t, Summary{Kept: 5, Rewritten: 1, Replaced: 2, Removed: 1, RewrittenKeys: []string{freeform + "NARRATOR"}, RemovedKeys: []string{"huge"}}, s)
	assert.Equal(t, "kept 5 existing items, rewrote 1 conflicting (----:com.apple.iTunes:NARRATOR), replaced 2 at zentag's keys, removed 1 (huge)", s.String())
}

// TestMergeM4B_MdtaItems: an mdta ilst's index-named children come back from TagLib without a key; they cannot be
// written as ilst items, so the merge removes them and says why.
func TestMergeM4B_MdtaItems(t *testing.T) {
	in := Input{Meta: fullMeta()}
	m := MergeM4B(in, nil, []taglib.MP4Item{{Key: "", Unparsed: true, Raw: []byte{0, 0, 0, 8, 0, 0, 0, 1}}}, map[string][]byte{"": {0, 0, 0, 8, 0, 0, 0, 1}})
	assert.Empty(t, m.Kept)
	assert.Empty(t, m.Carry)
	require.Len(t, m.Decisions, 1)
	assert.Equal(t, ActionRemove, m.Decisions[0].Action)
	assert.Contains(t, m.Decisions[0].Reason, "mdta")
}

// TestMergeMP3: kept frames by position (APIC, PRIV, described COMM), rewritten TXXX keeps its description spelling,
// a duplicate goes; with embed_cover_multifile the APIC makes way.
func TestMergeMP3(t *testing.T) {
	in := Input{Meta: fullMeta(), Version: "v"}
	written, err := MP3Frames(in)
	require.NoError(t, err)
	existingFrames := []taglib.ID3Frame{
		{ID: "TIT2", Text: []string{"Old"}},
		{ID: "APIC", Raw: []byte("APIC...")},
		{ID: "TXXX", Description: "Author", Text: []string{"Someone"}},
		{ID: "TXXX", Description: "AUTHOR", Text: []string{"Someone else"}},
		{ID: "COMM", Language: "eng", Description: "ID3v1 Comment", Text: []string{"Ripped by X"}},
		{ID: "COMM", Language: "eng", Text: []string{"old description"}},
		{ID: "PRIV", Raw: []byte("PRIV...")},
		{ID: "TENC", Text: []string{"RipperX"}},
	}
	m := MergeMP3(in, written, existingFrames, false)
	assert.Equal(t, []int{1, 4, 6, 7}, m.Keep)
	assert.Equal(t, []taglib.ID3Frame{existingFrames[1], existingFrames[4], existingFrames[6], existingFrames[7]}, m.Kept)
	require.Len(t, m.Written, len(written)+1)
	assert.Equal(t, taglib.ID3Frame{ID: "TXXX", Description: "Author", Text: []string{wantAuthor}, Encoding: taglib.ID3UTF8}, m.Written[len(written)])
	assert.Equal(t, ActionRemove, m.Decisions[3].Action, m.Decisions[3].Reason)

	m = MergeMP3(in, written, existingFrames, true)
	assert.Equal(t, []int{4, 6, 7}, m.Keep, "embed_cover_multifile replaces the APIC")
}

// TestMergeFLAC: kept fields verbatim, rewritten ones at their own key, zentag's own keys replaced.
func TestMergeFLAC(t *testing.T) {
	in := Input{Meta: fullMeta(), Version: "v"}
	written, err := FLACFields(in)
	require.NoError(t, err)
	existingFields := map[string][]string{
		"TITLE": {"Old"}, "COMMENT": {" Ripped by X\r\n"}, "ENCODER": {"Lavf"}, "PERFORMER": {"Other"},
		"ORGANIZATION": {"Pub House"}, "TRACKTOTAL": {"9"},
	}
	m := MergeFLAC(in, written, existingFields)
	assert.Equal(t, map[string][]string{"COMMENT": {" Ripped by X\r\n"}, "ENCODER": {"Lavf"}, "ORGANIZATION": {"Pub House"}}, m.Kept)
	assert.Equal(t, []string{wantNarrator}, m.Written["PERFORMER"])
	assert.Equal(t, written["TITLE"], m.Written["TITLE"])
	assert.Len(t, m.Written, len(written)+1)
	assert.Len(t, m.Decisions, len(existingFields))
}

// TestIsWrittenKey: the field tables, covr and extra_tags, with each format's case folding.
func TestIsWrittenKey(t *testing.T) {
	assert.True(t, IsWrittenKey(M4B, "desc", nil))
	assert.True(t, IsWrittenKey(M4B, "covr", nil))
	assert.True(t, IsWrittenKey(M4B, "----:com.apple.iTunes:zentag", nil))
	assert.False(t, IsWrittenKey(M4B, "©cmt", nil))
	assert.False(t, IsWrittenKey(M4B, freeform+"SUBTITLE", nil))
	assert.True(t, IsWrittenKey(M4B, "©cmt", []string{"©cmt="}), "an extra tag claims its key even when empty")
	assert.True(t, IsWrittenKey(MP3, "TXXX:series", nil))
	assert.True(t, IsWrittenKey(MP3, "COMM", nil))
	assert.False(t, IsWrittenKey(MP3, "COMM:ID3v1 Comment", nil))
	assert.True(t, IsWrittenKey(FLAC, "description", nil))
	assert.False(t, IsWrittenKey(FLAC, "COMMENT", nil))
}
