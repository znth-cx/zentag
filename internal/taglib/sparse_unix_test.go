//go:build unix

package taglib_test

import (
	"fmt"
	"os"
	"syscall"
)

// makeSparse is a no-op: unix filesystems leave holes where nothing was written.
func makeSparse(*os.File) error { return nil }

// checkSparse fails when the filesystem allocated the hole, so the test skips instead of eating disk.
func checkSparse(f *os.File, size int64) error {
	st, err := f.Stat()
	if err != nil {
		return err
	}
	sys, ok := st.Sys().(*syscall.Stat_t)
	if !ok {
		return fmt.Errorf("no stat blocks")
	}
	if used := int64(sys.Blocks) * 512; used > size/2 {
		return fmt.Errorf("filesystem allocated %d of %d bytes", used, size)
	}
	return nil
}
