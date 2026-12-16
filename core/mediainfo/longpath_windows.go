package mediainfo

import (
	"path/filepath"
	"strings"
	"unicode/utf16"
)

// maxPlainPath is the longest path handed to mediainfo unchanged: its CLI cannot open paths of MAX_PATH (260) characters or more,
// even with LongPathsEnabled, and then prints an empty report with exit code 0.
const maxPlainPath = 247

// cliPath is path as the mediainfo CLI can open it: long paths get the \\?\ form, which must be absolute and clean.
func cliPath(path string) string {
	if strings.HasPrefix(path, `\\?\`) {
		return path
	}
	abs, err := filepath.Abs(path)
	if err != nil || len(utf16.Encode([]rune(abs))) <= maxPlainPath {
		return path
	}
	if strings.HasPrefix(abs, `\\`) {
		return `\\?\UNC\` + abs[2:]
	}
	return `\\?\` + abs
}
