//go:build linux

package appdata

import (
	"archive/tar"
	"bytes"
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
// anything outside dir. What the app placed never makes Pack fail or grow
// beyond its budgets: pipes, sockets and devices, sparse files, further
// names of a hard-linked file, folders with too many names, entries beyond
// the budgets and owners beyond MaxOwnersBytes are left out and reported
// (one by one up to MaxReports, then counted in the incomplete marker).
// Every name read counts against the entry budget, so the names Pack
// holds are bounded too.
// A file that shrinks while it is copied is padded and withdrawn. Only
// errors of w or of dir itself end Pack.
func Pack(w io.Writer, dir, app string, idBase int, o PackOptions) error {
	_, err := packWith(w, dir, app, idBase, o)
	return err
}

// packWith is Pack; it returns the packer (for tests).
func packWith(w io.Writer, dir, app string, idBase int, o PackOptions) (p *packer, err error) {
	if !apps.ValidApp(app) || !apps.ValidDataKey(o.Key) {
		return nil, errors.New("not an app name")
	}
	if o.MaxEntries <= 0 || o.MaxEntries > MaxEntries {
		o.MaxEntries = MaxEntries
	}
	fd, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return p, fmt.Errorf("opening the data: %w", err)
	}
	defer unix.Close(fd)
	var st unix.Stat_t
	if err := unix.Fstat(fd, &st); err != nil {
		return p, err
	}
	p = &packer{tw: tar.NewWriter(w), app: app, base: idBase, dev: st.Dev, o: o, seen: map[inode]bool{}}
	now := time.Now()
	if err := p.tw.WriteHeader(&tar.Header{Name: Top(app) + "/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: now, Format: tar.FormatPAX}); err != nil {
		return p, err
	}
	if err := p.tw.WriteHeader(&tar.Header{Name: FileName(app, ""), Typeflag: tar.TypeDir, Mode: int64(st.Mode & 0o1777), ModTime: stamp(st.Mtim), Format: tar.FormatPAX}); err != nil {
		return p, err
	}
	names, crowded, err := p.list(fd)
	if err != nil {
		return p, fmt.Errorf("reading the data: %w", err)
	}
	p.crowdedTop = crowded
	if err := p.walk(fd, "", names); err != nil {
		return p, err
	}
	if err := p.tw.WriteHeader(empty(formatName(app))); err != nil {
		return p, err
	}
	if note := p.incomplete(); note != "" {
		h := empty(incompleteName(app))
		h.PAXRecords = map[string]string{PAXIncomplete: note}
		if err := p.tw.WriteHeader(h); err != nil {
			return p, err
		}
	}
	if o.Key != "" {
		if err := p.tw.WriteHeader(empty(keyName(app, o.Key))); err != nil {
			return p, err
		}
	}
	h := empty(OwnersName(app))
	h.Size, h.ModTime = int64(p.owners.Len()), now
	if err := p.tw.WriteHeader(h); err != nil {
		return p, err
	}
	if _, err := p.tw.Write(p.owners.Bytes()); err != nil {
		return p, err
	}
	return p, p.tw.Close()
}

type inode struct{ dev, ino uint64 }

type packer struct {
	tw      *tar.Writer
	app     string
	base    int
	dev     uint64
	o       PackOptions
	entries int
	bytes   int64
	// read and readBytes count the names read from folders (and their
	// bytes), charged against the budgets whether copied or not.
	read, readBytes int
	owners          bytes.Buffer
	seen            map[inode]bool // hard-linked files copied already
	// reports counts the entries reported one by one; unreported those
	// left out beyond MaxReports; cut that the entry budget ended the walk;
	// lostOwners the owners not kept.
	reports, unreported, lostOwners int
	// long counts the entries left out for a path too long.
	long            int
	cut, crowdedTop bool
}

// incomplete says what was left out as a whole ("" for nothing).
func (p *packer) incomplete() string {
	var parts []string
	if p.crowdedTop {
		parts = append(parts, "the top folder has too many entries and was left out")
	}
	if p.cut {
		parts = append(parts, "entries beyond the budget left out")
	}
	if p.long > 0 {
		parts = append(parts, fmt.Sprintf("%d entries with a path too long left out", p.long))
	}
	if p.unreported > 0 {
		parts = append(parts, fmt.Sprintf("%d more entries left out", p.unreported))
	}
	if p.lostOwners > 0 {
		parts = append(parts, fmt.Sprintf("owners of %d entries not kept", p.lostOwners))
	}
	return strings.Join(parts, "; ")
}

// skip reports an entry that is left out.
func (p *packer) skip(rel, reason string) error {
	if p.reports >= MaxReports {
		p.unreported++
		return nil
	}
	p.reports++
	return writeSkipped(p.tw, p.app, rel, reason)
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

// owner notes the owner of an entry, while the owners file has room.
func (p *packer) owner(rel string, uid, gid int) {
	if uid == 0 && gid == 0 {
		return
	}
	line := ownerLine(Owner{UID: uid, GID: gid, Path: rel})
	if p.owners.Len()+len(line) > MaxOwnersBytes {
		p.lostOwners++
		return
	}
	p.owners.WriteString(line)
}

func stamp(ts unix.Timespec) time.Time { return time.Unix(ts.Sec, ts.Nsec) }

// walk writes the entries named names of the open folder fd (at rel) in
// tree order.
func (p *packer) walk(fd int, rel string, names []string) error {
	slices.Sort(names)
	// A name twice (a folder changing while it was read) is one entry.
	names = slices.Compact(names)
	for _, name := range names {
		if p.cut {
			return nil
		}
		child := name
		if rel != "" {
			child = rel + "/" + name
		}
		if len(child) > MaxPath || !ValidRel(child) {
			// Counted, not reported: a shortened name would not be in
			// the stream's order.
			p.long++
			continue
		}
		var st unix.Stat_t
		if err := unix.Fstatat(fd, name, &st, unix.AT_SYMLINK_NOFOLLOW); err != nil {
			if err := p.skip(child, reason(err)); err != nil {
				return err
			}
			continue
		}
		if p.entries >= p.o.MaxEntries {
			p.cut = true
			return nil
		}
		p.entries++
		var werr error
		switch st.Mode & unix.S_IFMT {
		case unix.S_IFDIR:
			werr = p.dir(fd, name, child, &st)
		case unix.S_IFREG:
			werr = p.file(fd, name, child, &st)
		case unix.S_IFLNK:
			werr = p.link(fd, name, child, &st)
		default:
			werr = p.skip(child, SkipSpecial)
		}
		if werr != nil {
			return werr
		}
	}
	return nil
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
		return p.skip(rel, SkipSpecial)
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) || errors.Is(err, unix.ENOTDIR) {
			return p.skip(rel, SkipChanged)
		}
		return p.skip(rel, reason(err))
	}
	defer unix.Close(fd)
	if !same(fd, st, unix.S_IFDIR) {
		return p.skip(rel, SkipChanged)
	}
	// A folder with more names than a folder may have is left out whole
	// (its names are needed sorted, in memory).
	names, crowded, err := p.list(fd)
	if err != nil {
		return p.skip(rel, SkipUnread)
	}
	if crowded {
		return p.skip(rel, SkipCrowded)
	}
	if p.cut {
		return nil
	}
	uid, gid := p.ids(st)
	p.owner(rel, uid, gid)
	hdr := &tar.Header{Name: FileName(p.app, rel) + "/", Typeflag: tar.TypeDir, Mode: int64(st.Mode & 0o7777),
		ModTime: stamp(st.Mtim), Uid: uid, Gid: gid, Format: tar.FormatPAX}
	if err := p.tw.WriteHeader(hdr); err != nil {
		return err
	}
	return p.walk(fd, rel, names)
}

func (p *packer) file(parent int, name, rel string, st *unix.Stat_t) error {
	// Further names of a hard-linked file are not copied again: a few
	// inodes could otherwise stand for any number of copies.
	if st.Nlink > 1 {
		id := inode{uint64(st.Dev), st.Ino}
		if p.seen[id] {
			return p.skip(rel, SkipHardLink)
		}
		if len(p.seen) < MaxEntries {
			p.seen[id] = true
		}
	}
	// A sparse file would be copied with every hole as zeros.
	if st.Size > 1<<20 && st.Blocks*512 < st.Size/2 {
		return p.skip(rel, SkipSparse)
	}
	if p.o.MaxBytes > 0 && p.bytes+st.Size > p.o.MaxBytes {
		return p.skip(rel, SkipBudget)
	}
	fd, err := unix.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_CLOEXEC, 0)
	if err != nil {
		if errors.Is(err, unix.ELOOP) {
			return p.skip(rel, SkipChanged)
		}
		return p.skip(rel, reason(err))
	}
	f := os.NewFile(uintptr(fd), rel)
	defer f.Close()
	if !same(fd, st, unix.S_IFREG) {
		return p.skip(rel, SkipChanged)
	}
	var now unix.Stat_t
	if err := unix.Fstat(fd, &now); err != nil {
		return p.skip(rel, SkipUnread)
	}
	// The size it has now, within what was checked above.
	size := min(now.Size, st.Size)
	if now.Size > 1<<20 && now.Blocks*512 < now.Size/2 {
		return p.skip(rel, SkipSparse)
	}
	uid, gid := p.ids(&now)
	hdr := &tar.Header{Name: FileName(p.app, rel), Typeflag: tar.TypeReg, Mode: int64(now.Mode & 0o7777), Size: size,
		ModTime: stamp(now.Mtim), Uid: uid, Gid: gid, Format: tar.FormatPAX}
	if err := p.tw.WriteHeader(hdr); err != nil {
		return err
	}
	p.bytes += size
	n, err := io.CopyN(p.tw, f, size)
	if n == size && err == nil {
		p.owner(rel, uid, gid)
		return nil
	}
	// It shrank or could not be read: fill to the size given, then
	// withdraw it.
	if _, werr := io.CopyN(p.tw, zeros{}, size-n); werr != nil {
		return werr
	}
	return writeSkipped(p.tw, p.app, rel, SkipChanged)
}

func (p *packer) link(parent int, name, rel string, st *unix.Stat_t) error {
	buf := make([]byte, MaxLink+1)
	n, err := unix.Readlinkat(parent, name, buf)
	if err != nil {
		return p.skip(rel, reason(err))
	}
	if n == 0 || n > MaxLink {
		return p.skip(rel, SkipLong)
	}
	uid, gid := p.ids(st)
	p.owner(rel, uid, gid)
	return p.tw.WriteHeader(&tar.Header{Name: FileName(p.app, rel), Typeflag: tar.TypeSymlink, Linkname: string(buf[:n]),
		Mode: 0o777, ModTime: stamp(st.Mtim), Uid: uid, Gid: gid, Format: tar.FormatPAX})
}

// list reads the names of the open folder fd for the walk. Every name
// read counts against the entry budget and MaxNameBytes, copied or not:
// the names of every folder the walk is in are held while it descends,
// and hard links make names that cost no inode (#147 re-check M-b). When
// the budgets cannot hold a folder's names the walk ends there (cut); a
// folder with more than MaxDirNames names (within the budgets) is left
// out and reported (crowded).
func (p *packer) list(fd int) ([]string, bool, error) {
	most := max(min(MaxDirNames, p.o.MaxEntries-p.read), 0)
	names, over, err := readNames(fd, most, max(MaxNameBytes-p.readBytes, 0))
	if err != nil {
		return nil, false, err
	}
	switch over {
	case overNames:
		p.read += most
		if most < MaxDirNames {
			p.cut = true
			return nil, false, nil
		}
		return nil, true, nil
	case overBytes:
		p.read, p.readBytes = p.read+most, MaxNameBytes
		p.cut = true
		return nil, false, nil
	}
	p.read += len(names)
	for _, n := range names {
		p.readBytes += len(n)
	}
	return names, false, nil
}

// Why readNames stopped.
const (
	overNone = iota
	overNames
	overBytes
)

// readNames returns the names in the open folder fd, read in batches
// through a duplicate (fd stays open and at its place); with more than
// most names, or more than mostBytes bytes of names, it stops and says
// which.
func readNames(fd, most, mostBytes int) ([]string, int, error) {
	dup, err := unix.Openat(fd, ".", unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, overNone, err
	}
	f := os.NewFile(uintptr(dup), ".")
	defer f.Close()
	var names []string
	size := 0
	for {
		batch, err := f.Readdirnames(min(4096, most+1))
		names = append(names, batch...)
		if len(names) > most {
			return nil, overNames, nil
		}
		for _, n := range batch {
			size += len(n)
		}
		if size > mostBytes {
			return nil, overBytes, nil
		}
		if errors.Is(err, io.EOF) || (err == nil && len(batch) == 0) {
			return names, overNone, nil
		}
		if err != nil {
			return nil, overNone, err
		}
	}
}

// Unpack writes the data stream of app from r into the new folder dir (it
// must not exist; its parent must), as the app's data: everything belongs
// to the app's ids (idBase and the owners file), folders, files and links
// only, nothing is written below a link or outside dir, no link is ever
// followed. The stream goes through Check first. Modes keep their
// permission and sticky bits only. With chown false (tests as an ordinary
// user) owners are left as they are. On an error, what was written stays;
// the caller removes dir.
func Unpack(r io.Reader, dir, app string, idBase int, chown bool) (Stats, error) {
	var st Stats
	if !apps.ValidApp(app) {
		return st, errors.New("not an app name")
	}
	pr, pw := io.Pipe()
	var cst Stats
	checked := make(chan error, 1)
	go func() {
		tw := tar.NewWriter(pw)
		var err error
		cst, err = Check(r, tw, CheckOptions{From: app, To: app, KeepSkipped: true})
		if err == nil {
			err = tw.Close()
		}
		pw.CloseWithError(err)
		checked <- err
	}()
	st, err := unpackChecked(pr, dir, app, idBase, chown)
	if err == nil {
		// The end of the checked stream: Check finishes it.
		_, err = io.Copy(io.Discard, pr)
	} else {
		pr.CloseWithError(err)
	}
	if cerr := <-checked; err == nil && cerr != nil {
		err = cerr
	}
	st.Key, st.Incomplete = cst.Key, cst.Incomplete
	return st, err
}

// unpackChecked unpacks a stream Check wrote.
func unpackChecked(r io.Reader, dir, app string, idBase int, chown bool) (Stats, error) {
	var st Stats
	if err := unix.Mkdir(dir, 0o700); err != nil {
		return st, fmt.Errorf("making the folder for the data: %w", err)
	}
	root, err := unix.Open(dir, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if err != nil {
		return st, err
	}
	defer unix.Close(root)
	u := &unpacker{root: root, base: idBase, chown: chown}
	if err := u.own(root, "", 0, 0); err != nil {
		return st, err
	}
	if err := unix.Fchmod(root, 0o777); err != nil {
		return st, err
	}
	tr := tar.NewReader(r)
	files := filesDir(app) + "/"
	var last string
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			return st, errors.New("the data ended before it was complete")
		}
		if err != nil {
			return st, fmt.Errorf("the data is not readable: %v", err)
		}
		if hdr.Name == OwnersName(app) {
			data, err := io.ReadAll(io.LimitReader(tr, int64(MaxOwnersBytes)))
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
		rel, below := strings.CutPrefix(hdr.Name, files)
		if !below || rel == "" {
			continue // the folders, the format, the key and the marker
		}
		rel = strings.TrimSuffix(rel, "/")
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
	// The folders this restore made that later entries may still go
	// into: Check passed the stream strictly in tree order, so they are
	// the chain of folders of the last entry, outermost first. cur is the
	// innermost one's path, open[i] where the path of folder i ends in it.
	// Nothing is written into any other folder; a folder's mode and time
	// are set when the stream leaves it. Memory: one path and its depth.
	cur  string
	open []openDir
}

type openDir struct {
	end  int
	mode uint32
	mt   time.Time
}

// enter checks that the folder of rel is one this restore made and the
// stream is in (closing the folders it left).
func (u *unpacker) enter(rel string) error {
	dirPart, _ := path.Split(rel)
	dirPart = strings.TrimSuffix(dirPart, "/")
	for len(u.open) > 0 {
		top := u.cur[:u.open[len(u.open)-1].end]
		if dirPart == top || strings.HasPrefix(dirPart, top+"/") {
			break
		}
		if err := u.close(); err != nil {
			return err
		}
	}
	inner := ""
	if len(u.open) > 0 {
		inner = u.cur[:u.open[len(u.open)-1].end]
	}
	if dirPart != inner {
		return fmt.Errorf("the data holds an entry %q in a folder it does not hold before it", rel)
	}
	return nil
}

// close sets the mode and time of the innermost open folder and leaves it.
func (u *unpacker) close() error {
	d := u.open[len(u.open)-1]
	rel := u.cur[:d.end]
	u.open = u.open[:len(u.open)-1]
	fd, name, err := u.parent(rel)
	if err != nil {
		return err
	}
	defer u.done(fd)
	if err := unix.Fchmodat(fd, name, d.mode, 0); err != nil {
		return err
	}
	ts := []unix.Timespec{unix.NsecToTimespec(d.mt.UnixNano()), unix.NsecToTimespec(d.mt.UnixNano())}
	return unix.UtimesNanoAt(fd, name, ts, unix.AT_SYMLINK_NOFOLLOW)
}

// parent opens the folder an entry goes into, one folder at a time,
// without following a link. The caller closes it (unless it is root).
func (u *unpacker) parent(rel string) (int, string, error) {
	dirPart, base := path.Split(rel)
	dirPart = strings.TrimSuffix(dirPart, "/")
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
	if err := u.enter(rel); err != nil {
		return err
	}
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
		u.cur = rel
		u.open = append(u.open, openDir{end: len(rel), mode: perm(hdr.Mode), mt: hdr.ModTime})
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

// finish sets the modes and times of the folders still open, innermost
// first.
func (u *unpacker) finish() error {
	for len(u.open) > 0 {
		if err := u.close(); err != nil {
			return err
		}
	}
	return nil
}

// Swap puts the restored data in place in the app's folder appDir:
// restore/ becomes files/, the old files/ becomes old-<time>. It returns
// right after the renames, however much data there is; the old folder is
// removed by Drop (or Repair) afterwards, while the app runs again. No
// version of the app may run during the swap (its /data is files/ as it
// was when it started).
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
	return nil
}

// Clean removes what an earlier restore or swap left in appDir. Only when
// nothing else works on the folder (Repair, at the start of the service).
func Clean(appDir string) error {
	return remove(appDir, func(name string) bool { return name == "restore" || strings.HasPrefix(name, "old-") })
}

// Drop removes the data swaps replaced (old-*) from appDir, never restore/:
// it runs while the app runs again, and the next restore may already be
// writing restore/ (#147 re-check M-a).
func Drop(appDir string) error {
	return remove(appDir, func(name string) bool { return strings.HasPrefix(name, "old-") })
}

// RemoveRestore removes what an earlier restore left in restore/ of appDir
// (only one restore of an app runs at a time).
func RemoveRestore(appDir string) error {
	return remove(appDir, func(name string) bool { return name == "restore" })
}

func remove(appDir string, which func(string) bool) error {
	entries, err := os.ReadDir(appDir)
	if err != nil {
		return err
	}
	var errs []error
	for _, e := range entries {
		if which(e.Name()) {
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
		names, _, err := readNames(fd, MaxDirNames, MaxNameBytes)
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
