package lang

import (
	"testing"

	iso6393 "github.com/barbashov/iso639-3"
	"github.com/stretchr/testify/assert"
)

func TestValidCode(t *testing.T) {
	cases := []struct {
		code string
		want bool
	}{
		{"eng", true},
		{"ENG", true},
		{"en", false},  // ISO 639-1, not accepted (639-3 only)
		{"enc", false}, // banned: real code but a typo trap for "en"
		{"ENC", false}, // banned, case-insensitive
		{"xx", false},
		{"", false},
	}
	for _, c := range cases {
		if got := ValidCode(c.code); got != c.want {
			t.Errorf("ValidCode(%q) = %v, want %v", c.code, got, c.want)
		}
	}
}

func TestCodeForName_Lowercase(t *testing.T) {
	code, ok := CodeForName("english")
	if !ok || code != "eng" {
		t.Errorf("CodeForName(%q) = (%q, %v), want (%q, true)", "english", code, ok, "eng")
	}
}

func TestCodeForName_MixedCase(t *testing.T) {
	code, ok := CodeForName("English")
	if !ok || code != "eng" {
		t.Errorf("CodeForName(%q) = (%q, %v), want (%q, true)", "English", code, ok, "eng")
	}
}

func TestCodeForName_Unknown(t *testing.T) {
	_, ok := CodeForName("not-a-real-language")
	if ok {
		t.Error("CodeForName(unknown) ok = true, want false")
	}
}

func TestCodeForName_BannedNameRejected(t *testing.T) {
	_, ok := CodeForName("En")
	if ok {
		t.Error(`CodeForName("En") ok = true, want false (banned code "enc")`)
	}
}

func TestValidNameOrCode(t *testing.T) {
	cases := []struct {
		s    string
		want bool
	}{
		{"eng", true},
		{"ENG", true},
		{"English", true},
		{"english", true},
		{"en", true},   // ISO 639-1 alias for English, accepted
		{"EN", true},   // alias, case-insensitive
		{"En", true},   // alias wins over the banned name "En" (code "enc")
		{"enc", false}, // banned code, still rejected
		{"not-a-language", false},
	}
	for _, c := range cases {
		if got := ValidNameOrCode(c.s); got != c.want {
			t.Errorf("ValidNameOrCode(%q) = %v, want %v", c.s, got, c.want)
		}
	}
}

func TestResolveNameOrCode(t *testing.T) {
	cases := []struct {
		s        string
		wantCode string
		wantOK   bool
	}{
		{"eng", "eng", true},
		{"ENG", "eng", true},
		{"en", "eng", true},
		{"En", "eng", true}, // alias wins over the banned name
		{"English", "eng", true},
		{"enc", "", false}, // banned code, still rejected
		{"xx", "", false},
	}
	for _, c := range cases {
		got, ok := ResolveNameOrCode(c.s)
		if got != c.wantCode || ok != c.wantOK {
			t.Errorf("ResolveNameOrCode(%q) = (%q, %v), want (%q, %v)", c.s, got, ok, c.wantCode, c.wantOK)
		}
	}
}

func TestNormalizeToPart3(t *testing.T) {
	cases := []struct {
		code     string
		wantCode string
		wantOK   bool
	}{
		{"en", "eng", true},  // ISO 639-1 -> 639-3
		{"EN", "eng", true},  // case-insensitive
		{"ger", "deu", true}, // ISO 639-2/B -> 639-3
		{"eng", "eng", true}, // already 639-3, unchanged
		{"deu", "deu", true}, // already 639-3, unchanged
		{"zz", "", false},    // unknown
		{"", "", false},      // empty
		{"nope", "", false},  // wrong length
	}
	for _, c := range cases {
		got, ok := NormalizeToPart3(c.code)
		if got != c.wantCode || ok != c.wantOK {
			t.Errorf("NormalizeToPart3(%q) = (%q, %v), want (%q, %v)", c.code, got, ok, c.wantCode, c.wantOK)
		}
	}
}

func TestNormalize(t *testing.T) {
	tests := []struct {
		in   string
		want string
		ok   bool
	}{
		{"eng", "eng", true},
		{"ENG", "eng", true},
		{"en", "eng", true},
		{"fr", "fra", true},
		{"fre", "fra", true},
		{"fra", "fra", true},
		{"ger", "deu", true},
		{"de", "deu", true},
		{"chi", "zho", true},
		{"cmn", "cmn", true},
		{"French", "fra", true},
		{"german", "deu", true},
		{"Malay", "msa", true},
		{"en-US", "eng", true},
		{"fr_FR", "fra", true},
		{" spa ", "spa", true},
		{"und", "", false},
		{"UND", "", false},
		{"enc", "", false},
		{"", "", false},
		{"xx", "", false},
		{"Klingonish", "", false},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			got, ok := Normalize(tt.in)
			assert.Equal(t, tt.ok, ok)
			assert.Equal(t, tt.want, got)
		})
	}
}

func TestForMDHDAndTLAN(t *testing.T) {
	tests := []struct {
		in, mdhd, tlan string
	}{
		{"eng", "eng", "eng"},
		{"fra", "fra", "fra"},
		{"fre", "fra", "fra"},
		{"deu", "deu", "deu"},
		{"cmn", "zho", "zho"}, // macrolanguage fallback
		{"yue", "zho", "zho"},
		{"arb", "ara", "ara"},
		{"zho", "zho", "zho"},
		{"tlh", "tlh", "tlh"}, // Klingon has a 639-2 code
		{"aaa", "aaa", "aaa"}, // no 639-2: keep 639-3
		{"und", "und", ""},
		{"", "und", ""},
	}
	for _, tt := range tests {
		t.Run(tt.in, func(t *testing.T) {
			assert.Equal(t, tt.mdhd, ForMDHD(tt.in))
			assert.Equal(t, tt.tlan, ForTLAN(tt.in))
		})
	}
}

func TestForVorbis(t *testing.T) {
	assert.Equal(t, "cmn", ForVorbis("cmn"))
	assert.Equal(t, "fra", ForVorbis("fre"))
	assert.Equal(t, "", ForVorbis("und"))
}

func TestFromMediaInfo(t *testing.T) {
	for in, want := range map[string]string{"fr": "fra", "en": "eng", "de": "deu", "zh": "zho", "aaa": "aaa", "French": "fra", "en-GB": "eng"} {
		got, ok := FromMediaInfo(in)
		assert.True(t, ok, in)
		assert.Equal(t, want, got, in)
	}
	for _, in := range []string{"", "und", "enc"} {
		_, ok := FromMediaInfo(in)
		assert.False(t, ok, in)
	}
}

func TestIsCanonical(t *testing.T) {
	assert.True(t, IsCanonical("eng"))
	assert.False(t, IsCanonical("ENG"))
	assert.False(t, IsCanonical("en"))
	assert.False(t, IsCanonical("English"))
	assert.False(t, IsCanonical("und"))
}

// TestMacroTableTargetsAreKnown: every macrolanguage target exists in the iso639-3 db (its scope may lag the newer SIL table, e.g. san).
func TestMacroTableTargetsAreKnown(t *testing.T) {
	for ind, macro := range macroOf {
		assert.NotNil(t, iso6393.FromPart3Code(macro), "macro %q of %q unknown", macro, ind)
	}
}
