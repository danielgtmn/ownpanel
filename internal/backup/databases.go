package backup

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// Databases in backups (#241). A database is backed up as its engine's
// dump (apps.Client.Dump), never as a copy of the files of a running
// server. The part DatabasesDir holds, in tree order:
//
//	databases/
//	databases/<name>/
//	databases/<name>/dump/
//	databases/<name>/dump/00000000     the dump in pieces of at most
//	databases/<name>/dump/00000001     DumpPieceBytes, in order
//	…
//	databases/<name>/engine-<engine>   empty: the engine the dump is of
//	databases/<name>/format-1          empty: this layout
//	databases/<name>/key-<key>         empty: the key of the database's data
//	                                   (whose database it is)
//	databases/<name>/size-<bytes>      empty, last: the dump ended without
//	                                   an error and has that many bytes
//
// A database whose dump failed before its first byte is left out; one whose
// dump broke off has no size entry and is never restored. The layout is
// stored data: it is frozen once released.

// DatabasesDir is the part of a backup that holds the dumps of databases.
const DatabasesDir = "databases"

// DumpPieceBytes is the most one piece of a dump holds (a tar entry needs
// its size before its content; the dump's is not known until it ends).
const DumpPieceBytes = 8 << 20

// DatabaseFormat is the version of the layout (the format-N entry).
const DatabaseFormat = 1

// DatabaseInfo is a database to back up.
type DatabaseInfo struct {
	Name   string
	Engine string
	// Key is the key of its data (apps.Data.Key): whose database it is.
	Key string
}

// DatabaseSource is where the dumps come from: the app service.
type DatabaseSource struct {
	List func(ctx context.Context) ([]DatabaseInfo, error)
	Dump func(ctx context.Context, name string) (io.ReadCloser, error)
}

// DatabaseStats is what WriteDatabases wrote.
type DatabaseStats struct {
	Databases int
	Bytes     int64
	// Left are the databases left out by choice, Failed those whose dump
	// failed (FailedErr says why for the first).
	Left, Failed []string
	FailedErr    error
}

var (
	engineRe = regexp.MustCompile(`^[a-z][a-z0-9]{0,31}$`)
	pieceRe  = regexp.MustCompile(`^[0-9]{8}$`)
)

// WriteDatabases writes the dump of every database (but those in except)
// to tw under DatabasesDir. No database can make the backup fail; only
// errors of tw end it.
func WriteDatabases(ctx context.Context, tw *tar.Writer, src DatabaseSource, except []string) (DatabaseStats, error) {
	var st DatabaseStats
	list, err := src.List(ctx)
	if err != nil {
		return st, fmt.Errorf("listing the databases: %w", err)
	}
	slices.SortFunc(list, func(a, b DatabaseInfo) int { return strings.Compare(a.Name, b.Name) })
	list = slices.CompactFunc(list, func(a, b DatabaseInfo) bool { return a.Name == b.Name })
	now := time.Now()
	if err := tw.WriteHeader(dirHeader(DatabasesDir+"/", now)); err != nil {
		return st, err
	}
	for _, d := range list {
		if !apps.ValidApp(d.Name) || !engineRe.MatchString(d.Engine) || !apps.ValidDataKey(d.Key) {
			continue
		}
		if slices.Contains(except, d.Name) {
			st.Left = append(st.Left, d.Name)
			continue
		}
		n, err := writeDump(ctx, tw, src, d, now)
		var twErr *tarError
		if errors.As(err, &twErr) {
			return st, twErr.err
		}
		if err != nil {
			st.Failed = append(st.Failed, d.Name)
			if st.FailedErr == nil {
				st.FailedErr = fmt.Errorf("%s: %w", d.Name, err)
			}
			continue
		}
		st.Databases++
		st.Bytes += n
	}
	return st, nil
}

// tarError: writing to the backup itself failed.
type tarError struct{ err error }

func (e *tarError) Error() string { return e.err.Error() }

func dirHeader(name string, t time.Time) *tar.Header {
	return &tar.Header{Name: name, Typeflag: tar.TypeDir, Mode: 0o700, ModTime: t, Format: tar.FormatPAX}
}

func emptyHeader(name string, t time.Time) *tar.Header {
	return &tar.Header{Name: name, Typeflag: tar.TypeReg, Mode: 0o600, ModTime: t, Format: tar.FormatPAX}
}

// writeDump writes one database's entries. Errors of tw are tarErrors.
func writeDump(ctx context.Context, tw *tar.Writer, src DatabaseSource, d DatabaseInfo, now time.Time) (int64, error) {
	rc, err := src.Dump(ctx, d.Name)
	if err != nil {
		return 0, err
	}
	defer rc.Close()
	buf := make([]byte, DumpPieceBytes)
	top := DatabasesDir + "/" + d.Name + "/"
	var total int64
	started := false
	put := func(h *tar.Header, data []byte) error {
		if err := tw.WriteHeader(h); err != nil {
			return &tarError{err}
		}
		if len(data) > 0 {
			if _, err := tw.Write(data); err != nil {
				return &tarError{err}
			}
		}
		return nil
	}
	start := func() error {
		if started {
			return nil
		}
		started = true
		if err := put(dirHeader(top, now), nil); err != nil {
			return err
		}
		return put(dirHeader(top+"dump/", now), nil)
	}
	var readErr error
	for i := 0; ; i++ {
		n, err := fillPiece(rc, buf)
		if n > 0 {
			if err := start(); err != nil {
				return total, err
			}
			h := emptyHeader(fmt.Sprintf("%sdump/%08d", top, i), now)
			h.Size = int64(n)
			if err := put(h, buf[:n]); err != nil {
				return total, err
			}
			total += int64(n)
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			readErr = err
			break
		}
	}
	if readErr != nil && !started {
		// Nothing of it was written: it is left out.
		return 0, readErr
	}
	if err := start(); err != nil {
		return total, err
	}
	for _, name := range []string{"engine-" + d.Engine, "format-" + strconv.Itoa(DatabaseFormat), "key-" + d.Key} {
		if err := put(emptyHeader(top+name, now), nil); err != nil {
			return total, err
		}
	}
	if readErr != nil {
		// Without its size entry it is never taken for complete.
		return total, readErr
	}
	if err := put(emptyHeader(top+"size-"+strconv.FormatInt(total, 10), now), nil); err != nil {
		return total, err
	}
	return total, nil
}

// fillPiece reads r until buf is full (nil error) or r fails. Only io.EOF
// of r itself ends a dump: io.ReadFull would turn an early io.EOF into
// io.ErrUnexpectedEOF and pass r's own io.ErrUnexpectedEOF on unchanged,
// and the latter is what the HTTP client answers when the app service cuts
// a dump that broke off. A broken-off dump must never look complete.
func fillPiece(r io.Reader, buf []byte) (int, error) {
	n, empty := 0, 0
	for n < len(buf) {
		m, err := r.Read(buf[n:])
		n += m
		if err != nil {
			return n, err
		}
		if m > 0 {
			empty = 0
		} else if empty++; empty >= 100 {
			return n, io.ErrNoProgress
		}
	}
	return n, nil
}

// DatabaseDump describes the dump of one database in a backup, as its
// entries say.
type DatabaseDump struct {
	Engine string
	Key    string
	// Bytes is the size its size entry names; Complete that the entry is
	// there, the format is known and the pieces add up to it.
	Bytes    int64
	Complete bool
	pieces   int64
	pieceSum int64
	format   bool
}

// DatabaseScanner reads the entries of the part DatabasesDir for one
// database (in any order) and says what dump they hold.
type DatabaseScanner struct {
	Name string
	Dump DatabaseDump
	Seen bool
}

// Entry takes one path (relative to the backup) and the size of the entry.
func (s *DatabaseScanner) Entry(path string, size int64, regular bool) {
	top := DatabasesDir + "/" + s.Name
	if path == top {
		s.Seen = true
		return
	}
	rest, ok := strings.CutPrefix(path, top+"/")
	if !ok || !regular {
		return
	}
	switch {
	case strings.HasPrefix(rest, "dump/") && pieceRe.MatchString(rest[5:]):
		s.Dump.pieces++
		s.Dump.pieceSum += size
	case strings.HasPrefix(rest, "engine-") && engineRe.MatchString(rest[7:]):
		s.Dump.Engine = rest[7:]
	case rest == "format-"+strconv.Itoa(DatabaseFormat):
		s.Dump.format = true
	case strings.HasPrefix(rest, "key-") && apps.ValidDataKey(rest[4:]):
		s.Dump.Key = rest[4:]
	case strings.HasPrefix(rest, "size-"):
		if n, err := strconv.ParseInt(rest[5:], 10, 64); err == nil && n >= 0 {
			s.Dump.Bytes = n
			s.Dump.Complete = true
		}
	}
}

// Result is the dump found; Complete only when everything adds up.
func (s *DatabaseScanner) Result() DatabaseDump {
	d := s.Dump
	d.Complete = d.Complete && d.format && d.Engine != "" && d.Key != "" && d.pieceSum == d.Bytes
	return d
}

// ReadDump reads the dump of the database name from tr (a tar stream of
// the part's entries, as a restore of the database's folder writes them)
// to w. It fails unless the dump is complete: its pieces are in order,
// the size entry is there and matches. Untrusted: nothing but regular
// pieces is read, and never more than the size names.
func ReadDump(tr *tar.Reader, name string, w io.Writer) (DatabaseDump, error) {
	top := DatabasesDir + "/" + name + "/"
	var sc DatabaseScanner
	sc.Name = name
	next := 0
	var written int64
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return sc.Result(), fmt.Errorf("the backup is not readable: %w", err)
		}
		p := strings.TrimSuffix(hdr.Name, "/")
		sc.Entry(p, hdr.Size, hdr.Typeflag == tar.TypeReg)
		rest, ok := strings.CutPrefix(p, top+"dump/")
		if !ok || hdr.Typeflag != tar.TypeReg || !pieceRe.MatchString(rest) {
			continue
		}
		if rest != fmt.Sprintf("%08d", next) {
			return sc.Result(), errors.New("the pieces of the dump are not in order")
		}
		if hdr.Size > DumpPieceBytes {
			return sc.Result(), errors.New("a piece of the dump is too large")
		}
		next++
		n, err := io.Copy(w, io.LimitReader(tr, hdr.Size))
		written += n
		if err != nil {
			return sc.Result(), err
		}
	}
	d := sc.Result()
	if !sc.Seen && sc.Dump.pieces == 0 {
		return d, ErrNoDump
	}
	if !d.Complete || written != d.Bytes {
		return d, errors.New("the dump in the backup is not complete")
	}
	return d, nil
}

// ErrNoDump: the backup holds no dump of the database.
var ErrNoDump = errors.New("the backup holds no dump of this database")
