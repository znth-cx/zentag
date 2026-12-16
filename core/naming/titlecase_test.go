package naming

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestTitleCase_LowersMinorWordsMidTitle(t *testing.T) {
	got := TitleCase("the way of kings", "en")
	assert.Equal(t, "The Way of Kings", got)
}

func TestTitleCase_CapitalizesFirstLastAndAfterColon(t *testing.T) {
	got := TitleCase("a study in scarlet: a novel", "en")
	assert.Equal(t, "A Study in Scarlet: A Novel", got)
}

func TestTitleCase_PreservesGraphicAudioPartSuffix(t *testing.T) {
	got := TitleCase("shadowfall (1 of 5)", "en")
	assert.Equal(t, "Shadowfall (1 of 5)", got)
}

func TestTitleCase_UnknownLanguageFallsBackGracefully(t *testing.T) {
	got := TitleCase("the way of kings", "")
	assert.Equal(t, "The Way of Kings", got)
}

func TestTitleCase_EmptyTitleReturnsEmpty(t *testing.T) {
	got := TitleCase("", "en")
	assert.Equal(t, "", got)
}

func TestTitleCase_LowersIfMidTitle(t *testing.T) {
	got := TitleCase("what happens if you fall", "en")
	assert.Equal(t, "What Happens if You Fall", got)
}

// TestTitleCase_Table covers acronyms, mixed case, Roman numerals, hyphens, phrase breaks, quotes/brackets, numbers, non-English case mapping.
func TestTitleCase_Table(t *testing.T) {
	tests := []struct {
		name, in, lang, want string
	}{
		// basics
		{"minor words lowered", "the lord of the rings", "eng", "The Lord of the Rings"},
		{"already correct is idempotent", "The Way of Kings", "eng", "The Way of Kings"},
		{"minor word capitalised when last", "something to believe in", "eng", "Something to Believe In"},
		{"first word minor capitalised", "a wizard of earthsea", "eng", "A Wizard of Earthsea"},
		{"capitalised minor word lowered", "Harry Potter And The Chamber Of Secrets", "eng", "Harry Potter and the Chamber of Secrets"},
		{"four-letter words are major", "into the wild with them", "eng", "Into the Wild With Them"},
		{"pronoun i", "i, robot", "eng", "I, Robot"},
		{"multiple spaces collapse", "the  hobbit", "eng", "The Hobbit"},

		// acronyms and mixed case kept
		{"all caps acronym kept", "the NASA files", "eng", "The NASA Files"},
		{"FBI kept", "inside the FBI", "eng", "Inside the FBI"},
		{"acronym with dots kept", "the U.S. constitution", "eng", "The U.S. Constitution"},
		{"iPhone kept", "my life with the iPhone", "eng", "My Life With the iPhone"},
		{"McCarthy kept", "the McCarthy years", "eng", "The McCarthy Years"},
		{"eBay kept", "selling on eBay", "eng", "Selling on eBay"},
		{"single capital A lowered mid-title", "Catch A Falling Star", "eng", "Catch a Falling Star"},
		{"shouting title lowered first", "THE WAY OF KINGS", "eng", "The Way of Kings"},
		{"shouting with numeral", "ROCKY II", "eng", "Rocky II"},

		// Roman numerals
		{"upper roman kept", "henry V part II", "eng", "Henry V Part II"},
		{"lower roman upper-cased", "rocky iv", "eng", "Rocky IV"},
		{"XIV kept", "Louis XIV and his court", "eng", "Louis XIV and His Court"},
		{"mix is a word not a numeral", "the perfect mix", "eng", "The Perfect Mix"},
		{"civil is a word", "the civil war", "eng", "The Civil War"},

		// hyphens
		{"both hyphen parts capitalised", "the self-made man", "eng", "The Self-Made Man"},
		{"minor part inside hyphen lowered", "an up-to-date guide", "eng", "An Up-to-Date Guide"},
		{"number words hyphenated", "twenty-one days", "eng", "Twenty-One Days"},
		{"hyphenated already capitalised", "Self-Made", "eng", "Self-Made"},

		// phrase breakers
		{"after colon", "dune: the graphic novel", "eng", "Dune: The Graphic Novel"},
		{"after em dash in word", "kings—the beginning", "eng", "Kings—The Beginning"},
		{"after spaced em dash", "kings — a beginning", "eng", "Kings — A Beginning"},
		{"after spaced en dash", "rise – of the fallen", "eng", "Rise – Of the Fallen"},
		{"after question mark", "who goes there? a tale", "eng", "Who Goes There? A Tale"},
		{"after exclamation", "run! the end of it", "eng", "Run! The End of It"},

		// quotes and brackets
		{"leading double quote", `"the raven" and other poems`, "eng", `"The Raven" and Other Poems`},
		{"curly quotes", "“the road” to nowhere", "eng", "“The Road” to Nowhere"},
		{"bracket starts phrase", "dune (a novel)", "eng", "Dune (A Novel)"},
		{"elision apostrophe", "'tis the season", "eng", "'Tis the Season"},
		{"plural possessive", "the boys' war", "eng", "The Boys' War"},

		// GraphicAudio parts and numbers
		{"GraphicAudio part kept", "the stand (1 of 5)", "eng", "The Stand (1 of 5)"},
		{"GraphicAudio part with capital of", "The Stand (2 Of 5)", "eng", "The Stand (2 of 5)"},
		{"numbers untouched", "1984", "eng", "1984"},
		{"ordinal untouched", "the 1st law", "eng", "The 1st Law"},
		{"number then words", "20,000 leagues under the sea", "eng", "20,000 Leagues Under the Sea"},

		// apostrophes
		{"Ender's Game", "ender's game", "eng", "Ender's Game"},
		{"curly apostrophe", "ender’s game", "eng", "Ender’s Game"},
		{"o'clock", "the five o'clock man", "eng", "The Five O'clock Man"},

		// non-English: language only selects case mapping
		{"turkish dotted capital I", "istanbul hatırası", "tur", "İstanbul Hatırası"},
		{"english dotless mapping not applied", "istanbul memories", "eng", "Istanbul Memories"},
		{"dutch IJ digraph", "ijsland in de winter", "nld", "IJsland in De Winter"},
		{"german umlaut", "über den wolken", "deu", "Über Den Wolken"},
		{"french accented", "émile et les autres", "fra", "Émile Et Les Autres"},
		{"french minor english words still lowered", "le petit prince of paris", "fra", "Le Petit Prince of Paris"},
		{"639-1 tag accepted", "über alles", "de", "Über Alles"},
		{"bad tag falls back", "the way of kings", "not a tag!", "The Way of Kings"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			assert.Equal(t, tt.want, TitleCase(tt.in, tt.lang))
		})
	}
	assert.GreaterOrEqual(t, len(tests), 40)
}

func TestTitleCase_Idempotent(t *testing.T) {
	for _, in := range []string{"The NASA Files", "Kings—The Beginning", "The Stand (1 of 5)", "An Up-to-Date Guide", "Ender's Game", "Rocky IV"} {
		assert.Equal(t, in, TitleCase(TitleCase(in, "eng"), "eng"), in)
	}
}
