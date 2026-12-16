package ruleset

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/znth-cx/zentag/core/metadata"
)

func TestCheckCoverPlacement(t *testing.T) {
	tempDir := t.TempDir()

	// JPEG magic bytes so the "real JPEG" check passes; content is not decoded here
	largeCover := append([]byte{0xFF, 0xD8, 0xFF}, make([]byte, 3*1024*1024)...)
	smallCover := append([]byte{0xFF, 0xD8, 0xFF}, make([]byte, 100)...)

	tests := []struct {
		name        string
		meta        *metadata.Metadata
		setup       func(string) error
		wantViolLen int
		wantMsg     string
	}{
		{
			name: "M4B with embedded cover and no loose file",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   smallCover,
				Tracks: []metadata.Track{
					{Container: "M4B"},
				},
			},
			wantViolLen: 0,
		},
		{
			name: "M4B without embedded cover",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   []byte{},
				Tracks: []metadata.Track{
					{Container: "M4B"},
				},
			},
			wantViolLen: 1,
			wantMsg:     "must have embedded cover image",
		},
		{
			name: "M4B with embedded cover and loose cover.jpg",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   smallCover,
				Tracks: []metadata.Track{
					{Container: "M4B"},
				},
			},
			setup: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "cover.jpg"), smallCover, 0644)
			},
			wantViolLen: 1,
			wantMsg:     "should not have loose cover.jpg",
		},
		{
			name: "M4B with embedded cover over 3MB",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   largeCover,
				Tracks: []metadata.Track{
					{Container: "M4B"},
				},
			},
			wantViolLen: 0, // size is cover_size via CheckCover

		},
		{
			name: "MP3 with cover.jpg in directory",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   []byte{},
				Tracks: []metadata.Track{
					{Container: "MP3"},
				},
			},
			setup: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "cover.jpg"), smallCover, 0644)
			},
			wantViolLen: 0,
		},
		{
			name: "MP3 without cover.jpg in directory",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   []byte{},
				Tracks: []metadata.Track{
					{Container: "MP3"},
				},
			},
			wantViolLen: 1,
			wantMsg:     "cover.jpg must be present",
		},
		{
			name: "FLAC with cover.jpg in directory",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   []byte{},
				Tracks: []metadata.Track{
					{Container: "FLAC"},
				},
			},
			setup: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "cover.jpg"), smallCover, 0644)
			},
			wantViolLen: 0,
		},
		{
			name: "FLAC without cover.jpg in directory",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   []byte{},
				Tracks: []metadata.Track{
					{Container: "FLAC"},
				},
			},
			wantViolLen: 1,
			wantMsg:     "cover.jpg must be present",
		},
		{
			name: "cover.jpg over 3MB",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				CoverImage:   []byte{},
				Tracks: []metadata.Track{
					{Container: "MP3"},
				},
			},
			setup: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "cover.jpg"), largeCover, 0644)
			},
			wantViolLen: 1,
			wantMsg:     "exceeds 3MB size limit",
		},
		{
			name: "MP3 cover.jpg that is really a PNG",
			meta: &metadata.Metadata{
				Tracks: []metadata.Track{{Codec: "MP3"}},
			},
			setup: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "cover.jpg"), []byte{0x89, 'P', 'N', 'G', 0x0D, 0x0A, 0x1A, 0x0A}, 0644)
			},
			wantViolLen: 1,
			wantMsg:     "not a JPEG",
		},
		{
			name: "MP3 detected from codec when container is empty",
			meta: &metadata.Metadata{
				Tracks: []metadata.Track{{Container: "", Codec: "MP3"}},
			},
			wantViolLen: 1,
			wantMsg:     "cover.jpg must be present",
		},
		{
			name: "M4B with loose png",
			meta: &metadata.Metadata{
				CoverImage: smallCover,
				Tracks:     []metadata.Track{{Container: "M4B"}},
			},
			setup: func(dir string) error {
				return os.WriteFile(filepath.Join(dir, "folder.png"), smallCover, 0644)
			},
			wantViolLen: 1,
			wantMsg:     "loose image folder.png",
		},
		{
			name:        "Nil metadata",
			meta:        nil,
			wantViolLen: 0,
		},
		{
			name: "Empty tracks",
			meta: &metadata.Metadata{
				OriginalPath: tempDir,
				Tracks:       []metadata.Track{},
			},
			wantViolLen: 0,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			testDir := t.TempDir()
			if tt.meta != nil {
				tt.meta.OriginalPath = testDir
			}

			if tt.setup != nil {
				if err := tt.setup(testDir); err != nil {
					t.Fatalf("setup failed: %v", err)
				}
			}

			ctx := context.Background()
			violations := CheckCoverPlacement(ctx, tt.meta)

			if len(violations) != tt.wantViolLen {
				t.Errorf("CheckCoverPlacement() violations count = %v, want %v", len(violations), tt.wantViolLen)
			}

			if tt.wantMsg != "" && len(violations) > 0 {
				if !contains(violations[0].Message, tt.wantMsg) {
					t.Errorf("CheckCoverPlacement() message = %v, want to contain %v", violations[0].Message, tt.wantMsg)
				}
			}
		})
	}
}
