package importer

import (
	"errors"
	"os"
	"syscall"
)

// flush writes f's content to the drive. [os.File.Sync] would also make the drive empty
// its own cache, which takes several times longer than the copy itself. SQLite doesn't
// ask for that on macOS either, so the library's files are as safe as its database.
func flush(f *os.File) error {
	for {
		err := syscall.Fsync(int(f.Fd()))
		if !errors.Is(err, syscall.EINTR) {
			return err
		}
	}
}
