//go:build !windows

package mediainfo

// cliPath is path as the mediainfo CLI can open it.
func cliPath(path string) string { return path }
