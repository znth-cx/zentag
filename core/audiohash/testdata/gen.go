//go:build ignore

// gen regenerates the audiohash test files: bit-exact ffmpeg encodes of a lavfi sine, so reruns are
// byte-identical. Each *-tagged file carries the same audio as its plain twin, plus tags around it.
//
//	go run ./core/audiohash/testdata/gen.go   (FFMPEG overrides the ffmpeg binary)
package main

import (
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
)

func main() {
	_, self, _, _ := runtime.Caller(0)
	dir := filepath.Dir(self)
	ff := os.Getenv("FFMPEG")
	if ff == "" {
		ff = "ffmpeg"
	}
	src := []string{"-v", "error", "-y", "-f", "lavfi", "-i", "sine=frequency=440:duration=0.5:sample_rate=22050", "-ac", "1"}
	bx := []string{"-fflags", "+bitexact", "-flags:a", "+bitexact", "-map_metadata", "-1"}
	mp3 := []string{"-c:a", "libmp3lame", "-b:a", "32k", "-write_xing", "0"}
	flac := []string{"-c:a", "flac", "-sample_fmt", "s16"}
	runs := map[string][]string{
		"tone.mp3":         join(src, mp3, bx, []string{"-id3v2_version", "0", "-f", "mp3"}),
		"tone-tagged.mp3":  join(src, mp3, bx, []string{"-id3v2_version", "4", "-write_id3v1", "1", "-metadata", "title=Tagged Title", "-metadata", "artist=Tagged Artist", "-f", "mp3"}),
		"tone.flac":        join(src, flac, bx, []string{"-f", "flac"}),
		"tone-tagged.flac": join(src, flac, bx, []string{"-metadata", "TITLE=Tagged Title", "-metadata", "AUTHOR=Tagged Author", "-f", "flac"}),
	}
	for name, args := range runs {
		cmd := exec.Command(ff, append(args, filepath.Join(dir, name))...)
		if out, err := cmd.CombinedOutput(); err != nil {
			log.Fatalf("%s: %v: %s", name, err, out)
		}
	}
}

func join(parts ...[]string) []string {
	var out []string
	for _, p := range parts {
		out = append(out, p...)
	}
	return out
}
