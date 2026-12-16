//go:build fixtures

package isobmff

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"
)

// orawSample covers every L-axis layout present in the bundle (with several codecs), every CH and CV
// state, and every M state. ZENTAG_ORAW_ALL=1 runs every fixture instead.
var orawSample = []string{
	// L axis
	"C1-L1-Z1", "C1-L2-Z1", "C1-L3-Z2", "C1-L4-Z1", "C1-L4-Z2", "C1-L5-Z1", "C1-L6-Z1", "C1-L7-Z1", "C1-L8-Z1",
	"C1-L9-Z1", "C1-L11-Z1", "C1-L12-Z1", "C1-L13-Z1", "C1-L14-Z1", "C1-L19-Z2", "C1-L20-Z1", "C1-L21-Z1",
	"C1-L22-Z1", "C1-L23a-Z1", "C1-L23b-Z1", "C1-L24-Z1", "C1-L25-Z1", "C1-L26-Z1", "C1-L27-Z1", "C1-L28-Z1",
	"C1-L29a-Z1", "C1-L29b-Z1", "C1-L29c-Z1", "C1-L29d-Z1", "C1-L29e-Z1", "C1-L30-Z1", "C1-L31-Z1", "C1-L32-Z1",
	"C1-L33-Z1", "C1-L33r-Z1", "C1-L34a-Z1", "C1-L34b-Z1", "C1-L34c-Z1", "C1-L34d-Z1", "C1-L34e-Z1",
	"C1-L34f-Z1", "C1-L34g-Z1", "C1-L35-Z2", "C1-L35r-Z2", "C1-L36-Z1", "C1-L37-Z1",
	// C axis on assorted layouts
	"C2-L1-Z1", "C5-L1-Z2", "C6-L2-Z2", "C8-L1-Z1", "C9-L1-Z1", "C10-L2-Z1", "C11-L1-Z1", "C12-L1-Z1",
	"C14-L1-Z1", "C15a51-L1-Z1", "C15a71-L22-Z1", "C15e51-L36-Z1", "C15m-L4-Z1", "C9-L5-Z1", "C14-L4-Z1",
	"C11-L31-Z1", "C6-L33-Z1", "C5-L7-Z1", "C10-L20-Z1", "C12-L21-Z1",
	// CH axis
	"C1-L1-Z2-CH0", "C1-L1-Z2-CH1", "C1-L1-Z2-CH1v0", "C1-L1-Z2-CH2", "C1-L1-Z2-CH3", "C1-L1-Z2-CH4",
	"C1-L1-Z2-CH5", "C1-L1-Z2-CH6", "C1-L1-Z2-CH7", "C1-L1-Z2-CH8", "C1-L2-Z2-CH1", "C1-L2-Z2-CH2",
	"C1-L2-Z2-CH3", "C1-L2-Z2-CH4", "C1-L2-Z2-CH9",
	// CV axis
	"C1-L1-Z1-CV0", "C1-L1-Z1-CV1", "C1-L1-Z1-CV2", "C1-L1-Z1-CV3", "C1-L1-Z1-CV4", "C1-L1-Z1-CV5a",
	"C1-L1-Z1-CV5b", "C1-L2-Z1-CV1",
	// M axis and combinations
	"C1-L1-Z1-M0", "C1-L1-Z1-M1a", "C1-L1-Z1-M1f", "C1-L1-Z1-M1m", "C1-L1-Z1-M2", "C1-L1-Z1-M3", "C1-L1-Z1-M4",
	"C1-L1-Z1-M5", "C1-L1-Z1-M6", "C1-L1-Z1-M7", "C1-L1-Z1-M8", "C1-L1-Z1-M9", "C1-L1-Z1-M10", "C1-L1-Z1-M11",
	"C1-L1-Z1-M12", "C1-L2-Z1-M8", "C1-L2-Z2-M9-CH2-CV1", "C1-L1-Z2-M4-CH5-CV3", "C1-L2-Z2-M4-CH4-CV3",
	"C1-L1-Z2-M2-CH4-CV1", "C1-L1-Z2-M0-CH0-CV0",
}

// taglibTesting locates the read-only TAGLIB_TESTING tree next to the repo, or skips.
func taglibTesting(t *testing.T) string {
	t.Helper()
	root := os.Getenv("ZENTAG_TAGLIB_TESTING")
	if root == "" {
		root = filepath.Join("..", "..", "..", "TAGLIB_TESTING")
	}
	abs, err := filepath.Abs(root)
	require.NoError(t, err)
	if _, err := os.Stat(filepath.Join(abs, "fixtures", "gen")); err != nil {
		t.Skipf("TAGLIB_TESTING not found at %s (set ZENTAG_TAGLIB_TESTING)", abs)
	}
	return abs
}

func pythonBin(t *testing.T) string {
	t.Helper()
	if p := os.Getenv("PYTHON"); p != "" {
		return p
	}
	for _, name := range []string{"python3", "python"} {
		if p, err := exec.LookPath(name); err == nil {
			return p
		}
	}
	t.Skip("python not found (set PYTHON)")
	return ""
}

// runOraw runs the oracle on a fixture with --chunks, from a temp cwd so it cannot write into TAGLIB_TESTING.
func runOraw(py, oraw, fixture, cwd string) (map[string]any, error) {
	cmd := exec.Command(py, "-I", oraw, fixture, "--chunks")
	cmd.Dir = cwd
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("oraw %s: %w: %s", fixture, err, stderr.String())
	}
	var v map[string]any
	if err := json.Unmarshal(out, &v); err != nil {
		return nil, fmt.Errorf("oraw %s: %w", fixture, err)
	}
	return v, nil
}

// lat renders raw bytes the way oraw.py's latin-1 fourcc() does.
func lat(s string) string {
	r := make([]rune, len(s))
	for i := 0; i < len(s); i++ {
		r[i] = rune(s[i])
	}
	return string(r)
}

// orawView renders a File in oraw.py's JSON shape for the fields this package decodes.
func orawView(f *File) map[string]any {
	v := map[string]any{"size": f.Size, "ilstCount": f.ILSTs}
	var top []any
	for _, b := range f.Top {
		top = append(top, lat(b.Type))
	}
	v["top"] = orEmpty(top)
	if f.Ftyp != nil {
		var comp []any
		for _, c := range f.Ftyp.Compatible {
			comp = append(comp, lat(c))
		}
		v["ftyp"] = map[string]any{"major": lat(f.Ftyp.Major), "minor": f.Ftyp.Minor, "compatible": orEmpty(comp)}
	}
	if f.Mvhd != nil {
		v["mvhd"] = map[string]any{"version": f.Mvhd.Version, "timescale": f.Mvhd.Timescale, "duration": f.Mvhd.Duration,
			"nextTrackId": f.Mvhd.NextTrackID}
	}
	var mdats []any
	for _, m := range f.Mdats {
		mdats = append(mdats, map[string]any{"offset": m.Offset, "size": m.Size, "header": m.Header, "sizeField": m.SizeField})
	}
	v["mdats"] = orEmpty(mdats)
	var atoms []any
	for _, b := range f.Boxes {
		a := map[string]any{"path": lat(b.Path), "type": lat(b.Type), "offset": b.Offset, "size": b.Size,
			"header": b.Header, "sizeField": b.SizeField}
		if b.Type == "meta" {
			a["fullBox"] = b.FullBox
		}
		atoms = append(atoms, a)
	}
	v["atoms"] = orEmpty(atoms)
	var tracks, qt []any
	for _, t := range f.Tracks {
		tr := map[string]any{"offset": t.Box.Offset, "size": t.Box.Size}
		if t.Tkhd != nil {
			tr["tkhd"] = map[string]any{"version": t.Tkhd.Version, "flags": t.Tkhd.Flags, "trackId": t.Tkhd.TrackID, "duration": t.Tkhd.Duration}
		}
		if t.Mdhd != nil {
			var lang any
			if t.Mdhd.Language != "" {
				lang = lat(t.Mdhd.Language)
			}
			tr["mdhd"] = map[string]any{"version": t.Mdhd.Version, "timescale": t.Mdhd.Timescale, "duration": t.Mdhd.Duration,
				"langRaw": t.Mdhd.LangRaw, "language": lang, "langOffset": t.Mdhd.LangOffset}
		}
		if t.HasHandler {
			tr["hdlr"] = map[string]any{"handler": lat(t.Handler), "name": t.HandlerName}
		}
		if t.Trefs > 0 {
			groups := make([][]any, t.Trefs)
			for _, r := range t.Refs {
				ids := []any{}
				for _, id := range r.IDs {
					ids = append(ids, id)
				}
				groups[r.Tref] = append(groups[r.Tref], map[string]any{"type": lat(r.Type), "ids": ids})
			}
			var g []any
			for _, x := range groups {
				g = append(g, orEmpty(x))
			}
			tr["tref"] = g
		}
		if t.ChunkTable != "" {
			tr["chunkTable"] = t.ChunkTable
			offs := []any{}
			for _, o := range t.ChunkOffsets {
				offs = append(offs, o)
			}
			tr["chunkOffsets"] = offs
		}
		if t.SizeTable == "stsz" {
			tr["sampleCount"] = t.SampleCount
		}
		if t.Stsc != nil {
			l := []any{}
			for _, e := range t.Stsc {
				l = append(l, []any{e.FirstChunk, e.SamplesPerChunk, e.DescIndex})
			}
			tr["stsc"] = l
		}
		if t.Stts != nil {
			l := []any{}
			for _, e := range t.Stts {
				l = append(l, []any{e.Count, e.Delta})
			}
			tr["stts"] = l
		}
		if t.SampleEntry != "" {
			tr["sampleEntry"] = lat(t.SampleEntry)
		}
		if t.HasChunks {
			ch := []any{}
			for _, c := range t.Chunks {
				ch = append(ch, map[string]any{"offset": c.Offset, "size": c.Size, "firstSample": c.FirstSample, "inMdat": c.InMdat})
			}
			tr["chunks"] = ch
			tr["chunkCount"] = len(t.Chunks)
			tr["samplesCovered"] = t.Covered
		}
		tracks = append(tracks, tr)
		if t.IsText() {
			var tid any
			if t.Tkhd != nil {
				tid = t.Tkhd.TrackID
			}
			var ss []any
			for _, s := range t.Chapters {
				m := map[string]any{"titleHex": hex.EncodeToString(s.Raw), "len": s.Len, "enc": s.Enc,
					"trailer": hex.EncodeToString(s.Trailer)}
				if s.Enc == "utf-16" || utf8.Valid(s.Raw) {
					m["title"] = s.Title
				}
				if s.HasStart {
					m["start"] = s.Start
					m["startMs"] = s.StartMs
				}
				ss = append(ss, m)
			}
			qt = append(qt, map[string]any{"trackId": tid, "samples": orEmpty(ss)})
		}
	}
	v["tracks"] = orEmpty(tracks)
	v["qtchapters"] = orEmpty(qt)
	var items []any
	for _, it := range f.Items {
		m := map[string]any{"name": lat(it.Name), "nameHex": hex.EncodeToString([]byte(it.Name)), "offset": it.Box.Offset,
			"size": it.Box.Size, "sha256": hex.EncodeToString(it.SHA256[:]), "ilst": lat(it.ILST), "key": lat(it.Key())}
		if it.Name == "----" {
			m["key"] = it.Key() // freeform keys are built from decoded UTF-8, not latin-1
		}
		if it.Raw {
			m["raw"] = true
		}
		if it.HasMean {
			m["mean"] = it.Mean
		}
		if it.HasFreeName {
			m["freeName"] = it.FreeName
			m["freeNameHex"] = hex.EncodeToString(it.FreeNameRaw)
		}
		if len(it.Other) > 0 {
			var o []any
			for _, x := range it.Other {
				o = append(o, lat(x))
			}
			m["other"] = o
		}
		data := []any{}
		for _, d := range it.Data {
			dm := map[string]any{"type": d.Type, "typeVersion": d.TypeVersion, "len": len(d.Payload),
				"sha256": hex.EncodeToString(d.SHA256[:])}
			if d.HasLocale {
				dm["locale"] = d.Locale
			} else {
				dm["locale"] = nil
			}
			dt, n := d.Type, len(d.Payload)
			if (dt == 1 || dt == 0 || dt == 18 || dt == 21) && n <= 1<<20 || dt == 1 {
				if n <= 4096 {
					dm["hex"] = hex.EncodeToString(d.Payload)
				} else {
					dm["hex"] = nil
				}
			}
			switch {
			case dt == 1:
				dm["validUtf8"] = utf8.Valid(d.Payload)
				if utf8.Valid(d.Payload) {
					dm["text"] = string(d.Payload)
				}
			case dt == 2:
				dm["text"] = decodeUTF16(d.Payload, true)
			case dt == 0 && n <= 8:
				dm["int"] = beInt(d.Payload, false)
			case dt == 21 && n <= 8:
				dm["int"] = beInt(d.Payload, true)
			}
			data = append(data, dm)
		}
		m["data"] = data
		items = append(items, m)
	}
	v["ilst"] = orEmpty(items)
	var chpl []any
	for _, c := range f.Chpl {
		ch := []any{}
		for _, x := range c.Chapters {
			m := map[string]any{"start100ns": x.Start100ns, "startMs": x.StartMs, "titleHex": hex.EncodeToString(x.Title),
				"validUtf8": utf8.Valid(x.Title)}
			if utf8.Valid(x.Title) {
				m["title"] = string(x.Title)
			}
			ch = append(ch, m)
		}
		chpl = append(chpl, map[string]any{"path": lat(c.Path), "version": c.Version, "count": c.Count, "chapters": ch})
	}
	v["chpl"] = orEmpty(chpl)
	var keys []any
	for _, k := range f.Keys {
		ks := []any{}
		for _, x := range k.Keys {
			ks = append(ks, map[string]any{"ns": lat(x.Namespace), "key": x.Name})
		}
		keys = append(keys, map[string]any{"path": lat(k.Path), "keys": ks})
	}
	v["keys"] = orEmpty(keys)
	var errs []any
	for _, e := range f.Errors {
		if !orawVocabulary(e.Msg) {
			continue // Go-only bounds checks where oraw.py reads lazily or would crash
		}
		m := map[string]any{"err": e.Msg}
		switch {
		case e.Msg == "chunk outside mdat":
			m["offset"], m["size"], m["track"] = e.At, e.Size, e.Track
			if e.Track < 0 {
				m["track"] = nil
			}
		case e.Msg == "chpl truncated":
		case strings.Contains(e.Msg, " count ") && strings.Contains(e.Msg, "> available"):
			m["at"] = e.At
		case e.Msg == "atom size out of parent bounds":
			m["at"], m["path"], m["type"], m["size"] = e.At, lat(e.Path), lat(e.Type), e.Size
		default:
			m["at"], m["path"] = e.At, lat(e.Path)
		}
		errs = append(errs, m)
	}
	v["errors"] = orEmpty(errs)
	return v
}

// orawVocabulary reports the error messages oraw.py itself produces.
func orawVocabulary(msg string) bool {
	switch {
	case msg == "walk guard", msg == "atom size out of parent bounds", msg == "chunk outside mdat", msg == "chpl truncated",
		strings.HasPrefix(msg, "trailing "), strings.HasPrefix(msg, "stco count "), strings.HasPrefix(msg, "co64 count "):
		return true
	}
	return false
}

func beInt(b []byte, signed bool) any {
	if len(b) == 0 {
		return nil
	}
	var u uint64
	for _, c := range b {
		u = u<<8 | uint64(c)
	}
	if signed && b[0]&0x80 != 0 && len(b) < 8 {
		return int64(u) - int64(1)<<(8*len(b))
	}
	if signed {
		return int64(u)
	}
	return u
}

func orEmpty[T any](l []T) []T {
	if l == nil {
		return []T{}
	}
	return l
}

// normalise round-trips through JSON so both sides use float64/string/bool/nil/[]any/map[string]any.
func normalise(t *testing.T, v any) any {
	b, err := json.Marshal(v)
	require.NoError(t, err)
	var out any
	require.NoError(t, json.Unmarshal(b, &out))
	return out
}

// ignored oraw keys: payload hashes of every atom, elst hash, per-chunk hashes (checked via the digest),
// the absolute path.
var ignoredKeys = map[string]bool{"sha256@atoms": true, "elstSha": true, "chunksDigest": true, "file": true, "sha256@chunks": true}

// compare walks want (oraw) and got (ours) and records each leaf comparison. title/text keys missing on our
// side are skipped (we omit them only for invalid UTF-8, where Python's replacement count differs).
func compare(want, got any, path, parent string, fields *int, mism *[]string) {
	switch w := want.(type) {
	case map[string]any:
		g, ok := got.(map[string]any)
		if !ok {
			*mism = append(*mism, fmt.Sprintf("%s: oraw object, ours %T", path, got))
			return
		}
		keys := make([]string, 0, len(w))
		for k := range w {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if ignoredKeys[k] || ignoredKeys[k+"@"+parent] {
				continue
			}
			gv, ok := g[k]
			if !ok {
				if (k == "title" || k == "text") && path != "" {
					continue
				}
				*mism = append(*mism, fmt.Sprintf("%s.%s: missing on our side (oraw %v)", path, k, w[k]))
				continue
			}
			compare(w[k], gv, path+"."+k, parentOf(parent, k), fields, mism)
		}
		for k := range g {
			if _, ok := w[k]; !ok {
				*mism = append(*mism, fmt.Sprintf("%s.%s: only on our side (%v)", path, k, g[k]))
			}
		}
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			*mism = append(*mism, fmt.Sprintf("%s: oraw %d entries, ours %v", path, len(w), lenOf(got)))
			return
		}
		for i := range w {
			compare(w[i], g[i], fmt.Sprintf("%s[%d]", path, i), parent, fields, mism)
		}
	default:
		*fields++
		if !reflect.DeepEqual(want, got) {
			*mism = append(*mism, fmt.Sprintf("%s: oraw %v, ours %v", path, want, got))
		}
	}
}

func parentOf(parent, k string) string {
	switch k {
	case "atoms", "chunks", "tracks", "ilst", "data", "chpl", "keys", "qtchapters", "samples", "chapters", "errors":
		return k
	}
	return parent
}

func lenOf(v any) any {
	if l, ok := v.([]any); ok {
		return len(l)
	}
	return fmt.Sprintf("%T", v)
}

// orawChunkDigest hashes the first soun track's chunk bytes at oraw's extents, to check AudioSampleDigest.
func orawChunkDigest(path string, ov map[string]any) (string, bool, error) {
	tracks, _ := ov["tracks"].([]any)
	for _, x := range tracks {
		tr := x.(map[string]any)
		h, _ := tr["hdlr"].(map[string]any)
		if h == nil || h["handler"] != "soun" {
			continue
		}
		chunks, ok := tr["chunks"].([]any)
		if !ok {
			return "", false, nil
		}
		fh, err := os.Open(path)
		if err != nil {
			return "", false, err
		}
		defer fh.Close()
		sum := sha256.New()
		for _, c := range chunks {
			cm := c.(map[string]any)
			off, size := int64(cm["offset"].(float64)), int64(cm["size"].(float64))
			if _, err := io.Copy(sum, io.NewSectionReader(fh, off, size)); err != nil {
				return "", false, err
			}
		}
		return hex.EncodeToString(sum.Sum(nil)), true, nil
	}
	return "", false, nil
}

// derivedMetaHandlers reads each meta's hdlr handler_type at oraw's atom offsets (oraw.py does not decode it).
func derivedMetaHandlers(path string, ov map[string]any) ([]string, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	atoms := ov["atoms"].([]any)
	var out []string
	for i, x := range atoms {
		a := x.(map[string]any)
		if a["type"] != "meta" {
			continue
		}
		h := ""
		mp := a["path"].(string)
		for _, y := range atoms[i+1:] {
			b := y.(map[string]any)
			if b["path"] == mp+"/hdlr" {
				off := int64(b["offset"].(float64)) + int64(b["header"].(float64))
				if off+12 <= int64(len(raw)) {
					h = lat(string(raw[off+8 : off+12]))
				}
				break
			}
			if !strings.HasPrefix(b["path"].(string), mp+"/") {
				break
			}
		}
		out = append(out, h)
	}
	return out, nil
}

// parityOne compares one file; ok is false when oraw.py itself fails on it (it crashes on some corrupt files).
func parityOne(t *testing.T, py, oraw, path, cwd string) (fields int, mism []string, ok bool) {
	ov, err := runOraw(py, oraw, path, cwd)
	if err != nil {
		return 0, nil, false
	}
	f, err := Walk(path)
	require.NoError(t, err)
	compare(normalise(t, ov), normalise(t, orawView(f)), "", "", &fields, &mism)
	return fields, mism, true
}

// TestOrawParityCorrupt compares the corrupt/ set and (with ZENTAG_ORAW_ALL) the fuzz/ mutations wherever
// oraw.py itself survives the file.
func TestOrawParityCorrupt(t *testing.T) {
	root := taglibTesting(t)
	py := pythonBin(t)
	oraw := filepath.Join(root, "results", "_shared", "oracles", "oraw.py")
	dirs := []string{"corrupt"}
	if os.Getenv("ZENTAG_ORAW_ALL") != "" {
		dirs = append(dirs, "fuzz")
	}
	cwd := t.TempDir()
	var files, crashed, fields, mismatches atomic.Int64
	t.Run("files", func(t *testing.T) {
		for _, d := range dirs {
			ents, err := os.ReadDir(filepath.Join(root, "fixtures", "gen", d))
			require.NoError(t, err)
			for _, e := range ents {
				path := filepath.Join(root, "fixtures", "gen", d, e.Name())
				t.Run(d+"/"+e.Name(), func(t *testing.T) {
					t.Parallel()
					n, mism, ok := parityOne(t, py, oraw, path, cwd)
					if !ok {
						crashed.Add(1)
						return
					}
					files.Add(1)
					fields.Add(int64(n))
					mismatches.Add(int64(len(mism)))
					for i, m := range mism {
						if i == 10 {
							break
						}
						t.Errorf("%s", m)
					}
				})
			}
		}
	})
	t.Logf("oraw parity (%s): %d files compared, %d fields, %d mismatches; oraw.py failed on %d",
		strings.Join(dirs, "+"), files.Load(), fields.Load(), mismatches.Load(), crashed.Load())
}

func TestOrawParity(t *testing.T) {
	root := taglibTesting(t)
	py := pythonBin(t)
	oraw := filepath.Join(root, "results", "_shared", "oracles", "oraw.py")
	gen := filepath.Join(root, "fixtures", "gen")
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
	cwd := t.TempDir()
	var fields, compared, mismatches atomic.Int64
	var missing []string
	var mu sync.Mutex
	t.Run("fixtures", func(t *testing.T) {
		for _, name := range names {
			path := filepath.Join(gen, name+".m4b")
			if _, err := os.Stat(path); err != nil {
				mu.Lock()
				missing = append(missing, name)
				mu.Unlock()
				continue
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ov, err := runOraw(py, oraw, path, cwd)
				require.NoError(t, err)
				f, err := Walk(path)
				require.NoError(t, err)
				var n int
				var mism []string
				compare(normalise(t, ov), normalise(t, orawView(f)), "", "", &n, &mism)

				// Meta handlers, derived from oraw's atom offsets.
				hs, err := derivedMetaHandlers(path, ov)
				require.NoError(t, err)
				var ours []string
				for _, m := range f.Metas {
					ours = append(ours, lat(m.Handler))
				}
				n += len(hs)
				if !reflect.DeepEqual(orEmpty(hs), orEmpty(ours)) {
					mism = append(mism, fmt.Sprintf("meta handlers: oraw-derived %q, ours %q", hs, ours))
				}

				// Audio sample digest vs the bytes at oraw's chunk extents (non-fragmented tracks).
				if want, ok, err := orawChunkDigest(path, ov); err != nil {
					t.Fatal(err)
				} else if ok && !f.Fragmented() {
					sum, _, err := AudioSampleDigest(path, f.FirstAudio())
					n++
					if err != nil {
						mism = append(mism, fmt.Sprintf("digest: %v", err))
					} else if hex.EncodeToString(sum[:]) != want {
						mism = append(mism, fmt.Sprintf("digest: oraw extents %s, ours %x", want, sum))
					}
				}
				fields.Add(int64(n))
				compared.Add(1)
				mismatches.Add(int64(len(mism)))
				for i, m := range mism {
					if i == 20 {
						t.Errorf("... %d more", len(mism)-20)
						break
					}
					t.Errorf("%s", m)
				}
			})
		}
	})
	t.Logf("oraw parity: %d fixtures compared, %d fields compared, %d mismatches", compared.Load(), fields.Load(), mismatches.Load())
	if len(missing) > 0 {
		t.Logf("skipped, not in this bundle: %s", strings.Join(missing, ", "))
	}
}
