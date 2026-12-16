package ruleset

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/metadata"
	"github.com/znth-cx/zentag/core/naming"
	"github.com/znth-cx/zentag/core/plan"
)

func rulesOf(vs []Violation) map[string]bool {
	m := map[string]bool{}
	for _, v := range vs {
		m[v.Rule] = true
	}
	return m
}

// m4bItem is a compliant single-M4B item laid out on disk in a temp dir, so file-system rules can run.
func m4bItem(t *testing.T) *metadata.Metadata {
	t.Helper()
	meta := &metadata.Metadata{
		Author:     []string{"Brandon Sanderson"},
		Title:      "The Way of Kings",
		Year:       2010,
		Narrator:   []string{"Michael Kramer"},
		Language:   "eng",
		ISBN:       "9780306406157",
		Source:     metadata.ReleaseSourceWEB,
		CoverImage: noiseJPEG(t, 500, 500, 50),
		Tracks: []metadata.Track{{Container: "M4B", Codec: "AAC", Bitrate: 64, DurationMs: 3_600_000,
			Chapters: []metadata.Chapter{{Title: "One", Start: 0, End: 30 * time.Minute}, {Title: "Two", Start: 30 * time.Minute, End: time.Hour}}}},
	}
	dir, err := naming.DirectoryName(context.Background(), meta)
	require.NoError(t, err)
	meta.OriginalPath = filepath.Join(t.TempDir(), dir)
	require.NoError(t, os.MkdirAll(meta.OriginalPath, 0o755))
	meta.Tracks[0].Path = filepath.Join(meta.OriginalPath, dir+".m4b")
	require.NoError(t, os.WriteFile(meta.Tracks[0].Path, nil, 0o644))
	return meta
}

// mp3Item is a compliant two-file MP3 item on disk with a JPEG cover.jpg.
func mp3Item(t *testing.T) *metadata.Metadata {
	t.Helper()
	meta := &metadata.Metadata{
		Author:   []string{"Some Author"},
		Title:    "Example Title",
		Year:     2019,
		Narrator: []string{"Some Narrator"},
		Language: "eng",
		ASIN:     "B002V0QK4C",
		Source:   metadata.ReleaseSourceWEB,
		Tracks: []metadata.Track{
			{PartNumber: 1, Codec: "MP3", Bitrate: 128},
			{PartNumber: 2, Codec: "MP3", Bitrate: 128},
		},
	}
	ctx := context.Background()
	dir, err := naming.DirectoryName(ctx, meta)
	require.NoError(t, err)
	meta.OriginalPath = filepath.Join(t.TempDir(), dir)
	require.NoError(t, os.MkdirAll(meta.OriginalPath, 0o755))
	for i := range meta.Tracks {
		name, err := naming.TrackName(ctx, meta, i)
		require.NoError(t, err)
		meta.Tracks[i].Path = filepath.Join(meta.OriginalPath, name+".mp3")
		require.NoError(t, os.WriteFile(meta.Tracks[i].Path, nil, 0o644))
	}
	meta.CoverImage = noiseJPEG(t, 500, 500, 50)
	require.NoError(t, os.WriteFile(filepath.Join(meta.OriginalPath, "cover.jpg"), meta.CoverImage, 0o644))
	return meta
}

func boolPtr(b bool) *bool { return &b }

// TestRules11_PassAndFail gives every rule id one passing and one failing input.
func TestRules11_PassAndFail(t *testing.T) {
	ctx := context.Background()
	type rcase struct {
		pass, fail func(t *testing.T) []Violation
	}
	cases := map[string]rcase{
		RulePrimaryKeys: {
			pass: func(t *testing.T) []Violation { return CheckPrimaryKeys(&metadata.Metadata{ASIN: "B002V0QK4C"}) },
			fail: func(t *testing.T) []Violation { return CheckPrimaryKeys(&metadata.Metadata{ASIN: "NOT-AN-ASIN"}) },
		},
		RuleISBNPrefer13: {
			pass: func(t *testing.T) []Violation { return CheckPrimaryKeys(&metadata.Metadata{ISBN: "9780306406157"}) },
			fail: func(t *testing.T) []Violation { return CheckPrimaryKeys(&metadata.Metadata{ISBN: "0-306-40615-2"}) },
		},
		RuleISBNEdition: {
			pass: func(t *testing.T) []Violation {
				return CheckPrimaryKeys(&metadata.Metadata{ISBN: "9780306406157", Audnexus: &metadata.AudnexusInfo{ISBN: "9780765326355"}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckPrimaryKeys(&metadata.Metadata{ISBN: "9780306406157", Audnexus: &metadata.AudnexusInfo{ISBN: "0306406152"}})
			},
		},
		RuleNaming: {
			pass: func(t *testing.T) []Violation { return CheckNaming(ctx, m4bItem(t)) },
			fail: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.OriginalPath = filepath.Join(filepath.Dir(m.OriginalPath), "Wrong Name")
				return CheckNaming(ctx, m)
			},
		},
		RuleTitleCase: {
			pass: func(t *testing.T) []Violation { return CheckTitle(&metadata.Metadata{Title: "The NASA Files"}) },
			fail: func(t *testing.T) []Violation { return CheckTitle(&metadata.Metadata{Title: "the nasa files"}) },
		},
		RuleTitleHasSubtitle: {
			pass: func(t *testing.T) []Violation {
				return CheckTitle(&metadata.Metadata{Title: "Dune", Subtitle: "A Novel"})
			},
			fail: func(t *testing.T) []Violation {
				return CheckTitle(&metadata.Metadata{Title: "Dune: A Novel", Subtitle: "A Novel"})
			},
		},
		RulePrimaryOnly: {
			pass: func(t *testing.T) []Violation {
				return CheckPrimaryOnly(&metadata.Metadata{Author: []string{"Jane Doe; Jr", "John Roe"}}) // decoded from "Jane Doe\; Jr;John Roe"
			},
			fail: func(t *testing.T) []Violation {
				return CheckPrimaryOnly(&metadata.Metadata{Narrator: []string{"Jane Doe and John Roe"}})
			},
		},
		RuleLanguage: {
			pass: func(t *testing.T) []Violation {
				return CheckLanguage(&metadata.Metadata{Language: "fra", Tracks: []metadata.Track{{Container: "M4B"}},
					Provenance: map[string]metadata.FieldSource{metadata.FieldLanguage: {Location: "mdhd", Raw: []string{"fra"}}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckLanguage(&metadata.Metadata{Language: "eng", Tracks: []metadata.Track{{Codec: "MP3"}},
					Provenance: map[string]metadata.FieldSource{metadata.FieldLanguage: {Location: "TLAN", Raw: []string{"English"}}}})
			},
		},
		RuleYear: {
			pass: func(t *testing.T) []Violation { return CheckYear(&metadata.Metadata{Year: 2010}) },
			fail: func(t *testing.T) []Violation { return CheckYear(&metadata.Metadata{Year: 99}) },
		},
		RuleSource: {
			pass: func(t *testing.T) []Violation {
				return CheckSource(&metadata.Metadata{Source: metadata.ReleaseSourceCD})
			},
			fail: func(t *testing.T) []Violation { return CheckSource(&metadata.Metadata{}) },
		},
		RuleEdition: {
			pass: func(t *testing.T) []Violation {
				return CheckEdition(&metadata.Metadata{Edition: "Abridged", Audnexus: &metadata.AudnexusInfo{Edition: "Abridged"}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckEdition(&metadata.Metadata{Audnexus: &metadata.AudnexusInfo{Edition: "Abridged"}})
			},
		},
		RuleCodecToken: {
			pass: func(t *testing.T) []Violation { return CheckNaming(ctx, m4bItem(t)) },
			fail: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.Tracks[0].Codec = "USAC"
				m.OriginalPath = strings.Replace(m.OriginalPath, " AAC ", " xHE-AAC ", 1)
				return CheckNaming(ctx, m)
			},
		},
		RulePartNumberPadding: {
			pass: func(t *testing.T) []Violation { return CheckNaming(ctx, mp3Item(t)) },
			fail: func(t *testing.T) []Violation {
				m := mp3Item(t)
				m.Tracks[1].PartNumber = 10
				m.Tracks[0].Path = filepath.Join(m.OriginalPath, "1. Chapter 1 - Example Title (2019).mp3")
				return CheckNaming(ctx, m)
			},
		},
		RuleChapterName: {
			pass: func(t *testing.T) []Violation { return CheckNaming(ctx, mp3Item(t)) },
			fail: func(t *testing.T) []Violation {
				m := mp3Item(t)
				m.Tracks[0].Path = filepath.Join(m.OriginalPath, "1. Example Title (2019).mp3")
				return CheckNaming(ctx, m)
			},
		},
		RuleDiscNaming: {
			pass: func(t *testing.T) []Violation {
				m := mp3Item(t)
				m.Tracks[0].Path = filepath.Join(m.OriginalPath, "Disc 1", filepath.Base(m.Tracks[0].Path))
				return CheckNaming(ctx, m)
			},
			fail: func(t *testing.T) []Violation {
				m := mp3Item(t)
				m.Tracks[0].Path = filepath.Join(m.OriginalPath, "CD01", filepath.Base(m.Tracks[0].Path))
				return CheckNaming(ctx, m)
			},
		},
		RuleRequiredTags: {
			pass: func(t *testing.T) []Violation { return CheckRequiredTags(fullMeta()) },
			fail: func(t *testing.T) []Violation {
				m := fullMeta()
				m.Narrator = nil
				return CheckRequiredTags(m)
			},
		},
		RuleFormatSpecificTags: {
			pass: func(t *testing.T) []Violation {
				m := fullMeta()
				m.ASIN = "B002V0QK4C"
				m.Tracks = []metadata.Track{{Codec: "MP3"}}
				return CheckFormatSpecificTags(m)
			},
			fail: func(t *testing.T) []Violation {
				m := fullMeta()
				m.Tracks = []metadata.Track{{Codec: "FLAC"}}
				return CheckFormatSpecificTags(m)
			},
		},
		RuleTagVisibility: {
			pass: func(t *testing.T) []Violation {
				return CheckTagVisibility(&metadata.Metadata{Provenance: map[string]metadata.FieldSource{metadata.FieldNarrator: {Location: "©wrt", Visible: boolPtr(true)}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckTagVisibility(&metadata.Metadata{Provenance: map[string]metadata.FieldSource{metadata.FieldNarrator: {Location: "©wrt", Visible: boolPtr(false)}}})
			},
		},
		RuleTagLocation: {
			pass: func(t *testing.T) []Violation {
				return CheckTagLocation(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B"}},
					Provenance: map[string]metadata.FieldSource{metadata.FieldAuthor: {Location: "©ART"}, metadata.FieldSeries: {Location: "----:com.apple.iTunes:series"}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckTagLocation(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B"}},
					Provenance: map[string]metadata.FieldSource{metadata.FieldAuthor: {Location: "----:com.apple.iTunes:AUTHOR", Legacy: true}}})
			},
		},
		RuleTagSeparatorFormat: {
			pass: func(t *testing.T) []Violation {
				return CheckTagSeparators(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "FLAC"}},
					Provenance: map[string]metadata.FieldSource{metadata.FieldGenre: {Location: "GENRE", Raw: []string{`Sci\;Fi;Fantasy`}}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckTagSeparators(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "FLAC"}},
					Provenance: map[string]metadata.FieldSource{metadata.FieldGenre: {Location: "GENRE", Raw: []string{`Sci\Fi`}}}})
			},
		},
		RuleMultiValueAtoms: {
			pass: func(t *testing.T) []Violation {
				return CheckMultiValueAtoms(&metadata.Metadata{Provenance: map[string]metadata.FieldSource{metadata.FieldAuthor: {Location: "©ART", Raw: []string{"A;B"}}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckMultiValueAtoms(&metadata.Metadata{Provenance: map[string]metadata.FieldSource{metadata.FieldAuthor: {Location: "©ART", Raw: []string{"A", "B"}}}})
			},
		},
		RuleLegacyTags: {
			pass: func(t *testing.T) []Violation {
				return CheckLegacyTags(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "MP3"}}, FileTags: []metadata.TagItem{{Key: "TXXX:NARRATOR", Value: "x"}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckLegacyTags(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "MP3"}}, FileTags: []metadata.TagItem{{Key: "TXXX:AUTHOR", Value: "x"}}})
			},
		},
		RuleCover: {
			pass: func(t *testing.T) []Violation {
				return CheckCover(ctx, &metadata.Metadata{CoverImage: noiseJPEG(t, 500, 500, 50)})
			},
			fail: func(t *testing.T) []Violation { return CheckCover(ctx, &metadata.Metadata{}) },
		},
		RuleCoverSize: {
			pass: func(t *testing.T) []Violation { return coverSizeViolations("cover", 2_000_000) },
			fail: func(t *testing.T) []Violation { return coverSizeViolations("cover", 3<<20+1) },
		},
		RuleCoverPlacement: {
			pass: func(t *testing.T) []Violation { return CheckCoverPlacement(ctx, mp3Item(t)) },
			fail: func(t *testing.T) []Violation {
				m := mp3Item(t)
				require.NoError(t, os.Remove(filepath.Join(m.OriginalPath, "cover.jpg")))
				return CheckCoverPlacement(ctx, m)
			},
		},
		RuleCoverCount: {
			pass: func(t *testing.T) []Violation { return CheckCoverCount(&metadata.Metadata{CoverCount: 1}) },
			fail: func(t *testing.T) []Violation { return CheckCoverCount(&metadata.Metadata{CoverCount: 2}) },
		},
		RuleCoverQuality: {
			pass: func(t *testing.T) []Violation {
				return CheckCover(ctx, &metadata.Metadata{CoverImage: noiseJPEG(t, 500, 500, 50)})
			},
			fail: func(t *testing.T) []Violation {
				return CheckCover(ctx, &metadata.Metadata{CoverImage: noiseJPEG(t, 300, 300, 50)})
			},
		},
		RuleChapters: {
			pass: func(t *testing.T) []Violation { return CheckChapters(m4bItem(t)) },
			fail: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.Tracks[0].Chapters = nil
				return CheckChapters(m)
			},
		},
		RuleChaptersQTMissing: {
			pass: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.Tracks[0].ChapterKinds = []metadata.ChapterSource{metadata.ChapterSourceQT, metadata.ChapterSourceNero}
				return CheckChaptersQT(m)
			},
			fail: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.Tracks[0].ChapterKinds = []metadata.ChapterSource{metadata.ChapterSourceNero}
				return CheckChaptersQT(m)
			},
		},
		RuleChaptersInvalid: {
			pass: func(t *testing.T) []Violation { return CheckChaptersInvalid(m4bItem(t)) },
			fail: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.Tracks[0].Chapters[1].Start = 0
				return CheckChaptersInvalid(m)
			},
		},
		RuleAudnexusChapters: {
			pass: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.AudnexusChapterCount = 2
				return CheckAudnexusChapters(m)
			},
			fail: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.AudnexusChapterCount = 3
				return CheckAudnexusChapters(m)
			},
		},
		RuleM4BSplitFile: {
			pass: func(t *testing.T) []Violation {
				return CheckM4BSingleFile(&metadata.Metadata{Tracks: []metadata.Track{{Path: "Disc 1.m4b", Container: "M4B"}, {Path: "Disc 2.m4b", Container: "M4B"}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckM4BSingleFile(&metadata.Metadata{Tracks: []metadata.Track{{Path: "Part 1.m4b", Container: "M4B"}, {Path: "Part 2.m4b", Container: "M4B"}}})
			},
		},
		RuleNotInDirectory: {
			pass: func(t *testing.T) []Violation { return CheckNaming(ctx, m4bItem(t)) },
			fail: func(t *testing.T) []Violation {
				m := m4bItem(t)
				m.OriginalPath = m.Tracks[0].Path
				return CheckNaming(ctx, m)
			},
		},
		RuleExtraFiles: {
			pass: func(t *testing.T) []Violation { return CheckExtraFiles(ctx, m4bItem(t)) },
			fail: func(t *testing.T) []Violation {
				m := m4bItem(t)
				require.NoError(t, os.WriteFile(filepath.Join(m.OriginalPath, ".DS_Store"), nil, 0o644))
				return CheckExtraFiles(ctx, m)
			},
		},
		RuleFLACMD5: {
			pass: func(t *testing.T) []Violation {
				return CheckFLACMD5Info(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "FLAC", FLACMD5: "0123456789abcdef0123456789ABCDEF", FLACMD5Match: boolPtr(true)}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckFLACMD5Info(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "FLAC", FLACMD5: zeroMD5}}})
			},
		},
		RuleBitrate: {
			pass: func(t *testing.T) []Violation {
				return CheckBitrate(&metadata.Metadata{Tracks: []metadata.Track{{Bitrate: 64}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckBitrate(&metadata.Metadata{Tracks: []metadata.Track{{Bitrate: 48}}})
			},
		},
		RuleLossyContainer: {
			pass: func(t *testing.T) []Violation {
				return CheckLossyContainer(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B", Codec: "AAC"}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckLossyContainer(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "MP3"}}})
			},
		},
		RuleLossyTranscode: {
			pass: func(t *testing.T) []Violation {
				return CheckLossyTranscode(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B", Codec: "AAC"}}, FileTags: []metadata.TagItem{{Key: "©too", Value: "Lavf60.16.100"}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckLossyTranscode(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B", Codec: "AAC"}}, FileTags: []metadata.TagItem{{Key: "©too", Value: "LAME 3.100"}}})
			},
		},
		RuleMixedFormat: {
			pass: func(t *testing.T) []Violation {
				return CheckMixedFormat(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "MP3"}, {Codec: "MP3"}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckMixedFormat(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "MP3"}, {Codec: "FLAC"}}})
			},
		},
		RuleAtmosSlot: {
			pass: func(t *testing.T) []Violation {
				return CheckAtmosSlot(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B", Codec: "AAC"}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckAtmosSlot(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B", Codec: "DDP"}}})
			},
		},
		RuleDolbyNotAtmos: {
			pass: func(t *testing.T) []Violation {
				return CheckDolbyAtmos(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B", Codec: "DDP", Atmos: ptr(true)}}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckDolbyAtmos(&metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B", Codec: "DDP", Atmos: ptr(false)}}})
			},
		},
		RuleBannedContent: {
			pass: func(t *testing.T) []Violation { return CheckBannedContent(fullMeta()) },
			fail: func(t *testing.T) []Violation {
				return CheckBannedContent(&metadata.Metadata{Author: []string{"J.R.R. Tolkien"}})
			},
		},
		RulePublicDomain: {
			pass: func(t *testing.T) []Violation {
				return CheckPublicDomain(&metadata.Metadata{Publisher: []string{"Tor"}})
			},
			fail: func(t *testing.T) []Violation {
				return CheckPublicDomain(&metadata.Metadata{Publisher: []string{"LibriVox"}})
			},
		},
	}

	for _, id := range RuleIDs {
		c, ok := cases[id]
		if !assert.True(t, ok, "rule %q has no pass/fail case", id) {
			continue
		}
		t.Run(id, func(t *testing.T) {
			assert.False(t, rulesOf(c.pass(t))[id], "pass input reported %q", id)
			fail := c.fail(t)
			require.True(t, rulesOf(fail)[id], "fail input did not report %q: %+v", id, fail)
			for _, v := range fail {
				if v.Rule == id {
					assert.NotEmpty(t, v.Message)
					assert.Contains(t, []Severity{SeverityTrumpable, SeverityUpgradable, SeverityProhibited, SeverityWarn}, v.Severity)
				}
			}
		})
	}
	assert.Len(t, cases, len(RuleIDs), "a case exists for a rule id missing from RuleIDs")
}

func TestRuleIDs_UniqueAndFixableTable(t *testing.T) {
	seen := map[string]bool{}
	for _, id := range RuleIDs {
		assert.False(t, seen[id], "duplicate rule id %q", id)
		seen[id] = true
	}
	assert.True(t, IsFixable(RuleNaming))
	assert.True(t, IsFixable(RuleTagSeparatorFormat))
	assert.False(t, IsFixable(RuleBitrate))
	assert.False(t, IsFixable(RulePrimaryKeys), "primary_keys needs user input, transform cannot fix it")
	assert.False(t, IsFixable(RuleDiscNaming), "disc releases are out of scope: transform refuses them")
	assert.False(t, IsFixable(RuleLegacyTags), "transform keeps existing tags")
	assert.False(t, IsFixable("no_such_rule"))
}

// TestValidate_EmitsOnlyKnownRuleIDs guards drift between emitted ids and RuleIDs (report ordering relies on it).
func TestValidate_EmitsOnlyKnownRuleIDs(t *testing.T) {
	known := map[string]bool{}
	for _, id := range RuleIDs {
		known[id] = true
	}
	m := fullyBrokenMeta()
	m.Provenance = map[string]metadata.FieldSource{metadata.FieldAuthor: {Location: "AUTHOR", Legacy: true, Raw: []string{`a\x`, "b"}, Visible: boolPtr(false)}}
	m.CoverCount = 3
	m.Tracks[0].ChapterKinds = []metadata.ChapterSource{metadata.ChapterSourceNero}
	for _, v := range Validate(context.Background(), m) {
		assert.True(t, known[v.Rule], "unknown rule id %q", v.Rule)
	}
}

func TestViolation_JSONKeepsV1KeysAndAddsNew(t *testing.T) {
	data, err := json.Marshal(newViolation(RuleNaming, SeverityTrumpable, "m").withField("title").withHint("h"))
	require.NoError(t, err)
	assert.JSONEq(t, `{"Rule":"naming","Severity":"trumpable","Message":"m","Field":"title","Fixable":true,"Hint":"h"}`, string(data))

	data, err = json.Marshal(Violation{Rule: "bitrate", Severity: SeverityUpgradable, Message: "m"})
	require.NoError(t, err)
	assert.JSONEq(t, `{"Rule":"bitrate","Severity":"upgradable","Message":"m","Fixable":false}`, string(data))
}

func TestValidatePlan_BareSingleFileInputValidatesPlannedDirectory(t *testing.T) {
	ctx := context.Background()
	m := m4bItem(t)
	m.OriginalPath = m.Tracks[0].Path // input is a bare file: "single file must be inside a directory" fires on the input...
	assert.True(t, rulesOf(Validate(ctx, m))[RuleNotInDirectory])

	p, err := plan.Build(ctx, m)
	require.NoError(t, err)
	got := ValidatePlan(ctx, m, p) // ...but not on the planned output
	assert.Empty(t, got)
}

func TestValidatePlan_MultiFLACDifferingBitratesIsClean(t *testing.T) {
	ctx := context.Background()
	m := &metadata.Metadata{
		Author: []string{"A"}, Title: "Book", Year: 2020, Narrator: []string{"N"}, Language: "eng", ASIN: "B002V0QK4C",
		Source:     metadata.ReleaseSourceWEB,
		CoverImage: noiseJPEG(t, 500, 500, 50),
		Tracks: []metadata.Track{
			{Path: "in/a.flac", PartNumber: 1, Codec: "FLAC", Bitrate: 700},
			{Path: "in/b.flac", PartNumber: 2, Codec: "FLAC", Bitrate: 950},
		},
	}
	p, err := plan.Build(ctx, m)
	require.NoError(t, err)
	assert.Empty(t, ValidatePlan(ctx, m, p))
}

func TestValidatePlan_FlagsMetadataProblemsAndSplitM4B(t *testing.T) {
	ctx := context.Background()
	m := m4bItem(t)
	m.Title = "the way of kings"
	m.Tracks = append(m.Tracks, metadata.Track{Container: "M4B", Codec: "AAC", Bitrate: 64, PartNumber: 2})
	m.Tracks[0].PartNumber = 1
	p, err := plan.Build(ctx, m)
	require.NoError(t, err)
	got := rulesOf(ValidatePlan(ctx, m, p))
	assert.True(t, got[RuleTitleCase])
	assert.True(t, got[RuleM4BSplitFile])
	assert.False(t, got[RuleNaming], "planned names come from core/naming")
	assert.False(t, got[RuleExtraFiles], "file-system rules do not apply to the plan")
}

func TestChapterProblems(t *testing.T) {
	ch := func(title string, s, e int) metadata.Chapter {
		return metadata.Chapter{Title: title, Start: time.Duration(s) * time.Second, End: time.Duration(e) * time.Second}
	}
	assert.Empty(t, ChapterProblems([]metadata.Chapter{ch("a", 0, 10), ch("b", 10, 20)}, 20*time.Second, true))
	tests := []struct {
		name string
		chs  []metadata.Chapter
		dur  time.Duration
		zero bool
		want string
	}{
		{"empty title", []metadata.Chapter{ch(" ", 0, 10)}, 0, false, "empty title"},
		{"NUL title", []metadata.Chapter{ch("a\x00b", 0, 10)}, 0, false, "NUL"},
		{"non-monotonic", []metadata.Chapter{ch("a", 5, 10), ch("b", 5, 20)}, 0, false, "not after chapter 1"},
		{"zero length", []metadata.Chapter{ch("a", 5, 5)}, 0, false, "zero-length"},
		{"starts past end", []metadata.Chapter{ch("a", 0, 10), ch("b", 30, 40)}, 20 * time.Second, false, "at or past the audio end"},
		{"ends past end", []metadata.Chapter{ch("a", 0, 25)}, 20 * time.Second, false, "past the audio end"},
		{"first not at zero (write-time)", []metadata.Chapter{ch("a", 3, 10)}, 0, true, "not 0"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ChapterProblems(tt.chs, tt.dur, tt.zero)
			require.NotEmpty(t, got)
			assert.Contains(t, strings.Join(got, "\n"), tt.want)
		})
	}
	// end within tolerance is fine
	assert.Empty(t, ChapterProblems([]metadata.Chapter{ch("a", 0, 20)}, 19500*time.Millisecond, false))
}

func TestCheckChaptersInvalid_QTvsNeroDisagree(t *testing.T) {
	m := m4bItem(t)
	m.Tracks[0].NeroChapters = []metadata.Chapter{{Title: "One"}}
	got := CheckChaptersInvalid(m)
	require.Len(t, got, 1)
	assert.Contains(t, got[0].Message, "QuickTime has 2 chapters but Nero has 1")
}

func TestCheckFLACMD5Info_MismatchIsUpgradableNotFixable(t *testing.T) {
	got := CheckFLACMD5Info(&metadata.Metadata{Tracks: []metadata.Track{{Codec: "FLAC", FLACMD5: "0123456789abcdef0123456789abcdef", FLACMD5Match: boolPtr(false)}}})
	require.Len(t, got, 1)
	assert.Equal(t, SeverityUpgradable, got[0].Severity)
	assert.False(t, got[0].Fixable)
}

func TestCheckLanguage_RawUndAndCanonicalWarn(t *testing.T) {
	und := &metadata.Metadata{Tracks: []metadata.Track{{Container: "M4B"}},
		Provenance: map[string]metadata.FieldSource{metadata.FieldLanguage: {Location: "mdhd", Raw: []string{"und"}}}}
	got := CheckLanguage(und)
	require.Len(t, got, 1)
	assert.Contains(t, got[0].Message, `"und"`)
	assert.Empty(t, CheckRequiredTags(&metadata.Metadata{Author: []string{"a"}, Title: "t", Year: 2000, Narrator: []string{"n"}, Provenance: und.Provenance}),
		"und is reported once, by the language rule")

	b := &metadata.Metadata{Language: "fra", Tracks: []metadata.Track{{Container: "M4B"}},
		Provenance: map[string]metadata.FieldSource{metadata.FieldLanguage: {Location: "mdhd", Raw: []string{"fre"}}}}
	got = CheckLanguage(b)
	require.Len(t, got, 1)
	assert.Equal(t, SeverityWarn, got[0].Severity)
	assert.Contains(t, got[0].Message, `"fra"`)
}

func TestCheckYear_AudnexusMismatchWarns(t *testing.T) {
	got := CheckYear(&metadata.Metadata{Year: 2010, Audnexus: &metadata.AudnexusInfo{ReleaseYear: 2011}})
	require.Len(t, got, 1)
	assert.Equal(t, SeverityWarn, got[0].Severity)
}

func TestValidatePlan_DiscLayoutsAreClean(t *testing.T) {
	ctx := context.Background()
	base := func(tracks ...metadata.Track) *metadata.Metadata {
		return &metadata.Metadata{
			Author: []string{"A"}, Title: "Book", Year: 2020, Narrator: []string{"N"}, Language: "eng", ASIN: "B002V0QK4C",
			Source: metadata.ReleaseSourceCD, CoverImage: noiseJPEG(t, 500, 500, 50), Tracks: tracks,
		}
	}
	dirs := base(
		metadata.Track{Disc: 1, PartNumber: 1, Codec: "FLAC", Bitrate: 800},
		metadata.Track{Disc: 1, PartNumber: 12, Codec: "FLAC", Bitrate: 900},
		metadata.Track{Disc: 2, PartNumber: 1, Codec: "FLAC", Bitrate: 850},
	)
	dirs.DiscLayout = metadata.DiscLayoutDirs
	files := base(
		metadata.Track{Disc: 1, Container: "M4B", Codec: "AAC", Bitrate: 64, Chapters: []metadata.Chapter{{Title: "a"}}},
		metadata.Track{Disc: 2, Container: "M4B", Codec: "AAC", Bitrate: 64, Chapters: []metadata.Chapter{{Title: "b"}}},
	)
	for name, m := range map[string]*metadata.Metadata{"disc dirs": dirs, "disc files": files} {
		p, err := plan.Build(ctx, m)
		require.NoError(t, err, name)
		assert.Empty(t, ValidatePlan(ctx, m, p), name)
	}
}

func TestCheckTagVisibility_JoinedValue(t *testing.T) {
	vs := CheckTagVisibility(&metadata.Metadata{Provenance: map[string]metadata.FieldSource{
		metadata.FieldSeries: {Location: "----:com.apple.iTunes:SERIES", Raw: []string{"HP"}, Visible: boolPtr(false), Shown: "HP / HP2"}}})
	if assert.Len(t, vs, 1) {
		assert.Equal(t, RuleTagVisibility, vs[0].Rule)
		assert.Contains(t, vs[0].Message, `MediaInfo shows "HP / HP2"`)
		assert.True(t, vs[0].Fixable)
	}
}
