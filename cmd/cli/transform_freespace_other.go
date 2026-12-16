//go:build !unix && !windows

package main

import "errors"

// errFreeSpaceUnknown: the free-space check is skipped (with a warning) where it cannot be measured.
var errFreeSpaceUnknown = errors.New("free space cannot be measured on this platform")

func diskFreeBytes(string) (uint64, error) { return 0, errFreeSpaceUnknown }
