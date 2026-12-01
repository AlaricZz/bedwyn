//go:build unix

package gateway

import (
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// All writers share the same whole-file POSIX record lock.
func lockCatalog(path string) (*os.File, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY, 0600)
	if err != nil {
		return nil, err
	}
	err = unix.FcntlFlock(f.Fd(), unix.F_SETLK, &unix.Flock_t{Type: unix.F_WRLCK, Whence: io.SeekStart})
	if err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}
