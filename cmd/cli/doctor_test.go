package main

import (
	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/assert"
)

func fakeTools(t *testing.T, outputs map[string]string) {
	t.Helper()
	old := runTool
	runTool = func(_ context.Context, bin string, _ ...string) ([]byte, error) {
		out, ok := outputs[bin]
		if !ok {
			return nil, errors.New("executable file not found")
		}
		return []byte(out), nil
	}
	t.Cleanup(func() { runTool = old })
}

func TestDoctor_ToolVersions(t *testing.T) {
	fakeTools(t, map[string]string{
		"ffmpeg":    "ffmpeg version 9.0.2-full_build-www.gyan.dev Copyright (c) 2000-2026",
		"ffprobe":   "ffprobe version N-113238-gbb819a4ef8-20240109 Copyright",
		"old":       "ffmpeg version 4.4.2-0ubuntu0.22.04.1",
		"mediainfo": "MediaInfo Command line,\nMediaInfoLib - v26.05",
		"oldmi":     "MediaInfo Command line,\nMediaInfoLib - v24.12",
	})
	ctx := context.Background()
	c := checkFFTool(ctx, "ffmpeg", "ffmpeg")
	assert.Equal(t, doctorOK, c.Status)
	assert.Contains(t, c.Detail, "9.0.2")
	assert.Equal(t, doctorWarn, checkFFTool(ctx, "ffprobe", "ffprobe").Status, "git builds have no release number")
	assert.Equal(t, doctorWarn, checkFFTool(ctx, "ffmpeg", "old").Status, "ffmpeg < 6.0 is only a warning")
	assert.Equal(t, doctorFail, checkFFTool(ctx, "ffmpeg", "missing").Status)
	assert.Equal(t, doctorOK, checkMediaInfo(ctx, "mediainfo").Status)
	assert.Equal(t, doctorFail, checkMediaInfo(ctx, "oldmi").Status, "MediaInfo >= 25.07 is required for cover visibility")
	assert.Equal(t, doctorWarn, checkEbookMeta(ctx, "missing").Status, "ebook-meta is optional")
}

// The embedded TagLib writes a tag into a generated file and reads it back.
func TestDoctor_TagLibRoundTrip(t *testing.T) {
	c := checkTagLib()
	assert.Equal(t, doctorOK, c.Status, c.Detail)
}

func TestDoctor_OutputSpace(t *testing.T) {
	c := checkOutputSpace(t.TempDir() + "/not/yet")
	assert.NotEqual(t, doctorFail, c.Status)
	assert.Contains(t, c.Detail, "GiB free")
	assert.Contains(t, c.Detail, "not created yet")
}
