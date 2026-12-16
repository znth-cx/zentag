package corpus

import (
	"path/filepath"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestFFMetaEscape(t *testing.T) {
	assert.Equal(t, `Jane Doe\\\; Jr\;Max`, ffmetaEscape(`Jane Doe\; Jr;Max`))
	assert.Equal(t, `a\=b\#c`, ffmetaEscape(`a=b#c`))
}

func TestEvenChapters(t *testing.T) {
	ch := evenChapters(30000, 3, func(i int) string { return string(rune('A' + i)) })
	assert.Equal(t, []Chapter{{"A", 0, 10000}, {"B", 10000, 20000}, {"C", 20000, 30000}}, ch)
}

func TestTransformFlagsExpandAssets(t *testing.T) {
	it := &Item{Flags: []string{"--isbn", "9780306406157", "--cover", AssetsToken + "/cover.jpg"}, Dir: filepath.FromSlash("/c/E3-abc")}
	assert.Equal(t, []string{"--isbn", "9780306406157", "--cover", filepath.Join(it.Dir, "assets", "cover.jpg")}, it.TransformFlags())
}

func TestKeyDependsOnRevAndTools(t *testing.T) {
	e := &env{fingerprint: map[string]string{"ffmpeg": "ffmpeg version 9.0.2"}}
	r := recipe{id: "E1", rev: 1}
	k1 := e.key(r)
	assert.Equal(t, k1, e.key(r), "stable")
	r.rev = 2
	assert.NotEqual(t, k1, e.key(r), "recipe revision changes the key")
	r.rev = 1
	e.fingerprint["mutagen"] = "yes"
	assert.NotEqual(t, k1, e.key(r), "tool set changes the key")
}

func TestRecipeIDsUniqueAndOrdered(t *testing.T) {
	seen := map[string]bool{}
	for i, id := range IDs() {
		assert.False(t, seen[id], "duplicate %s", id)
		seen[id] = true
		assert.Equal(t, "E"+strconv.Itoa(i+1), id, "recipes are E1..E24 in order")
	}
	assert.Len(t, seen, 24)
}
