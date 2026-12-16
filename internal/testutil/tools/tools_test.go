package tools

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestRepoRoot(t *testing.T) {
	r, err := RepoRoot()
	require.NoError(t, err)
	assert.FileExists(t, filepath.Join(r, "go.mod"))
	assert.FileExists(t, filepath.Join(r, "RULES.md"))
}

func TestFindEnvOverrideWins(t *testing.T) {
	t.Setenv("ZT_FAKE_TOOL_XYZ", filepath.Join(t.TempDir(), "does-not-exist"))
	_, err := find("zt-fake-tool-xyz")
	assert.True(t, errors.Is(err, ErrNotFound), "a bad override is an error, not a silent PATH fallback: %v", err)

	exe, err := os.Executable()
	require.NoError(t, err)
	t.Setenv("ZT_FAKE_TOOL_XYZ", exe)
	p, err := find("zt-fake-tool-xyz")
	require.NoError(t, err)
	assert.Equal(t, exe, p)
}

func TestFindMissing(t *testing.T) {
	_, err := find("zt-definitely-missing-tool")
	assert.ErrorIs(t, err, ErrNotFound)
}
