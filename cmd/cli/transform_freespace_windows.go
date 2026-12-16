//go:build windows

package main

import (
	"syscall"
	"unsafe"
)

// kernel32 via LazyDLL keeps CGO_ENABLED=0 builds working.
var procGetDiskFreeSpaceEx = syscall.NewLazyDLL("kernel32.dll").NewProc("GetDiskFreeSpaceExW")

// diskFreeBytes returns the bytes available to the caller on dir's volume (quota-aware).
func diskFreeBytes(dir string) (uint64, error) {
	p, err := syscall.UTF16PtrFromString(dir)
	if err != nil {
		return 0, err
	}
	var avail, total, free uint64
	r, _, callErr := procGetDiskFreeSpaceEx.Call(uintptr(unsafe.Pointer(p)),
		uintptr(unsafe.Pointer(&avail)), uintptr(unsafe.Pointer(&total)), uintptr(unsafe.Pointer(&free)))
	if r == 0 {
		return 0, callErr
	}
	return avail, nil
}
