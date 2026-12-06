package statefile

import (
	"os"

	"golang.org/x/sys/windows"
)

func lock(f *os.File) error {
	// The whole file range, so that every holder asks for the same bytes.
	return windows.LockFileEx(windows.Handle(f.Fd()), windows.LOCKFILE_EXCLUSIVE_LOCK, 0, ^uint32(0), ^uint32(0), new(windows.Overlapped))
}
