package ffmpeg

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"
)

// Non-MP4 ffmpeg uses: FLAC re-encode, decoded-PCM MD5 and the --deep decode checks.

// pcmCodec is the little-endian PCM codec whose bytes FLAC's STREAMINFO MD5 covers for a bit depth
// (FLAC format spec, STREAMINFO: MD5 of the unencoded audio, samples as signed little-endian).
func pcmCodec(bits uint) (string, error) {
	switch bits {
	case 0, 16:
		return "pcm_s16le", nil
	case 8:
		return "pcm_s8", nil
	case 24:
		return "pcm_s24le", nil
	case 32:
		return "pcm_s32le", nil
	}
	return "", fmt.Errorf("ffmpeg: no PCM codec for %d-bit audio", bits)
}

// DecodedMD5Args decodes path's first audio stream to PCM at the given bit depth and prints its MD5.
func DecodedMD5Args(path string, bits uint) ([]string, error) {
	codec, err := pcmCodec(bits)
	if err != nil {
		return nil, err
	}
	return []string{"-nostdin", "-v", "error", "-i", path, "-map", "0:a:0", "-c:a", codec, "-f", "md5", "-"}, nil
}

// FLACReencodeArgs re-encodes in losslessly with ffmpeg's FLAC encoder, which writes a correct STREAMINFO MD5.
// Tags are dropped (TagLib writes them afterwards); the sample format is kept.
func FLACReencodeArgs(in, out string) []string {
	return []string{"-nostdin", "-v", "error", "-y", "-i", in, "-map", "0:a:0", "-map_metadata", "-1",
		"-c:a", "flac", "-compression_level", "8", "-fflags", "+bitexact", "-flags:a", "+bitexact", "-f", "flac", out}
}

// DeepDecodeArgs decodes path's first audio stream to nowhere; any stderr output is a decode problem.
func DeepDecodeArgs(path string) []string {
	return []string{"-nostdin", "-v", "error", "-i", path, "-map", "0:a:0", "-f", "null", "-"}
}

// DecodedMD5 returns the hex MD5 of path's decoded PCM at the given bit depth.
func (w *Wrapper) DecodedMD5(ctx context.Context, path string, bits uint) (string, error) {
	args, err := DecodedMD5Args(path, bits)
	if err != nil {
		return "", err
	}
	out, err := w.Runner.Run(ctx, w.BinPath, args)
	if err != nil {
		return "", fmt.Errorf("ffmpeg decoded md5 %q: %w: %s", path, err, strings.TrimSpace(string(out)))
	}
	s := strings.TrimSpace(string(out))
	if i := strings.LastIndex(s, "MD5="); i >= 0 {
		s = s[i+len("MD5="):]
	}
	s = strings.ToLower(strings.TrimSpace(s))
	if len(s) != 32 {
		return "", fmt.Errorf("ffmpeg decoded md5 %q: unexpected output %q", path, string(out))
	}
	return s, nil
}

// ReencodeFLAC runs FLACReencodeArgs; a failed run removes out.
func (w *Wrapper) ReencodeFLAC(ctx context.Context, in, out string) error {
	if err := checkInputs([]string{"-i", in}, out); err != nil {
		return err
	}
	slog.DebugContext(ctx, "ffmpeg flac re-encode starting", "input", in, "output", out)
	if b, err := w.Runner.Run(ctx, w.BinPath, FLACReencodeArgs(in, out)); err != nil {
		_ = os.Remove(out)
		return fmt.Errorf("ffmpeg flac re-encode %q: %w: %s", in, err, strings.TrimSpace(string(b)))
	}
	slog.InfoContext(ctx, "ffmpeg flac re-encode succeeded", "input", in, "output", out)
	return nil
}

// DeepDecode decodes path fully and returns ffmpeg's error output; "" with a nil error means a clean decode.
func (w *Wrapper) DeepDecode(ctx context.Context, path string) (string, error) {
	out, err := w.Runner.Run(ctx, w.BinPath, DeepDecodeArgs(path))
	msg := strings.TrimSpace(string(out))
	if err != nil {
		return msg, fmt.Errorf("ffmpeg deep decode %q: %w", path, err)
	}
	return msg, nil
}
