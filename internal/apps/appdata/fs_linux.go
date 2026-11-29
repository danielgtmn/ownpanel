//go:build linux

package appdata

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"os"
	"path"
	"slices"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// Pack writes the folder dir (an app's data folder, files/) as the data
// stream of app to w. idBase is the id the app's root has where Pack runs
// (in the app user's namespace): owners are written as the app sees them.
// Every entry is opened relative to its open folder without following a
// link and checked against what was looked at: an app that swaps a folder
// for a link while it is read gets the entry reported as changed, never
// anything outside dir. Pipes, sockets and devices are reported, not read.
// A file that shrinks while it is copied is padded and withdrawn.
func Pack(w io.Writer, dir, app string, idBase int) error {
	if !apps.ValidApp(app) {
		return errors.New("not an app name")
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("opening the data: %w", err)
	}
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		unix.Close(fd)
		return err
	}
	p := &packer{tw: tar.NewWriter(w), app: app, base: idBase, dev: st.Dev}
	if err := p.entry(fd, "", &st); err != nil {
		unix.Close(fd)
		return err
	}
	err = p.walk(fd, "")
	unix.Close(fd)
	if err != nil {
		return err
	}
	data := FormatOwners(p.owners)
	hdr := &tar.Header{Name: apps.DataOwnersName(app), Typeflag: tar.TypeReg, Mode: 0o600, Size: int64(len(data)), ModTime: time.Now(), Format: tar.FormatPAX}
	if err := p.tw.WriteHeader(hdr); err != nil {
		return err
	}
	if _, err := p.tw.Write(data); err != nil {
		return err
	}
	return p.tw.Close()
}

type packer struct {
	tw      *tar.Writer
	app     string
	base    int
	dev     uint64
	entries int
	owners  []Owner
}

// ids turns an owner on the server into one of the app's (outside the
// app's range: its root).
func (p *packer) ids(st *unix.Stat_t) (int, int) {
	uid, gid := int(st.Uid)-p.base, int(st.Gid)-p.base
	if uid < 0 || uid >= IDs || gid < 0 || gid >= IDs {
		return 0, 0
	}
	return uid, gid
}

func stamp(ts unix.Timespec) time.Time { return time.Unix(ts.Sec, ts.Nsec) }

// entry writes the header of a folder (with st) or link.
func (p *packer) entry(_ int, rel string, st *unix.Stat_t) error {
	uid, gid := p.ids(st)
	if rel != "" && (uid != 0 || gid != 0) {
		p.owners = append(p.owners, Owner{UID: uid, GID: gid, Path: rel})
	}
	hdr := &tar.Header{Name: header(p.app, rel), Typeflag: tar.TypeDir, Mode: int64(st.Mode & 0o7777),
		ModTime: stamp(st.Mtim), Uid: uid, Gid: gid, Format: tar.FormatPAX}
	return p.tw.WriteHeader(hdr)
}

func (p *packer) count() error {
	p.entries++
	if p.entries > MaxEntries {
		return fmt.Errorf("the data holds more than %d entries", MaxEntries)
	}
	return nil
}

// walk writes the entries of the open folder fd (at rel) in tree order.
func (p *packer) walk(fd int, rel string) error {
	names, err := readNames(fd)
	if err != nil {
		return fmt.Errorf("reading a folder of the data: %w", err)
	}
	slices.Sort(names)
	for _, name := range names {
		if err := p.count(); err != nil {
			return err
		}
		child := name
		if rel != "" {
			child = rel + "/" + name
		}
		if len(child) > MaxPath || strings.ContainsRune(name, 0) {
			if err := writeSkipped(p.tw, p.app, safeName(child), SkipLong); err != nil {
				return err
			}
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if err := writeSkipped(p.tw, p.app, child, reason(err)); err != nil {
				return err
			}
			continue
		}
		var werr error
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			werr = p.dir(fd, name, child, &st)
		case unix.S_IFREG:
			werr = p.file(fd, name, child, &st)
		case unix.S_IFLNK:
			werr = p.link(fd, name, child, &st)
		default:
			werr = writeSkipped(p.tw, p.app, child, SkipSpecial)
		}
		if werr != nil {
			return werr
		}
	}
	return nil
}

// safeName is a name too long for the stream, cut so it can be reported.
func safeName(s string) string {
	s = strings.ReplaceAll(s, "\x00", "?")
	if len(s) > 200 {
		s = s[:200]
	}
	return strings.Trim(s, "/")
}

func reason(err error) string {
	if errors.Is(err, unix.ENOENT) {
		return SkipGone
	}
	return SkipUnread
}

// same tells whether the opened entry is the one looked at.
func same(fd int, want *unix.Stat_t, kind uint32) bool {
	var got unix.Stat_t
	return unix.Fstat(fd, &got) == nil && got.Dev == want.Dev && got.Ino == want.Ino && got.Mode&unix.S_IFMT == kind
}

func (p *packer) dir(parent int, name, rel string, st *unix.Stat_t) error {
	if st.Dev != p.dev {
		// Another file system mounted inside (cannot happen in a data
		// folder; never crossed).
		return writeSkipped(p.tw, p.app, rel, SkipSpecial)
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return writeSkipped(p.tw, p.app, rel, SkipChanged)
		}
		return writeSkipped(p.tw, p.app, rel, reason(err))
	}
	defer unix.Close(fd)
	if !same(fd, st, unix.S_IFDIR) {
		return writeSkipped(p.tw, p.app, rel, SkipChanged)
	}
	if err := p.entry(fd, rel, st); err != nil {
		return err
	}
	return p.walk(fd, rel)
}

func (p *packer) file(parent int, name, rel string, st *unix.Stat_t) error {
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return writeSkipped(p.tw, p.app, rel, SkipChanged)
		}
		return writeSkipped(p.tw, p.app, rel, reason(err))
	}
	f := os.NewFile(uintptr(fd), rel)
	defer f.Close()
	if !same(fd, st, unix.S_IFREG) {
		return writeSkipped(p.tw, p.app, rel, SkipChanged)
	}
	var now unix.Stat_t
	if err := unix.Fstat(fd, &now); err != nil {
		return writeSkipped(p.tw, p.app, rel, SkipUnread)
	}
	uid, gid := p.ids(&now)
	if uid != 0 || gid != 0 {
		p.owners = append(p.owners, Owner{UID: uid, GID: gid, Path: rel})
	}
	size := now.Size
	hdr := &tar.Header{Name: header(p.app, rel), Typeflag: tar.TypeReg, Mode: int64(now.Mode & 0o7777), Size: size,
		ModTime: stamp(now.Mtim), Uid: uid, Gid: gid, Format: tar.FormatPAX}
	if err := p.tw.WriteHeader(hdr); err != nil {
		return err
	}
	n, err := io.CopyN(p.tw, f, size)
	if n == size && err == nil {
		return nil
	}
	// It shrank or could not be read: fill to the size given, then
	// withdraw it.
	if _, werr := io.CopyN(p.tw, zeros{}, size-n); werr != nil {
		return werr
	}
	return writeSkipped(p.tw, p.app, rel, SkipChanged)
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) {
	clear(b)
	return len(b), nil
}

func (p *packer) link(parent int, name, rel string, st *unix.Stat_t) error {
	buf := make([]byte, MaxLink+1)
	n, err := unix.Readlinkat(parent, name, buf)
	if err != nil {
		return writeSkipped(p.tw, p.app, rel, reason(err))
	}
	if n == 0 || n > MaxLink {
		return writeSkipped(p.tw, p.app, rel, SkipLong)
	}
	uid, gid := p.ids(st)
	if uid != 0 || gid != 0 {
		p.owners = append(p.owners, Owner{UID: uid, GID: gid, Path: rel})
	}
	return p.tw.WriteHeader(&tar.Header{Name: header(p.app, rel), Typeflag: tar.TypeSymlink, Linkname: string(buf[:n]),
		Mode: 0o777, ModTime: stamp(st.Mtim), Uid: uid, Gid: gid, Format: tar.FormatPAX})
}

// readNames returns the names in the open folder fd (it is read through a
// duplicate, fd stays open and at its place).
func readNames(fd int) ([]string, error) {
	dup, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	f := os.NewFile(uintptr(dup), ".")
	defer f.Close()
	return f.Readdirnames(-1)
}

// Unpack writes the data stream of app from r into the new folder dir (it
// must not exist; its parent must), as the app's data: everything belongs
// to the app's ids (idBase and the owners file), folders, files and links
// only, nothing is written below a link or outside dir, no link is ever
// followed. Modes keep their permission and sticky bits only. With
// chown false (tests as an ordinary user) owners are left as they are.
// On an error, what was written stays; the caller removes dir.
func Unpack(r io.Reader, dir, app string, idBase int, chown bool) (Stats, error) {
	var st Stats
	if !apps.ValidApp(app) {
		return st, errors.New("not an app name")
	}
	if err := unix.Mkdir(dir, 0o700); err != nil {
		return st, fmt.Errorf("making the folder for the data: %w", err)
	}
	root, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return st, err
	}
	defer unix.Close(root)
	u := &unpacker{root: root, base: idBase, chown: chown, dirs: map[string]bool{"": true}}
	if err := u.own(root, "", 0, 0); err != nil {
		return st, err
	}
	if err := unix.Fchmod(root, 0o777); err != nil {
		return st, err
	}
	tr := tar.NewReader(r)
	top, ownersName := Top(app)+"/", apps.DataOwnersName(app)
	var last string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return st, errors.New("the data ended before it was complete")
		}
		if err != nil {
			return st, fmt.Errorf("the data is not readable: %v", err)
		}
		st.Entries++
		if st.Entries > MaxEntries+2 {
			return st, fmt.Errorf("the data has more than %d entries", MaxEntries)
		}
		if hdr.Name == ownersName && hdr.Typeflag == tar.TypeReg {
			if hdr.Size < 0 || hdr.Size > MaxOwnersBytes {
				return st, errors.New("the owners of the data are too large")
			}
			data, err := io.ReadAll(io.LimitReader(tr, hdr.Size))
			if err != nil {
				return st, err
			}
			owners, err := ParseOwners(data)
			if err != nil {
				return st, err
			}
			for _, o := range owners {
				if err := u.setOwner(o); err != nil {
					return st, err
				}
			}
			return st, u.finish()
		}
		if hdr.Name == top {
			continue
		}
		if !strings.HasPrefix(hdr.Name, top) {
			return st, errors.New("the data holds an entry outside its folder")
		}
		rel := strings.TrimSuffix(strings.TrimPrefix(hdr.Name, top), "/")
		if !ValidRel(rel) {
			return st, errors.New("the data holds an entry with a name that is not allowed")
		}
		if _, skipped := hdr.PAXRecords[PAXSkipped]; skipped {
			st.Skipped++
			if rel == last {
				// It withdraws the file before it.
				if err := u.remove(rel); err != nil {
					return st, err
				}
			}
			continue
		}
		last = rel
		if err := u.add(hdr, tr, rel); err != nil {
			if errors.Is(err, unix.EDQUOT) || errors.Is(err, unix.ENOSPC) {
				return st, errors.New("the data does not fit within the app's limit (it needs room next to the data the app has now until it replaces it)")
			}
			return st, err
		}
		if hdr.Typeflag == tar.TypeReg {
			st.Files++
			st.Bytes += hdr.Size
		}
	}
}

type unpacker struct {
	root  int
	base  int
	chown bool
	// dirs are the folders this restore made: nothing is written into
	// anything else.
	dirs  map[string]bool
	times []dirTime
}

type dirTime struct {
	rel  string
	mode uint32
	mt   time.Time
}

// parent opens the folder an entry goes into, one folder at a time,
// without following a link. The caller closes it (unless it is root).
func (u *unpacker) parent(rel string) (int, string, error) {
	dirPart, base := path.Split(rel)
	dirPart = strings.TrimSuffix(dirPart, "/")
	if !u.dirs[dirPart] {
		return -1, "", fmt.Errorf("the data holds an entry %q in a folder it does not hold before it", rel)
	}
	if dirPart == "" {
		return u.root, base, nil
	}
	fd := u.root
	for _, part := range strings.Split(dirPart, "/") {
		next, err := unix.Openat(fd, part, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if fd != u.root {
			unix.Close(fd)
		}
		if err != nil {
			return -1, "", err
		}
		fd = next
	}
	return fd, base, nil
}

func (u *unpacker) done(fd int) {
	if fd != u.root && fd >= 0 {
		unix.Close(fd)
	}
}

// own gives an entry (in folder fd) the owner uid:gid of the app.
func (u *unpacker) own(fd int, name string, uid, gid int) error {
	if !u.chown {
		return nil
	}
	if name == "" {
		return unix.Fchown(fd, u.base+uid, u.base+gid)
	}
	return unix.Fchownat(fd, name, u.base+uid, u.base+gid, unix.AT_SYMLINK_NOFOLLOW)
}

func perm(mode int64) uint32 { return uint32(mode) & 0o1777 }

func (u *unpacker) add(hdr *tar.Header, r io.Reader, rel string) error {
	fd, name, err := u.parent(rel)
	if err != nil {
		return err
	}
	defer u.done(fd)
	switch hdr.Typeflag {
	case tar.TypeDir:
		if err := unix.Mkdirat(fd, name, 0o700); err != nil {
			return fmt.Errorf("making a folder of the data: %w", err)
		}
		if err := u.own(fd, name, 0, 0); err != nil {
			return err
		}
		u.dirs[rel] = true
		u.times = append(u.times, dirTime{rel: rel, mode: perm(hdr.Mode), mt: hdr.ModTime})
	case tar.TypeReg:
		f, err := unix.Openat(fd, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return fmt.Errorf("writing a file of the data: %w", err)
		}
		file := os.NewFile(uintptr(f), rel)
		n, err := io.Copy(file, r)
		if err == nil && n != hdr.Size {
			err = errors.New("the data ended inside a file")
		}
		if err == nil && u.chown {
			err = unix.Fchown(f, u.base, u.base)
		}
		if err == nil {
			err = unix.Fchmod(f, perm(hdr.Mode))
		}
		if err == nil {
			ts := []unix.Timespec{unix.NsecToTimespec(hdr.ModTime.UnixNano()), unix.NsecToTimespec(hdr.ModTime.UnixNano())}
			err = unix.UtimesNanoAt(fd, name, ts, unix.AT_SYMLINK_NOFOLLOW)
		}
		if cerr := file.Close(); err == nil {
			err = cerr
		}
		return err
	case tar.TypeSymlink:
		if hdr.Linkname == "" || len(hdr.Linkname) > MaxLink || strings.ContainsRune(hdr.Linkname, 0) {
			return errors.New("the data holds a link that is not valid")
		}
		if err := unix.Symlinkat(hdr.Linkname, fd, name); err != nil {
			return fmt.Errorf("making a link of the data: %w", err)
		}
		if err := u.own(fd, name, 0, 0); err != nil {
			return err
		}
		ts := []unix.Timespec{unix.NsecToTimespec(hdr.ModTime.UnixNano()), unix.NsecToTimespec(hdr.ModTime.UnixNano())}
		_ = unix.UtimesNanoAt(fd, name, ts, unix.AT_SYMLINK_NOFOLLOW)
	default:
		return errors.New("the data holds an entry of a kind it cannot hold")
	}
	return nil
}

// remove takes back a file that was withdrawn.
func (u *unpacker) remove(rel string) error {
	fd, name, err := u.parent(rel)
	if err != nil {
		return err
	}
	defer u.done(fd)
	if err := unix.Unlinkat(fd, name, 0); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	return nil
}

// setOwner gives an entry the owner the owners file names; entries that
// are not there (left out) are skipped.
func (u *unpacker) setOwner(o Owner) error {
	if !u.chown {
		return nil
	}
	fd, name, err := u.parent(o.Path)
	if err != nil {
		return nil
	}
	defer u.done(fd)
	err = u.own(fd, name, o.UID, o.GID)
	if errors.Is(err, unix.ENOENT) {
		return nil
	}
	return err
}

// finish sets the modes and times of the folders, innermost first.
func (u *unpacker) finish() error {
	for i := len(u.times) - 1; i >= 0; i-- {
		d := u.times[i]
		fd, name, err := u.parent(d.rel)
		if err != nil {
			return err
		}
		err = unix.Fchmodat(fd, name, d.mode, 0)
		if err == nil {
			ts := []unix.Timespec{unix.NsecToTimespec(d.mt.UnixNano()), unix.NsecToTimespec(d.mt.UnixNano())}
			err = unix.UtimesNanoAt(fd, name, ts, unix.AT_SYMLINK_NOFOLLOW)
		}
		u.done(fd)
		if err != nil {
			return err
		}
	}
	return nil
}

// Swap puts the restored data in place in the app's folder appDir:
// restore/ becomes files/ and the old files/ is removed. No version of the
// app may run (its /data is files/ as it was when it started).
func Swap(appDir string) error {
	fd, err := unix.Open(appDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	old := fmt.Sprintf("old-%d", time.Now().UnixNano())
	if err := unix.Renameat(fd, "files", fd, old); err != nil && !errors.Is(err, unix.ENOENT) {
		return err
	}
	if err := unix.Renameat(fd, "restore", fd, "files"); err != nil {
		_ = unix.Renameat(fd, old, fd, "files")
		return err
	}
	// os.RemoveAll removes below a folder without following links.
	return os.RemoveAll(path.Join(appDir, old))
}

// Clean removes what an earlier restore or swap left in appDir.
func Clean(appDir string) error {
	entries, err := os.ReadDir(appDir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if e.Name() == "restore" || strings.HasPrefix(e.Name(), "old-") {
			errs = append(errs, os.RemoveAll(path.Join(appDir, e.Name())))
		}
	}
	return errors.Join(errs...)
}

// Prepare gives the new data folder dir and its files/ to the app's root
// (base), without following a link.
func Prepare(dir string, base int) error {
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	if err := unix.Fchownat(fd, "files", base, base, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return err
	}
	if err := unix.Fchmodat(fd, "files", 0o777, 0); err != nil {
		return err
	}
	if err := unix.Fchown(fd, base, base); err != nil {
		return err
	}
	return unix.Fchmod(fd, 0o700)
}

// Repair puts an app's folder appDir in order after the service stopped
// in the middle of a restore: files/ missing (a swap cut off) is taken
// back from restore/ (complete before a swap starts) or the newest old-*;
// without either, files/ is made empty for the app's root (base). Then
// what is left of restores and swaps goes.
func Repair(appDir string, base int) error {
	fd, err := unix.Open(appDir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstatat(fd, "files", &st, unix.AT_SYMLINK_NOFOLLOW); err == nil {
		if st.Mode&unix.S_IFMT != unix.S_IFDIR {
			return errors.New("the data folder of the app is not a folder")
		}
		return Clean(appDir)
	} else if !errors.Is(err, unix.ENOENT) {
		return err
	}
	from := ""
	if err := unix.Fstatat(fd, "restore", &st, unix.AT_SYMLINK_NOFOLLOW); err == nil && st.Mode&unix.S_IFMT == unix.S_IFDIR {
		from = "restore"
	} else {
		names, err := readNames(fd)
		if err != nil {
			return err
		}
		slices.Sort(names)
		for i := len(names) - 1; i >= 0; i-- {
			if strings.HasPrefix(names[i], "old-") {
				from = names[i]
				break
			}
		}
	}
	if from != "" {
		if err := unix.Renameat(fd, from, fd, "files"); err != nil {
			return err
		}
	} else {
		if err := unix.Mkdirat(fd, "files", 0o700); err != nil {
			return err
		}
		if err := unix.Fchownat(fd, "files", base, base, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			return err
		}
		if err := unix.Fchmodat(fd, "files", 0o777, 0); err != nil {
			return err
		}
	}
	return Clean(appDir)
}
