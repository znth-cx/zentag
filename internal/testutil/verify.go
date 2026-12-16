package testutil

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/znth-cx/zentag/internal/testutil/corpus"
	"github.com/znth-cx/zentag/internal/testutil/media"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// The checks below re-implement zentag's output verification and field tables
// from the spec, with their own parsers, so a bug shared by zentag's writer and
// its verifier cannot hide itself.

// MaxCoverBytes is the largest cover zentag may produce.
const MaxCoverBytes = 3 << 20

// JoinTags joins multi-value fields per RULES §4: ";" separated, with "\" → "\\" and ";" → "\;".
func JoinTags(vals []string) string {
	esc := make([]string, len(vals))
	for i, v := range vals {
		esc[i] = strings.ReplaceAll(strings.ReplaceAll(v, `\`, `\\`), ";", `\;`)
	}
	return strings.Join(esc, ";")
}

// Transform keeps the tag items the input already has and rewrites only conflicts. The checks below therefore allow,
// besides zentag's own keys, every item of the input file (the first part of a merge): an item outside zentag's keys
// must come back byte-identical, or, at another location of a field zentag writes, hold zentag's value. Nothing else
// may appear and no kept item may disappear.

// m4bAllowed is every ilst item zentag writes, so an input item there is replaced.
var m4bAllowed = map[string]bool{
	"©ART": true, "aART": true, "©nam": true, "©alb": true, "©day": true, "©wrt": true, "©nrt": true,
	"desc": true, "©gen": true, "covr": true, "disk": true,
	"----:com.apple.iTunes:YEAR": true, "----:com.apple.iTunes:SERIES": true, "----:com.apple.iTunes:SERIES-PART": true,
	"----:com.apple.iTunes:ISBN": true, "----:com.apple.iTunes:ASIN": true, "----:com.apple.iTunes:PUBLISHER": true,
	"----:com.apple.iTunes:ZENTAG": true,
}

// mp3Allowed is every ID3v2 frame zentag writes (TXXX keyed by description; COMM is the description comment, without a description).
var mp3Allowed = map[string]bool{
	"TIT2": true, "TPE1": true, "TDRC": true, "TLAN": true, "TCOM": true, "TALB": true, "TPUB": true,
	"COMM": true, "TCON": true, "TIT3": true, "TPE2": true, "TRCK": true, "TPOS": true,
	"TXXX:SERIES": true, "TXXX:SERIES-PART": true, "TXXX:ISBN": true, "TXXX:ASIN": true,
	"TXXX:YEAR": true, "TXXX:NARRATOR": true, "TXXX:ZENTAG": true,
}

// id3v23Only are ID3v2.3 frames ID3v2.4 replaced; TagLib converts (TYER/TDAT/TIME into TDRC, TORY into TDOR) or drops
// them when it saves v2.4, so a v2.3 input frame of these kinds is not expected back.
var id3v23Only = map[string]bool{"TYER": true, "TDAT": true, "TIME": true, "TORY": true, "TRDA": true, "TSIZ": true, "EQUA": true, "RVAD": true}

// conflictValue gives, for the locations that are another place of a field zentag writes (core/tagread's sources
// minus the greedy and description-fallback ones), the value zentag rewrites them to; an input item there either comes
// back byte-identical (it already held that value) or with this value.
func conflictValue(format, key string, b corpus.Book) (string, bool) {
	ff := "----:com.apple.iTunes:"
	if p := strings.SplitN(key, ":", 3); format == "m4b" && len(p) == 3 && p[0] == "----" && p[1] != "com.apple.iTunes" {
		// Another tagger's freeform competes by name: MediaInfo ignores the mean.
		switch strings.ToUpper(p[2]) {
		case "SERIES":
			return b.Series, b.Series != ""
		case "SERIES-PART":
			return b.SeriesPart, b.SeriesPart != ""
		}
		key = ff + p[2]
	}
	switch format + " " + strings.ToUpper(key) {
	case "m4b " + strings.ToUpper(ff+"AUTHOR"), "mp3 TXXX:AUTHOR":
		return JoinTags(b.Author), true
	case "m4b " + strings.ToUpper(ff+"NARRATOR"), "flac PERFORMER":
		return JoinTags(b.Narrator), true
	case "m4b " + strings.ToUpper(ff+"LANGUAGE"), "mp3 TXXX:LANGUAGE":
		return b.Language, true
	case "m4b ©PUB", "mp3 TXXX:PUBLISHER", "flac ORGANIZATION", "flac LABEL":
		return JoinTags(b.Publisher), true
	case "m4b LDES", "mp3 TXXX:DESCRIPTION":
		return b.Description, true
	}
	return "", false
}

// flacAllowed is every Vorbis comment field zentag writes.
var flacAllowed = map[string]bool{
	"AUTHOR": true, "TITLE": true, "YEAR": true, "NARRATOR": true, "SERIES": true, "SERIES-PART": true,
	"LANGUAGE": true, "ISBN": true, "ASIN": true, "ARTIST": true, "SUBTITLE": true, "PUBLISHER": true,
	"COMPOSER": true, "DESCRIPTION": true, "GENRE": true, "ALBUM": true, "DATE": true,
	"TRACKNUMBER": true, "TRACKTOTAL": true, "DISCNUMBER": true, "DISCTOTAL": true, "ZENTAG": true,
}

// lang1 maps the few 639-3 codes the corpus uses to MediaInfo's 639-1 display.
var lang1 = map[string]string{"eng": "en", "deu": "de", "fra": "fr", "spa": "es"}

// M4BExpect describes what one output M4B must contain.
type M4BExpect struct {
	Book corpus.Book
	// Sources are the input files whose first audio track, concatenated, must
	// equal the output's audio samples (one file, or the parts of a merge).
	Sources []string
	// Chapters expected in the output; nil means "none required", and
	// ChapterCounts (if set) lists acceptable counts instead of exact titles.
	Chapters      []corpus.Chapter
	ChapterCounts []int
	Disc          string // "n/total" for disc M4Bs
}

// VerifyM4B runs checks 1–5 below on out: structure, audio bytes, tag read-back, MediaInfo visibility, deep decode.
func VerifyM4B(t *testing.T, out string, e M4BExpect) {
	t.Helper()
	assert.Equal(t, ".m4b", strings.ToLower(filepath.Ext(out)), "output extension")
	m, err := media.ReadMP4(out)
	require.NoError(t, err)

	// 1. Structure.
	assert.Empty(t, m.Problems, "box walk problems")
	assert.False(t, m.Fragmented, "output must not be fragmented")
	assert.False(t, m.HasKeys, "no mdta keys atom")
	for _, h := range m.MetaHandlers {
		assert.Equal(t, "mdir", h, "every meta handler is mdir")
	}
	var soun, text, vide []*media.Track
	for _, tr := range m.Tracks {
		switch tr.Handler {
		case "soun":
			soun = append(soun, tr)
		case "text":
			text = append(text, tr)
		case "vide":
			vide = append(vide, tr)
		}
		samples, err := tr.SampleOffsets()
		assert.NoError(t, err, "track %d sample tables", tr.ID)
		for _, s := range samples {
			if !m.InMdat(s[0], s[1]) {
				t.Errorf("track %d (%s): sample at %d+%d outside every mdat", tr.ID, tr.Handler, s[0], s[1])
				break
			}
		}
	}
	require.Len(t, soun, 1, "exactly one soun trak")
	assert.Empty(t, vide, "no video trak (MJPEG cover tracks are dropped)")
	audio := soun[0]
	assert.Equal(t, e.Book.Language, audio.Language, "mdhd language of the soun trak")

	wantChapters := len(e.Chapters) > 0 || len(e.ChapterCounts) > 0
	qt, ct, qtErr := m.QTChapters()
	if wantChapters {
		require.NoError(t, qtErr, "QT chapters")
		require.Len(t, text, 1, "exactly one QT chapter text trak")
		require.NotNil(t, ct, "audio tref/chap present")
		assert.Equal(t, []uint32{text[0].ID}, audio.ChapRefs, "tref/chap references exactly the text trak")
		assert.LessOrEqual(t, ct.TkhdDuration, m.MovieDuration+1, "chapter tkhd duration <= mvhd duration + 1")
		n := len(qt)
		if len(e.Chapters) > 0 {
			require.Len(t, qt, len(e.Chapters), "QT chapter count")
			for i, c := range e.Chapters {
				assert.Equal(t, c.Title, qt[i].Title, "QT chapter %d title", i)
				assert.InDelta(t, float64(c.StartMs), qt[i].StartMs, 1.0, "QT chapter %d start", i)
			}
		} else {
			assert.Contains(t, e.ChapterCounts, n, "QT chapter count")
		}
		assert.True(t, m.HasChpl, "Nero chpl also written")
		assert.Len(t, m.Chpl, min(n, 255), "chpl count = min(n,255)")
		for i := range m.Chpl {
			if i < len(qt) {
				assert.Equal(t, qt[i].Title, m.Chpl[i].Title, "Nero title %d matches QT", i)
				assert.InDelta(t, qt[i].StartMs, m.Chpl[i].StartMs, 1.0, "Nero start %d matches QT", i)
			}
		}
	}

	// 3. Read-back: zentag's items with one data child and exact values; every other input item kept byte-identical.
	var base *media.MP4File
	if len(e.Sources) > 0 {
		base, err = media.ReadMP4(e.Sources[0])
		require.NoError(t, err)
		if base.HasKeys || slices.Contains(base.MetaHandlers, "mdta") {
			// Limitation: an mdta ilst holds ffmpeg's index-named items, which cannot be carried as iTunes items.
			t.Logf("input %s has mdta metadata: its items are not expected back", filepath.Base(e.Sources[0]))
			base = nil
		}
	}
	for _, it := range m.Items {
		if m4bAllowed[it.Name] {
			assert.Len(t, it.Data, 1, "item %q has exactly one data child", it.Name)
			continue
		}
		var in *media.MP4Item
		if base != nil {
			in = base.Item(it.Name)
		}
		if !assert.NotNil(t, in, "item %q is neither written by zentag nor in the input (kept tags)", it.Name) {
			continue
		}
		if want, ok := conflictValue("m4b", it.Name, e.Book); ok && !bytes.Equal(in.Body, it.Body) {
			assert.Equal(t, []string{want}, it.Text(), "conflicting %q rewritten to zentag's value at its own key", it.Name)
			continue
		}
		assert.Equal(t, in.Body, it.Body, "input item %q kept byte-identical", it.Name)
	}
	if base != nil {
		merged := len(e.Sources) > 1
		for _, in := range base.Items {
			switch {
			case merged && (in.Name == "trkn" || in.Name == "disk"):
				assert.Nil(t, m.Item(in.Name), "the first part's %q does not describe the merged file and is removed", in.Name)
			case !m4bAllowed[in.Name]:
				assert.NotNil(t, m.Item(in.Name), "input item %q is kept (it is not one zentag writes)", in.Name)
			}
		}
	}
	text1 := func(name string) string {
		it := m.Item(name)
		if it == nil || len(it.Data) == 0 {
			return ""
		}
		return string(it.Data[0].Value)
	}
	b := e.Book
	assert.Equal(t, JoinTags(b.Author), text1("©ART"), "©ART")
	assert.Equal(t, b.Title, text1("©nam"), "©nam")
	assert.Equal(t, strconv.Itoa(b.Year), text1("©day"), "©day")
	assert.Equal(t, JoinTags(b.Narrator), text1("©wrt"), "©wrt")
	if b.ISBN != "" {
		assert.Equal(t, b.ISBN, text1("----:com.apple.iTunes:ISBN"), "ISBN")
	}
	if b.ASIN != "" {
		assert.Equal(t, b.ASIN, text1("----:com.apple.iTunes:ASIN"), "ASIN")
	}
	if b.Series != "" {
		assert.Equal(t, b.Series, text1("----:com.apple.iTunes:SERIES"), "SERIES")
		assert.Equal(t, b.SeriesPart, text1("----:com.apple.iTunes:SERIES-PART"), "SERIES-PART")
	}
	if len(b.Publisher) > 0 {
		assert.Equal(t, JoinTags(b.Publisher), text1("----:com.apple.iTunes:PUBLISHER"), "PUBLISHER")
	}
	if b.Description != "" {
		assert.Equal(t, b.Description, strings.TrimSpace(text1("desc")), "desc")
	}
	// zentag does not write the M4B SUBTITLE freeform; an input one is kept (checked above).
	if base == nil || base.Item("----:com.apple.iTunes:SUBTITLE") == nil {
		assert.Empty(t, text1("----:com.apple.iTunes:SUBTITLE"), "zentag writes no SUBTITLE freeform in M4B")
	}
	assert.NotEmpty(t, text1("----:com.apple.iTunes:ZENTAG"), "ZENTAG version tag")
	if e.Disc != "" {
		assert.NotNil(t, m.Item("disk"), "disk n/total")
	}
	covr := m.Item("covr")
	if assert.NotNil(t, covr, "covr") && assert.Len(t, covr.Data, 1, "exactly one covr image") {
		d := covr.Data[0]
		assert.LessOrEqual(t, len(d.Value), MaxCoverBytes, "embedded cover <= 3 MiB")
		switch d.Type {
		case 13:
			assert.True(t, bytes.HasPrefix(d.Value, []byte{0xff, 0xd8, 0xff}), "covr type 13 is JPEG")
		case 14:
			assert.True(t, bytes.HasPrefix(d.Value, []byte("\x89PNG")), "covr type 14 is PNG")
		default:
			t.Errorf("covr data type %d, want 13 or 14", d.Type)
		}
	}

	// 2. Audio bytes unchanged.
	if len(e.Sources) > 0 {
		assertM4BSamples(t, e.Sources, m, audio)
	}

	// 4. MediaInfo visibility.
	mi := ReadMediaInfo(t, out)
	g := mi.Track("General")
	assert.Equal(t, text1("©ART"), g.Get("Performer"), "MediaInfo General.Performer")
	assert.Equal(t, b.Title, g.Get("Title"), "MediaInfo General.Title")
	assert.Equal(t, strconv.Itoa(b.Year), g.Get("Recorded_Date"), "MediaInfo General.Recorded_Date")
	assert.Equal(t, text1("©wrt"), g.Get("Composer"), "MediaInfo General.Composer")
	if b.ISBN != "" {
		assert.Equal(t, b.ISBN, g.Get("ISBN"), "MediaInfo General.ISBN")
	}
	if b.Series != "" {
		assert.Equal(t, b.Series, g.Get("extra.SERIES"), "MediaInfo extra.SERIES")
		assert.Equal(t, b.SeriesPart, g.Get("extra.SERIESPART"), "MediaInfo extra.SERIESPART")
	}
	assert.Equal(t, "Yes", g.Get("Cover"), "MediaInfo General.Cover (needs MediaInfo >= 25.07)")
	assertLanguage(t, e.Book.Language, mi.Track("Audio").Get("Language"))
	if wantChapters {
		assert.GreaterOrEqual(t, mi.Count("Menu"), 1, "MediaInfo Menu track for chapters")
	}

	// 5. Deep decode.
	var src0 string
	if len(e.Sources) > 0 {
		src0 = e.Sources[0]
	}
	DeepDecode(t, out, src0)
}

func assertLanguage(t *testing.T, want639_3, got string) {
	t.Helper()
	if got == lang1[want639_3] || strings.EqualFold(got, want639_3) {
		return
	}
	t.Errorf("MediaInfo Audio.Language = %q, want %q or %q", got, lang1[want639_3], want639_3)
}

// assertM4BSamples compares the concatenated first-soun samples of the sources
// with the output's, natively (unfragmented sources) and via ffmpeg packet hashes.
func assertM4BSamples(t *testing.T, sources []string, out *media.MP4File, audio *media.Track) {
	t.Helper()
	srcHash := sha256.New()
	native := true
	var srcSamples int
	for _, s := range sources {
		sm, err := media.ReadMP4(s)
		require.NoError(t, err)
		sa := sm.AudioTrack()
		if sm.Fragmented || sa == nil || len(sa.SampleSizes) == 0 {
			native = false
			break
		}
		srcSamples += len(sa.SampleSizes)
		require.NoError(t, sm.WriteSamples(sa, srcHash))
	}
	if native {
		outHash := sha256.New()
		require.NoError(t, out.WriteSamples(audio, outHash))
		assert.Equal(t, srcSamples, len(audio.SampleSizes), "sample count = sum of sources")
		assert.Equal(t, hex.EncodeToString(srcHash.Sum(nil)), hex.EncodeToString(outHash.Sum(nil)), "audio sample bytes identical (native stsz/stco walk)")
	} else {
		t.Logf("source is fragmented: audio compared via ffmpeg packet hashes only")
	}
	if _, err := tools.Find(tools.FFmpeg); err != nil {
		return
	}
	var want []string
	for _, s := range sources {
		want = append(want, PacketHashes(t, s)...)
	}
	assert.Equal(t, hashOfStrings(want), hashOfStrings(PacketHashes(t, out.Path)), "audio packets identical (ffmpeg framemd5)")
}

func hashOfStrings(s []string) string {
	h := sha256.Sum256([]byte(strings.Join(s, "\n")))
	return hex.EncodeToString(h[:])
}

// PacketHashes returns ffmpeg's per-packet MD5s of the first audio stream
// (stream copy, edit lists ignored so priming packets are compared too).
func PacketHashes(t *testing.T, path string) []string {
	t.Helper()
	args := []string{"-v", "error"}
	if isMP4(path) {
		args = append(args, "-ignore_editlist", "1")
	}
	args = append(args, "-i", path, "-map", "0:a:0", "-c", "copy", "-f", "framemd5", "-")
	out := runTool(t, tools.FFmpeg, args...)
	var hashes []string
	for _, line := range strings.Split(out, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		// framemd5: stream_index, dts, pts, duration, size, hash[, side-data hashes]; column 6 is the packet hash
		f := strings.Split(line, ",")
		if len(f) < 6 {
			continue
		}
		hashes = append(hashes, strings.TrimSpace(f[5]))
	}
	return hashes
}

func isMP4(p string) bool {
	switch strings.ToLower(filepath.Ext(p)) {
	case ".m4b", ".m4a", ".mp4", ".mov":
		return true
	}
	return false
}

// DeepDecode is check 5: a full decode exits 0 with empty stderr. Like core/verify, an output this ffmpeg cannot
// decode (e.g. USAC on ffmpeg 9.0.2: "Not yet implemented in FFmpeg") is only a failure when the source decodes cleanly;
// otherwise it is logged and skipped, as deep decode checks skip with a warning on a limited ffmpeg.
func DeepDecode(t *testing.T, path, source string) {
	t.Helper()
	p, err := tools.Find(tools.FFmpeg)
	if err != nil {
		return
	}
	msg, err := decodeAll(p, path)
	if err == nil && msg == "" {
		return
	}
	if source != "" {
		if smsg, serr := decodeAll(p, source); serr != nil || smsg != "" {
			t.Logf("deep decode of %s skipped: ffmpeg cannot fully decode the source either: %s", filepath.Base(path), firstLine(smsg))
			return
		}
	}
	assert.NoError(t, err, "deep decode of %s", filepath.Base(path))
	assert.Empty(t, msg, "deep decode stderr of %s", filepath.Base(path))
}

// decodeAll runs a full decode of the first audio stream and returns ffmpeg's trimmed stderr.
func decodeAll(ffmpeg, path string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, ffmpeg, "-v", "error", "-nostdin", "-i", path, "-map", "0:a:0", "-f", "null", "-")
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	return strings.TrimSpace(stderr.String()), err
}

func firstLine(s string) string {
	line, _, _ := strings.Cut(s, "\n")
	return line
}

// DecodedMD5 is the MD5 of the decoded PCM (s16le for 16-bit sources), which
// equals the FLAC STREAMINFO MD5 for 16-bit FLAC.
func DecodedMD5(t *testing.T, path string, bits int) string {
	t.Helper()
	codec := "pcm_s16le"
	switch bits {
	case 24:
		codec = "pcm_s24le"
	case 32:
		codec = "pcm_s32le"
	}
	out := runTool(t, tools.FFmpeg, "-v", "error", "-nostdin", "-i", path, "-map", "0:a:0", "-c:a", codec, "-f", "md5", "-")
	return strings.TrimPrefix(strings.TrimSpace(out), "MD5=")
}

func runTool(t *testing.T, name string, args ...string) string {
	t.Helper()
	p, err := tools.Find(name)
	if err != nil {
		t.Skipf("%s: %v", name, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()
	cmd := exec.CommandContext(ctx, p, args...)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("%s %s: %v\n%s", name, strings.Join(args, " "), err, stderr.String())
	}
	return stdout.String()
}

// MediaInfo is `mediainfo --Output=JSON`.
type MediaInfo struct {
	Tracks []MITrack
}

// MITrack is one MediaInfo track; values are strings, "extra" is nested.
type MITrack map[string]any

// ReadMediaInfo runs mediainfo on path.
func ReadMediaInfo(t *testing.T, path string) *MediaInfo {
	t.Helper()
	out := runTool(t, tools.MediaInfo, "--Output=JSON", path)
	var doc struct {
		Media struct {
			Track []MITrack `json:"track"`
		} `json:"media"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &doc), "mediainfo JSON")
	return &MediaInfo{Tracks: doc.Media.Track}
}

// Track returns the first track of @type typ (empty map when absent).
func (m *MediaInfo) Track(typ string) MITrack {
	for _, tr := range m.Tracks {
		if tr["@type"] == typ {
			return tr
		}
	}
	return MITrack{}
}

// Count counts tracks of @type typ.
func (m *MediaInfo) Count(typ string) int {
	n := 0
	for _, tr := range m.Tracks {
		if tr["@type"] == typ {
			n++
		}
	}
	return n
}

// Get returns key ("extra.X" for nested extras) as a string.
func (tr MITrack) Get(key string) string {
	if rest, ok := strings.CutPrefix(key, "extra."); ok {
		if ex, ok := tr["extra"].(map[string]any); ok {
			s, _ := ex[rest].(string)
			return s
		}
		return ""
	}
	s, _ := tr[key].(string)
	return s
}

// VerifyMP3 checks one output MP3 against zentag's frame table and its source.
func VerifyMP3(t *testing.T, out, src string, b corpus.Book, track string) {
	t.Helper()
	f, err := media.ReadMP3(out)
	require.NoError(t, err)
	assert.Empty(t, f.Problems)
	assert.Equal(t, 4, f.ID3Version, "ID3v2.4")
	assert.False(t, f.HasID3v1, "no ID3v1")
	assert.False(t, f.HasAPE, "no APE")
	sf, err := media.ReadMP3(src)
	require.NoError(t, err)
	seen := map[string]int{}
	used := make([]bool, len(sf.Frames))
	for _, fr := range f.Frames {
		key := mp3Key(fr)
		if mp3Allowed[key] {
			seen[key]++
			assert.EqualValues(t, 3, fr.Encoding, "frame %s uses UTF-8 (encoding 3)", key)
			continue
		}
		i := -1
		for j, in := range sf.Frames {
			if !used[j] && mp3Key(in) == key {
				i = j
				break
			}
		}
		if !assert.GreaterOrEqual(t, i, 0, "frame %s is neither written by zentag nor in the input (kept tags)", key) {
			continue
		}
		used[i] = true
		in := sf.Frames[i]
		if want, ok := conflictValue("mp3", key, b); ok && !sameText(in, fr) {
			assert.Equal(t, []string{want}, fr.Values, "conflicting %s rewritten to zentag's value at its own key", key)
			assert.EqualValues(t, 3, fr.Encoding, "rewritten frame %s uses UTF-8", key)
			continue
		}
		if isTextFrame(in.ID) {
			// TagLib re-renders every text frame when it saves ID3v2.4 (a v2.3 writer's trailing NUL terminator goes),
			// so a kept text frame is compared by encoding, description, language and values.
			assert.True(t, sameText(in, fr), "input frame %s kept (encoding %d %q %q, now %d %q %q)", key, in.Encoding, in.Lang, in.Values, fr.Encoding, fr.Lang, fr.Values)
			continue
		}
		assert.Equal(t, in.Raw, fr.Raw, "input frame %s kept byte-identical (frame body)", key)
	}
	for k, n := range seen {
		assert.Equal(t, 1, n, "frame %s appears once", k)
	}
	for i, in := range sf.Frames {
		if k := mp3Key(in); !used[i] && !mp3Allowed[k] && !id3v23Only[in.ID] {
			t.Errorf("input frame %s was not kept (it is not one zentag writes)", k)
		}
	}
	val := func(id, desc string) string {
		fr := f.Frame(id, desc)
		if len(fr) == 0 || len(fr[0].Values) == 0 {
			return ""
		}
		return strings.Join(fr[0].Values, "\x00")
	}
	assert.Equal(t, b.Title, val("TIT2", ""), "TIT2")
	assert.Equal(t, JoinTags(b.Author), val("TPE1", ""), "TPE1")
	assert.Equal(t, strconv.Itoa(b.Year), val("TDRC", ""), "TDRC")
	assert.Equal(t, b.Language, val("TLAN", ""), "TLAN (639-2/T)")
	assert.Equal(t, JoinTags(b.Narrator), val("TCOM", ""), "TCOM")
	if b.ISBN != "" {
		assert.Equal(t, b.ISBN, val("TXXX", "ISBN"), "TXXX:ISBN")
	}
	if b.Series != "" {
		assert.Equal(t, b.Series, val("TXXX", "SERIES"), "TXXX:SERIES")
		assert.Equal(t, b.SeriesPart, val("TXXX", "SERIES-PART"), "TXXX:SERIES-PART")
	}
	assert.NotEmpty(t, val("TXXX", "ZENTAG"), "TXXX:ZENTAG")
	assert.Len(t, f.Frame("APIC", "*"), len(sf.Frame("APIC", "*")), "zentag embeds no APIC; the input's are kept")
	if track != "" {
		assert.Equal(t, track, val("TRCK", ""), "TRCK n/total")
	}

	sh, err := sf.AudioHash()
	require.NoError(t, err)
	oh, err := f.AudioHash()
	require.NoError(t, err)
	assert.Equal(t, sh, oh, "MP3 audio bytes between tags unchanged (Xing/LAME frame included)")

	mi := ReadMediaInfo(t, out)
	g := mi.Track("General")
	assert.Equal(t, b.Title, g.Get("Title"), "MediaInfo Title")
	assert.Equal(t, JoinTags(b.Author), g.Get("Performer"), "MediaInfo Performer")
	assert.Equal(t, JoinTags(b.Narrator), g.Get("Composer"), "MediaInfo Composer")
	assert.Equal(t, strconv.Itoa(b.Year), g.Get("Recorded_Date"), "MediaInfo Recorded_Date")
	assertLanguage(t, b.Language, mi.Track("Audio").Get("Language"))
	DeepDecode(t, out, src)
}

// VerifyFLAC checks one output FLAC against zentag's field table and its source.
func VerifyFLAC(t *testing.T, out, src string, b corpus.Book, fixedMD5 bool) {
	t.Helper()
	f, err := media.ReadFLAC(out)
	require.NoError(t, err)
	s, err := media.ReadFLAC(src)
	require.NoError(t, err)
	assert.Zero(t, f.Leading, "no ID3v2 before fLaC")
	assert.False(t, f.HasID3v1, "no ID3v1 after the frames")
	assert.Equal(t, flacPictures(t, s), flacPictures(t, f), "zentag embeds no picture; the input's PICTURE images are kept")
	srcKeys := s.Keys()
	for k, n := range f.Keys() {
		if flacAllowed[k] {
			assert.Equal(t, 1, n, "Vorbis field %s appears once", k)
			continue
		}
		if !assert.Contains(t, srcKeys, k, "Vorbis field %s is neither written by zentag nor in the input (kept tags)", k) {
			continue
		}
		if want, ok := conflictValue("flac", k, b); ok && !slices.Equal(s.Field(k), f.Field(k)) {
			assert.Equal(t, []string{want}, f.Field(k), "conflicting %s rewritten to zentag's value at its own key", k)
			continue
		}
		assert.Equal(t, s.Field(k), f.Field(k), "input field %s kept verbatim", k)
	}
	for k := range srcKeys {
		if !flacAllowed[k] {
			assert.Contains(t, f.Keys(), k, "input field %s is kept (it is not one zentag writes)", k)
		}
	}
	one := func(k string) string {
		v := f.Field(k)
		if len(v) == 0 {
			return ""
		}
		return v[0]
	}
	assert.Equal(t, JoinTags(b.Author), one("AUTHOR"), "AUTHOR")
	assert.Equal(t, b.Title, one("TITLE"), "TITLE")
	assert.Equal(t, strconv.Itoa(b.Year), one("YEAR"), "YEAR")
	assert.Equal(t, JoinTags(b.Narrator), one("NARRATOR"), "NARRATOR")
	assert.Equal(t, b.Language, one("LANGUAGE"), "LANGUAGE (639-3)")
	if b.ISBN != "" {
		assert.Equal(t, b.ISBN, one("ISBN"), "ISBN")
	}
	if b.Series != "" {
		assert.Equal(t, b.Series, one("SERIES"), "SERIES")
		assert.Equal(t, b.SeriesPart, one("SERIES-PART"), "SERIES-PART")
	}
	assert.NotEmpty(t, one("ZENTAG"), "ZENTAG")
	zero := strings.Repeat("0", 32)
	assert.NotEqual(t, zero, f.MD5(), "STREAMINFO MD5 set")
	if fixedMD5 {
		assert.Equal(t, DecodedMD5(t, src, s.BitsPerSamp), DecodedMD5(t, out, f.BitsPerSamp), "re-encode keeps decoded PCM")
		assert.Equal(t, DecodedMD5(t, out, f.BitsPerSamp), f.MD5(), "re-encoded STREAMINFO MD5 matches the audio")
	} else {
		assert.Equal(t, s.MD5(), f.MD5(), "STREAMINFO MD5 unchanged")
		sh, err := s.AudioHash()
		require.NoError(t, err)
		oh, err := f.AudioHash()
		require.NoError(t, err)
		assert.Equal(t, sh, oh, "FLAC frames byte-identical")
		if s.Count(media.FLACSeekTable) > 0 {
			// a missing block fails the subtest instead of crashing the test binary (nil Block)
			if ob := f.Block(media.FLACSeekTable); assert.NotNil(t, ob, "SEEKTABLE kept") {
				assert.Equal(t, s.Block(media.FLACSeekTable).Data, ob.Data, "SEEKTABLE kept")
			}
		}
		if s.Count(media.FLACPadding) > 0 {
			assert.Positive(t, f.Count(media.FLACPadding), "PADDING kept")
		}
	}
	mi := ReadMediaInfo(t, out)
	g := mi.Track("General")
	assert.Equal(t, JoinTags(b.Author), g.Get("WrittenBy"), "MediaInfo WrittenBy (AUTHOR)")
	assert.Equal(t, b.Title, g.Get("Title"), "MediaInfo Title")
	assert.Equal(t, JoinTags(b.Narrator), g.Get("extra.NARRATOR"), "MediaInfo extra.NARRATOR")
	assertLanguage(t, b.Language, mi.Track("Audio").Get("Language"))
	assert.NotEmpty(t, mi.Track("Audio").Get("extra.MD5_Unencoded"), "MediaInfo Audio.extra.MD5_Unencoded")
	DeepDecode(t, out, src)
}

// VerifyLooseCover checks the multi-file cover.jpg (RULES §8).
func VerifyLooseCover(t *testing.T, itemDir string) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(itemDir, "cover.jpg"))
	if !assert.NoError(t, err, "cover.jpg in the item root") {
		return
	}
	assert.True(t, bytes.HasPrefix(data, []byte{0xff, 0xd8, 0xff}), "cover.jpg is a real JPEG")
	assert.LessOrEqual(t, len(data), MaxCoverBytes, "cover.jpg <= 3 MiB")
}

// TrackNamePattern matches a RULES §3 multi-file track name and captures
// (PartNumber, ChapterName).
func TrackNamePattern(b corpus.Book, ext string) *regexp.Regexp {
	return regexp.MustCompile(`^(\d+)\. (.+) - ` + regexp.QuoteMeta(b.Title) + ` \(` + strconv.Itoa(b.Year) + `\)` + regexp.QuoteMeta(ext) + `$`)
}

// DirNamePattern matches the RULES §3 directory name for b and captures the bitrate.
func DirNamePattern(b corpus.Book, container, codec string) *regexp.Regexp {
	head := fmt.Sprintf("%s - %s (%d) %s", b.Author[0], b.Title, b.Year, strings.ToUpper(b.Language))
	tailS := fmt.Sprintf("{%s} [WEB] ", b.Narrator[0])
	if container != "" {
		tailS += container + " "
	}
	tailS += codec + " "
	return regexp.MustCompile(`^` + regexp.QuoteMeta(head) + ` (?:[^{}]+ )?` + regexp.QuoteMeta(tailS) + `(\d+)kbps$`)
}

// CrossRead runs the optional cross-readers and asserts each one sees the
// title. Known reader limitations are not asserted.
func CrossRead(t *testing.T, path, title string) {
	t.Helper()
	if p := OptionalTool(t, tools.FFprobe); p != "" {
		out := runTool(t, tools.FFprobe, "-v", "error", "-show_format", "-of", "json", path)
		var doc struct {
			Format struct {
				Tags map[string]string `json:"tags"`
			} `json:"format"`
		}
		if assert.NoError(t, json.Unmarshal([]byte(out), &doc), "ffprobe JSON") {
			got := ""
			for k, v := range doc.Format.Tags {
				if strings.EqualFold(k, "title") {
					got = v
				}
			}
			assert.Equal(t, title, got, "ffprobe format.tags.title")
		}
	}
	if p := OptionalTool(t, tools.MutagenInspect); p != "" {
		out := runTool(t, tools.MutagenInspect, path)
		assert.Contains(t, out, title, "mutagen-inspect shows the title")
	}
	if isMP4(path) {
		if fi, err := os.Stat(path); err == nil && fi.Size() > 1<<32 {
			// the bundled AtomicParsley (20240608, Windows) prints nothing for any file above 4 GiB, ffmpeg-made sources included
			t.Logf("AtomicParsley cross-read skipped: %s is %d bytes, beyond what this AtomicParsley reads", filepath.Base(path), fi.Size())
		} else if p := OptionalTool(t, tools.AtomicParsley); p != "" {
			out := runTool(t, tools.AtomicParsley, path, "-t")
			assert.Contains(t, out, title, "AtomicParsley -t shows the title")
		}
	}
}

// mp3Key names an ID3v2 frame like core/tagread: "TXXX:<desc>", "COMM" for the description comment, "COMM:<desc>".
func mp3Key(fr media.ID3Frame) string {
	switch {
	case fr.ID == "TXXX":
		return "TXXX:" + fr.Desc
	case fr.ID == "COMM" && fr.Desc != "":
		return "COMM:" + fr.Desc
	}
	return fr.ID
}

// flacPictures returns the image data of every PICTURE block (FLAC format, METADATA_BLOCK_PICTURE), in order.
func flacPictures(t *testing.T, f *media.FLACFile) [][]byte {
	t.Helper()
	var out [][]byte
	for _, blk := range f.Blocks {
		if blk.Type != media.FLACPicture {
			continue
		}
		b, i := blk.Data, 4
		for range 2 { // MIME type, description
			require.LessOrEqual(t, i+4, len(b), "PICTURE block")
			i += 4 + int(binary.BigEndian.Uint32(b[i:]))
		}
		i += 16
		require.LessOrEqual(t, i+4, len(b), "PICTURE block")
		n := int(binary.BigEndian.Uint32(b[i:]))
		require.LessOrEqual(t, i+4+n, len(b), "PICTURE block")
		out = append(out, b[i+4:i+4+n])
	}
	return out
}

// isTextFrame reports the ID3v2 frames TagLib parses as text (text information, TXXX, COMM).
func isTextFrame(id string) bool { return strings.HasPrefix(id, "T") || id == "COMM" }

// sameText compares two text frames by encoding, description, language and values, ignoring a trailing empty value
// (the NUL terminator some ID3v2.3 writers add).
func sameText(a, b media.ID3Frame) bool {
	trim := func(vs []string) []string {
		for len(vs) > 0 && vs[len(vs)-1] == "" {
			vs = vs[:len(vs)-1]
		}
		return vs
	}
	return a.ID == b.ID && a.Encoding == b.Encoding && a.Desc == b.Desc && a.Lang == b.Lang && slices.Equal(trim(a.Values), trim(b.Values))
}
