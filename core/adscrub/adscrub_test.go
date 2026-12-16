package adscrub

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// positives: real-looking ad text from retail synopses and rip tags, each with the pattern that must catch it.
var positives = []struct {
	field, value, pattern string
	kind                  Kind
}{
	{"©too", "Ripped by AudioHoarder", "ripper_credit", KindPersonal},
	{"COMM", "Encoded & tagged by xX_Ripz_Xx for the community", "ripper_credit", KindPersonal},
	{"desc", "A boy discovers he is a wizard.\n\nUploaded by BookWyrm.", "ripper_credit", KindPersonal},
	{"DESCRIPTION", "-- Converted by m4bmaker99 --", "ripper_credit", KindPersonal},
	{"©nam", "The Way of Kings [Ripped by Stormlight]", "bracket_tag", KindPersonal},
	{"TIT2", "Project Hail Mary (AudioBookBay)", "bracket_tag", KindPersonal},
	{"TITLE", "Dune {www.freeaudiobooks.example}", "bracket_tag", KindPersonal},
	{"©alb", "Mistborn [MAM]", "bracket_tag", KindPersonal},
	{"desc", "Downloaded from AudioBookBay, enjoy!", "tracker_site", KindPersonal},
	{"desc", "More rips at https://rips.example.net/books", "url", KindPersonal},
	{"COMM", "Get more books: www.audiofreebies.example", "url", KindPersonal},
	{"desc", "Questions? Email me at ripper.guy@example.com.", "email", KindPersonal},
	{"desc", "Follow me on Instagram for new uploads.", "social", KindPersonal},
	{"COMM", "Join our Discord to request books!", "social", KindPersonal},
	{"desc", "If this helped, buy me a coffee.", "donation", KindPersonal},
	{"desc", "Support new rips on my Patreon.", "donation", KindPersonal},
	{"desc", "For a free reading guide, visit the author's website.", "visit_site", KindPromo},
	{"desc", "Visit penguin.co.uk for more great listens.", "visit_site", KindPromo},
	{"desc", "Head over to booksbyjane.com to join the reader club.", "go_to_domain", KindPromo},
	{"desc", "Listen to the rest of the series, available now.", "listen_cta", KindPromo},
	{"desc", "Listen free with your trial membership today.", "listen_cta", KindPromo},
	{"desc", "This thrilling saga is available exclusively on Audible.", "audible_cta", KindPromo},
	{"desc", "*Download the accompanying PDF from your Library.", "download_cta", KindPromo},
	{"desc", "PLEASE NOTE: When you purchase this title, the accompanying PDF will be available in your Audible Library along with the audio.", "accompanying_pdf", KindPromo},
	{"desc", "Brought to you by Penguin.", "brought_to_you", KindPromo},
	{"desc", "Now a major motion picture starring Ryan Gosling.", "screen_tie_in", KindPromo},
	{"desc", "Project Hail Mary is now playing exclusively in theaters.", "screen_tie_in", KindPromo},
	{"desc", "Now a Netflix original series!", "screen_tie_in", KindPromo},
	{"desc", "Start your free trial and listen to thousands of titles.", "call_to_action", KindPromo},
	{"desc", "Sign up for the author's newsletter and get a free novella.", "call_to_action", KindPromo},
	{"desc", "If you enjoyed this audiobook, please leave a review!", "review_request", KindPromo},
	{"desc", "Check out my other audiobooks in the series.", "check_out_more", KindPromo},
	{"desc", "Also available: The Dragon Reborn, Book 3.", "also_available", KindPromo},
}

// negatives: plot and catalogue text that shares trigger words with ads and must not be flagged.
var negatives = []struct{ field, value string }{
	{"desc", "Every summer she would visit her grandmother in the mountains."},
	{"desc", "He learned to listen to the wind and read the stars."},
	{"desc", "\"Listen to me, Harry,\" said Dumbledore gravely."},
	{"desc", "The sails were ripped by the storm on the third night."},
	{"desc", "Ripped by the wind."},
	{"desc", "Converted by missionaries, he became the village priest."},
	{"desc", "Tagged by the police as a suspect, she runs."},
	{"desc", "She downloaded the dead man's files before the agents arrived."},
	{"desc", "Download complete, the AI opened its eyes for the first time."},
	{"desc", "A torrent of rain swept the village away."},
	{"desc", "They visit the site of the ancient battle at dawn."},
	{"desc", "The whisper was barely audible over the engines."},
	{"desc", "He joined our expedition on the coldest day of the year."},
	{"desc", "Follow us into the forest, the elves said."},
	{"desc", "The founder of Amazon.com tells the story of the company's early years."},
	{"desc", "THE #1 NEW YORK TIMES BESTSELLER FROM THE AUTHOR OF THE MARTIAN."},
	{"desc", "PLEASE NOTE: To accommodate this audio edition, some changes to the original text have been made with the approval of author Andy Weir."},
	{"desc", "She was now a film student in a city that never slept."},
	{"desc", "Check out the library book before the fines pile up, her mother said."},
	{"desc", "The code words were hidden in the margins of the old map."},
	{"desc", "© Chris Riddell & Paul Stewart 2001 (P) Penguin Audio 2008"},
	{"desc", "Uploaded his consciousness to the network, he lives forever."},
	{"©nam", "The Eye of the World (Book 1) [Unabridged]"},
	{"©nam", "Dune [Dramatized Adaptation]"},
	{"----:com.apple.iTunes:PUBLISHER", "Audible Studios"},
	{"----:com.apple.iTunes:SERIES", "The Edge Chronicles (abridged)"},
	{"TPUB", "Brilliance Audio"},
	{"desc", "Brought to his knees by grief, the king abdicates."},
	{"desc", "Join my crew, the pirate offered."},
	{"desc", "Dr. Watson listens to the clues and solves the case."},
}

func TestFind_Positives(t *testing.T) {
	for _, tt := range positives {
		t.Run(tt.pattern+"/"+tt.value, func(t *testing.T) {
			got := Find(tt.field, tt.value)
			require.NotEmpty(t, got, "expected an ad hit")
			var ids []string
			for _, m := range got {
				ids = append(ids, m.Pattern)
				assert.Equal(t, tt.field, m.Field)
			}
			assert.Contains(t, ids, tt.pattern)
			for _, m := range got {
				if m.Pattern == tt.pattern {
					assert.Equal(t, tt.kind, m.Kind)
				}
			}
		})
	}
}

func TestFind_Negatives(t *testing.T) {
	for _, tt := range negatives {
		t.Run(tt.value, func(t *testing.T) {
			assert.Empty(t, Find(tt.field, tt.value))
		})
	}
}

func TestFind_CaseCounts(t *testing.T) {
	assert.GreaterOrEqual(t, len(positives), 20)
	assert.GreaterOrEqual(t, len(negatives), 20)
}

func TestFind_EveryPatternHasAPositive(t *testing.T) {
	covered := map[string]bool{}
	for _, p := range positives {
		covered[p.pattern] = true
	}
	for _, p := range Patterns {
		assert.True(t, covered[p.ID], "pattern %s has no positive sample", p.ID)
	}
}

func TestFind_ZENTAGExemptInEveryFormat(t *testing.T) {
	// The version tag is never an ad, even when its value would otherwise match.
	value := "v0.4.0 https://github.com/znth-cx/zentag (encoded by zentag)"
	require.NotEmpty(t, Find("desc", value), "control: value must match when not exempt")
	for _, field := range []string{
		"----:com.apple.iTunes:ZENTAG", // M4B
		"TXXX:ZENTAG",                  // MP3
		"ZENTAG",                       // FLAC (TagLib upper-case)
		"zentag",                       // Vorbis names are case-insensitive
		"General.extra.ZENTAG",         // MediaInfo JSON key
	} {
		t.Run(field, func(t *testing.T) {
			assert.True(t, IsExempt(field))
			assert.Empty(t, Find(field, value))
		})
	}
	for _, field := range []string{"desc", "©too", "TXXX:ZENTAGGED", "ZENTAG2", "----:com.apple.iTunes:NOTZENTAG"} {
		assert.False(t, IsExempt(field), field)
	}
}

func TestFind_HTMLValueConvertedFirst(t *testing.T) {
	got := Find("desc", "<p>A story.</p><p><b>Ripped by</b> NightOwl</p>")
	require.Len(t, got, 1)
	assert.Equal(t, "ripper_credit", got[0].Pattern)
	assert.Equal(t, "Ripped by NightOwl", got[0].Text)
}

func TestFind_EmptyValue(t *testing.T) {
	assert.Nil(t, Find("desc", "   "))
}

func TestScrub(t *testing.T) {
	tests := []struct {
		name    string
		in      string
		want    string
		removed []string
	}{
		{"no ads unchanged", "A lone astronaut wakes up.\n\nHe has no memory.", "A lone astronaut wakes up.\n\nHe has no memory.", nil},
		{"leading boilerplate paragraph", "Brought to you by Penguin.\n\nFourteen-year-old Quint is the son of a sky pirate.", "Fourteen-year-old Quint is the son of a sky pirate.", []string{"Brought to you by Penguin."}},
		{"sentence inside paragraph", "The ship is failing. Visit our website for maps. Grace must act.", "The ship is failing. Grace must act.", []string{"Visit our website for maps."}},
		{"bracket tag keeps title", "Dune [AudioBookBay].", "Dune.", []string{"[AudioBookBay]"}},
		{"bracket tag mid title", "Dune (ABB) Messiah", "Dune Messiah", []string{"(ABB)"}},
		{"line removed without leaving a blank line", "Line one.\nRipped by Foo\nLine two.", "Line one.\nLine two.", []string{"Ripped by Foo"}},
		{"trailing credit", "A good story.\n\nEncoded by BarBaz.", "A good story.", []string{"Encoded by BarBaz."}},
		{"everything removed", "Ripped by Foo", "", []string{"Ripped by Foo"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, spans := Scrub(tt.in)
			assert.Equal(t, tt.want, got)
			var removed []string
			for _, s := range spans {
				removed = append(removed, s.Text)
				assert.Equal(t, s.Text, tt.in[s.Start:s.End], "span offsets index the input")
			}
			assert.Equal(t, tt.removed, removed)
		})
	}
}

func TestScrub_Idempotent(t *testing.T) {
	in := "Brought to you by Penguin.\n\nA story. Follow me on Twitter for more. The end."
	once, _ := Scrub(in)
	twice, spans := Scrub(once)
	assert.Equal(t, once, twice)
	assert.Empty(t, spans)
}

func TestScrub_OverlappingHitsMerged(t *testing.T) {
	// url and visit_site hit the same sentence; one span comes back
	_, spans := Scrub("Visit us at www.example.com today.")
	require.Len(t, spans, 1)
	assert.Equal(t, "Visit us at www.example.com today.", spans[0].Text)
}

func TestCleanDescription_RecordedSummary(t *testing.T) {
	in := `<p><b>THE #1 </b><b><i> NEW YORK TIMES </i></b><b> BESTSELLER FROM THE AUTHOR OF </b><b><i> THE MARTIAN. </i></b><b> Now a major motion picture starring Ryan Gosling, directed by Phil Lord and Christopher Miller, with a screenplay by Drew Goddard. Project Hail Mary is now playing exclusively in theaters.</b></p> <p>Ryland Grace is the sole survivor on a desperate, last-chance mission - and if he fails, humanity and the Earth itself will perish.</p> <p>PLEASE NOTE: To accommodate this audio edition, some changes to the original text have been made with the approval of author Andy Weir.</p>`
	plain, clean, removed := CleanDescription(in)
	assert.Contains(t, plain, "Now a major motion picture")
	assert.Equal(t, "THE #1 NEW YORK TIMES BESTSELLER FROM THE AUTHOR OF THE MARTIAN.\n\n"+
		"Ryland Grace is the sole survivor on a desperate, last-chance mission - and if he fails, humanity and the Earth itself will perish.\n\n"+
		"PLEASE NOTE: To accommodate this audio edition, some changes to the original text have been made with the approval of author Andy Weir.", clean)
	require.Len(t, removed, 2)
	assert.Equal(t, "screen_tie_in", removed[0].Pattern)
	assert.Equal(t, "screen_tie_in", removed[1].Pattern)
}

func TestSentences(t *testing.T) {
	text := `One. "Two!" Three? www.x.com is 3.5 long… Four` + "\nFive."
	var got []string
	for _, r := range sentences(text) {
		got = append(got, text[r[0]:r[1]])
	}
	assert.Equal(t, []string{"One.", `"Two!"`, "Three?", "www.x.com is 3.5 long…", "Four", "Five."}, got)
}
