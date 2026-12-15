//go:build unix

package recorder

import (
	"os"
	"syscall"
)

// tryLock takes an exclusive lock on the open file without waiting; false
// means another holder, a live run, owns it. The lock is released when the
// file is closed (DEC-RECORD-ONLY-SITE-MEASUREMENTS).
func tryLock(f *os.File) bool {
	return syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB) == nil
}
