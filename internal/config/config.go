package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/viper"
)

// M4B chapter writers. The default lives in DefaultM4BChapterWriter only.
const (
	ChapterWriterTagLib = "taglib" // TagLib writes QT + Nero chapters and mdhd in the single save
	ChapterWriterFFmpeg = "ffmpeg" // fallback: an ffmpeg remux writes the chapter track and mdhd, TagLib only ilst + covr
)

// DefaultM4BChapterWriter is the chapter writer used when the config names none.
const DefaultM4BChapterWriter = ChapterWriterTagLib

// DefaultAudnexusCacheTTL is how long audnexus responses stay cached.
const DefaultAudnexusCacheTTL = 24 * time.Hour

// OfflineEnv set to a true value ("1", "true", ...) skips every audnexus/network lookup in transform, like config `offline: true`.
const OfflineEnv = "ZENTAG_OFFLINE"

// ExtraTagFormats are the extra_tags map keys: one list of "KEY=value" per output format.
var ExtraTagFormats = []string{"m4b", "mp3", "flac"}

// Config holds the zentag runtime configuration.
type Config struct {
	FFmpegPath    string `mapstructure:"ffmpeg_path"`
	FFprobePath   string `mapstructure:"ffprobe_path"`
	MediaInfoPath string `mapstructure:"mediainfo_path"`
	EbookMetaPath string `mapstructure:"ebook_meta_path"`
	OutputDir     string `mapstructure:"output_dir"`
	// SessionDir holds per-item session JSON for resuming after crashes. Removed only via --clean.
	SessionDir string `mapstructure:"session_dir"`

	// M4BChapterWriter picks the chapter writer: ChapterWriterTagLib or ChapterWriterFFmpeg.
	M4BChapterWriter string `mapstructure:"m4b_chapter_writer"`
	// EmbedCoverMultifile re-enables embedded pictures in MP3/FLAC output; default strips them, cover.jpg is the RULES location.
	EmbedCoverMultifile bool `mapstructure:"embed_cover_multifile"`
	// ExtraTags lets power users write extra items: format ("m4b", "mp3", "flac") -> "KEY=value" entries. They replace an existing item with the same key.
	ExtraTags map[string][]string `mapstructure:"extra_tags"`
	// VerifyDeep runs the full ffmpeg decode check on every write, as if --deep were given.
	VerifyDeep bool `mapstructure:"verify_deep"`
	// AudnexusCacheTTL is how long cached audnexus responses are trusted.
	AudnexusCacheTTL time.Duration `mapstructure:"audnexus_cache_ttl"`
	// RegionFallback retries other audnexus regions on 404; false asks only the requested region.
	RegionFallback bool `mapstructure:"region_fallback"`
	// Offline skips all audnexus/network lookups in transform; the ZENTAG_OFFLINE env var forces it on.
	Offline bool `mapstructure:"offline"`
}

// ExtraTag is one parsed extra_tags entry.
type ExtraTag struct {
	Key   string
	Value string
}

// ExtraTagsFor returns format's extra_tags entries parsed into key/value pairs, in config order. Load has already validated them.
func (c *Config) ExtraTagsFor(format string) []ExtraTag {
	if c == nil {
		return nil
	}
	var out []ExtraTag
	for _, e := range c.ExtraTags[strings.ToLower(format)] {
		k, v, _ := strings.Cut(e, "=")
		out = append(out, ExtraTag{Key: strings.TrimSpace(k), Value: v})
	}
	return out
}

// Load reads config from cfgFile or searches "." and user config dir for "zentag.yaml".
// If not found and cfgFile is empty, writes a default to user config dir as a starting point.
func Load(cfgFile string) (*Config, error) {
	v := viper.New()
	v.SetDefault("ffmpeg_path", "ffmpeg")
	v.SetDefault("ffprobe_path", "ffprobe")
	v.SetDefault("mediainfo_path", "mediainfo")
	v.SetDefault("ebook_meta_path", "ebook-meta")
	v.SetDefault("output_dir", "./zentag-output")
	// Prefer user config dir for session_dir so resume works from any cwd. Fallback is Abs'd after unmarshal.
	if configDir, err := os.UserConfigDir(); err == nil {
		v.SetDefault("session_dir", filepath.Join(configDir, "zentag", "sessions"))
	} else {
		v.SetDefault("session_dir", "./zentag-sessions")
	}
	v.SetDefault("m4b_chapter_writer", DefaultM4BChapterWriter)
	v.SetDefault("embed_cover_multifile", false)
	v.SetDefault("extra_tags", map[string][]string{})
	v.SetDefault("verify_deep", false)
	// string, not a Duration, so the written default file reads "24h0m0s" rather than nanoseconds
	v.SetDefault("audnexus_cache_ttl", DefaultAudnexusCacheTTL.String())
	v.SetDefault("region_fallback", true)
	v.SetDefault("offline", false)

	if cfgFile != "" {
		v.SetConfigFile(cfgFile)
	} else {
		v.SetConfigName("zentag")
		// LANDMINE: SetConfigType matches extensionless files like "./zentag" binary.
		// Leaving unset forces ".yaml" extension match, avoiding false positives.
		v.AddConfigPath(".")
		if configDir, err := os.UserConfigDir(); err == nil {
			v.AddConfigPath(filepath.Join(configDir, "zentag"))
		}
	}

	if err := v.ReadInConfig(); err != nil {
		var notFound viper.ConfigFileNotFoundError
		// Explicit path must exist and parse. Auto-discovery may miss, defaults OK.
		if cfgFile != "" || !errors.As(err, &notFound) {
			return nil, fmt.Errorf("reading config: %w", err)
		}

		if err := writeDefaultConfig(v); err != nil {
			return nil, fmt.Errorf("writing default config: %w", err)
		}
	}

	var cfg Config
	if err := v.Unmarshal(&cfg); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}

	// Resolve dirs to absolute so behavior is cwd-independent across runs.
	for _, dir := range []*string{&cfg.OutputDir, &cfg.SessionDir} {
		abs, err := filepath.Abs(*dir)
		if err != nil {
			return nil, fmt.Errorf("resolving path %q: %w", *dir, err)
		}
		*dir = abs
	}

	if err := cfg.validate(); err != nil {
		return nil, fmt.Errorf("parsing config: %w", err)
	}
	if EnvOffline() {
		cfg.Offline = true
	}
	return &cfg, nil
}

// EnvOffline reports ZENTAG_OFFLINE set to a true value (strconv.ParseBool: 1, t, true, ...).
func EnvOffline() bool {
	on, ok := envBool(OfflineEnv)
	return ok && on
}

// IsOffline is the one offline switch for every command: config offline or ZENTAG_OFFLINE. A nil Config (tests that skip
// Load) still honours the env var.
func (c *Config) IsOffline() bool {
	return (c != nil && c.Offline) || EnvOffline()
}

// validate rejects values the writers would otherwise misread silently.
func (c *Config) validate() error {
	c.M4BChapterWriter = strings.ToLower(strings.TrimSpace(c.M4BChapterWriter))
	if c.M4BChapterWriter == "" {
		c.M4BChapterWriter = DefaultM4BChapterWriter
	}
	if c.M4BChapterWriter != ChapterWriterTagLib && c.M4BChapterWriter != ChapterWriterFFmpeg {
		return fmt.Errorf("m4b_chapter_writer %q: want %q or %q", c.M4BChapterWriter, ChapterWriterTagLib, ChapterWriterFFmpeg)
	}
	if c.AudnexusCacheTTL < 0 {
		return fmt.Errorf("audnexus_cache_ttl %s: must not be negative", c.AudnexusCacheTTL)
	}
	if c.AudnexusCacheTTL == 0 {
		c.AudnexusCacheTTL = DefaultAudnexusCacheTTL
	}
	// viper lower-cases map keys; normalise anyway for hand-built Configs
	norm := make(map[string][]string, len(c.ExtraTags))
	for format, entries := range c.ExtraTags {
		f := strings.ToLower(strings.TrimSpace(format))
		if !slices.Contains(ExtraTagFormats, f) {
			return fmt.Errorf("extra_tags: unknown format %q, want one of %s", format, strings.Join(ExtraTagFormats, ", "))
		}
		for _, e := range entries {
			if k, _, ok := strings.Cut(e, "="); !ok || strings.TrimSpace(k) == "" {
				return fmt.Errorf("extra_tags.%s: entry %q is not KEY=value", f, e)
			}
		}
		norm[f] = append(norm[f], entries...)
	}
	c.ExtraTags = norm
	return nil
}

// envBool parses an env var with strconv.ParseBool; ok is false when unset or unparseable.
func envBool(name string) (val, ok bool) {
	s := strings.TrimSpace(os.Getenv(name))
	if s == "" {
		return false, false
	}
	b, err := strconv.ParseBool(s)
	if err != nil {
		slog.Warn("ignoring unparseable boolean env var", "name", name, "value", s)
		return false, false
	}
	return b, true
}

// writeDefaultConfig writes default config to user config dir so user has an editable starting point. No-op if user config dir unavailable.
func writeDefaultConfig(v *viper.Viper) error {
	configDir, err := os.UserConfigDir()
	if err != nil {
		slog.Warn("skipping default config write, user config dir unavailable", "error", err)
		return nil
	}

	dir := filepath.Join(configDir, "zentag")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	return v.SafeWriteConfigAs(filepath.Join(dir, "zentag.yaml"))
}
