package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/znth-cx/zentag/internal/taglib"
	"github.com/znth-cx/zentag/internal/version"
)

// Version and free-space thresholds.
const (
	ffmpegRecommendedMajor = 6       // older builds lack features the deep checks use; warn only
	mediainfoCoverMajor    = 25      // General.Cover for every format needs MediaInfo >= 25.07
	mediainfoCoverMinor    = 7       //
	lowFreeSpace           = 1 << 30 // warn below 1 GiB free in output_dir
	toolTimeout            = 15 * time.Second
)

// runTool runs a tool for doctor; a seam for tests.
var runTool = func(ctx context.Context, bin string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, toolTimeout)
	defer cancel()
	return exec.CommandContext(ctx, bin, args...).CombinedOutput()
}

// doctorStatus is one check's outcome.
type doctorStatus int

const (
	doctorOK doctorStatus = iota
	doctorWarn
	doctorFail
)

// doctorCheck is one line of the doctor report.
type doctorCheck struct {
	Name   string
	Status doctorStatus
	Detail string
}

var doctorCmd = &cobra.Command{
	Use:   "doctor",
	Short: "Check zentag's tools, tag engine and output directory",
	Long: `doctor checks that ffmpeg, ffprobe and MediaInfo are installed and recent enough (ffmpeg >= 6.0 recommended,
MediaInfo >= 25.07 required to judge cover visibility), that the embedded TagLib engine can write and read back a
generated file, and how much space output_dir has. It exits nonzero when something required is missing.`,
	Args: cobra.NoArgs,
	RunE: func(cmd *cobra.Command, _ []string) error {
		checks := runDoctor(cmd.Context())
		out := cmd.OutOrStdout()
		fmt.Fprintf(out, "zentag %s\n", version.Version)
		failed := false
		for _, c := range checks {
			symbol := checkPassStyle.Render("✓")
			switch c.Status {
			case doctorWarn:
				symbol = checkWarnStyle.Render("⚠")
			case doctorFail:
				symbol = checkFailStyle.Render("✗")
				failed = true
			}
			fmt.Fprintf(out, "%s %s: %s\n", symbol, c.Name, c.Detail)
		}
		if failed {
			return errors.New("doctor: required checks failed")
		}
		return nil
	},
}

func init() {
	rootCmd.AddCommand(doctorCmd)
}

// runDoctor runs every check in display order.
func runDoctor(ctx context.Context) []doctorCheck {
	return []doctorCheck{
		checkFFTool(ctx, "ffmpeg", cfg.FFmpegPath),
		checkFFTool(ctx, "ffprobe", cfg.FFprobePath),
		checkMediaInfo(ctx, cfg.MediaInfoPath),
		checkEbookMeta(ctx, cfg.EbookMetaPath),
		checkTagLib(),
		checkOutputSpace(cfg.OutputDir),
	}
}

// ffVersion matches "ffmpeg version 9.0.2-full_build…" and "ffprobe version n7.1…"; git builds ("N-113238-g…") have no release number.
var ffVersion = regexp.MustCompile(`version\s+n?(\d+)\.(\d+)(?:\.(\d+))?`)

func checkFFTool(ctx context.Context, name, bin string) doctorCheck {
	c := doctorCheck{Name: name}
	out, err := runTool(ctx, bin, "-hide_banner", "-version")
	if err != nil && len(out) == 0 {
		c.Status, c.Detail = doctorFail, fmt.Sprintf("not runnable at %q: %v (set %s_path in the config)", bin, err, name)
		return c
	}
	first := firstLine(out)
	m := ffVersion.FindSubmatch(out)
	if m == nil {
		c.Status, c.Detail = doctorWarn, fmt.Sprintf("version unknown (%s); %d.0 or newer is recommended", first, ffmpegRecommendedMajor)
		return c
	}
	major, _ := strconv.Atoi(string(m[1]))
	v := string(m[1]) + "." + string(m[2])
	if len(m[3]) > 0 {
		v += "." + string(m[3])
	}
	c.Detail = fmt.Sprintf("%s (%s)", v, bin)
	if major < ffmpegRecommendedMajor {
		c.Status = doctorWarn
		c.Detail += fmt.Sprintf("; %d.0 or newer is recommended", ffmpegRecommendedMajor)
	}
	return c
}

// miVersion matches "MediaInfoLib - v26.05".
var miVersion = regexp.MustCompile(`v(\d+)\.(\d+)`)

func checkMediaInfo(ctx context.Context, bin string) doctorCheck {
	c := doctorCheck{Name: "mediainfo"}
	out, err := runTool(ctx, bin, "--Version")
	if err != nil && len(out) == 0 {
		c.Status, c.Detail = doctorFail, fmt.Sprintf("not runnable at %q: %v (set mediainfo_path in the config)", bin, err)
		return c
	}
	m := miVersion.FindSubmatch(out)
	if m == nil {
		c.Status, c.Detail = doctorWarn, fmt.Sprintf("version unknown (%s)", strings.TrimSpace(string(out)))
		return c
	}
	major, _ := strconv.Atoi(string(m[1]))
	minor, _ := strconv.Atoi(string(m[2]))
	c.Detail = fmt.Sprintf("%s.%s (%s)", m[1], m[2], bin)
	if major < mediainfoCoverMajor || (major == mediainfoCoverMajor && minor < mediainfoCoverMinor) {
		c.Status = doctorFail
		c.Detail += fmt.Sprintf("; %d.%02d or newer is required to check cover visibility (RULES §4/§8)", mediainfoCoverMajor, mediainfoCoverMinor)
	}
	return c
}

// checkEbookMeta is optional: only `zentag ebook` uses calibre's ebook-meta.
func checkEbookMeta(ctx context.Context, bin string) doctorCheck {
	c := doctorCheck{Name: "ebook-meta"}
	out, err := runTool(ctx, bin, "--version")
	if err != nil && len(out) == 0 {
		c.Status, c.Detail = doctorWarn, fmt.Sprintf("not found at %q; only `zentag ebook` needs it", bin)
		return c
	}
	c.Detail = firstLine(out)
	return c
}

// checkTagLib writes a tag into a generated FLAC through the embedded TagLib and reads it back with a fresh handle.
func checkTagLib() doctorCheck {
	c := doctorCheck{Name: "tag engine"}
	dir, err := os.MkdirTemp("", "zentag-doctor-")
	if err != nil {
		c.Status, c.Detail = doctorFail, fmt.Sprintf("temp dir: %v", err)
		return c
	}
	defer os.RemoveAll(dir)
	path := filepath.Join(dir, "doctor.flac")
	if err := os.WriteFile(path, minimalFLAC(), 0o644); err != nil {
		c.Status, c.Detail = doctorFail, fmt.Sprintf("write temp file: %v", err)
		return c
	}
	nonce := strconv.FormatInt(time.Now().UnixNano(), 36)
	if err := tagRoundTrip(path, nonce); err != nil {
		c.Status, c.Detail = doctorFail, fmt.Sprintf("TagLib round trip failed: %v", err)
		return c
	}
	c.Detail = "TagLib (wasm) wrote and read back a tag"
	return c
}

func tagRoundTrip(path, nonce string) error {
	f, err := taglib.Open(path, taglib.OpenOptions{})
	if err != nil {
		return err
	}
	if err := f.XiphReplaceFields(map[string][]string{"ZENTAG_DOCTOR": {nonce}}); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Save(); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	g, err := taglib.Open(path, taglib.OpenOptions{ReadOnly: true})
	if err != nil {
		return err
	}
	defer g.Close()
	fields, err := g.XiphFields()
	if err != nil {
		return err
	}
	if got := fields["ZENTAG_DOCTOR"]; len(got) != 1 || got[0] != nonce {
		return fmt.Errorf("read back %q, wrote %q", got, nonce)
	}
	return nil
}

// minimalFLAC is a valid FLAC stream with no audio frames: the "fLaC" marker, STREAMINFO (44.1 kHz, mono, 16 bit) and an empty
// VORBIS_COMMENT block (FLAC format spec, METADATA_BLOCK_STREAMINFO / VORBIS_COMMENT).
func minimalFLAC() []byte {
	b := []byte("fLaC")
	b = append(b, 0x00, 0, 0, 34) // STREAMINFO, not last, 34 bytes
	si := make([]byte, 34)
	binary.BigEndian.PutUint16(si[0:], 4096) // min block size
	binary.BigEndian.PutUint16(si[2:], 4096) // max block size
	binary.BigEndian.PutUint64(si[10:], uint64(44100)<<44|uint64(15)<<36)
	b = append(b, si...)
	vendor := "zentag doctor"
	vc := binary.LittleEndian.AppendUint32(nil, uint32(len(vendor)))
	vc = append(vc, vendor...)
	vc = binary.LittleEndian.AppendUint32(vc, 0)
	b = append(b, 0x84, 0, 0, byte(len(vc))) // VORBIS_COMMENT, last block
	return append(b, vc...)
}

// checkOutputSpace reports the free space where transform stages its output (staging needs input size × 1.1 + 64 MiB).
func checkOutputSpace(dir string) doctorCheck {
	c := doctorCheck{Name: "output_dir"}
	probe := dir
	for {
		if _, err := os.Stat(probe); err == nil {
			break
		}
		parent := filepath.Dir(probe)
		if parent == probe {
			c.Status, c.Detail = doctorWarn, fmt.Sprintf("%s: no existing parent directory", dir)
			return c
		}
		probe = parent
	}
	free, err := diskFreeBytes(probe)
	if err != nil {
		c.Status, c.Detail = doctorWarn, fmt.Sprintf("%s: free space unknown: %v", dir, err)
		return c
	}
	c.Detail = fmt.Sprintf("%s: %.1f GiB free", dir, float64(free)/(1<<30))
	if probe != dir {
		c.Detail += " (directory not created yet)"
	}
	if free < lowFreeSpace {
		c.Status = doctorWarn
		c.Detail += "; transform needs about 1.1x the input size plus 64 MiB"
	}
	return c
}

func firstLine(b []byte) string {
	line, _, _ := bytes.Cut(bytes.TrimSpace(b), []byte("\n"))
	return strings.TrimSpace(string(line))
}
