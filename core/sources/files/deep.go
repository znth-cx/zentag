package files

import (
	"context"
	"fmt"
	"regexp"
	"strings"

	"github.com/znth-cx/zentag/core/ffmpeg"
)

// zeroMD5 is an unset STREAMINFO MD5 (FLAC format spec); there is nothing to verify against.
const zeroMD5 = "00000000000000000000000000000000"

// md5Line is ffmpeg's md5 muxer output ("MD5=<hex>").
var md5Line = regexp.MustCompile(`MD5=([0-9a-fA-F]{32})`)

// flacPCM maps the FLAC bit depth to the PCM codec whose bytes the STREAMINFO MD5 covers: signed little-endian samples of
// ceil(bits/8) bytes, interleaved (FLAC format spec, STREAMINFO). Depths ffmpeg does not decode at their own width are not verified.
var flacPCM = map[uint]string{8: "pcm_s8", 16: "pcm_s16le", 24: "pcm_s24le", 32: "pcm_s32le"}

// FLACMD5Args is the --deep decode argv: the first audio stream decoded to raw PCM at the stream's bit depth, hashed by ffmpeg.
func FLACMD5Args(path string, bitDepth uint) ([]string, bool) {
	codec, ok := flacPCM[bitDepth]
	if !ok {
		return nil, false
	}
	return []string{"-v", "error", "-nostdin", "-i", path, "-map", "0:a:0", "-c:a", codec, "-f", "md5", "-"}, true
}

// verifyFLACMD5 decodes path and reports whether the decoded audio matches the STREAMINFO signature want (lowercase hex).
// This is the only place check reads audio, and only with --deep.
func verifyFLACMD5(ctx context.Context, fw *ffmpeg.Wrapper, path string, bitDepth uint, want string) (bool, error) {
	args, ok := FLACMD5Args(path, bitDepth)
	if !ok {
		return false, fmt.Errorf("verify flac md5 %q: %d-bit audio is not verifiable", path, bitDepth)
	}
	out, err := fw.Runner.Run(ctx, fw.BinPath, args)
	if err != nil {
		return false, fmt.Errorf("verify flac md5 %q: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	m := md5Line.FindSubmatch(out)
	if m == nil {
		return false, fmt.Errorf("verify flac md5 %q: no MD5 in ffmpeg output %q", path, strings.TrimSpace(string(out)))
	}
	return strings.EqualFold(string(m[1]), want), nil
}
