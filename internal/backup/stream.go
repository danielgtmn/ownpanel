package backup

import (
	"archive/tar"
	"errors"
	"io"
	"io/fs"
	"os"
	"syscall"

	"github.com/danielgtmn/ownpanel/internal/backup/repo"
)

// Why the producers of the offsite backup's streams (WriteTree, WriteAppData)
// left an entry out (repo.PAXSkipped). They are shown to the admin.
const (
	skipVanished = "it disappeared while the backup ran"
	skipChanged  = "it changed while it was read"
	skipUnread   = "it could not be read"
	skipSpecial  = "special file"
)

// writeSkipped tells the backup that name was left out and why. Right after
// the file of the same name, it withdraws that file.
func writeSkipped(tw *tar.Writer, name, reason string) error {
	return tw.WriteHeader(&tar.Header{
		Name: name, Typeflag: tar.TypeReg, Mode: 0o600, Format: tar.FormatPAX,
		PAXRecords: map[string]string{repo.PAXSkipped: reason},
	})
}

// skipReason says why a file could not be opened or read.
func skipReason(err error) string {
	if errors.Is(err, fs.ErrNotExist) {
		return skipVanished
	}
	return skipUnread
}

// writeRegular copies one regular file. It is opened without following a
// link and checked again after opening, so a file swapped for something
// else meanwhile is not read, and at most the size it had then is copied.
// header makes the tar header from what the open file says.
//
// With stream (the offsite backup), a file that cannot be read, has
// disappeared or turned into something else is reported with
// writeSkipped, and a file that turned out shorter than its header said
// (it shrank, or a read failed) is padded to that size and then withdrawn.
// Without (the archive), those are errors, except a file swapped for a
// link or a special file, which is left out.
func writeRegular(tw *tar.Writer, p, name string, stream bool, header func(fs.FileInfo) (*tar.Header, error)) error {
	f, err := os.OpenFile(p, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		switch {
		case errors.Is(err, syscall.ELOOP):
			if stream {
				return writeSkipped(tw, name, skipChanged)
			}
			return nil
		case stream:
			return writeSkipped(tw, name, skipReason(err))
		}
		return err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		if stream {
			return writeSkipped(tw, name, skipUnread)
		}
		return err
	}
	if !fi.Mode().IsRegular() {
		if stream {
			return writeSkipped(tw, name, skipChanged)
		}
		return nil
	}
	hdr, err := header(fi)
	if err != nil {
		return err
	}
	if err := tw.WriteHeader(hdr); err != nil {
		return err
	}
	src := &readErr{r: io.LimitReader(f, hdr.Size)}
	n, err := io.Copy(tw, src)
	if err != nil && src.err == nil {
		return err // writing failed: the stream is broken
	}
	if n == hdr.Size {
		return nil
	}
	if !stream {
		if src.err != nil {
			return src.err
		}
		return io.ErrUnexpectedEOF
	}
	// The header promised hdr.Size bytes: write them, then take the file
	// back.
	if _, err := io.CopyN(tw, zeros{}, hdr.Size-n); err != nil {
		return err
	}
	reason := skipChanged
	if src.err != nil {
		reason = skipUnread
	}
	return writeSkipped(tw, name, reason)
}

// readErr remembers the error of the reader, to tell it from one of the
// writer in io.Copy.
type readErr struct {
	r   io.Reader
	err error
}

func (r *readErr) Read(p []byte) (int, error) {
	n, err := r.r.Read(p)
	if err != nil && err != io.EOF {
		r.err = err
	}
	return n, err
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
