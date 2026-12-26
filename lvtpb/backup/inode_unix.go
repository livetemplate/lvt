//go:build unix

package backup

import (
	"os"
	"syscall"
)

// inodeOf is the number that the disk gives a file, 0 when it is not known.
func inodeOf(path string) uint64 {
	info, err := os.Stat(path)
	if err != nil {
		return 0
	}
	if s, ok := info.Sys().(*syscall.Stat_t); ok {
		return uint64(s.Ino) //nolint:unconvert // it has another type on some systems
	}
	return 0
}
