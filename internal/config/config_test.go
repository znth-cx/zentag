package config

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoad_DefaultsWhenNoConfigFile(t *testing.T) {
	t.Chdir(t.TempDir())
	homeDir := t.TempDir()
	t.Setenv("HOME", homeDir)
	t.Setenv("APPDATA", homeDir)

	wd, err := os.Getwd()
	require.NoError(t, err)

	cfg, err := Load("")
	require.NoError(t, err)
	assert.Equal(t, "ffmpeg", cfg.FFmpegPath)
	assert.Equal(t, "ffprobe", cfg.FFprobePath)
	assert.Equal(t, "mediainfo", cfg.MediaInfoPath)
	// Dirs resolved to absolute at load time.
	assert.Equal(t, filepath.Join(wd, "zentag-output"), cfg.OutputDir)
	assert.True(t, filepath.IsAbs(cfg.SessionDir))
}

func TestLoad_ExplicitConfigFileOverridesDefaults(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "custom.yaml")
	outDir := filepath.Join(dir, "out")
	content := []byte("ffmpeg_path: /usr/local/bin/ffmpeg\nffprobe_path: /usr/local/bin/ffprobe\nmediainfo_path: /usr/local/bin/mediainfo\noutput_dir: " + filepath.ToSlash(outDir) + "\n")
	require.NoError(t, os.WriteFile(cfgPath, content, 0o644))

	cfg, err := Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, "/usr/local/bin/ffmpeg", cfg.FFmpegPath)
	assert.Equal(t, "/usr/local/bin/ffprobe", cfg.FFprobePath)
	assert.Equal(t, "/usr/local/bin/mediainfo", cfg.MediaInfoPath)
	assert.Equal(t, outDir, cfg.OutputDir)
}

func TestLoad_ExplicitConfigFileMissingErrors(t *testing.T) {
	cfg, err := Load(filepath.Join(t.TempDir(), "missing.yaml"))
	require.Error(t, err)
	assert.Nil(t, cfg)
}

func TestLoad_NewKeysDefaults(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "zentag.yaml")
	require.NoError(t, os.WriteFile(cfgPath, []byte("output_dir: "+filepath.ToSlash(dir)+"\n"), 0o644))
	t.Setenv(OfflineEnv, "")

	cfg, err := Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, ChapterWriterTagLib, cfg.M4BChapterWriter)
	assert.Equal(t, DefaultM4BChapterWriter, cfg.M4BChapterWriter)
	assert.False(t, cfg.EmbedCoverMultifile)
	assert.Empty(t, cfg.ExtraTags)
	assert.False(t, cfg.VerifyDeep)
	assert.Equal(t, 24*time.Hour, cfg.AudnexusCacheTTL)
	assert.True(t, cfg.RegionFallback)
	assert.False(t, cfg.Offline)
}

func TestLoad_NewKeysFromFile(t *testing.T) {
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "zentag.yaml")
	content := `output_dir: ` + filepath.ToSlash(dir) + `
m4b_chapter_writer: FFmpeg
embed_cover_multifile: true
verify_deep: true
audnexus_cache_ttl: 90m
region_fallback: false
offline: true
extra_tags:
  m4b:
    - "----:com.apple.iTunes:AUTHOR=Jane Doe"
  MP3:
    - "TXXX:NOTE=a=b"
`
	require.NoError(t, os.WriteFile(cfgPath, []byte(content), 0o644))
	t.Setenv(OfflineEnv, "")

	cfg, err := Load(cfgPath)
	require.NoError(t, err)
	assert.Equal(t, ChapterWriterFFmpeg, cfg.M4BChapterWriter, "value is case-folded")
	assert.True(t, cfg.EmbedCoverMultifile)
	assert.True(t, cfg.VerifyDeep)
	assert.Equal(t, 90*time.Minute, cfg.AudnexusCacheTTL)
	assert.False(t, cfg.RegionFallback)
	assert.True(t, cfg.Offline)
	assert.Equal(t, []ExtraTag{{Key: "----:com.apple.iTunes:AUTHOR", Value: "Jane Doe"}}, cfg.ExtraTagsFor("m4b"))
	assert.Equal(t, []ExtraTag{{Key: "TXXX:NOTE", Value: "a=b"}}, cfg.ExtraTagsFor("MP3"), "only the first = splits")
	assert.Empty(t, cfg.ExtraTagsFor("flac"))
}

func TestLoad_InvalidNewKeysError(t *testing.T) {
	cases := map[string]string{
		"chapter writer": "m4b_chapter_writer: mp4box\n",
		"negative ttl":   "audnexus_cache_ttl: -1h\n",
		"extra format":   "extra_tags:\n  ogg: [\"A=b\"]\n",
		"extra entry":    "extra_tags:\n  flac: [\"NOVALUE\"]\n",
		"extra key":      "extra_tags:\n  flac: [\"=value\"]\n",
	}
	for name, body := range cases {
		t.Run(name, func(t *testing.T) {
			cfgPath := filepath.Join(t.TempDir(), "zentag.yaml")
			require.NoError(t, os.WriteFile(cfgPath, []byte(body), 0o644))
			_, err := Load(cfgPath)
			assert.Error(t, err)
		})
	}
}

func TestLoad_OfflineEnvForcesOffline(t *testing.T) {
	for _, tc := range []struct {
		env  string
		want bool
	}{{"1", true}, {"true", true}, {"0", false}, {"", false}, {"bogus", false}} {
		t.Run(tc.env, func(t *testing.T) {
			cfgPath := filepath.Join(t.TempDir(), "zentag.yaml")
			require.NoError(t, os.WriteFile(cfgPath, []byte("offline: false\n"), 0o644))
			t.Setenv(OfflineEnv, tc.env)
			cfg, err := Load(cfgPath)
			require.NoError(t, err)
			assert.Equal(t, tc.want, cfg.Offline)
		})
	}
}

func TestExtraTagsFor_NilConfig(t *testing.T) {
	var c *Config
	assert.Nil(t, c.ExtraTagsFor("m4b"))
}

func TestIsOffline_ConfigOrEnv(t *testing.T) {
	t.Setenv(OfflineEnv, "")
	var none *Config
	assert.False(t, none.IsOffline())
	assert.False(t, (&Config{}).IsOffline())
	assert.True(t, (&Config{Offline: true}).IsOffline())
	for _, v := range []string{"1", "true", "TRUE", "t"} {
		t.Setenv(OfflineEnv, v)
		assert.True(t, none.IsOffline(), v)
		assert.True(t, (&Config{}).IsOffline(), v)
	}
	t.Setenv(OfflineEnv, "0")
	assert.False(t, (&Config{}).IsOffline())
}
