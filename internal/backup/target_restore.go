package backup

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/user"
	"path"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/repo"
)

// Parts of a snapshot as `ownpaneld backup` and the backup to a target
// write them (see repo.Part).
const (
	SecretKeyFile = "secret.key"
	SitesDir      = "sites"
	MailTLSDir    = "mail-tls"
)

// Layout says where the parts of a snapshot go and who owns them.
type Layout struct {
	// Data is the daemon's data directory: ownpanel.db, secret.key, sites
	// and mail-tls go there.
	Data string
	// Mail is the mail service's data directory (the part "mail" without
	// its top folder).
	Mail string
	// CaddyStorage is Caddy's certificate storage (the part "caddy"
	// without its top folder).
	CaddyStorage string

	// DataUser, MailUser and CaddyUser own what is restored into a
	// directory that does not exist yet (as root only; an existing
	// directory's owner owns what is restored into it).
	DataUser, MailUser, CaddyUser string
}

// TargetRestoreOptions are the choices of RestoreTarget.
type TargetRestoreOptions struct {
	// MoveAside renames files and folders that are in the way to
	// "<name>.before-restore-<UTC time>" instead of refusing.
	MoveAside bool
	// NoMail leaves the mail data out.
	NoMail bool
	// Chown gives restored files the owner of the directory they go into
	// (needs root).
	Chown bool
	// Progress, if set, is called after every file.
	Progress func(repo.RestoreProgress)
	// Now is the clock for the names of moved data; nil means time.Now.
	Now func() time.Time
}

// TargetRestoreReport tells what a restore did.
type TargetRestoreReport struct {
	Parts   []string // restored parts
	Skipped []string // parts of the snapshot that were not restored
	Moved   []string // paths that were moved aside (their new names)
	Removed []string // stale database journals that were removed
	repo.RestoreSummary
}

// ErrInTheWay means data exists where a restore would write; see
// TargetRestoreOptions.MoveAside.
var ErrInTheWay = errors.New("restore: data exists where the backup would go")

// movedSuffix is put after the names of data that MoveAside moves.
const movedSuffix = ".before-restore-"

// dbJournals are the files SQLite keeps next to a database.
var dbJournals = []string{"-wal", "-shm", "-journal"}

// destination is one directory a restore writes into.
type destination struct {
	dir      string
	user     string   // owner if dir does not exist yet
	strip    string   // folder of the snapshot that becomes dir
	parts    []string // parts that go here
	top      []string // names the restore creates directly in dir
	database string   // SQLite database among top, if any
}

// RestoreTarget restores the snapshot id of r into the directories of l:
// the database, secret.key, sites, Caddy's storage, mail-tls and the mail
// data, with the owners of those directories. It checks first that nothing
// is in the way (or moves it aside) and that the snapshot's links stay
// inside their part; it never overwrites. It removes journals of a former
// database next to a restored one and leaves the mail service's restored
// marker. The services must not run.
func RestoreTarget(ctx context.Context, r *repo.Repo, id string, l Layout, o TargetRestoreOptions) (TargetRestoreReport, error) {
	var rep TargetRestoreReport
	s, err := r.Snapshot(ctx, id)
	if err != nil {
		return rep, err
	}
	dests, skipped, err := plan(ctx, s, l, o.NoMail)
	if err != nil {
		return rep, err
	}
	rep.Skipped = skipped

	// Check everything before writing anything.
	var inTheWay []string
	for _, d := range dests {
		for _, name := range d.top {
			p := filepath.Join(d.dir, name)
			if _, err := os.Lstat(p); err == nil {
				inTheWay = append(inTheWay, p)
			} else if !errors.Is(err, fs.ErrNotExist) {
				return rep, err
			}
		}
	}
	if len(inTheWay) > 0 && !o.MoveAside {
		return rep, fmt.Errorf("%w: %s (move it away first, or restore with -move-aside)", ErrInTheWay, strings.Join(inTheWay, ", "))
	}
	owners := make([]owner, len(dests))
	for i, d := range dests {
		if owners[i], err = ownerFor(d.dir, d.user, o.Chown); err != nil {
			return rep, err
		}
	}

	now := time.Now
	if o.Now != nil {
		now = o.Now
	}
	stamp := now().UTC().Format("20060102T150405Z")
	for i, d := range dests {
		if err := ensureDir(d.dir, owners[i]); err != nil {
			return rep, err
		}
		// A database moves together with its journals; journals without
		// their database are stale and would be applied to the restored one.
		if d.database != "" {
			moving := slices.Contains(inTheWay, filepath.Join(d.dir, d.database))
			for _, j := range dbJournals {
				p := filepath.Join(d.dir, d.database+j)
				if _, err := os.Lstat(p); err != nil {
					continue
				}
				if moving {
					to := filepath.Join(d.dir, d.database+movedSuffix+stamp+j)
					if err := moveAside(p, to); err != nil {
						return rep, err
					}
					rep.Moved = append(rep.Moved, to)
				} else {
					if err := os.Remove(p); err != nil {
						return rep, err
					}
					rep.Removed = append(rep.Removed, p)
				}
			}
		}
		for _, name := range d.top {
			p := filepath.Join(d.dir, name)
			if !slices.Contains(inTheWay, p) {
				continue
			}
			to := p + movedSuffix + stamp
			if err := moveAside(p, to); err != nil {
				return rep, err
			}
			rep.Moved = append(rep.Moved, to)
		}
	}

	for i, d := range dests {
		sum, err := restoreInto(ctx, r, s, d, owners[i], o.Progress)
		rep.Files += sum.Files
		rep.Dirs += sum.Dirs
		rep.Links += sum.Links
		rep.Bytes += sum.Bytes
		if err != nil {
			return rep, fmt.Errorf("restore into %s: %w", d.dir, err)
		}
		rep.Parts = append(rep.Parts, d.parts...)
	}
	return rep, nil
}

// plan decides which parts of s go where and checks the snapshot's shape.
func plan(ctx context.Context, s *repo.Snapshot, l Layout, noMail bool) ([]destination, []string, error) {
	data := destination{dir: l.Data, user: l.DataUser}
	caddy := destination{dir: l.CaddyStorage, user: l.CaddyUser, strip: CaddyDir, parts: []string{CaddyDir}}
	mail := destination{dir: l.Mail, user: l.MailUser, strip: MailDir, parts: []string{MailDir}, database: mailDB}
	var skipped []string
	for _, p := range s.Parts {
		switch p {
		case DBFile, SecretKeyFile, SitesDir, MailTLSDir:
			data.parts = append(data.parts, p)
			data.top = append(data.top, p)
			if p == DBFile {
				data.database = DBFile
			}
		case CaddyDir:
		case MailDir:
			if noMail {
				skipped = append(skipped, p)
			}
		default:
			skipped = append(skipped, p)
		}
	}
	has := func(p string) bool { return slices.Contains(s.Parts, p) }
	for e, err := range s.Entries(ctx) {
		if err != nil {
			return nil, nil, err
		}
		part, rest, _ := strings.Cut(e.Path, "/")
		if !slices.Contains(s.Parts, part) {
			continue
		}
		switch {
		case part == DBFile || part == SecretKeyFile:
			if rest != "" || !e.Mode.IsRegular() {
				return nil, nil, fmt.Errorf("restore: %s in the backup is not a file", part)
			}
		case rest == "":
			// The top folder of a part; its folder entry, if any.
			if !e.Mode.IsDir() {
				return nil, nil, fmt.Errorf("restore: %s in the backup is not a folder", part)
			}
		case part == CaddyDir:
			caddy.addTop(rest)
		case part == MailDir:
			mail.addTop(rest)
		}
		if e.Mode&fs.ModeSymlink != 0 && !linkInside(e.Path, e.Link) {
			return nil, nil, fmt.Errorf("restore: the link %s in the backup points outside its part (%s)", e.Path, e.Link)
		}
	}
	dests := []destination{}
	if len(data.parts) > 0 {
		if l.Data == "" {
			return nil, nil, errors.New("restore: no data directory given")
		}
		dests = append(dests, data)
	}
	if has(CaddyDir) {
		if l.CaddyStorage == "" {
			return nil, nil, errors.New("restore: no directory for Caddy's storage given")
		}
		dests = append(dests, caddy)
	}
	if has(MailDir) && !noMail {
		if l.Mail == "" {
			return nil, nil, errors.New("restore: no mail data directory given")
		}
		// The marker is written below, but must not be in the way either.
		mail.addTop(RestoredMarker)
		dests = append(dests, mail)
	}
	for i := range dests {
		for j := range i {
			if filepath.Clean(dests[i].dir) == filepath.Clean(dests[j].dir) {
				return nil, nil, fmt.Errorf("restore: %s is given for two parts", dests[i].dir)
			}
		}
	}
	return dests, skipped, nil
}

func (d *destination) addTop(rest string) {
	top, _, _ := strings.Cut(rest, "/")
	if !slices.Contains(d.top, top) {
		d.top = append(d.top, top)
	}
}

// linkInside reports whether a link at p (a slash path in the snapshot)
// with target link is relative and stays inside the part p lies in.
func linkInside(p, link string) bool {
	if path.IsAbs(link) || strings.HasPrefix(link, "\\") {
		return false
	}
	part, _, _ := strings.Cut(p, "/")
	t := path.Join(path.Dir(p), link)
	return t == part || strings.HasPrefix(t, part+"/")
}

// restoreInto writes d's parts below d.dir and gives them their owner.
func restoreInto(ctx context.Context, r *repo.Repo, s *repo.Snapshot, d destination, own owner, progress func(repo.RestoreProgress)) (repo.RestoreSummary, error) {
	root, err := os.OpenRoot(d.dir)
	if err != nil {
		return repo.RestoreSummary{}, err
	}
	defer root.Close()
	opts := repo.RestoreOptions{Strip: d.strip, Progress: progress}
	if d.strip == "" {
		opts.Filter = repo.Under(d.parts...)
	}
	sum, err := r.RestoreFiles(ctx, s.ID, root, opts)
	if err != nil {
		return sum, err
	}
	if d.strip == MailDir {
		// The backup has the marker; a snapshot without it still must not
		// make mail programs show messages that are not there any more.
		f, err := root.OpenFile(RestoredMarker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			err = f.Close()
		} else if errors.Is(err, fs.ErrExist) {
			err = nil
		}
		if err != nil {
			return sum, err
		}
	}
	if !own.set {
		return sum, nil
	}
	// Lchown through the root: never follows a link, never leaves it.
	chown := func(name string) error {
		if err := root.Lchown(name, own.uid, own.gid); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	for e, err := range s.Entries(ctx) {
		if err != nil {
			return sum, err
		}
		name := e.Path
		if d.strip != "" {
			rest, ok := strings.CutPrefix(e.Path, d.strip+"/")
			if !ok {
				continue
			}
			name = rest
		} else if !repo.Under(d.parts...)(name) {
			continue
		}
		if err := chown(name); err != nil {
			return sum, err
		}
	}
	if d.strip == MailDir {
		if err := chown(RestoredMarker); err != nil {
			return sum, err
		}
	}
	return sum, nil
}

// owner is who restored files belong to; set is false when they keep the
// owner they get (the user running the restore).
type owner struct {
	set      bool
	uid, gid int
}

// ownerFor returns the owner of dir, or of user if dir does not exist yet.
func ownerFor(dir, userName string, chown bool) (owner, error) {
	if !chown {
		return owner{}, nil
	}
	fi, err := os.Lstat(dir)
	if err == nil {
		if !fi.IsDir() {
			return owner{}, fmt.Errorf("restore: %s is not a directory", dir)
		}
		st, ok := fi.Sys().(*syscall.Stat_t)
		if !ok {
			return owner{}, nil
		}
		return owner{set: true, uid: int(st.Uid), gid: int(st.Gid)}, nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return owner{}, err
	}
	if userName == "" {
		return owner{}, fmt.Errorf("restore: %s does not exist", dir)
	}
	u, err := user.Lookup(userName)
	if err != nil {
		return owner{}, fmt.Errorf("restore: %s does not exist and there is no user %s to own it (install first with install.sh)", dir, userName)
	}
	uid, err1 := strconv.Atoi(u.Uid)
	gid, err2 := strconv.Atoi(u.Gid)
	if err1 != nil || err2 != nil {
		return owner{}, fmt.Errorf("restore: user %s has no numeric ids", userName)
	}
	return owner{set: true, uid: uid, gid: gid}, nil
}

// ensureDir creates dir (0700, for own) if it does not exist.
func ensureDir(dir string, own owner) error {
	if err := os.MkdirAll(filepath.Dir(dir), 0o755); err != nil {
		return err
	}
	err := os.Mkdir(dir, 0o700)
	if errors.Is(err, fs.ErrExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if own.set {
		return os.Lchown(dir, own.uid, own.gid)
	}
	return nil
}

// moveAside renames from to to, refusing to replace anything.
func moveAside(from, to string) error {
	if _, err := os.Lstat(to); err == nil {
		return fmt.Errorf("restore: %s exists already", to)
	}
	return os.Rename(from, to)
}
