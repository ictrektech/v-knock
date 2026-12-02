package sub

import (
	"os"

	"golang.org/x/sys/unix"
)

// A watcher holds this lock for the lifetime of each session it owns.
func lockKnockSession() (func(), bool) {
	path := os.Getenv("KNOCK_HOST_UPGRADE_LOCK")
	if path == "" {
		return func() {}, true
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, false
	}
	if err := unix.Flock(int(file.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		file.Close()
		return nil, false
	}
	return func() { file.Close() }, true
}
