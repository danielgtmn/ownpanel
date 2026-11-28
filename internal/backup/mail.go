package backup

import (
	"archive/tar"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/store"
)

// MailSource writes the mail service's data as an uncompressed tar stream
// with every entry under MailDir (see WriteMail).
type MailSource func(w io.Writer) error

// The mail data belongs to the mail service's user, and the mail service
// faces the Internet: if it were taken over, everything in its directory
// would be under an attacker's control. The backup runs as root, so root
// never reads that directory itself. ownpaneld runs WriteMail as the
// directory's owner (a child process, see cmd/ownpaneld) and only takes the
// tar stream, keeping nothing but plain files and folders below MailDir.
//
// Limits on what the stream may contain, so a hostile stream cannot fill the
// disk with names or headers alone.
const (
	maxMailEntries = 10_000_000
	maxMailName    = 512
)

// WriteMail writes the mail data in dir to w as a tar stream in tree order:
// every file except the live index and the scratch folders, a consistent
// copy of the index, and the restore marker. The index is copied before
// anything else is read, so every message it lists has its file in the
// archive; files of messages that arrive meanwhile are indexed again on
// restore. Links and other special files are left out, and they, files
// that cannot be read and files that disappear meanwhile (an expunged
// message) are reported in the stream (repo.PAXSkipped). Every file
// carries its change time and inode (repo.IdentityRecords) for the backup
// cache. Call it as the owner of dir.
func WriteMail(w io.Writer, dir string) error {
	return WriteMailExcept(w, dir, nil)
}

// MailboxDirs are the folders of the mail data with a folder per mailbox,
// named by its storage id: its messages, and its calendars and contacts.
var MailboxDirs = []string{"messages", "dav"}

// WriteMailExcept is WriteMail without the messages, calendars and
// contacts of the mailboxes whose storage ids are in except (the
// mailboxes left out of backups). They are left out silently, not
// reported; their rows in the index stay, and a restore drops them, as it
// does for any message whose file is missing.
func WriteMailExcept(w io.Writer, dir string, except []string) error {
	fi, err := os.Lstat(dir)
	if err != nil {
		return err
	}
	if !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", dir)
	}
	tmp, err := os.MkdirTemp("", "ownpanel-mail-backup-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	indexCopy := ""
	if _, err := os.Lstat(filepath.Join(dir, mailDB)); err == nil {
		indexCopy = filepath.Join(tmp, mailDB)
		if err := store.VacuumInto(filepath.Join(dir, mailDB), indexCopy); err != nil {
			return fmt.Errorf("copy mail index: %w", err)
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	top, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	// The top level, in tree order with the index copy and the marker
	// among the rest.
	var names []string
	for _, d := range top {
		n := d.Name()
		switch {
		case n == mailDB || strings.HasPrefix(n, mailDB+"-") || n == RestoredMarker:
		case strings.HasPrefix(n, mailDB+".pre-ablage-"):
			// The copy the service kept of an index before its conversion
			// (internal/mail/storage): the archive has the index itself.
		case n == "tmp" || n == "trash":
		default:
			names = append(names, n)
		}
	}
	if indexCopy != "" {
		names = append(names, mailDB)
	}
	names = append(names, RestoredMarker)
	slices.Sort(names)

	tw := tar.NewWriter(w)
	if err := writeDir(tw, MailDir, fi); err != nil {
		return err
	}
	for _, n := range names {
		var err error
		switch {
		case n == mailDB && indexCopy != "":
			err = writeFile(tw, indexCopy, MailDir+"/"+mailDB)
		case n == RestoredMarker:
			// Unpacked, the marker makes the mail service give every folder
			// a new UIDVALIDITY, so mail programs drop what they cached from
			// newer mail.
			err = tw.WriteHeader(&tar.Header{Name: MailDir + "/" + RestoredMarker, Mode: 0o600, Typeflag: tar.TypeReg, ModTime: time.Now()})
		default:
			err = writeMailTree(tw, dir, filepath.Join(dir, n), except)
		}
		if err != nil {
			return err
		}
	}
	return tw.Close()
}

// writeMailTree writes root, a file or folder in the mail directory dir,
// and everything below it, except the folders of the mailboxes in except.
func writeMailTree(tw *tar.Writer, dir, root string, except []string) error {
	return filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		rel, rerr := filepath.Rel(dir, p)
		if rerr != nil {
			return rerr
		}
		if len(except) > 0 {
			top, id, ok := strings.Cut(filepath.ToSlash(rel), "/")
			if ok && !strings.Contains(id, "/") && slices.Contains(MailboxDirs, top) && slices.Contains(except, id) {
				if d != nil && d.IsDir() {
					return fs.SkipDir
				}
				return nil
			}
		}
		name := MailDir + "/" + filepath.ToSlash(rel)
		if err != nil {
			// A message expunged while we walk is simply not in the
			// backup; it is reported like a folder that cannot be read.
			return writeSkipped(tw, name, skipReason(err))
		}
		info, err := d.Info()
		if err != nil {
			return writeSkipped(tw, name, skipReason(err))
		}
		switch {
		case info.IsDir():
			return writeDir(tw, name, info)
		case info.Mode().IsRegular():
			return writeFile(tw, p, name)
		}
		return writeSkipped(tw, name, skipSpecial) // links, sockets and the like
	})
}

func writeDir(tw *tar.Writer, name string, fi fs.FileInfo) error {
	return tw.WriteHeader(&tar.Header{Name: name + "/", Typeflag: tar.TypeDir, Mode: int64(fi.Mode().Perm()), ModTime: fi.ModTime()})
}

// writeFile copies one regular file (see writeRegular).
func writeFile(tw *tar.Writer, p, name string) error {
	return writeRegular(tw, p, name, true, func(fi fs.FileInfo) (*tar.Header, error) {
		return &tar.Header{
			Name: name, Typeflag: tar.TypeReg, Mode: int64(fi.Mode().Perm()), Size: fi.Size(), ModTime: fi.ModTime(),
			PAXRecords: repo.IdentityRecords(fi), Format: tar.FormatPAX,
		}, nil
	})
}

// embedMail runs mail and copies its stream into tw, keeping only plain
// files and folders whose names lie below MailDir. Owners are not kept:
// the restore sets them.
func embedMail(tw *tar.Writer, mail MailSource) error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	go func() {
		err := mail(pw)
		pw.CloseWithError(err)
		done <- err
	}()
	err := copyMail(tw, pr)
	if err != nil {
		pr.CloseWithError(err)
	}
	if merr := <-done; err == nil && merr != nil {
		err = merr
	}
	return err
}

func copyMail(tw *tar.Writer, r io.Reader) error {
	tr := tar.NewReader(r)
	// lastFile is the name of the file copied last: a report right after
	// it withdraws it, and the archive already holds what was copied.
	lastFile := ""
	for n := 0; ; n++ {
		hdr, err := tr.Next()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		if n >= maxMailEntries {
			return errors.New("too many entries")
		}
		if reason, ok := hdr.PAXRecords[repo.PAXSkipped]; ok {
			// A report of something WriteMail left out, not an entry. The
			// archive is strict: only files that disappeared or are not
			// regular files may be missing; anything else (a file that could
			// not be read, or one withdrawn after it was copied) fails it.
			if hdr.Name == lastFile {
				return fmt.Errorf("%q changed while it was copied", hdr.Name)
			}
			if reason != skipVanished && reason != skipSpecial {
				return fmt.Errorf("%q: %s", hdr.Name, reason)
			}
			lastFile = ""
			continue
		}
		lastFile = ""
		name, ok := mailName(hdr.Name)
		if !ok {
			return fmt.Errorf("unexpected entry %q", hdr.Name)
		}
		out := &tar.Header{Name: name, Mode: hdr.Mode & 0o777, ModTime: hdr.ModTime}
		switch hdr.Typeflag {
		case tar.TypeDir:
			out.Typeflag = tar.TypeDir
			out.Name += "/"
			if err := tw.WriteHeader(out); err != nil {
				return err
			}
		case tar.TypeReg:
			out.Typeflag, out.Size = tar.TypeReg, hdr.Size
			if err := tw.WriteHeader(out); err != nil {
				return err
			}
			if _, err := io.Copy(tw, tr); err != nil {
				return err
			}
			lastFile = hdr.Name
		default:
			return fmt.Errorf("unexpected entry type of %q", hdr.Name)
		}
	}
}

// mailName returns the clean form of an entry name if it is MailDir or lies
// below it.
func mailName(name string) (string, bool) {
	if len(name) > maxMailName || strings.ContainsRune(name, 0) || strings.Contains(name, "\\") {
		return "", false
	}
	clean := path.Clean(strings.TrimSuffix(name, "/"))
	if clean != MailDir && !strings.HasPrefix(clean, MailDir+"/") {
		return "", false
	}
	for _, part := range strings.Split(clean, "/") {
		if part == ".." || part == "." || part == "" {
			return "", false
		}
	}
	return clean, true
}
