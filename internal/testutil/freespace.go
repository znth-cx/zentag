package testutil

import "github.com/znth-cx/zentag/internal/testutil/tools"

// FreeBytes returns the bytes available to the caller on dir's volume (tools.FreeBytes; the corpus generator uses it too).
func FreeBytes(dir string) (uint64, error) { return tools.FreeBytes(dir) }
