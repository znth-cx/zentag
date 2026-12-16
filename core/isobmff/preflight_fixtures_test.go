//go:build fixtures

package isobmff

import (
	"bytes"
	"encoding/hex"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// axesOf splits a fixture id like C1-L2-Z2-CH4 into its axes.
func axesOf(name string) map[string]string {
	ax := map[string]string{}
	for _, p := range strings.Split(name, "-") {
		for _, k := range []string{"CH", "CV", "C", "L", "Z", "M"} {
			if strings.HasPrefix(p, k) && len(p) > len(k) && p[len(k)] >= '0' && p[len(k)] <= '9' {
				ax[k] = p
				break
			}
		}
	}
	return ax
}

// expectedReasons predicts the preflight triggers from a fixture's id, using how fixtures/generate.py builds it.
func expectedReasons(name string) []ReasonCode {
	ax := axesOf(name)
	l, ch := ax["L"], ax["CH"]
	var want []ReasonCode
	add := func(c ...ReasonCode) { want = append(want, c...) }
	// C14 (LPCM) is muxed with -f mov unless the layout forces mp4, remuxes with MP4Box, rewrites the
	// brand, or strips udta.
	movC14 := ax["C"] == "C14" && !regexp.MustCompile(`^L(4|5|7|8|9|25|31|32|34[a-eg])$`).MatchString(l)
	switch {
	case l == "L4" || l == "L5":
		add(ReasonFragmented)
	case l == "L7":
		add(ReasonMdtaMetadata)
	}
	if l == "L32" {
		add(ReasonMultipleAudio)
	}
	if l == "L37" {
		add(ReasonNoAudio)
	}
	if l == "L33" || l == "L33r" || l == "L37" {
		add(ReasonVideoTrack)
	}
	if ch == "CH7" {
		add(ReasonBrokenChapterRef, ReasonOrphanText)
	}
	// QT chapter text inside the audio mdat with moov at the head. L2 is faststart; CH3 and CH9 are
	// crafted with moov at the head (CH3 interleaves its own text chunks, CH9 by definition).
	if (l == "L2" && (ch == "CH2" || ch == "CH4")) || ch == "CH3" || ch == "CH9" {
		add(ReasonChaptersInAudio)
	}
	if l == "L6" || l == "L33" || l == "L33r" || movC14 {
		add(ReasonQuickTimeMeta)
	}
	if l == "L20" {
		add(ReasonMdatToEOF)
	}
	if l == "L34g" {
		add(ReasonNoFtyp)
	}
	return want
}

func sortedCodes(cs []ReasonCode) []ReasonCode {
	out := append([]ReasonCode(nil), cs...)
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// TestPreflightCorpus checks every fixture in the bundle gets exactly the predicted triggers, so the
// acceptance layouts (L4/L5/L7/L32/L33/CH7) are flagged and nothing else is.
func TestPreflightCorpus(t *testing.T) {
	gen := filepath.Join(taglibTesting(t), "fixtures", "gen")
	ents, err := os.ReadDir(gen)
	require.NoError(t, err)
	byCode := map[ReasonCode][]string{}
	n := 0
	for _, e := range ents {
		if !strings.HasSuffix(e.Name(), ".m4b") {
			continue
		}
		name := strings.TrimSuffix(e.Name(), ".m4b")
		f, err := Walk(filepath.Join(gen, e.Name()))
		require.NoError(t, err)
		got := codes(f.Preflight())
		for _, c := range got {
			byCode[c] = append(byCode[c], name)
		}
		assert.Equal(t, sortedCodes(expectedReasons(name)), sortedCodes(got), "%s: %v", name, f.Preflight())
		n++
	}
	keys := make([]string, 0, len(byCode))
	for c := range byCode {
		keys = append(keys, string(c))
	}
	sort.Strings(keys)
	for _, c := range keys {
		t.Logf("%-20s %3d fixtures", c, len(byCode[ReasonCode(c)]))
	}
	t.Logf("%d fixtures checked", n)
}

// TestPreflightAcceptance names the acceptance fixtures; Z5 lives in cache/large, which the bundle lacks
// (TestWalk_Z5Layout covers its layout on a synthetic 4 GiB reader).
func TestPreflightAcceptance(t *testing.T) {
	root := taglibTesting(t)
	cases := map[string][]ReasonCode{
		"fixtures/gen/C1-L4-Z1.m4b":     {ReasonFragmented},
		"fixtures/gen/C1-L5-Z1.m4b":     {ReasonFragmented},
		"fixtures/gen/C1-L7-Z1.m4b":     {ReasonMdtaMetadata},
		"fixtures/gen/C1-L32-Z1.m4b":    {ReasonMultipleAudio},
		"fixtures/gen/C1-L33-Z1.m4b":    {ReasonVideoTrack, ReasonQuickTimeMeta},
		"fixtures/gen/C1-L1-Z2-CH7.m4b": {ReasonBrokenChapterRef, ReasonOrphanText},
		"cache/large/Z5.m4b":            {ReasonStcoOverflow},
	}
	names := make([]string, 0, len(cases))
	for k := range cases {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, rel := range names {
		t.Run(filepath.Base(rel), func(t *testing.T) {
			p := filepath.Join(root, filepath.FromSlash(rel))
			if _, err := os.Stat(p); err != nil {
				t.Skipf("%s not in this bundle", rel)
			}
			f, err := Walk(p)
			require.NoError(t, err)
			assert.Equal(t, cases[rel], codes(f.Preflight()))
		})
	}
}

// TestDigestVsFFmpeg compares AudioSampleDigest with ffmpeg's hash muxer on a stream copy of the first audio
// stream, which concatenates the same packet bytes; fragmented and plain layouts of one encode agree.
func TestDigestVsFFmpeg(t *testing.T) {
	ff := os.Getenv("FFMPEG")
	if ff == "" {
		var err error
		if ff, err = exec.LookPath("ffmpeg"); err != nil {
			t.Skip("ffmpeg not found")
		}
	}
	gen := filepath.Join(taglibTesting(t), "fixtures", "gen")
	names := orawSample
	if os.Getenv("ZENTAG_ORAW_ALL") != "" {
		ents, err := os.ReadDir(gen)
		require.NoError(t, err)
		names = nil
		for _, e := range ents {
			if strings.HasSuffix(e.Name(), ".m4b") {
				names = append(names, strings.TrimSuffix(e.Name(), ".m4b"))
			}
		}
	}
	compared := 0
	for _, name := range names {
		p := filepath.Join(gen, name+".m4b")
		f, err := Walk(p)
		require.NoError(t, err)
		i := f.FirstAudio()
		if i < 0 {
			continue
		}
		out, err := exec.Command(ff, "-v", "error", "-i", p, "-map", "0:a:0", "-c", "copy", "-f", "hash", "-hash", "sha256", "-").Output()
		if err != nil {
			t.Logf("%s: ffmpeg cannot copy this stream (%v); skipped", name, err)
			continue
		}
		want := strings.TrimPrefix(strings.TrimSpace(string(bytes.TrimSpace(out))), "SHA256=")
		sum, _, err := f.SampleDigest(i)
		require.NoError(t, err, name)
		assert.Equal(t, want, hex.EncodeToString(sum[:]), name)
		compared++
	}
	t.Logf("digest == ffmpeg stream-copy hash on %d fixtures", compared)
}
