//go:build integration && windows

package main

import (
	"os"
	"syscall"
)

// fsctlSetSparse is FSCTL_SET_SPARSE (winioctl.h).
const fsctlSetSparse = 0x000900c4

// makeSparse marks f sparse, so the unwritten hole takes no disk space (NTFS, ReFS).
func makeSparse(f *os.File) error {
	var n uint32
	return syscall.DeviceIoControl(syscall.Handle(f.Fd()), fsctlSetSparse, nil, 0, nil, 0, &n, nil)
}

// checkSparse trusts FSCTL_SET_SPARSE: it fails on file systems without sparse support.
func checkSparse(*os.File, int64) error { return nil }
