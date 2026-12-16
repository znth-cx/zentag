package plan

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/znth-cx/zentag/core/metadata"
)

func bookMeta(tracks ...metadata.Track) *metadata.Metadata {
	return &metadata.Metadata{
		OriginalPath: "/in/book",
		Author:       []string{"Jane Doe"},
		Title:        "The Book",
		Year:         2021,
		Narrator:     []string{"John Roe"},
		Language:     "eng",
		Source:       metadata.ReleaseSourceWEB,
		Tracks:       tracks,
	}
}

const root64 = "Jane Doe - The Book (2021) ENG {John Roe} [WEB] M4B AAC 64kbps"

func TestBuild_Single(t *testing.T) {
	p, err := Build(context.Background(), bookMeta(metadata.Track{Path: "/in/book/x.m4a", Container: "M4B", Codec: "AAC", Bitrate: 64}))
	require.NoError(t, err)
	assert.Equal(t, root64, p.Root)
	assert.Equal(t, LayoutSingle, p.Layout)
	assert.Equal(t, []File{{Track: 0, RelPath: root64 + ".m4b"}}, p.Files)
	assert.Empty(t, p.Dirs)
	assert.Empty(t, p.CoverFile, "M4B cover is embedded")
	assert.Equal(t, root64+"/"+root64+".m4b", p.TrackPath(0))
	assert.Equal(t, "", p.TrackPath(3))
	assert.Equal(t, []string{root64}, p.Names())
}

func TestBuild_MultiFLACDifferingBitrates(t *testing.T) {
	p, err := Build(context.Background(), bookMeta(
		metadata.Track{Path: "a.flac", PartNumber: 1, Codec: "FLAC", Bitrate: 800},
		metadata.Track{Path: "b.flac", PartNumber: 2, Codec: "FLAC", Bitrate: 900},
	))
	require.NoError(t, err)
	assert.Equal(t, LayoutMulti, p.Layout)
	assert.Equal(t, "Jane Doe - The Book (2021) ENG {John Roe} [WEB] FLAC 850kbps", p.Root)
	assert.Equal(t, "1. Chapter 1 - The Book (2021).flac", p.Files[0].RelPath)
	assert.Equal(t, CoverFileName, p.CoverFile)
}

func TestBuild_DiscDirs(t *testing.T) {
	m := bookMeta(
		metadata.Track{Path: "d2/1.mp3", Disc: 2, PartNumber: 1, Codec: "MP3", Bitrate: 128},
		metadata.Track{Path: "d1/1.mp3", Disc: 1, PartNumber: 1, Codec: "MP3", Bitrate: 128},
		metadata.Track{Path: "d1/10.mp3", Disc: 1, PartNumber: 10, Codec: "MP3", Bitrate: 128},
	)
	m.DiscLayout = metadata.DiscLayoutDirs
	m.Discs = 2
	p, err := Build(context.Background(), m)
	require.NoError(t, err)
	assert.Equal(t, LayoutDiscDirs, p.Layout)
	assert.Equal(t, []string{"Disc 1", "Disc 2"}, p.Dirs)
	assert.Equal(t, "Disc 2/1. Chapter 1 - The Book (2021).mp3", p.Files[0].RelPath)
	assert.Equal(t, "Disc 1/01. Chapter 1 - The Book (2021).mp3", p.Files[1].RelPath)
	assert.Equal(t, "Disc 1/10. Chapter 10 - The Book (2021).mp3", p.Files[2].RelPath)
	assert.Equal(t, CoverFileName, p.CoverFile, "cover.jpg sits in the item root")
}

func TestBuild_DiscFiles(t *testing.T) {
	m := bookMeta(
		metadata.Track{Path: "Disc 1.m4b", Disc: 1, Container: "M4B", Codec: "AAC", Bitrate: 64},
		metadata.Track{Path: "Disc 2.m4b", Disc: 2, Container: "M4B", Codec: "AAC", Bitrate: 64},
	)
	p, err := Build(context.Background(), m)
	require.NoError(t, err)
	assert.Equal(t, LayoutDiscFiles, p.Layout)
	assert.Equal(t, []File{{0, "Disc 1.m4b"}, {1, "Disc 2.m4b"}}, p.Files)
	assert.Empty(t, p.Dirs)
	assert.Empty(t, p.CoverFile)
	assert.Equal(t, []string{"Disc 1", "Disc 2"}, p.Names())
}

func TestBuild_Errors(t *testing.T) {
	ctx := context.Background()
	tests := []struct {
		name string
		meta *metadata.Metadata
		msg  string
	}{
		{"nil", nil, "no tracks"},
		{"no tracks", bookMeta(), "no tracks"},
		{"missing author", func() *metadata.Metadata {
			m := bookMeta(metadata.Track{Container: "M4B", Codec: "AAC"})
			m.Author = nil
			return m
		}(), "author"},
		{"unknown format", bookMeta(metadata.Track{Codec: "OPUS", Bitrate: 64}), "no output extension"},
		{"disc layout missing disc number", func() *metadata.Metadata {
			m := bookMeta(metadata.Track{Disc: 1, PartNumber: 1, Codec: "MP3"}, metadata.Track{PartNumber: 2, Codec: "MP3"})
			m.DiscLayout = metadata.DiscLayoutDirs
			return m
		}(), "no disc number"},
		{"two M4B on one disc", bookMeta(
			metadata.Track{Disc: 1, Container: "M4B", Codec: "AAC"},
			metadata.Track{Disc: 1, Container: "M4B", Codec: "AAC"},
		), "want 1"},
		{"disc files need M4B", func() *metadata.Metadata {
			m := bookMeta(metadata.Track{Disc: 1, Codec: "MP3"}, metadata.Track{Disc: 2, Codec: "MP3"})
			m.DiscLayout = metadata.DiscLayoutFiles
			return m
		}(), "needs M4B"},
		{"colliding names", bookMeta(
			metadata.Track{PartNumber: 1, Codec: "MP3"},
			metadata.Track{PartNumber: 1, Codec: "MP3"},
		), "both map to"},
		{"mixed formats", bookMeta(
			metadata.Track{PartNumber: 1, Codec: "MP3"},
			metadata.Track{PartNumber: 2, Codec: "FLAC"},
		), "inconsistent"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Build(ctx, tt.meta)
			assert.ErrorContains(t, err, tt.msg)
		})
	}
}

func TestExtension(t *testing.T) {
	tests := []struct {
		tr   metadata.Track
		want string
	}{
		{metadata.Track{Container: "M4B", Codec: "USAC"}, ".m4b"},
		{metadata.Track{Container: "M4B", Codec: "DDP"}, ".m4b"},
		{metadata.Track{Codec: "MP3"}, ".mp3"},
		{metadata.Track{Codec: "FLAC"}, ".flac"},
	}
	for _, tt := range tests {
		got, err := Extension(tt.tr)
		require.NoError(t, err)
		assert.Equal(t, tt.want, got)
	}
	_, err := Extension(metadata.Track{Codec: "WAV"})
	assert.ErrorIs(t, err, ErrLayout)
}
