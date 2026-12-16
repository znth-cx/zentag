package mediainfo

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNormalizeAudioFormat(t *testing.T) {
	cases := []struct {
		name          string
		path          string
		info          TechnicalInfo
		wantContainer string
		wantCodec     string
	}{
		{
			name:          "m4b aac",
			path:          "book.m4b",
			info:          TechnicalInfo{Codec: "AAC"},
			wantContainer: "M4B",
			wantCodec:     "AAC",
		},
		{
			name:          "mp3",
			path:          "001. Chapter One.mp3",
			info:          TechnicalInfo{Codec: "MPEG Audio", Profile: "Layer 3"},
			wantContainer: "",
			wantCodec:     "MP3",
		},
		{
			name:          "flac",
			path:          "001. Chapter One.flac",
			info:          TechnicalInfo{Codec: "FLAC"},
			wantContainer: "",
			wantCodec:     "FLAC",
		},
		{
			name:          "m4b dolby digital",
			path:          "book.m4b",
			info:          TechnicalInfo{Codec: "AC-3"},
			wantContainer: "M4B",
			wantCodec:     "DD",
		},
		{
			name:          "m4b dolby digital plus",
			path:          "book.m4b",
			info:          TechnicalInfo{Codec: "E-AC-3"},
			wantContainer: "M4B",
			wantCodec:     "DDP",
		},
		{
			name:          "m4b atmos folds into ddp",
			path:          "book.m4b",
			info:          TechnicalInfo{Codec: "E-AC-3 JOC"},
			wantContainer: "M4B",
			wantCodec:     "DDP",
		},
		{
			name:          "m4b truehd",
			path:          "book.m4b",
			info:          TechnicalInfo{Codec: "MLP FBA"},
			wantContainer: "M4B",
			wantCodec:     "TrueHD",
		},
		{
			name:          "m4b usac",
			path:          "book.m4b",
			info:          TechnicalInfo{Codec: "USAC"},
			wantContainer: "M4B",
			wantCodec:     "USAC",
		},
		{
			name:          "m4b xhe-aac reported as usac token",
			path:          "book.m4b",
			info:          TechnicalInfo{Codec: "xHE-AAC"},
			wantContainer: "M4B",
			wantCodec:     "USAC",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			container, codec, err := NormalizeAudioFormat(tc.path, tc.info)
			require.NoError(t, err)
			assert.Equal(t, tc.wantContainer, container)
			assert.Equal(t, tc.wantCodec, codec)
		})
	}
}

func TestNormalizeAudioFormat_UnknownFormatErrors(t *testing.T) {
	_, _, err := NormalizeAudioFormat("book.wav", TechnicalInfo{Codec: "PCM"})
	assert.ErrorIs(t, err, ErrUnsupportedAudioFormat)
}

func TestNormalizeAudioFormat_AACWithoutMP4ExtensionErrors(t *testing.T) {
	_, _, err := NormalizeAudioFormat("book.aac", TechnicalInfo{Codec: "AAC"})
	assert.ErrorIs(t, err, ErrUnsupportedAudioFormat)
}

// .m4a and .mp4 audio inputs are accepted and become M4B.
func TestNormalizeAudioFormat_M4AAndMP4AreM4B(t *testing.T) {
	for _, p := range []string{"book.m4a", "book.MP4", "book.m4b"} {
		c, codec, err := NormalizeAudioFormat(p, TechnicalInfo{Codec: "AAC"})
		assert.NoError(t, err, p)
		assert.Equal(t, "M4B", c, p)
		assert.Equal(t, "AAC", codec, p)
	}
}
