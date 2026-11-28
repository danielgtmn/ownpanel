//go:build unix

package target

import (
	"errors"
	"io/fs"
	"os"
	"syscall"
)

// checkOwner accepts a file that belongs to us or to root.
func checkOwner(fi fs.FileInfo) error {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	if st.Uid != 0 && int(st.Uid) != os.Geteuid() {
		return errors.New("must belong to root or to the user running this")
	}
	return nil
}
