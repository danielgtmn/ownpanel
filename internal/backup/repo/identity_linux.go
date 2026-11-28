package repo

import (
	"io/fs"
	"syscall"
)

func statIdentity(fi fs.FileInfo) (int64, uint64, bool) {
	st, ok := fi.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, false
	}
	return st.Ctim.Sec*1e9 + st.Ctim.Nsec, st.Ino, true
}
