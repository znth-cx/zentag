//go:build !unix && !windows

package tools

import "errors"

// FreeBytes is not implemented on this platform; large tests skip.
func FreeBytes(string) (uint64, error) { return 0, errors.New("free space unknown on this platform") }
