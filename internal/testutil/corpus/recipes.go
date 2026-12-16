package corpus

import (
	"encoding/binary"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/znth-cx/zentag/internal/testutil/media"
	"github.com/znth-cx/zentag/internal/testutil/tools"
)

// recipe builds one corpus item. Bump rev whenever its output bytes change.
type recipe struct {
	id      string
	summary string
	rev     int
	large   bool
	needs   []string // hard requirements beyond ffmpeg ("mutagen", "exhale", ...)
	keyFn   func(e *env) string
	build   func(g *gen) error
}

// baseBook is the RULES-complete book most items carry.
func baseBook() Book {
	return Book{
		Author:      []string{"Jane Doe"},
		Title:       "The Test Book",
		Year:        2021,
		Narrator:    []string{"John Smith"},
		Language:    "eng",
		ISBN:        "9780306406157",
		Series:      "Test Series",
		SeriesPart:  "1",
		Publisher:   []string{"Test Publisher"},
		Genre:       []string{"Fiction"},
		Description: "A short synopsis of the test book.",
	}
}

const singleSecs = 30

func threeChapters(prefix string) []Chapter {
	return evenChapters(singleSecs*1000, 3, func(i int) string { return fmt.Sprintf("%sChapter %d", prefix, i+1) })
}

// m4bItem is the common single-file M4B path: encode with std tags, then add
// freeforms (and extra atoms) with mutagen or fall back to flags.
func (g *gen) m4bItem(dir, file string, b Book, s m4bSpec, extra mutagenSpec) (string, error) {
	g.it.Kind = "m4b"
	g.it.Book = b
	g.it.Input = dir
	if err := g.mkdir(dir); err != nil {
		return "", err
	}
	s.out = g.in(dir + "/" + file)
	if s.seconds == 0 {
		s.seconds = singleSecs
	}
	if s.tags == nil {
		s.tags = mp4StdTags(b)
	}
	g.it.Chapters = s.chapters
	if err := g.encodeMP4(s); err != nil {
		return "", err
	}
	return s.out, g.tagFreeforms(s.out, b, extra)
}

var recipes = []recipe{
	{id: "E1", rev: 1, summary: "single M4B AAC, moov tail, QT+Nero chapters, junk tags (©cmt Ripped by, ©too, CDEK), 4 MB PNG cover", build: func(g *gen) error {
		b := baseBook()
		png, err := g.noisePNG("cover-noise.png")
		if err != nil {
			return err
		}
		if fi, err := os.Stat(png); err == nil {
			g.feature("cover_png_bytes", strconv.FormatInt(fi.Size(), 10))
		}
		tags := append(mp4StdTags(b), [2]string{"comment", "Ripped by X"})
		extra := mutagenSpec{Text: map[string][]string{"©too": {"Encoded by RipperX v1.0"}, "CDEK": {"B00JUNK123"}}}
		if _, err := g.m4bItem("Jane Doe - The Test Book (rip)", "book.m4b", b,
			m4bSpec{seed: 1, tags: tags, chapters: threeChapters(""), lang: "eng", cover: png}, extra); err != nil {
			return err
		}
		if g.hasMutagen() {
			g.feature("junk", "cmt,too,CDEK")
		} else {
			g.feature("junk", "cmt")
		}
		return nil
	}},
	{id: "E2", rev: 1, summary: "single M4B moov head (faststart), QT chapters inside the audio mdat, no chpl", build: func(g *gen) error {
		b := baseBook()
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		out, err := g.m4bItem("E2 input", "book.m4b", b,
			m4bSpec{seed: 2, movflags: "+faststart", chapters: threeChapters(""), lang: "eng", cover: jpg}, mutagenSpec{})
		if err != nil {
			return err
		}
		n, err := media.RetypeBoxes(out, func(_ *media.MP4File, x *media.Box) bool { return x.Type == "chpl" }, "free")
		if err != nil {
			return err
		}
		m, err := media.ReadMP4(out)
		if err != nil {
			return err
		}
		_, ct, err := m.QTChapters()
		if err != nil || ct == nil || len(ct.ChunkOffsets) == 0 {
			return fmt.Errorf("E2: expected a QT chapter track: %v", err)
		}
		g.feature("chpl_removed", strconv.Itoa(n))
		g.feature("moov", strings.Join(m.TopTypes(), ","))
		g.feature("chapter_text_in_mdat", strconv.FormatBool(m.InMdat(ct.ChunkOffsets[0], 1)))
		return nil
	}},
	{id: "E3", rev: 1, summary: "fragmented M4A", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "m4b", b, "E3 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		if err := g.encodeMP4(m4bSpec{out: g.in("E3 input/book.m4a"), seconds: singleSecs, seed: 3, format: "mp4",
			movflags: "frag_keyframe+empty_moov+default_base_moof", extra: []string{"-frag_duration", "5000000"},
			tags: mp4StdTags(b), lang: "eng"}); err != nil {
			return err
		}
		g.bookFlags(b, "isbn", "series", "publisher")
		return g.coverFlag()
	}},
	{id: "E4", rev: 1, summary: "M4A with mdta metadata (-movflags +use_metadata_tags)", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "m4b", b, "E4 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		tags := append(mp4StdTags(b), [2]string{"series", b.Series}, [2]string{"isbn", b.ISBN})
		if err := g.encodeMP4(m4bSpec{out: g.in("E4 input/book.m4a"), seconds: singleSecs, seed: 4, format: "mp4",
			movflags: "+use_metadata_tags", tags: tags, lang: "eng", chapters: threeChapters("")}); err != nil {
			return err
		}
		g.it.Chapters = threeChapters("")
		g.bookFlags(b, "isbn", "series", "publisher")
		return g.coverFlag()
	}},
	{id: "E5", rev: 1, summary: "M4B with an MJPEG video track (first) + 2 audio tracks (eng, deu)", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "m4b", b, "E5 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		meta, err := g.writeFFMeta("e5.ffmeta", mp4StdTags(b), nil)
		if err != nil {
			return err
		}
		args := []string{"-f", "lavfi", "-i", fmt.Sprintf("testsrc2=s=320x240:r=1:d=%d", singleSecs)}
		args = append(args, noise(singleSecs, 5, 44100, "pink", 0.25)...)
		args = append(args, noise(singleSecs, 55, 44100, "white", 0.1)...)
		args = append(args, "-i", meta, "-map", "0:v", "-map", "1:a", "-map", "2:a", "-map_metadata", "3",
			"-c:v", "mjpeg", "-q:v", "5", "-c:a", "aac", "-b:a", "64k", "-ac", "2",
			"-metadata:s:a:0", "language=eng", "-metadata:s:a:1", "language=deu")
		args = append(append(args, bitexact...), "-f", "mp4", g.in("E5 input/book.m4b"))
		if err := g.ff(args...); err != nil {
			return err
		}
		g.bookFlags(b, "isbn", "series", "publisher")
		return g.coverFlag()
	}},
	{id: "E6", rev: 1, summary: "USAC M4B (exhale preset 1, ~64 kbps)", needs: []string{"exhale"}, build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "m4b", b, "E6 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		wav := g.work("e6.wav")
		args := append(noise(singleSecs, 6, 44100, "pink", 0.25), "-ac", "2", "-c:a", "pcm_s16le")
		if err := g.ff(append(append(args, bitexact...), wav)...); err != nil {
			return err
		}
		m4a := g.work("e6.m4a")
		if err := g.run("exhale", g.env.exhale, "1", wav, m4a); err != nil {
			return err
		}
		out := g.in("E6 input/book.m4b")
		if err := os.Rename(m4a, out); err != nil {
			return err
		}
		if err := media.SetMdhdLanguage(out, "eng"); err != nil {
			return err
		}
		if g.hasMutagen() {
			jpg, err := g.cover("cover.jpg", 600)
			if err != nil {
				return err
			}
			spec := mutagenSpec{Text: map[string][]string{
				"©nam": {b.Title}, "©alb": {b.Title}, "©ART": {b.Author[0]}, "©wrt": {b.Narrator[0]},
				"©day": {strconv.Itoa(b.Year)}, "©gen": {b.Genre[0]}, "desc": {b.Description},
			}}
			spec.Cover = &struct {
				Path string `json:"path"`
				Fmt  string `json:"fmt"`
			}{jpg, "jpeg"}
			return g.tagFreeforms(out, b, spec)
		}
		g.bookFlags(b, "author", "title", "year", "narrator", "isbn", "series", "publisher")
		return g.coverFlag()
	}},
	{id: "E7", rev: 1, summary: "E-AC-3 5.1 M4B, moov tail, Nero chapters only (ffmpeg mp4 mode writes no QT text track)", build: func(g *gen) error {
		b := baseBook()
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		out, err := g.m4bItem("E7 input", "book.m4b", b, m4bSpec{seed: 7, codec: "eac3", bitrate: "192k", channels: 6, rate: 48000,
			format: "mp4", chapters: threeChapters(""), lang: "eng", cover: jpg}, mutagenSpec{})
		if err != nil {
			return err
		}
		// ffmpeg's mp4 muxer leaves tref/chap -> track 0 next to chpl; drop the dangling ref.
		n, err := media.RetypeBoxes(out, func(_ *media.MP4File, x *media.Box) bool { return x.Type == "tref" }, "free")
		if err != nil {
			return err
		}
		g.feature("dangling_tref_removed", strconv.Itoa(n))
		return nil
	}},
	{id: "E8", rev: 1, summary: "E-AC-3 M4B fragmented", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "m4b", b, "E8 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		if err := g.encodeMP4(m4bSpec{out: g.in("E8 input/book.m4b"), seconds: singleSecs, seed: 8, codec: "eac3", bitrate: "192k",
			channels: 6, rate: 48000, format: "mp4", movflags: "frag_keyframe+empty_moov+delay_moov+default_base_moof",
			extra: []string{"-frag_duration", "5000000"}, tags: mp4StdTags(b), lang: "eng"}); err != nil {
			return err
		}
		g.bookFlags(b, "isbn", "series", "publisher")
		return g.coverFlag()
	}},
	{id: "E9", rev: 2, large: true, summary: "30 h 32 kbps M4B (~430 MB), 120 chapters, mvhd timescale 44100", build: buildE9},
	{id: "E10", rev: 2, large: true, summary: "> 4 GiB AAC M4B (165 h, 64 kbps mono 22.05 kHz, concat of a 1 h clip), co64 chapter track, 165 chapters, junk ©cmt", build: buildE10},
	{id: "E11", rev: 1, summary: "split M4B, 3 parts with 2 chapters each", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "m4b-split", b, "E11 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		for i := 1; i <= 3; i++ {
			out := g.in(fmt.Sprintf("E11 input/The Test Book - Part %d.m4b", i))
			ch := evenChapters(12000, 2, func(k int) string { return fmt.Sprintf("Part %d Chapter %d", i, k+1) })
			if err := g.encodeMP4(m4bSpec{out: out, seconds: 12, seed: 110 + i, tags: append(mp4StdTags(b), [2]string{"track", fmt.Sprintf("%d/3", i)}),
				chapters: ch, lang: "eng", cover: jpg}); err != nil {
				return err
			}
			if err := g.tagFreeforms(out, b, mutagenSpec{}); err != nil {
				return err
			}
		}
		g.flag("--merge")
		return nil
	}},
	{id: "E12", rev: 1, summary: "disc M4B: Disc 1.m4b, Disc 2.m4b", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "m4b-disc", b, "E12 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		for i := 1; i <= 2; i++ {
			out := g.in(fmt.Sprintf("E12 input/Disc %d.m4b", i))
			ch := evenChapters(15000, 2, func(k int) string { return fmt.Sprintf("Disc %d Chapter %d", i, k+1) })
			if err := g.encodeMP4(m4bSpec{out: out, seconds: 15, seed: 120 + i, tags: append(mp4StdTags(b), [2]string{"disc", fmt.Sprintf("%d/2", i)}),
				chapters: ch, lang: "eng", cover: jpg}); err != nil {
				return err
			}
			if err := g.tagFreeforms(out, b, mutagenSpec{}); err != nil {
				return err
			}
		}
		return nil
	}},
	{id: "E13", rev: 4, summary: "multi-file MP3 CBR 64k, ID3v1 + APE + ID3v2.3 junk, embedded APIC", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "mp3", b, "E13 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		jpg, err := g.cover("apic.jpg", 400)
		if err != nil {
			return err
		}
		var files []string
		for i := 1; i <= 3; i++ {
			out := g.in(fmt.Sprintf("E13 input/%02d - Track %d.mp3", i, i))
			tags := append(mp3BookTags(b, b.Title), [2]string{"track", fmt.Sprintf("%d/3", i)},
				[2]string{"comment", "Ripped by X"}, [2]string{"encoded_by", "RipperX v1.0"})
			if err := g.encodeMP3(mp3Spec{out: out, seconds: 12, seed: 130 + i, cbr: "64k", id3v2: 3, id3v1: true, tags: tags, cover: jpg}); err != nil {
				return err
			}
			files = append(files, out)
		}
		if g.hasMutagen() {
			for _, f := range files {
				if err := g.run("mutagen", g.env.mutagenPy, "-I", "-c", apeScript, f); err != nil {
					return err
				}
			}
			g.feature("ape", "yes")
		} else {
			g.feature("ape", "no (no mutagen)")
		}
		return nil
	}},
	{id: "E14", rev: 1, summary: "multi-file MP3 VBR (V5), chapter-like TIT2 titles, loose cover.jpg", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "mp3", b, "E14 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		titles := []string{"Chapter One: The Beginning", "Chapter Two: The Middle", "Chapter Three: The End"}
		for i, t := range titles {
			out := g.in(fmt.Sprintf("E14 input/%02d.mp3", i+1))
			tags := append(mp3BookTags(b, t), [2]string{"track", fmt.Sprintf("%d/3", i+1)})
			if err := g.encodeMP3(mp3Spec{out: out, seconds: 12, seed: 140 + i, vbrQ: "5", id3v2: 4, tags: tags}); err != nil {
				return err
			}
		}
		g.feature("chapter_titles", strings.Join(titles, "|"))
		g.bookFlags(b, "title") // TIT2 holds chapter titles, so the book title comes from the flag
		_, err := g.copyCover("E14 input/cover.jpg")
		return err
	}},
	{id: "E15", rev: 1, summary: "multi-file FLAC 16/44.1, differing bitrates, PADDING + SEEKTABLE", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "flac", b, "E15 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		signals := []struct {
			color string
			amp   float64
		}{{"pink", 0.3}, {"white", 0.05}, {"brown", 0.5}}
		for i, s := range signals {
			out := g.in(fmt.Sprintf("E15 input/%02d - part.flac", i+1))
			if err := g.encodeFLAC(flacSpec{out: out, seconds: 10 + float64(2*i), seed: 150 + i, color: s.color, amp: s.amp,
				tags: append(flacBookTags(b), [2]string{"TRACKNUMBER", strconv.Itoa(i + 1)}, [2]string{"TITLE", b.Title})}); err != nil {
				return err
			}
			if err := addSeekTableAndPadding(out); err != nil {
				return err
			}
		}
		_, err := g.copyCover("E15 input/cover.jpg")
		return err
	}},
	{id: "E16", rev: 1, summary: "FLAC with a zeroed STREAMINFO MD5 (track 1 of 2)", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "flac", b, "E16 input"
		if err := g.mkdir(g.it.Input); err != nil {
			return err
		}
		for i := 1; i <= 2; i++ {
			out := g.in(fmt.Sprintf("E16 input/%02d.flac", i))
			if err := g.encodeFLAC(flacSpec{out: out, seconds: 10, seed: 160 + i, color: "pink", amp: 0.3,
				tags: append(flacBookTags(b), [2]string{"TRACKNUMBER", strconv.Itoa(i)}, [2]string{"TITLE", b.Title})}); err != nil {
				return err
			}
			if i == 1 {
				if err := media.RewriteFLACMetadata(out, func(bl []media.FLACBlock) []media.FLACBlock {
					copy(bl[0].Data[18:34], make([]byte, 16))
					return bl
				}); err != nil {
					return err
				}
			}
		}
		g.feature("zero_md5", "01.flac")
		g.flag("--fix-flac-md5")
		_, err := g.copyCover("E16 input/cover.jpg")
		return err
	}},
	{id: "E17", rev: 1, summary: "multi-file FLAC in Disc 1/, Disc 2/", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "flac-disc", b, "E17 input"
		for d := 1; d <= 2; d++ {
			if err := g.mkdir(fmt.Sprintf("E17 input/Disc %d", d)); err != nil {
				return err
			}
			for i := 1; i <= 2; i++ {
				out := g.in(fmt.Sprintf("E17 input/Disc %d/%02d.flac", d, i))
				tags := append(flacBookTags(b), [2]string{"TRACKNUMBER", strconv.Itoa(i)}, [2]string{"DISCNUMBER", strconv.Itoa(d)},
					[2]string{"TITLE", b.Title})
				if err := g.encodeFLAC(flacSpec{out: out, seconds: 8, seed: 170 + 10*d + i, color: "pink", amp: 0.3, tags: tags}); err != nil {
					return err
				}
			}
		}
		_, err := g.copyCover("E17 input/cover.jpg")
		return err
	}},
	{id: "E18", rev: 1, summary: "single MP3 file not inside an item directory", build: func(g *gen) error {
		b := baseBook()
		g.it.Kind, g.it.Book, g.it.Input = "mp3", b, "loose.mp3"
		if err := g.encodeMP3(mp3Spec{out: g.in("loose.mp3"), seconds: 15, seed: 18, cbr: "64k", id3v2: 4, tags: mp3BookTags(b, b.Title)}); err != nil {
			return err
		}
		return g.coverFlag()
	}},
	{id: "E19", rev: 1, summary: "lowercase title with subtitle and acronyms (the history of NASA: an iPhone story)", build: func(g *gen) error {
		b := baseBook()
		raw := "the history of NASA: an iPhone story"
		b.Title, b.Subtitle = "The History of NASA", "An iPhone Story"
		tags := mp4StdTags(b)
		tags[0][1], tags[1][1] = raw, raw
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		g.feature("raw_title", raw)
		_, err = g.m4bItem("E19 input", "book.m4b", b, m4bSpec{seed: 19, tags: tags, lang: "eng", cover: jpg, chapters: threeChapters("")}, mutagenSpec{})
		return err
	}},
	{id: "E20", rev: 1, summary: "names containing ; and \\ (raw ©ART \"Jane Doe\\; Jr;Max Mustermann\", ©wrt \"Back\\\\Slash Reader\")", build: func(g *gen) error {
		b := baseBook()
		b.Author = []string{"Jane Doe; Jr", "Max Mustermann"}
		b.Narrator = []string{`Back\Slash Reader`}
		rawART, rawWRT := `Jane Doe\; Jr;Max Mustermann`, `Back\\Slash Reader`
		tags := mp4StdTags(b)
		tags[2][1], tags[3][1] = rawART, rawWRT
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		g.feature("raw_art", rawART)
		g.feature("raw_wrt", rawWRT)
		_, err = g.m4bItem("E20 input", "book.m4b", b, m4bSpec{seed: 20, tags: tags, lang: "eng", cover: jpg, chapters: threeChapters("")}, mutagenSpec{})
		return err
	}},
	{id: "E21", rev: 1, summary: "description with HTML and Audible ads", build: func(g *gen) error {
		b := baseBook()
		raw := `<p>A sweeping tale of <b>courage</b> &amp; loss.</p><p>Listen to more great titles at https://www.audible.com/ today!</p>`
		b.Description = "A sweeping tale of courage & loss."
		tags := mp4StdTags(b)
		for i := range tags {
			if tags[i][0] == "description" {
				tags[i][1] = raw
			}
		}
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		g.feature("raw_desc", raw)
		_, err = g.m4bItem("E21 input", "book.m4b", b, m4bSpec{seed: 21, tags: tags, lang: "eng", cover: jpg, chapters: threeChapters("")}, mutagenSpec{})
		return err
	}},
	{id: "E22", rev: 1, summary: "M4B with .DS_Store, Thumbs.db, .nfo, .cue extra files", build: func(g *gen) error {
		b := baseBook()
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		if _, err := g.m4bItem("E22 input", "book.m4b", b, m4bSpec{seed: 22, lang: "eng", cover: jpg, chapters: threeChapters("")}, mutagenSpec{}); err != nil {
			return err
		}
		extras := map[string]string{
			".DS_Store":   "\x00\x00\x00\x01Bud1\x00\x00\x10\x00",
			"Thumbs.db":   "\xd0\xcf\x11\xe0\xa1\xb1\x1a\xe1",
			"release.nfo": "Ripped by X for the scene\n",
			"book.cue":    "FILE \"book.m4b\" MP4\n  TRACK 01 AUDIO\n    INDEX 01 00:00:00\n",
		}
		for name, body := range extras {
			if err := g.write("E22 input/"+name, body); err != nil {
				return err
			}
		}
		g.feature("extra_files", ".DS_Store,Thumbs.db,release.nfo,book.cue")
		return nil
	}},
	{id: "E23", rev: 1, summary: "M4B with only Nero chapters (QT text trak and tref retyped to free)", build: func(g *gen) error {
		b := baseBook()
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		out, err := g.m4bItem("E23 input", "book.m4b", b, m4bSpec{seed: 23, lang: "eng", cover: jpg, chapters: threeChapters("")}, mutagenSpec{})
		if err != nil {
			return err
		}
		n, err := media.RetypeBoxes(out, func(m *media.MP4File, x *media.Box) bool {
			if x.Type == "tref" {
				return true
			}
			if x.Type == "trak" {
				t := m.TrackOf(x)
				return t != nil && t.Handler == "text"
			}
			return false
		}, "free")
		if err != nil {
			return err
		}
		g.feature("retyped", strconv.Itoa(n))
		return nil
	}},
	{id: "E24", rev: 2, summary: "M4B with freeform LANGUAGE=English and mdhd und, and another tagger's SERIES freeform", needs: []string{"mutagen|atomicparsley"}, build: func(g *gen) error {
		b := baseBook()
		jpg, err := g.cover("cover.jpg", 600)
		if err != nil {
			return err
		}
		if !g.hasMutagen() {
			// AtomicParsley path: std tags from ffmpeg, freeforms from AP.
			g.it.Kind, g.it.Book, g.it.Input = "m4b", b, "E24 input"
			if err := g.mkdir(g.it.Input); err != nil {
				return err
			}
			out := g.in("E24 input/book.m4b")
			if err := g.encodeMP4(m4bSpec{out: out, seconds: singleSecs, seed: 24, tags: mp4StdTags(b), cover: jpg}); err != nil {
				return err
			}
			args := []string{out}
			for k, v := range map[string]string{"LANGUAGE": "English", "ISBN": b.ISBN, "SERIES": b.Series, "PUBLISHER": b.Publisher[0]} {
				args = append(args, "--rDNSatom", v, "name="+k, "domain=com.apple.iTunes")
			}
			args = append(args, "--rDNSatom", "Other Series", "name=SERIES", "domain=com.pilabor.tone")
			g.bookFlags(b, "series")
			return g.run("atomicparsley", g.env.ap, append(args, "--overWrite")...)
		}
		_, err = g.m4bItem("E24 input", "book.m4b", b, m4bSpec{seed: 24, cover: jpg},
			mutagenSpec{Freeform: map[string][]string{"LANGUAGE": {"English"}},
				RDNS: map[string][]string{"----:com.pilabor.tone:SERIES": {"Other Series"}}})
		return err
	}},
}

// copyCover writes a JPEG cover into the input tree at rel.
func (g *gen) copyCover(rel string) (string, error) {
	p, err := g.cover("cover.jpg", 600)
	if err != nil {
		return "", err
	}
	data, err := os.ReadFile(p)
	if err != nil {
		return "", err
	}
	return g.in(rel), os.WriteFile(g.in(rel), data, 0o644)
}

// mp3BookTags are ffmpeg id3v2 keys (TIT2, TPE1, TALB, TCOM, TDRC, TLAN, TPUB,
// TCON, TXXX:ISBN/SERIES/SERIES-PART) for b, with title as TIT2.
func mp3BookTags(b Book, title string) [][2]string {
	return [][2]string{
		{"title", title}, {"artist", strings.Join(b.Author, ";")}, {"album", b.Title},
		{"composer", strings.Join(b.Narrator, ";")}, {"date", strconv.Itoa(b.Year)}, {"language", b.Language},
		{"publisher", strings.Join(b.Publisher, ";")}, {"genre", strings.Join(b.Genre, ";")},
		{"ISBN", b.ISBN}, {"SERIES", b.Series}, {"SERIES-PART", b.SeriesPart},
	}
}

// flacBookTags are the RULES Vorbis fields for b (TITLE added per track).
func flacBookTags(b Book) [][2]string {
	return [][2]string{
		{"AUTHOR", strings.Join(b.Author, ";")}, {"ARTIST", strings.Join(b.Author, ";")}, {"ALBUM", b.Title},
		{"NARRATOR", strings.Join(b.Narrator, ";")}, {"COMPOSER", strings.Join(b.Narrator, ";")},
		{"YEAR", strconv.Itoa(b.Year)}, {"LANGUAGE", b.Language}, {"ISBN", b.ISBN},
		{"SERIES", b.Series}, {"SERIES-PART", b.SeriesPart}, {"PUBLISHER", strings.Join(b.Publisher, ";")},
		{"GENRE", strings.Join(b.Genre, ";")},
	}
}

type mp3Spec struct {
	out     string
	seconds float64
	seed    int
	cbr     string // e.g. 64k
	vbrQ    string // LAME -q:a (V level)
	id3v2   int
	id3v1   bool
	tags    [][2]string
	cover   string
}

func (g *gen) encodeMP3(s mp3Spec) error {
	args := noise(s.seconds, s.seed, 44100, "pink", 0.25)
	if s.cover != "" {
		args = append(args, "-i", s.cover, "-map", "0:a", "-map", "1:v", "-c:v", "copy", "-disposition:v:0", "attached_pic")
	}
	args = append(args, "-ac", "2", "-c:a", "libmp3lame")
	if s.vbrQ != "" {
		args = append(args, "-q:a", s.vbrQ)
	} else {
		args = append(args, "-b:a", s.cbr)
	}
	args = append(args, "-id3v2_version", strconv.Itoa(s.id3v2), "-map_metadata", "-1")
	if s.id3v1 {
		args = append(args, "-write_id3v1", "1")
	}
	for _, kv := range s.tags {
		args = append(args, "-metadata", kv[0]+"="+kv[1])
	}
	return g.ff(append(append(args, bitexact...), "-f", "mp3", s.out)...)
}

// apeScript adds a junk COMM frame keeping ID3v2.3 and ID3v1, then appends an
// APEv2 tag (mutagen keeps ID3v1 last). ffmpeg up to 9.0 writes "comment" as
// TXXX:comment, 9.1 as an undescribed COMM; the script normalises both to
// TXXX:comment plus one COMM so the input does not depend on the ffmpeg version.
// transform replaces the COMM (zentag's description location), keeps the
// TXXX:comment, TENC and APIC frames, and strips ID3v1 and APE.
const apeScript = `
import sys
from mutagen.apev2 import APEv2
from mutagen.id3 import ID3, COMM, TXXX
id3 = ID3(sys.argv[1])
for k in [k for k in id3 if k.startswith("COMM:") and id3[k].desc == ""]:
    del id3[k]
if "TXXX:comment" not in id3:
    id3.add(TXXX(encoding=3, desc="comment", text=["Ripped by X"]))
id3.add(COMM(encoding=3, lang="eng", desc="", text=["Ripped by X"]))
id3.save(sys.argv[1], v1=1, v2_version=3)
t = APEv2()
t["Comment"] = "Ripped by X"
t["Tool"] = "RipperX v1.0"
t.save(sys.argv[1])
`

type flacSpec struct {
	out     string
	seconds float64
	seed    int
	color   string
	amp     float64
	tags    [][2]string
}

func (g *gen) encodeFLAC(s flacSpec) error {
	args := noise(s.seconds, s.seed, 44100, s.color, s.amp)
	args = append(args, "-ac", "2", "-sample_fmt", "s16", "-c:a", "flac", "-compression_level", "5", "-map_metadata", "-1")
	for _, kv := range s.tags {
		args = append(args, "-metadata", kv[0]+"="+kv[1])
	}
	return g.ff(append(append(args, bitexact...), "-f", "flac", s.out)...)
}

// addSeekTableAndPadding gives a FLAC a SEEKTABLE (one real point at sample 0
// plus placeholders, RFC 9639 §8.5) and a 4 KiB PADDING if it lacks them, so
// "seektable/padding kept" is testable without the flac tool.
func addSeekTableAndPadding(path string) error {
	return media.RewriteFLACMetadata(path, func(bl []media.FLACBlock) []media.FLACBlock {
		var out []media.FLACBlock
		hasSeek := false
		for _, b := range bl {
			hasSeek = hasSeek || b.Type == media.FLACSeekTable
		}
		for _, b := range bl {
			if b.Type == media.FLACPadding {
				continue // re-added last
			}
			out = append(out, b)
			if b.Type == media.FLACStreamInfo && !hasSeek {
				st := make([]byte, 18*3)
				blockSize := binary.BigEndian.Uint16(b.Data[0:2])
				binary.BigEndian.PutUint64(st[0:], 0)
				binary.BigEndian.PutUint64(st[8:], 0)
				binary.BigEndian.PutUint16(st[16:], blockSize)
				for i := 1; i < 3; i++ {
					binary.BigEndian.PutUint64(st[18*i:], ^uint64(0))
				}
				out = append(out, media.FLACBlock{Type: media.FLACSeekTable, Data: st})
			}
		}
		return append(out, media.FLACBlock{Type: media.FLACPadding, Data: make([]byte, 4096)})
	})
}

// buildE9 loops a 15 min 32 kbps clip with -c copy (fast) to 30 h and adds 120 chapters.
func buildE9(g *gen) error {
	const hours = 30
	b := baseBook()
	g.it.Kind, g.it.Book, g.it.Input = "m4b", b, "E9 input"
	if err := g.mkdir(g.it.Input); err != nil {
		return err
	}
	clip := g.work("clip.m4a")
	// A long clip keeps -stream_loop cheap: each loop reopens the input (60 s clips took ~6 min).
	args := append(noise(900, 9, 44100, "pink", 0.25), "-ac", "1", "-c:a", "aac", "-b:a", "32k")
	if err := g.ff(append(append(args, bitexact...), "-f", "ipod", clip)...); err != nil {
		return err
	}
	durMs := int64(hours * 3600 * 1000)
	ch := evenChapters(durMs, 120, func(i int) string { return fmt.Sprintf("Chapter %d", i+1) })
	meta, err := g.writeFFMeta("e9.ffmeta", mp4StdTags(b), ch)
	if err != nil {
		return err
	}
	jpg, err := g.cover("cover.jpg", 600)
	if err != nil {
		return err
	}
	out := g.in("E9 input/book.m4b")
	args = []string{"-stream_loop", "-1", "-i", clip, "-i", meta, "-i", jpg, "-t", strconv.Itoa(hours * 3600),
		"-map", "0:a", "-map", "2:v", "-map_metadata", "1", "-map_chapters", "1", "-c", "copy", "-disposition:v:0", "attached_pic",
		"-metadata:s:a:0", "language=eng", "-movie_timescale", "44100"}
	if err := g.ff(append(append(args, bitexact...), "-f", "ipod", out)...); err != nil {
		return err
	}
	g.it.Chapters = ch
	return g.tagFreeforms(out, b, mutagenSpec{})
}

// E10 sizes: 165 one-hour clips of 64 kbps mono AAC-LC are about 4.75 GB, above 4.3 GiB, so the moov sits after an mdat
// that ends past 2^32 and ffmpeg's mov muxer switches every chunk table to co64 (and TagLib must seek past 2 GiB under WASI).
const (
	e10Hours   = 165
	e10Bitrate = 64000
	// e10Need is the free space the build needs: the output once, plus the 1 h clip and slack.
	e10Need = uint64(e10Hours)*3600*e10Bitrate/8 + 1<<30
)

// buildE10 encodes one deterministic hour (seeded pink noise, bitexact, two threads), then joins e10Hours copies with the concat
// demuxer and -c copy (no re-encode, I/O bound) into an ipod M4B with one QT + Nero chapter per hour from FFMETADATA (as the ffmpeg
// chapter writer does: -map_chapters 1 -map_metadata 1), an attached cover, mdhd eng and a "Ripped by X" ©cmt, which transform keeps (kept tags). Book fields the
// muxer cannot write (ISBN, series, publisher) come as flags, like E4. It skips when the corpus volume lacks the space.
func buildE10(g *gen) error {
	if free, err := tools.FreeBytes(g.dir); err == nil && free < e10Need {
		return skipf("E10 needs %d MB free in %s, only %d MB available", e10Need>>20, g.dir, free>>20)
	}
	b := baseBook()
	g.it.Kind, g.it.Book, g.it.Input = "m4b", b, "E10 input"
	if err := g.mkdir(g.it.Input); err != nil {
		return err
	}
	clip := g.work("hour.m4a")
	// 22.05 kHz halves the AAC packet count (ffmpeg's concat/mux cost is per packet: ~12.8 M packets instead of ~25.6 M)
	args := append(noise(3600, 10, 22050, "pink", 0.25), "-ac", "1", "-c:a", "aac", "-b:a", strconv.Itoa(e10Bitrate/1000)+"k")
	if err := g.ff(append(append(args, bitexact...), "-f", "ipod", clip)...); err != nil {
		return err
	}
	var list strings.Builder
	for range e10Hours {
		list.WriteString("file 'hour.m4a'\n")
	}
	listPath := g.work("hours.txt")
	if err := os.WriteFile(listPath, []byte(list.String()), 0o644); err != nil {
		return err
	}
	// chapters end 10 s before the nominal end, so AAC priming/rounding never puts a chapter past the audio
	durMs := int64(e10Hours)*3600*1000 - 10_000
	ch := evenChapters(durMs, e10Hours, func(i int) string { return fmt.Sprintf("Hour %d", i+1) })
	tags := append(mp4StdTags(b), [2]string{"comment", "Ripped by X"})
	meta, err := g.writeFFMeta("e10.ffmeta", tags, ch)
	if err != nil {
		return err
	}
	jpg, err := g.cover("cover.jpg", 600)
	if err != nil {
		return err
	}
	out := g.in("E10 input/book.m4b")
	args = []string{"-f", "concat", "-safe", "0", "-i", listPath, "-i", meta, "-i", jpg,
		"-map", "0:a", "-map", "2:v", "-map_metadata", "1", "-map_chapters", "1", "-c", "copy", "-disposition:v:0", "attached_pic",
		"-metadata:s:a:0", "language=eng"}
	if err := g.ffFor(2*time.Hour, append(append(args, bitexact...), "-f", "ipod", out)...); err != nil {
		return err
	}
	fi, err := os.Stat(out)
	if err != nil {
		return err
	}
	if fi.Size() <= 1<<32 {
		return fmt.Errorf("E10 output is %d bytes, not above 4 GiB", fi.Size())
	}
	g.it.Chapters = ch
	g.feature("hours", strconv.Itoa(e10Hours))
	g.feature("bytes", strconv.FormatInt(fi.Size(), 10))
	g.bookFlags(b, "isbn", "series", "publisher")
	return nil
}
