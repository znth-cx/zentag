package main

import (
	"bytes"
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// dumpRunner answers mediainfo's text dump (no --Output) and delegates JSON to the fake.
type dumpRunner struct{ json *fakeMediainfoRunner }

func (d dumpRunner) Run(ctx context.Context, bin string, args []string) ([]byte, error) {
	if len(args) == 1 {
		return []byte("General\nFormat : MPEG-4\n"), nil
	}
	return d.json.Run(ctx, bin, args)
}

func runInfo(t *testing.T, path string) string {
	t.Helper()
	var out bytes.Buffer
	infoCmd.SetContext(context.Background())
	infoCmd.SetOut(&out)
	require.NoError(t, infoCmd.RunE(infoCmd, []string{path}))
	return out.String()
}

// info prints the torrent title (the directory name) and the MediaInfo text of the first audio file.
func TestInfoCmd_TitleAndMediaInfo(t *testing.T) {
	setTestConfig(t)
	bookDir, file := cleanM4B(t, cleanGeneral)
	mi := newMediaInfoWrapper("")
	mi.Runner = dumpRunner{json: mi.Runner.(*fakeMediainfoRunner)}
	swapWrappers(t, newFFmpegWrapper("", ""), mi)

	out := runInfo(t, bookDir)
	assert.Contains(t, out, "Torrent title:\nTest Author - Test Book (2020) ENG {Test Narrator} [WEB] M4B AAC 64kbps\n")
	assert.Contains(t, out, "Format : MPEG-4")
	assert.NotContains(t, out, "Note:", "the directory already has the RULES name")

	out = runInfo(t, file)
	assert.Contains(t, out, "Torrent title:\nTest Author - Test Book (2020) ENG {Test Narrator} [WEB] M4B AAC 64kbps\n")
}

func TestRedactCompleteName(t *testing.T) {
	in := "General\r\nComplete name                            : C:\\Users\\someone\\Books\\X - Y\\X - Y.m4b\r\nFormat                                   : MPEG-4\r\n"
	want := "General\r\nComplete name                            : X - Y.m4b\r\nFormat                                   : MPEG-4\r\n"
	if got := redactCompleteName(in); got != want {
		t.Fatalf("redactCompleteName() = %q, want %q", got, want)
	}
	unix := "Complete name : /home/u/a b/c.mp3\n"
	if got := redactCompleteName(unix); got != "Complete name : c.mp3\n" {
		t.Fatalf("unix: %q", got)
	}
}
