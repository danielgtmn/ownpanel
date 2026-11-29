// Package appdata reads and writes the data of an app (#147) as a tar
// stream and checks such streams.
//
// The data belongs to the app: it runs code nobody reviewed, and anything
// may be in its folder: links pointing anywhere, hard links, sparse files,
// pipes, sockets, millions of names. So Pack and Unpack run with no more
// rights than the app user (inside its user namespace, through
// `ownpaneld app-data`, never as root), they open every entry relative to
// an open folder without following a link, and they check what they
// opened is what they looked at. Nothing the app puts there makes Pack
// fail or grow beyond its budgets: what does not fit is left out and
// reported. Check is for whoever takes a stream (the backup, a restore):
// it lets through only what the format allows.
//
// The format (version 1), in this order, which is also the order a backup
// target keeps paths in:
//
//	app-data/<app>/                 the app's folder
//	app-data/<app>/files/...        its data: folders, regular files, links
//	app-data/<app>/format-1         empty: the version of the format
//	app-data/<app>/incomplete       optional, empty: what was left out as a
//	                                whole (PAX record OWNPANEL.incomplete)
//	app-data/<app>/key-<key>        optional, empty: whose data it is
//	                                (apps.Spec.DataKey)
//	app-data/<app>/owners           last: "<uid> <gid> <path>" per entry not
//	                                owned by the app's root, ids as the app
//	                                sees them, path below files/ with "\\"
//	                                and "\n" escaped. It marks a complete
//	                                stream; reported as left out, it marks
//	                                one that broke off.
//
// Entries that could not be copied are reported with PAXSkipped.
package appdata

import (
	"archive/tar"
	"bufio"
	"bytes"
	"cmp"
	"errors"
	"fmt"
	"io"
	"path"
	"regexp"
	"strconv"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// Limits of a stream.
const (
	// MaxEntries bounds the entries of one app's data.
	MaxEntries = 10_000_000
	// MaxPath bounds a path below files/.
	MaxPath = 16 << 10
	// MaxLink bounds the target of a link.
	MaxLink = 4096
	// IDs is how many user and group ids an app has.
	IDs = 65536
	// Format is the version of the format.
	Format = 1
)

// Limits of Pack (variables so tests can lower them).
var (
	// MaxOwnersBytes bounds the owners file.
	MaxOwnersBytes = 64 << 20
	// MaxDirNames is how many names one folder may have; a larger one is
	// left out (reported).
	MaxDirNames = 1_000_000
	// MaxReports is how many entries are reported one by one; more are
	// counted in the incomplete marker.
	MaxReports = 10_000
	// MaxNameBytes bounds the bytes of all names Pack reads (names are
	// held while a walk descends; hard links make names cost no inode).
	MaxNameBytes = 256 << 20
)

// PAX records of the format. PAXSkipped is internal/backup/repo's (checked
// by a test there): a header with it and no content stands for an entry
// that was left out; right after a regular file of the same name it
// withdraws that file.
const (
	PAXSkipped    = "OWNPANEL.skipped"
	PAXIncomplete = "OWNPANEL.incomplete"
)

// Reasons an entry was left out.
const (
	SkipSpecial  = "special file"
	SkipChanged  = "changed while it was read"
	SkipUnread   = "could not be read"
	SkipGone     = "disappeared"
	SkipLong     = "name too long"
	SkipSparse   = "sparse file"
	SkipHardLink = "another name of a file already copied"
	SkipBudget   = "beyond the size of the copy"
	SkipCrowded  = "folder with too many entries"
	SkipBrokeOff = "the copy broke off"
)

// Owner is the owner of one entry, as the app sees it.
type Owner struct {
	UID, GID int
	Path     string
}

// EscapePath escapes a path for the owners file.
func EscapePath(p string) string {
	if !strings.ContainsAny(p, "\\\n") {
		return p
	}
	return strings.NewReplacer("\\", "\\\\", "\n", "\\n").Replace(p)
}

// UnescapePath undoes EscapePath; false for a malformed path.
func UnescapePath(p string) (string, bool) {
	if !strings.Contains(p, "\\") {
		return p, true
	}
	var b strings.Builder
	for i := 0; i < len(p); i++ {
		if p[i] != '\\' {
			b.WriteByte(p[i])
			continue
		}
		if i+1 >= len(p) {
			return "", false
		}
		i++
		switch p[i] {
		case '\\':
			b.WriteByte('\\')
		case 'n':
			b.WriteByte('\n')
		default:
			return "", false
		}
	}
	return b.String(), true
}

func ownerLine(o Owner) string {
	return fmt.Sprintf("%d %d %s\n", o.UID, o.GID, EscapePath(o.Path))
}

// FormatOwners writes the owners file.
func FormatOwners(list []Owner) []byte {
	var b bytes.Buffer
	for _, o := range list {
		b.WriteString(ownerLine(o))
	}
	return b.Bytes()
}

// ParseOwners reads an owners file; every line must be valid.
func ParseOwners(data []byte) ([]Owner, error) {
	var out []Owner
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 0, 64<<10), MaxPath*2+64)
	for n := 1; sc.Scan(); n++ {
		f := strings.SplitN(sc.Text(), " ", 3)
		if len(f) != 3 {
			return nil, fmt.Errorf("line %d of the owners is not valid", n)
		}
		uid, err1 := strconv.Atoi(f[0])
		gid, err2 := strconv.Atoi(f[1])
		p, ok := UnescapePath(f[2])
		if err1 != nil || err2 != nil || !ok || uid < 0 || uid >= IDs || gid < 0 || gid >= IDs || !ValidRel(p) {
			return nil, fmt.Errorf("line %d of the owners is not valid", n)
		}
		out = append(out, Owner{UID: uid, GID: gid, Path: p})
	}
	if err := sc.Err(); err != nil {
		return nil, fmt.Errorf("the owners are not readable: %v", err)
	}
	return out, nil
}

// ValidRel tells whether p is a clean relative path below files/: no "..",
// ".", empty or absolute parts, no zero byte.
func ValidRel(p string) bool {
	if p == "" || len(p) > MaxPath || strings.ContainsRune(p, 0) || strings.HasPrefix(p, "/") || strings.HasSuffix(p, "/") {
		return false
	}
	for _, part := range strings.Split(p, "/") {
		if part == "" || part == "." || part == ".." || len(part) > 255 {
			return false
		}
	}
	return true
}

// Names in the stream of app.
func Top(app string) string        { return apps.DataPrefix + "/" + app }
func filesDir(app string) string   { return Top(app) + "/files" }
func formatName(app string) string { return Top(app) + "/format-" + strconv.Itoa(Format) }
func incompleteName(app string) string {
	return Top(app) + "/incomplete"
}
func keyName(app, key string) string { return Top(app) + "/key-" + key }

// OwnersName is the owners file of app (its last entry).
func OwnersName(app string) string { return apps.DataOwnersName(app) }

// FileName is the name in the stream of rel below the app's files/ ("" is
// files/ itself).
func FileName(app, rel string) string {
	if rel == "" {
		return filesDir(app) + "/"
	}
	return path.Join(filesDir(app), rel)
}

var formatRe = regexp.MustCompile(`^format-([0-9]{1,4})$`)

// Stats is what a checked stream held.
type Stats struct {
	Entries, Files, Bytes, Skipped int64
	// Key is the key the stream names ("" for none); Incomplete what it
	// says was left out as a whole ("" when nothing).
	Key        string
	Incomplete string
}

// CheckOptions says how Check takes a stream.
type CheckOptions struct {
	// From is the app the stream is of, To the app it is written for
	// (they differ when data goes into another app).
	From, To string
	// KeepSkipped keeps the reports of entries that were left out (for a
	// backup target); without, they are dropped, except a report that
	// withdraws the file right before it.
	KeepSkipped bool
	// Key, when not "", is the key the stream must name.
	Key string
}

// ErrBrokeOff means the stream broke off after entries were written to tw:
// tw is left at the end of a whole entry (a file cut short is filled up
// with zeros and reported as left out), so the caller may go on with the
// next app after marking this one incomplete (MarkBrokeOff).
var ErrBrokeOff = errors.New("the data of the app broke off")

// Check reads the data stream of an app (as Pack writes it) and writes
// what the format allows to tw. Owners, times and modes are taken over;
// names of users and groups are not. A stream that is not complete or
// holds anything else fails; nothing after the owners file is read.
func Check(r io.Reader, tw *tar.Writer, o CheckOptions) (Stats, error) {
	return CheckTar(tar.NewReader(r), nil, tw, o)
}

type checker struct {
	tr     *tar.Reader
	tw     *tar.Writer
	o      CheckOptions
	st     Stats
	wrote  bool
	format bool
	// last is the entry below files/ before this one (seen: there was
	// one); lastFile that it was a file (a report of the same name may
	// withdraw it).
	last           string
	seen, lastFile bool
}

// CheckTar is Check on a tar stream that is read already: first, if not
// nil, is the entry just read (the app's folder, with tr at its content).
func CheckTar(tr *tar.Reader, first *tar.Header, tw *tar.Writer, o CheckOptions) (Stats, error) {
	if !apps.ValidApp(o.From) || !apps.ValidApp(o.To) || !apps.ValidDataKey(o.Key) {
		return Stats{}, errors.New("not an app name")
	}
	c := &checker{tr: tr, tw: tw, o: o}
	err := c.run(first)
	if err != nil && c.wrote && !errors.Is(err, ErrBrokeOff) {
		err = fmt.Errorf("%w: %v", ErrBrokeOff, err)
	}
	return c.st, err
}

func (c *checker) next(first *tar.Header) (*tar.Header, error) {
	if first != nil {
		return first, nil
	}
	hdr, err := c.tr.Next()
	if err == io.EOF {
		return nil, errors.New("the data of the app ended before it was complete")
	}
	if err != nil {
		return nil, fmt.Errorf("the data of the app is not readable: %v", err)
	}
	c.st.Entries++
	if c.st.Entries > MaxEntries+16 {
		return nil, fmt.Errorf("the data of the app has more than %d entries", MaxEntries)
	}
	return hdr, nil
}

func (c *checker) write(h *tar.Header) error {
	c.wrote = true
	return c.tw.WriteHeader(h)
}

func empty(name string) *tar.Header {
	return &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Format: tar.FormatPAX}
}

func (c *checker) run(first *tar.Header) error {
	from, to := c.o.From, c.o.To
	hdr, err := c.next(first)
	if err != nil {
		return err
	}
	if hdr.Name != Top(from)+"/" || hdr.Typeflag != tar.TypeDir {
		return errors.New("the data of the app does not start with its folder")
	}
	if err := c.write(&tar.Header{Name: Top(to) + "/", Typeflag: tar.TypeDir, Mode: 0o700, ModTime: hdr.ModTime, Format: tar.FormatPAX}); err != nil {
		return err
	}
	hdr, err = c.next(nil)
	if err != nil {
		return err
	}
	if hdr.Name != filesDir(from)+"/" || hdr.Typeflag != tar.TypeDir {
		return errors.New("the data of the app has no files folder")
	}
	out := &tar.Header{Name: filesDir(to) + "/", Typeflag: tar.TypeDir, Mode: hdr.Mode & 0o1777, ModTime: hdr.ModTime, Format: tar.FormatPAX}
	if err := c.write(out); err != nil {
		return err
	}
	filesPrefix := filesDir(from) + "/"
	for {
		hdr, err = c.next(nil)
		if err != nil {
			return err
		}
		if !strings.HasPrefix(hdr.Name, filesPrefix) {
			break
		}
		if err := c.entry(hdr, strings.TrimSuffix(strings.TrimPrefix(hdr.Name, filesPrefix), "/")); err != nil {
			return err
		}
	}
	// The format, then what may follow it, then the owners.
	rest := strings.TrimPrefix(hdr.Name, Top(from)+"/")
	m := formatRe.FindStringSubmatch(rest)
	if m == nil || hdr.Typeflag != tar.TypeReg || hdr.Size != 0 {
		return errors.New("the data of the app names no format")
	}
	if m[1] != strconv.Itoa(Format) {
		return fmt.Errorf("the data of the app is in format %s, which this version cannot read", m[1])
	}
	if err := c.write(empty(formatName(to))); err != nil {
		return err
	}
	hdr, err = c.next(nil)
	if err != nil {
		return err
	}
	if hdr.Name == incompleteName(from) && hdr.Typeflag == tar.TypeReg && hdr.Size == 0 {
		c.st.Incomplete = cleanIncomplete(hdr.PAXRecords[PAXIncomplete])
		h := empty(incompleteName(to))
		h.PAXRecords = map[string]string{PAXIncomplete: c.st.Incomplete}
		if err := c.write(h); err != nil {
			return err
		}
		if hdr, err = c.next(nil); err != nil {
			return err
		}
	}
	if k, ok := strings.CutPrefix(hdr.Name, Top(from)+"/key-"); ok && hdr.Typeflag == tar.TypeReg && hdr.Size == 0 {
		if k == "" || !apps.ValidDataKey(k) {
			return errors.New("the data of the app names a key that is not valid")
		}
		c.st.Key = k
		if err := c.write(empty(keyName(to, k))); err != nil {
			return err
		}
		if hdr, err = c.next(nil); err != nil {
			return err
		}
	}
	if c.o.Key != "" && c.st.Key != c.o.Key {
		return errors.New("the data in the backup belongs to another app")
	}
	if hdr.Name != OwnersName(from) || hdr.Typeflag != tar.TypeReg {
		return errors.New("the data of the app holds an entry outside its place")
	}
	if _, skipped := hdr.PAXRecords[PAXSkipped]; skipped {
		return errors.New("the copy of the app's data broke off and is not complete")
	}
	if hdr.Size < 0 || hdr.Size > int64(MaxOwnersBytes) {
		return errors.New("the owners of the data are too large")
	}
	data, err := io.ReadAll(io.LimitReader(c.tr, hdr.Size))
	if err != nil || int64(len(data)) != hdr.Size {
		return errors.New("the owners of the data are not readable")
	}
	if _, err := ParseOwners(data); err != nil {
		return err
	}
	h := empty(OwnersName(to))
	h.Size, h.ModTime = int64(len(data)), hdr.ModTime
	if err := c.write(h); err != nil {
		return err
	}
	_, err = c.tw.Write(data)
	return err
}

// entry checks one entry below files/.
func (c *checker) entry(hdr *tar.Header, rel string) error {
	if !ValidRel(rel) || (strings.HasSuffix(hdr.Name, "/") && hdr.Typeflag != tar.TypeDir) {
		return errors.New("the data of the app holds an entry with a name that is not allowed")
	}
	// Strictly in tree order: a backup target keeps entries so, and a
	// name twice could stand for two things.
	reason, skipped := hdr.PAXRecords[PAXSkipped]
	withdraws := skipped && c.lastFile && rel == c.last
	if c.seen && !withdraws && cmpPath(c.last, rel) >= 0 {
		return errors.New("the data of the app is not in order")
	}
	c.last, c.seen, c.lastFile = rel, true, !skipped && hdr.Typeflag == tar.TypeReg
	name := FileName(c.o.To, rel)
	if skipped {
		if hdr.Size != 0 {
			return errors.New("the data of the app holds a report that is not valid")
		}
		c.st.Skipped++
		// A report withdrawing the file before it (it changed while it
		// was copied, filled up to its size) stays in every case: without
		// it the filled-up copy would be restored (#147 re-check L-e).
		if !c.o.KeepSkipped && !withdraws {
			return nil
		}
		h := empty(name)
		h.PAXRecords = map[string]string{PAXSkipped: cleanReason(reason)}
		return c.write(h)
	}
	out := &tar.Header{Name: name, Mode: hdr.Mode & 0o7777, ModTime: hdr.ModTime, Uid: hdr.Uid, Gid: hdr.Gid, Format: tar.FormatPAX}
	if hdr.Uid < 0 || hdr.Uid >= IDs || hdr.Gid < 0 || hdr.Gid >= IDs {
		out.Uid, out.Gid = 0, 0
	}
	switch hdr.Typeflag {
	case tar.TypeDir:
		out.Typeflag, out.Name = tar.TypeDir, name+"/"
		return c.write(out)
	case tar.TypeSymlink:
		if hdr.Linkname == "" || len(hdr.Linkname) > MaxLink || strings.ContainsRune(hdr.Linkname, 0) {
			return errors.New("the data of the app holds a link that is not valid")
		}
		out.Typeflag, out.Linkname = tar.TypeSymlink, hdr.Linkname
		return c.write(out)
	case tar.TypeReg:
		if hdr.Size < 0 {
			return errors.New("the data of the app holds a file of a size that is not valid")
		}
		out.Typeflag, out.Size = tar.TypeReg, hdr.Size
		if err := c.write(out); err != nil {
			return err
		}
		n, err := io.Copy(c.tw, io.LimitReader(c.tr, hdr.Size))
		if err == nil && n != hdr.Size {
			err = io.ErrUnexpectedEOF
		}
		if err != nil {
			// Fill the file up and withdraw it, so tw stays whole.
			if _, ferr := io.CopyN(c.tw, zeros{}, hdr.Size-n); ferr != nil {
				return ferr
			}
			h := empty(name)
			h.PAXRecords = map[string]string{PAXSkipped: SkipBrokeOff}
			if werr := c.tw.WriteHeader(h); werr != nil {
				return werr
			}
			return fmt.Errorf("%w: %v", ErrBrokeOff, err)
		}
		c.st.Files++
		c.st.Bytes += n
		return nil
	}
	return errors.New("the data of the app holds an entry of a kind it cannot hold")
}

// MarkBrokeOff ends the entries of an app whose stream broke off (after
// Check returned ErrBrokeOff): its owners file is reported as left out,
// so nobody takes the data for complete.
func MarkBrokeOff(tw *tar.Writer, app string) error {
	h := empty(OwnersName(app))
	h.PAXRecords = map[string]string{PAXSkipped: SkipBrokeOff}
	return tw.WriteHeader(h)
}

type zeros struct{}

func (zeros) Read(b []byte) (int, error) {
	clear(b)
	return len(b), nil
}

// cmpPath is internal/backup/repo's order of paths, the order Pack writes
// entries in: segment by segment, a folder right before what is in it
// ("a", "a/b", "a.b"); bytes compared with '/' lowest.
func cmpPath(a, b string) int {
	for i := 0; i < min(len(a), len(b)); i++ {
		if a[i] == b[i] {
			continue
		}
		if a[i] == '/' {
			return -1
		}
		if b[i] == '/' {
			return 1
		}
		return cmp.Compare(a[i], b[i])
	}
	return cmp.Compare(len(a), len(b))
}

// cleanReason keeps a report short and plain.
func cleanReason(s string) string {
	switch s {
	case SkipSpecial, SkipChanged, SkipUnread, SkipGone, SkipLong, SkipSparse, SkipHardLink, SkipBudget, SkipCrowded, SkipBrokeOff:
		return s
	}
	return SkipUnread
}

var incompleteRe = regexp.MustCompile(`^[a-z0-9 ,;:]{0,200}$`)

func cleanIncomplete(s string) string {
	if s == "" || !incompleteRe.MatchString(s) {
		return "some entries were left out"
	}
	return s
}

// writeSkipped reports an entry below files/ that was left out.
func writeSkipped(tw *tar.Writer, app, rel, reason string) error {
	h := empty(FileName(app, rel))
	h.PAXRecords = map[string]string{PAXSkipped: reason}
	return tw.WriteHeader(h)
}

// PackOptions are the budgets of Pack: what goes beyond them is left out
// and reported, never an error.
type PackOptions struct {
	// Key is written into the stream ("" for none).
	Key string
	// MaxBytes bounds the content of the files (0: no bound); MaxEntries
	// the entries (0: MaxEntries).
	MaxBytes   int64
	MaxEntries int
}

// Empty writes the stream of an app that has no data yet.
func Empty(w io.Writer, app, key string) error {
	if !apps.ValidApp(app) || !apps.ValidDataKey(key) {
		return errors.New("not an app name")
	}
	tw := tar.NewWriter(w)
	hdrs := []*tar.Header{
		{Name: Top(app) + "/", Typeflag: tar.TypeDir, Mode: 0o700, Format: tar.FormatPAX},
		{Name: FileName(app, ""), Typeflag: tar.TypeDir, Mode: 0o777, Format: tar.FormatPAX},
		empty(formatName(app)),
	}
	if key != "" {
		hdrs = append(hdrs, empty(keyName(app, key)))
	}
	hdrs = append(hdrs, empty(OwnersName(app)))
	for _, h := range hdrs {
		if err := tw.WriteHeader(h); err != nil {
			return err
		}
	}
	return tw.Close()
}

// PackBudget is the budget Pack gets for data limited to limit bytes:
// room for files that grow while they are copied, and for the entries.
func PackBudget(limit int64, key string) PackOptions {
	return PackOptions{Key: key, MaxBytes: limit + limit/4 + 64<<20, MaxEntries: int(min(apps.DataFilesLimit(limit)*2, MaxEntries))}
}
