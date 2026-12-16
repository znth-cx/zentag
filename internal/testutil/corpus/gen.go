package corpus

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// gen is the per-item build context handed to a recipe.
type gen struct {
	ctx   context.Context
	env   *env
	it    *Item
	dir   string // item temp dir: in/, assets/, work/
	mu    sync.Mutex
	tools map[string]bool
}

func (g *gen) use(tool string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.tools == nil {
		g.tools = map[string]bool{}
	}
	g.tools[tool] = true
}

func (g *gen) used() []string {
	out := make([]string, 0, len(g.tools))
	for t := range g.tools {
		out = append(out, t)
	}
	sort.Strings(out)
	return out
}

func (g *gen) in(rel string) string { return filepath.Join(g.dir, "in", filepath.FromSlash(rel)) }
func (g *gen) asset(rel string) string {
	return filepath.Join(g.dir, "assets", filepath.FromSlash(rel))
}
func (g *gen) work(name string) string { return filepath.Join(g.dir, "work", name) }
func (g *gen) feature(k, v string)     { g.it.Features[k] = v }

// flag records a transform flag (with an optional value) once per name.
func (g *gen) flag(name string, value ...string) {
	for _, f := range g.it.Flags {
		if f == name {
			return
		}
	}
	g.it.Flags = append(append(g.it.Flags, name), value...)
}
func (g *gen) hasMutagen() bool          { return g.env.mutagenPy != "" }
func (g *gen) mkdir(rel string) error    { return os.MkdirAll(g.in(rel), 0o755) }
func (g *gen) write(rel, s string) error { return os.WriteFile(g.in(rel), []byte(s), 0o644) }

// toolTimeout bounds one tool run; ffFor raises it for the few long builds (E10's > 4 GiB concat).
const toolTimeout = 10 * time.Minute

// run executes a tool with a timeout and returns a wrapped error with its output.
func (g *gen) run(name, bin string, args ...string) error {
	return g.runFor(toolTimeout, name, bin, args...)
}

// runFor is run with an explicit timeout.
func (g *gen) runFor(timeout time.Duration, name, bin string, args ...string) error {
	g.use(name)
	ctx, cancel := context.WithTimeout(g.ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, args...)
	cmd.Dir = filepath.Join(g.dir, "work")
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s %s: %w\n%s", name, strings.Join(args, " "), err, bytes.TrimSpace(out))
	}
	return nil
}

// ff runs ffmpeg deterministically (bitexact) and lightly (two threads per job).
func (g *gen) ff(args ...string) error { return g.ffFor(toolTimeout, args...) }

// ffFor is ff with an explicit timeout.
func (g *gen) ffFor(timeout time.Duration, args ...string) error {
	base := []string{"-hide_banner", "-nostdin", "-v", "error", "-y", "-threads", "2"}
	return g.runFor(timeout, "ffmpeg", g.env.ffmpeg, append(base, args...)...)
}

// bitexact is appended before every ffmpeg output path.
var bitexact = []string{"-fflags", "+bitexact", "-flags", "+bitexact"}

// noise is a lavfi pink-noise input with a fixed seed (noise, not silence, so
// codecs cannot collapse frames).
func noise(seconds float64, seed, rate int, color string, amp float64) []string {
	return []string{"-f", "lavfi", "-i", fmt.Sprintf("anoisesrc=d=%g:c=%s:r=%d:a=%g:seed=%d", seconds, color, rate, amp, seed)}
}

// ffmetaEscape escapes the FFMETADATA special characters = ; # \ and newline.
func ffmetaEscape(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch r {
		case '=', ';', '#', '\\', '\n':
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	return b.String()
}

// writeFFMeta writes an FFMETADATA1 file with global tags and chapters.
func (g *gen) writeFFMeta(name string, tags [][2]string, chapters []Chapter) (string, error) {
	var b strings.Builder
	b.WriteString(";FFMETADATA1\n")
	for _, kv := range tags {
		fmt.Fprintf(&b, "%s=%s\n", kv[0], ffmetaEscape(kv[1]))
	}
	for _, c := range chapters {
		fmt.Fprintf(&b, "[CHAPTER]\nTIMEBASE=1/1000\nSTART=%d\nEND=%d\ntitle=%s\n", c.StartMs, c.EndMs, ffmetaEscape(c.Title))
	}
	p := g.work(name)
	return p, os.WriteFile(p, []byte(b.String()), 0o644)
}

// mp4StdTags are the iTunes atoms ffmpeg's ipod/mp4 muxer writes from metadata
// keys (title→©nam, artist→©ART, composer→©wrt, date→©day, genre→©gen,
// description→desc, album→©alb).
func mp4StdTags(b Book) [][2]string {
	tags := [][2]string{
		{"title", b.Title}, {"album", b.Title}, {"artist", strings.Join(b.Author, ";")},
		{"composer", strings.Join(b.Narrator, ";")}, {"date", strconv.Itoa(b.Year)},
	}
	if len(b.Genre) > 0 {
		tags = append(tags, [2]string{"genre", strings.Join(b.Genre, ";")})
	}
	if b.Description != "" {
		tags = append(tags, [2]string{"description", b.Description})
	}
	return tags
}

// evenChapters splits durMs into n chapters titled by title(i).
func evenChapters(durMs int64, n int, title func(i int) string) []Chapter {
	out := make([]Chapter, n)
	for i := range out {
		out[i] = Chapter{Title: title(i), StartMs: durMs * int64(i) / int64(n), EndMs: durMs * int64(i+1) / int64(n)}
	}
	return out
}

// cover writes a deterministic JPEG (testsrc2 frame) to assets/name.
func (g *gen) cover(name string, size int) (string, error) {
	p := g.asset(name)
	args := []string{"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=%dx%d:d=1", size, size), "-frames:v", "1", "-q:v", "3"}
	args = append(append(args, bitexact...), p)
	return p, g.ff(args...)
}

// noisePNG writes a ~4.3 MB PNG of seeded noise (over 3 MiB, so cover_size trips).
func (g *gen) noisePNG(name string) (string, error) {
	p := g.asset(name)
	args := []string{"-f", "lavfi", "-i", "color=c=gray:s=1200x1200:d=1,format=rgb24,noise=alls=100:allf=t:all_seed=42", "-frames:v", "1"}
	args = append(append(args, bitexact...), p)
	return p, g.ff(args...)
}

// m4bSpec describes one ffmpeg MP4 encode.
type m4bSpec struct {
	out      string
	seconds  float64
	seed     int
	codec    string // aac (default) or eac3
	bitrate  string
	channels int
	rate     int
	format   string // ipod (default) or mp4
	movflags string
	extra    []string // extra output args (before bitexact)
	tags     [][2]string
	chapters []Chapter
	lang     string // mdhd language of the audio track ("" = und)
	cover    string // attached picture (jpeg or png) to embed as covr
}

func (g *gen) encodeMP4(s m4bSpec) error {
	if s.codec == "" {
		s.codec = "aac"
	}
	if s.bitrate == "" {
		s.bitrate = "64k"
	}
	if s.channels == 0 {
		s.channels = 2
	}
	if s.rate == 0 {
		s.rate = 44100
	}
	if s.format == "" {
		s.format = "ipod"
	}
	meta, err := g.writeFFMeta(filepath.Base(s.out)+".ffmeta", s.tags, s.chapters)
	if err != nil {
		return err
	}
	args := noise(s.seconds, s.seed, s.rate, "pink", 0.25)
	args = append(args, "-i", meta)
	if s.cover != "" {
		args = append(args, "-i", s.cover)
	}
	args = append(args, "-map", "0:a", "-map_metadata", "1", "-map_chapters", "1")
	if s.cover != "" {
		args = append(args, "-map", "2:v", "-c:v", "copy", "-disposition:v:0", "attached_pic")
	}
	args = append(args, "-ac", strconv.Itoa(s.channels), "-c:a", s.codec, "-b:a", s.bitrate)
	if s.lang != "" {
		args = append(args, "-metadata:s:a:0", "language="+s.lang)
	}
	if s.movflags != "" {
		args = append(args, "-movflags", s.movflags)
	}
	args = append(args, s.extra...)
	args = append(append(args, bitexact...), "-f", s.format, s.out)
	return g.ff(args...)
}

// mutagenScript is run with python -I; argv[1] is a JSON spec file. It sets
// text atoms (incl. arbitrary 4cc such as CDEK), iTunes freeforms and covr.
const mutagenScript = `
import json, sys
from mutagen.mp4 import MP4, MP4FreeForm, MP4Cover
spec = json.load(open(sys.argv[1], encoding="utf-8"))
m = MP4(spec["path"])
if m.tags is None:
    m.add_tags()
for k in spec.get("delete", []):
    if k in m.tags:
        del m.tags[k]
for k, v in spec.get("text", {}).items():
    m.tags[k] = v
for k, v in spec.get("freeform", {}).items():
    m.tags["----:com.apple.iTunes:" + k] = [MP4FreeForm(x.encode("utf-8")) for x in v]
for k, v in spec.get("rdns", {}).items():
    m.tags[k] = [MP4FreeForm(x.encode("utf-8")) for x in v]
c = spec.get("cover")
if c:
    fmt = MP4Cover.FORMAT_PNG if c["fmt"] == "png" else MP4Cover.FORMAT_JPEG
    m.tags["covr"] = [MP4Cover(open(c["path"], "rb").read(), fmt)]
m.save()
`

type mutagenSpec struct {
	Path     string              `json:"path"`
	Delete   []string            `json:"delete,omitempty"`
	Text     map[string][]string `json:"text,omitempty"`
	Freeform map[string][]string `json:"freeform,omitempty"`
	RDNS     map[string][]string `json:"rdns,omitempty"` // freeforms under their full "----:mean:name" key
	Cover    *struct {
		Path string `json:"path"`
		Fmt  string `json:"fmt"`
	} `json:"cover,omitempty"`
}

func (g *gen) mutagenMP4(s mutagenSpec) error {
	data, err := json.Marshal(s)
	if err != nil {
		return err
	}
	spec := g.work(fmt.Sprintf("mutagen-%d.json", time.Now().UnixNano()))
	if err := os.WriteFile(spec, data, 0o644); err != nil {
		return err
	}
	return g.run("mutagen", g.env.mutagenPy, "-I", "-c", mutagenScript, spec)
}

// bookFreeforms are the RULES iTunes freeforms for b.
func bookFreeforms(b Book) map[string][]string {
	ff := map[string][]string{}
	if b.ISBN != "" {
		ff["ISBN"] = []string{b.ISBN}
	}
	if b.ASIN != "" {
		ff["ASIN"] = []string{b.ASIN}
	}
	if b.Series != "" {
		ff["SERIES"] = []string{b.Series}
		ff["SERIES-PART"] = []string{b.SeriesPart}
	}
	if len(b.Publisher) > 0 {
		ff["PUBLISHER"] = []string{strings.Join(b.Publisher, ";")}
	}
	return ff
}

// tagFreeforms writes the RULES freeforms (plus extra) with mutagen, or, when
// mutagen is absent, records the equivalent transform flags instead.
func (g *gen) tagFreeforms(path string, b Book, extra mutagenSpec) error {
	if g.hasMutagen() {
		extra.Path = path
		if extra.Freeform == nil {
			extra.Freeform = map[string][]string{}
		}
		for k, v := range bookFreeforms(b) {
			if _, set := extra.Freeform[k]; !set {
				extra.Freeform[k] = v
			}
		}
		return g.mutagenMP4(extra)
	}
	g.feature("freeforms", "flags (no mutagen)")
	g.bookFlags(b, "isbn", "asin", "series", "publisher")
	return nil
}

// bookFlags appends transform flags for the named fields of b.
func (g *gen) bookFlags(b Book, fields ...string) {
	for _, f := range fields {
		switch f {
		case "author":
			g.flag("--author", strings.Join(b.Author, ","))
		case "title":
			g.flag("--title", b.Title)
		case "year":
			g.flag("--year", strconv.Itoa(b.Year))
		case "narrator":
			g.flag("--narrator", strings.Join(b.Narrator, ","))
		case "language":
			g.flag("--language", b.Language)
		case "isbn":
			if b.ISBN != "" {
				g.flag("--isbn", b.ISBN)
			}
		case "asin":
			if b.ASIN != "" {
				g.flag("--asin", b.ASIN)
			}
		case "series":
			if b.Series != "" {
				g.flag("--series", b.Series)
				g.flag("--series-part", b.SeriesPart)
			}
		case "publisher":
			if len(b.Publisher) > 0 {
				g.flag("--publisher", strings.Join(b.Publisher, ","))
			}
		case "genre":
			if len(b.Genre) > 0 {
				g.flag("--genre", strings.Join(b.Genre, ","))
			}
		}
	}
}

// coverFlag generates a JPEG asset and passes it as --cover.
func (g *gen) coverFlag() error {
	p, err := g.cover("cover.jpg", 600)
	if err != nil {
		return err
	}
	g.flag("--cover", AssetsToken+"/"+filepath.Base(p))
	return nil
}
