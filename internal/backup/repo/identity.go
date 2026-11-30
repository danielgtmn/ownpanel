package repo

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
)

// PAX records that the producers of tar streams (backup.WriteAppData,
// backup.WriteTree) add to every regular file, so the local cache can tell
// a file that was rewritten with the same size and modification time:
// PAXChangeTime is the inode change time in nanoseconds since 1970 (UTC),
// PAXInode the inode number, both in decimal. Files without both are always
// hashed again. They are not stored in snapshots.
const (
	PAXChangeTime = "OWNPANEL.ctime"
	PAXInode      = "OWNPANEL.ino"
)

// IdentityRecords returns the PAX records PAXChangeTime and PAXInode for a
// file, or nil where the system does not tell them. fi must come from
// os.Stat, os.Lstat or File.Stat.
func IdentityRecords(fi fs.FileInfo) map[string]string {
	ctime, ino, ok := statIdentity(fi)
	if !ok {
		return nil
	}
	return map[string]string{
		PAXChangeTime: strconv.FormatInt(ctime, 10),
		PAXInode:      strconv.FormatUint(ino, 10),
	}
}

// fileIdentity reads the records of a tar header.
func fileIdentity(recs map[string]string) (ctime int64, ino uint64, ok bool) {
	c, okc := recs[PAXChangeTime]
	i, oki := recs[PAXInode]
	if !okc || !oki || !isDecimal(c) || !isDecimal(i) {
		return 0, 0, false
	}
	ctime, err1 := strconv.ParseInt(c, 10, 64)
	ino, err2 := strconv.ParseUint(i, 10, 64)
	return ctime, ino, err1 == nil && err2 == nil
}

func isDecimal(s string) bool {
	if s == "" || len(s) > 20 {
		return false
	}
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

// readBootID returns the id of the running boot of this machine, or "" where
// there is none (anything but Linux). A lock is taken over at once only when
// it was written by this installation during this boot (see lock.go).
func readBootID() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	b, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return ""
	}
	id := strings.TrimSpace(string(b))
	if len(id) > 64 || !printable(id) {
		return ""
	}
	return id
}

// readPIDNamespace returns the PID namespace of this process ("pid:[…]"),
// or "" where there is none (anything but Linux). Two processes see each
// other's PIDs only within one namespace.
func readPIDNamespace() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	ns, err := os.Readlink("/proc/self/ns/pid")
	if err != nil || len(ns) > 64 || !printable(ns) {
		return ""
	}
	return ns
}

const installationFile = "installation-id"

// installationID returns the random id of this installation, kept in the
// cache folder and created there once; "" without a cache folder.
func (r *Repo) installationID() string {
	if r.opts.CacheDir == "" {
		return ""
	}
	p := filepath.Join(r.opts.CacheDir, installationFile)
	for range 2 {
		b, err := os.ReadFile(p)
		if err == nil {
			if id := strings.TrimSpace(string(b)); isHex(id, 32) {
				return id
			}
			return ""
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return ""
		}
		if err := os.MkdirAll(r.opts.CacheDir, 0o700); err != nil {
			return ""
		}
		f, err := os.OpenFile(p, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if errors.Is(err, fs.ErrExist) {
			continue // created meanwhile: read it
		}
		if err != nil {
			return ""
		}
		id := randomHex(16)
		_, err = f.WriteString(id + "\n")
		if err == nil {
			err = f.Sync()
		}
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			os.Remove(p)
			return ""
		}
		return id
	}
	return ""
}
