//go:build integration

package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/core/ffmpeg"
	"github.com/znth-cx/zentag/core/session"
	"github.com/znth-cx/zentag/core/writers"
	"github.com/znth-cx/zentag/core/writers/ItemEngine"
	"github.com/znth-cx/zentag/internal/config"
	"github.com/znth-cx/zentag/internal/logging"
	"github.com/znth-cx/zentag/internal/testutil"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// TestTransform_InterruptDuringWriteLeavesNothingAndResumes checks staging and resume: a SIGINT (context
// cancel, as main.go's signal.NotifyContext does) while the real engines write a multi-file item leaves no output and no
// staging dir, keeps the session, and the next run resumes from it and writes the item.
func TestTransform_InterruptDuringWriteLeavesNothingAndResumes(t *testing.T) {
	paths := testutil.RequireTools(t, tools.FFmpeg, tools.FFprobe, tools.MediaInfo)
	res := testutil.Corpus(t, false)
	it := testutil.CorpusItem(t, res, "E13") // multi-file MP3: several engine writes to interrupt between
	_, input := testutil.CopyItem(t, it)

	logger = logging.New(false)
	old := cfg
	base := t.TempDir()
	cfg = &config.Config{
		FFmpegPath: paths[tools.FFmpeg], FFprobePath: paths[tools.FFprobe], MediaInfoPath: paths[tools.MediaInfo],
		OutputDir: filepath.Join(base, "out"), SessionDir: filepath.Join(base, "sessions"),
		M4BChapterWriter: config.DefaultM4BChapterWriter, Offline: true,
	}
	t.Cleanup(func() { cfg = old })
	flags := it.TransformFlags()
	for i := 0; i < len(flags); i++ {
		name := strings.TrimPrefix(flags[i], "--")
		if i+1 < len(flags) && !strings.HasPrefix(flags[i+1], "--") {
			setTransformFlag(t, name, flags[i+1])
			i++
		} else {
			setTransformFlag(t, name, "true")
		}
	}
	setTransformFlag(t, "yes", "true")

	// Interrupt as soon as the first output file exists in staging, and let the engine return only after the
	// cancel, so the interrupt always lands before the rename.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	realWrite := engineWrite
	t.Cleanup(func() { engineWrite = realWrite })
	var staging string
	engineWrite = func(wctx context.Context, req writers.Request, ff *ffmpeg.Wrapper, o writers.Options) (*writers.Result, error) {
		staging = filepath.Dir(req.StagingDir)
		var once sync.Once
		done := make(chan struct{})
		go func() {
			defer once.Do(func() { cancel(); close(done) })
			for range 2000 {
				if entries, _ := os.ReadDir(req.StagingDir); len(entries) > 0 {
					return
				}
				time.Sleep(5 * time.Millisecond)
			}
		}()
		r, err := ItemEngine.Write(wctx, req, ff, o)
		<-done
		return r, err
	}

	transformCmd.SetContext(ctx)
	transformCmd.SetIn(strings.NewReader(""))
	var out strings.Builder
	transformCmd.SetOut(&out)
	err := transformCmd.RunE(transformCmd, []string{input})
	require.Error(t, err, "an interrupted write fails")
	assert.ErrorIs(t, err, context.Canceled)
	require.NotEmpty(t, staging, "the engine was reached")

	entries, err := os.ReadDir(cfg.OutputDir)
	require.NoError(t, err)
	assert.Empty(t, entries, "no partial output and no staging dir after the interrupt")
	assert.NoDirExists(t, staging)

	st, found, err := session.LoadState(context.Background(), cfg.SessionDir, input)
	require.NoError(t, err)
	require.True(t, found, "the session survives the interrupt")
	assert.Empty(t, st.StagingDir, "the aborted staging dir is no longer recorded")
	assert.Equal(t, 2, st.Version)
	stale, why := st.Stale(input)
	assert.False(t, stale, why)

	// resume: no interrupt this time
	engineWrite = realWrite
	transformCmd.SetContext(context.Background())
	out.Reset()
	require.NoError(t, transformCmd.RunE(transformCmd, []string{input}), out.String())
	assert.Contains(t, out.String(), "Wrote")
	entries, err = os.ReadDir(cfg.OutputDir)
	require.NoError(t, err)
	require.Len(t, entries, 1, "exactly the item directory")
	assert.False(t, strings.HasPrefix(entries[0].Name(), "."), entries[0].Name())
}
