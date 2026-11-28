package backup

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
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
	"unicode/utf8"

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

// RestoreSource is a snapshot as RestoreTarget reads it: its parts, a
// listing of its entries (WriteListing), and then its content as the tar
// stream repo.RestoreTar writes, with the same filter. Both streams come
// from the process that talks to the backup target and are not trusted:
// every entry is checked again while it is written.
type RestoreSource struct {
	Parts []string
	// Listing is read to the end before Content is read at all.
	Listing io.Reader
	Content io.Reader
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

const (
	// maxEntryPath is the longest path the backup format stores (paths
	// are kept as the bytes the file system gave, also invalid UTF-8).
	maxEntryPath = 64 << 10
	// maxTop bounds the names a restore creates directly in one directory
	// (a few for each part; the listing is not trusted).
	maxTop = 10000
	// maxDepth bounds the folders of one path.
	maxDepth = 4096
	// maxLinkHops is how many links one link may lead through (Linux
	// follows 40 at most).
	maxLinkHops = 40
)

// Bounds of what a restore keeps per destination, as the streams are not
// trusted: the folders and links it creates (files are not kept), the bytes
// of their names and targets, and the bytes of names that following the
// links may look at. Variables for the tests.
var (
	maxKept      = 1 << 20
	maxKeptBytes = 256 << 20
	maxLinkWalk  = 64 << 20
)

// destination is one directory a restore writes into.
type destination struct {
	dir      string
	user     string   // owner if dir does not exist yet
	strip    string   // folder of the snapshot that becomes dir
	parts    []string // parts that go here
	top      []string // names the restore creates directly in dir
	topSet   map[string]bool
	database string // SQLite database dir may hold
}

// WriteListing writes the entries of s that filter selects (nil: all) to w
// as the listing RestoreTarget reads: a tar stream of their headers, as
// repo.RestoreTar writes them, with no content.
func WriteListing(ctx context.Context, w io.Writer, s *repo.Snapshot, filter func(string) bool) error {
	tw := tar.NewWriter(w)
	for e, err := range s.Entries(ctx) {
		if err != nil {
			return err
		}
		if filter != nil && !filter(e.Path) {
			continue
		}
		hdr := &tar.Header{Name: e.Path, Mode: int64(e.Mode.Perm()), ModTime: e.ModTime, Format: tar.FormatPAX, Typeflag: tar.TypeReg}
		switch {
		case e.Mode.IsDir():
			hdr.Typeflag, hdr.Name = tar.TypeDir, hdr.Name+"/"
		case e.Mode&fs.ModeSymlink != 0:
			hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, e.Link
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return err
		}
	}
	return tw.Close()
}

// Without returns a filter for repo.RestoreOptions and WriteListing that
// leaves out the given parts.
func Without(parts ...string) func(string) bool {
	if len(parts) == 0 {
		return nil
	}
	under := repo.Under(parts...)
	return func(p string) bool { return !under(p) }
}

// RestoreTarget restores a snapshot into the directories of l: the
// database, secret.key, sites, Caddy's storage, mail-tls and the mail data,
// with the owners of those directories. From the listing it checks first
// that nothing is in the way (or moves it aside) and that the snapshot's
// links stay inside their part; then it writes the content below an
// os.Root per directory, checking every entry again, and never overwrites.
// It removes journals of a former database next to a restored one and
// leaves the mail service's restored marker. The services must not run.
func RestoreTarget(ctx context.Context, src RestoreSource, l Layout, o TargetRestoreOptions) (TargetRestoreReport, error) {
	var rep TargetRestoreReport
	dests, skipped, listed, err := plan(src.Parts, src.Listing, l, o.NoMail)
	if err != nil {
		return rep, err
	}
	rep.Skipped = skipped
	// To the end of the stream, past the tar stream's own end, so Content
	// starts where it should.
	if _, err := io.Copy(io.Discard, src.Listing); err != nil {
		return rep, fmt.Errorf("restore: read the list of files: %w", err)
	}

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
		if d.database != "" && d.topSet[d.database] {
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

	ex := extractor{progress: o.Progress, sum: &rep.RestoreSummary}
	for i := range dests {
		root, err := os.OpenRoot(dests[i].dir)
		if err != nil {
			return rep, err
		}
		defer root.Close()
		ex.dests = append(ex.dests, &extractDest{destination: &dests[i], root: root, own: owners[i], tree: newTree(dests[i].strip != "")})
	}
	if err := ex.run(ctx, src.Content); err != nil {
		return rep, err
	}
	if ex.entries != listed {
		return rep, fmt.Errorf("restore: the backup held %d entries, its list of files %d (it ended early?)", ex.entries, listed)
	}
	for _, d := range ex.dests {
		rep.Parts = append(rep.Parts, d.parts...)
	}
	return rep, nil
}

// entryName checks a name from a listing or content stream (a folder ends
// in '/') and returns it without the slash, with its part and the rest.
func entryName(name string) (p, part, rest string, err error) {
	p = strings.TrimSuffix(name, "/")
	bad := p == "" || len(p) > maxEntryPath || strings.ContainsRune(p, 0) || strings.Count(p, "/") >= maxDepth
	for seg := range strings.SplitSeq(p, "/") {
		bad = bad || seg == "" || seg == "." || seg == ".."
	}
	if bad {
		return "", "", "", fmt.Errorf("restore: the backup holds a bad name %q", name)
	}
	part, rest, _ = strings.Cut(p, "/")
	return p, part, rest, nil
}

// checkEntry checks what a restore needs of one entry, from the listing or
// the content: the files that are parts are files, the top of a part is a
// folder, nothing else but files, folders and links, and a link's target
// is relative and does not leave its part as text. Where a link leads
// through other links is checked once all are known (tree.checkLinks).
func checkEntry(hdr *tar.Header, part, rest string) error {
	switch hdr.Typeflag {
	case tar.TypeReg, tar.TypeDir, tar.TypeSymlink:
	default:
		return fmt.Errorf("restore: %q in the backup is of an unknown type", hdr.Name)
	}
	switch {
	case part == DBFile || part == SecretKeyFile:
		if rest != "" || hdr.Typeflag != tar.TypeReg {
			return fmt.Errorf("restore: %s in the backup is not a file", part)
		}
	case rest == "":
		if hdr.Typeflag != tar.TypeDir {
			return fmt.Errorf("restore: %s in the backup is not a folder", part)
		}
	}
	if hdr.Typeflag == tar.TypeSymlink && (len(hdr.Linkname) > maxEntryPath || !linkInside(strings.TrimSuffix(hdr.Name, "/"), hdr.Linkname)) {
		return fmt.Errorf("restore: the link %q in the backup points outside its part (%q)", hdr.Name, hdr.Linkname)
	}
	return nil
}

// plan decides which parts go where, from the parts and the listing, and
// checks the snapshot's shape, including where its links lead.
func plan(parts []string, listing io.Reader, l Layout, noMail bool) (dests []destination, skipped []string, listed int64, err error) {
	data := destination{dir: l.Data, user: l.DataUser, database: DBFile}
	caddy := destination{dir: l.CaddyStorage, user: l.CaddyUser, strip: CaddyDir, parts: []string{CaddyDir}}
	mail := destination{dir: l.Mail, user: l.MailUser, strip: MailDir, parts: []string{MailDir}, database: mailDB}
	for i, p := range parts {
		if slices.Contains(parts[:i], p) {
			return nil, nil, 0, fmt.Errorf("restore: the backup names the part %q twice", p)
		}
		switch p {
		case DBFile, SecretKeyFile, SitesDir, MailTLSDir:
			data.parts = append(data.parts, p)
			if err := data.addTop(p); err != nil {
				return nil, nil, 0, err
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
	has := func(p string) bool { return slices.Contains(parts, p) && !slices.Contains(skipped, p) }
	trees := map[*destination]*tree{&data: newTree(false), &caddy: newTree(true), &mail: newTree(true)}
	tr := tar.NewReader(listing)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, nil, 0, fmt.Errorf("restore: read the list of files: %w", err)
		}
		p, part, rest, err := entryName(hdr.Name)
		if err != nil {
			return nil, nil, 0, err
		}
		if !has(part) {
			continue
		}
		if err := checkEntry(hdr, part, rest); err != nil {
			return nil, nil, 0, err
		}
		listed++
		d, name := &data, p
		switch part {
		case CaddyDir:
			d, name = &caddy, rest
		case MailDir:
			d, name = &mail, rest
		}
		if name == "" {
			continue // the top folder of a part: the directory itself
		}
		if d != &data {
			top, _, _ := strings.Cut(name, "/")
			if err := d.addTop(top); err != nil {
				return nil, nil, 0, err
			}
		}
		if err := trees[d].add(name, hdr); err != nil {
			return nil, nil, 0, fmt.Errorf("restore: %w", err)
		}
	}
	if len(data.parts) > 0 {
		if l.Data == "" {
			return nil, nil, 0, errors.New("restore: no data directory given")
		}
		dests = append(dests, data)
	}
	if has(CaddyDir) {
		if l.CaddyStorage == "" {
			return nil, nil, 0, errors.New("restore: no directory for Caddy's storage given")
		}
		dests = append(dests, caddy)
	}
	if has(MailDir) {
		if l.Mail == "" {
			return nil, nil, 0, errors.New("restore: no mail data directory given")
		}
		// The marker is written below, but must not be in the way either.
		if err := mail.addTop(RestoredMarker); err != nil {
			return nil, nil, 0, err
		}
		dests = append(dests, mail)
	}
	for _, d := range []*destination{&data, &caddy, &mail} {
		if err := trees[d].checkLinks(d.topSet); err != nil {
			return nil, nil, 0, fmt.Errorf("restore: %w", err)
		}
	}
	for i := range dests {
		for j := range i {
			if filepath.Clean(dests[i].dir) == filepath.Clean(dests[j].dir) {
				return nil, nil, 0, fmt.Errorf("restore: %s is given for two parts", dests[i].dir)
			}
		}
	}
	return dests, skipped, listed, nil
}

// addTop notes a name the restore creates directly in d.dir. Journals of
// the database there are never restored: they belong to the database that
// is there, or are stale.
func (d *destination) addTop(top string) error {
	if d.topSet[top] {
		return nil
	}
	for _, j := range dbJournals {
		if d.database != "" && strings.EqualFold(top, d.database+j) {
			return fmt.Errorf("restore: the backup holds the database journal %q", top)
		}
	}
	for _, o := range d.top {
		if mayBeSame(top, o) {
			return fmt.Errorf("restore: %q and %q may be the same name on this file system", top, o)
		}
	}
	if len(d.top) >= maxTop {
		return fmt.Errorf("restore: too many files directly in %s", d.dir)
	}
	if d.topSet == nil {
		d.topSet = map[string]bool{}
	}
	d.topSet[top] = true
	d.top = append(d.top, top)
	return nil
}

// mayBeSame reports whether two different names may be one name on a file
// system that ignores case (APFS, ext4 with casefold, ZFS) or Unicode
// normalization (APFS). Without tables for either, a name with letters
// outside ASCII counts as possibly the same as any other.
func mayBeSame(a, b string) bool {
	return strings.EqualFold(a, b) || !isASCII(a) || !isASCII(b)
}

func isASCII(s string) bool {
	for i := range len(s) {
		if s[i] >= utf8.RuneSelf {
			return false
		}
	}
	return true
}

// linkInside reports whether a link at p (a slash path in the snapshot)
// with target link is relative and stays inside the part p lies in.
func linkInside(p, link string) bool {
	if link == "" || path.IsAbs(link) || strings.HasPrefix(link, "\\") || strings.ContainsRune(link, 0) {
		return false
	}
	part, _, _ := strings.Cut(p, "/")
	t := path.Join(path.Dir(p), link)
	return t == part || strings.HasPrefix(t, part+"/")
}

// tree is what a restore knows of one destination from a stream: the
// folders and links it creates there (not the files). The stream creates
// every folder below a part itself, before what lies in it, so what is in
// such a folder is exactly what the stream names. That makes it possible
// to follow a link as the file system will, through the other links.
type tree struct {
	root node
	// open is true when the destination is a part itself (caddy, mail): its
	// directory exists and holds more than the backup; only the names the
	// restore creates there (top) are known. Otherwise the parts are in the
	// root and a link must stay inside its part (sites, say).
	open        bool
	kept, bytes int
}

type node struct {
	parent *node
	depth  int
	kids   map[string]*node // folders and links
	link   string
	isLink bool
}

func newTree(open bool) *tree { return &tree{open: open} }

// add notes one entry, a name relative to the destination: its folder must
// be a folder the stream created before it (or the destination), never a
// link, and no name comes twice.
func (t *tree) add(name string, hdr *tar.Header) error {
	dir, base := path.Split(name)
	parent := &t.root
	if dir != "" {
		for seg := range strings.SplitSeq(strings.TrimSuffix(dir, "/"), "/") {
			k := parent.kids[seg]
			if k == nil {
				return fmt.Errorf("%q comes without its folder before it", name)
			}
			if k.isLink {
				return fmt.Errorf("%q lies below a link", name)
			}
			parent = k
		}
	}
	if parent.kids[base] != nil {
		return fmt.Errorf("%q is in the backup twice", name)
	}
	if hdr.Typeflag != tar.TypeDir && hdr.Typeflag != tar.TypeSymlink {
		return nil
	}
	t.kept++
	t.bytes += len(name) + len(hdr.Linkname)
	if t.kept > maxKept || t.bytes > maxKeptBytes {
		return errors.New("too many folders and links")
	}
	if parent.kids == nil {
		parent.kids = map[string]*node{}
	}
	parent.kids[base] = &node{parent: parent, depth: parent.depth + 1, link: hdr.Linkname, isLink: hdr.Typeflag == tar.TypeSymlink}
	return nil
}

// checkLinks follows every link as the file system will, component by
// component, through the other links of the tree, and refuses a link that
// leaves its part, that leads through more than maxLinkHops links, or (in
// an open destination) to a name directly there that is not the backup's.
// top is the set of names the restore creates directly in the destination.
func (t *tree) checkLinks(top map[string]bool) error {
	budget := maxLinkWalk
	var walk func(n *node, name string) error
	walk = func(n *node, name string) error {
		if n.isLink {
			if err := t.follow(n, name, top, &budget); err != nil {
				return err
			}
		}
		for k, kid := range n.kids {
			if err := walk(kid, path.Join(name, k)); err != nil {
				return err
			}
		}
		return nil
	}
	return walk(&t.root, "")
}

func (t *tree) follow(link *node, name string, top map[string]bool, budget *int) error {
	floor := 1 // the part: the folder directly in the destination
	if t.open {
		floor = 0 // the destination itself
	}
	outside := fmt.Errorf("the link %q in the backup leads outside its part (%q)", name, link.link)
	var stack []string // what is left to follow, next on top
	push := func(target string) {
		segs := strings.Split(target, "/")
		for i := len(segs) - 1; i >= 0; i-- {
			stack = append(stack, segs[i])
		}
	}
	cur, hops := link.parent, 0
	push(link.link)
	for len(stack) > 0 {
		seg := stack[len(stack)-1]
		stack = stack[:len(stack)-1]
		if *budget -= len(seg) + 1; *budget < 0 {
			return errors.New("the links in the backup are too many to follow")
		}
		if cur.depth < floor {
			return outside
		}
		switch seg {
		case "", ".":
			continue
		case "..":
			if cur.depth <= floor {
				return outside
			}
			cur = cur.parent
			continue
		}
		k := cur.kids[seg]
		switch {
		case k == nil:
			if t.open && cur == &t.root && !top[seg] {
				// Something already in the destination: unknown.
				return outside
			}
			// A file of the backup, or nothing: the file system stops here,
			// unless it ignores case or Unicode normalization and finds a
			// folder or link of the backup under this name. Going down from
			// there stays inside (every link is checked from where it is),
			// but going up does not: so nothing may be left to follow up.
			if slices.Contains(stack, "..") {
				return outside
			}
			return nil
		case k.isLink:
			if hops++; hops > maxLinkHops {
				return fmt.Errorf("the link %q in the backup leads through too many links", name)
			}
			if k.link == "" || path.IsAbs(k.link) {
				return outside
			}
			push(k.link)
		default:
			cur = k
		}
	}
	return nil
}

// extractDest is a destination being written.
type extractDest struct {
	*destination
	root  *os.Root
	own   owner
	tree  *tree
	dirs  []dirMeta
	links []linkEntry
}

type dirMeta struct {
	name  string
	mode  fs.FileMode
	mtime time.Time
}

type linkEntry struct{ name, target string }

// extractor writes a content stream into its destinations.
type extractor struct {
	dests    []*extractDest
	progress func(repo.RestoreProgress)
	sum      *repo.RestoreSummary
	entries  int64 // of the parts that are restored
}

// dest returns the destination of a part and the entry's name in it; nil
// for parts that are not restored.
func (x *extractor) dest(p, part, rest string) (*extractDest, string) {
	for _, d := range x.dests {
		if !slices.Contains(d.parts, part) {
			continue
		}
		if d.strip != "" {
			return d, rest
		}
		return d, p
	}
	return nil, ""
}

func (x *extractor) run(ctx context.Context, content io.Reader) error {
	tr := tar.NewReader(content)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return fmt.Errorf("restore: read the backup: %w", err)
		}
		p, part, rest, err := entryName(hdr.Name)
		if err != nil {
			return err
		}
		d, name := x.dest(p, part, rest)
		if d == nil {
			continue // a part that is not restored
		}
		if err := checkEntry(hdr, part, rest); err != nil {
			return err
		}
		x.entries++
		if name == "" {
			continue // the top folder of a part: the directory itself
		}
		if err := d.write(tr, hdr, name, x); err != nil {
			return fmt.Errorf("restore into %s: %w", d.dir, err)
		}
	}
	for _, d := range x.dests {
		if err := d.finish(x.sum); err != nil {
			return fmt.Errorf("restore into %s: %w", d.dir, err)
		}
	}
	return nil
}

// write creates one entry below d.root.
func (d *extractDest) write(r io.Reader, hdr *tar.Header, name string, x *extractor) error {
	top, _, _ := strings.Cut(name, "/")
	if !d.topSet[top] {
		// Everything that is created was checked not to exist.
		return fmt.Errorf("%q is not in the list of files", name)
	}
	// Its folder was created by the stream (and so has the right owner),
	// it is not a link, and the name is new.
	if err := d.tree.add(name, hdr); err != nil {
		return err
	}
	mode := fs.FileMode(hdr.Mode).Perm()
	switch hdr.Typeflag {
	case tar.TypeDir:
		if err := d.root.Mkdir(name, 0o700); err != nil {
			return err
		}
		// Folders get the mode and time of the backup at the end.
		d.dirs = append(d.dirs, dirMeta{name, mode, hdr.ModTime})
		if err := d.chown(name); err != nil {
			return err
		}
		x.sum.Dirs++
	case tar.TypeSymlink:
		// Created last, after every file and folder and once all are known
		// to stay inside their part, so nothing is written through one.
		d.links = append(d.links, linkEntry{name, hdr.Linkname})
	case tar.TypeReg:
		if err := d.writeFile(r, name, mode, hdr.ModTime); err != nil {
			return err
		}
		x.sum.Files++
		x.sum.Bytes += hdr.Size
		if x.progress != nil {
			x.progress(repo.RestoreProgress{Path: hdr.Name, Files: x.sum.Files, Bytes: x.sum.Bytes})
		}
	}
	return nil
}

func (d *extractDest) writeFile(r io.Reader, name string, mode fs.FileMode, mtime time.Time) error {
	f, err := d.root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	_, err = io.Copy(f, r)
	if err == nil {
		err = f.Chmod(mode)
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = d.root.Chtimes(name, mtime, mtime)
	}
	if err == nil {
		err = d.chown(name)
	}
	if err != nil {
		d.root.Remove(name)
	}
	return err
}

// finish creates the links, gives the new folders their mode and time and
// leaves the mail service's marker.
func (d *extractDest) finish(sum *repo.RestoreSummary) error {
	if err := d.tree.checkLinks(d.topSet); err != nil {
		return err
	}
	for _, l := range d.links {
		if err := d.root.Symlink(l.target, l.name); err != nil {
			return err
		}
		if err := d.chown(l.name); err != nil {
			return err
		}
		sum.Links++
	}
	// Folders get their mode and time last: writing into them changed the
	// time, and a read-only folder could not have been filled.
	for i := len(d.dirs) - 1; i >= 0; i-- {
		m := d.dirs[i]
		if err := d.root.Chmod(m.name, m.mode); err != nil {
			return err
		}
		if err := d.root.Chtimes(m.name, m.mtime, m.mtime); err != nil {
			return err
		}
	}
	if d.strip == MailDir {
		// The backup has the marker; a snapshot without it still must not
		// make mail programs show messages that are not there any more.
		f, err := d.root.OpenFile(RestoredMarker, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		if err == nil {
			err = f.Close()
		} else if errors.Is(err, fs.ErrExist) {
			err = nil
		}
		if err != nil {
			return err
		}
		return d.chown(RestoredMarker)
	}
	return nil
}

// chown gives name the destination's owner. Lchown through the root: never
// follows a link, never leaves it.
func (d *extractDest) chown(name string) error {
	if !d.own.set {
		return nil
	}
	return d.root.Lchown(name, d.own.uid, d.own.gid)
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
