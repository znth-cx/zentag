package mediainfo

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestCLIPath(t *testing.T) {
	long := strings.Repeat("a", 130) + `\` + strings.Repeat("b", 130) + ".m4b"
	for _, tt := range []struct{ name, in, want string }{
		{"short stays as given", `x\book.m4b`, `x\book.m4b`},
		{"short with slashes", `D:/in/book.m4b`, `D:/in/book.m4b`},
		{"long drive path", `D:\in\` + long, `\\?\D:\in\` + long},
		{"long with slashes is cleaned", `D:/in/` + strings.ReplaceAll(long, `\`, "/"), `\\?\D:\in\` + long},
		{"long UNC path", `\\nas\share\` + long, `\\?\UNC\nas\share\` + long},
		{"already extended", `\\?\D:\` + long, `\\?\D:\` + long},
	} {
		t.Run(tt.name, func(t *testing.T) { assert.Equal(t, tt.want, cliPath(tt.in)) })
	}
}
