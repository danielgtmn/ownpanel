package repo

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"path"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// Part is one part of a backup, such as the database, the sites or the mail
// data. Its Name is the top folder (or the single file) it has in a
// snapshot, as in the archive of `ownpaneld backup`: "ownpanel.db",
// "secret.key", "sites", "caddy", "mail-tls", "mail". Exactly one of Tar and
// File is set.
//
// The streams come from children that run as the owner of the data (see
// cmd/ownpaneld) and are checked like untrusted input: only plain files,
// folders and links whose clean names lie at or below Name are accepted,
// and nothing below a file or a link.
type Part struct {
	Name string
	// Tar writes an uncompressed tar stream (backup.WriteMail,
	// backup.WriteTree). Regular files that carry the PAX records
	// PAXChangeTime and PAXInode may be taken from the local cache.
	Tar func(w io.Writer) error
	// File writes the content of the single file Name (backup.WriteDB).
	// It is stored with mode 0600 and the time of the backup.
	File func(w io.Writer) error
}

// BackupOptions are optional settings of a backup.
type BackupOptions struct {
	// Progress, if set, is called after every file.
	Progress func(BackupProgress)
}

// BackupProgress tells how far a backup is.
type BackupProgress struct {
	Part, Path string
	// Files and Bytes counted so far; NewObjects and NewBytes are the
	// chunks (and their plain size) that were not on the target yet;
	// Uploaded is what was sent so far (sealed, maybe compressed).
	Files, Bytes, NewObjects, NewBytes, Uploaded int64
}

// BackupSummary describes a finished backup.
type BackupSummary struct {
	SnapshotID string
	Time       time.Time
	Files      int64
	Dirs       int64
	Links      int64
	Bytes      int64
	// NewObjects and NewBytes: chunks of file content that were not on the
	// target yet and their plain size. Uploaded is what was sent, pages of
	// entries and the manifest included.
	NewObjects int64
	NewBytes   int64
	Uploaded   int64
	// CachedFiles were found unchanged in the local cache and not hashed.
	CachedFiles int64
	Duration    time.Duration
}

// ErrObjectsRemoved means objects a backup needed were removed from the
// target while it ran (by a clean-up that took the target over). No
// snapshot was written; the next backup uploads them again.
var ErrObjectsRemoved = errors.New("backup: data this backup needs was removed from the target while it ran; nothing was saved, run the backup again")

const (
	maxTarTrailer = 1 << 20
	lockOpBackup  = "backup"
)

// Flags of the objects a backup knows of.
const (
	objUsed    = 1 << iota // the new snapshot refers to it
	objPresent             // seen in the last listing
)

type backupRun struct {
	r      *Repo
	opts   BackupOptions
	start  time.Time
	cache  map[string]cacheEntry
	known  map[objKey]uint8 // objects on the target or uploaded by this run
	cancel context.CancelCauseFunc

	entries  []entry // of the current part
	parts    []partList
	newCache map[string]cacheEntry
	sum      BackupSummary
	uploaded atomic.Int64

	jobs     chan uploadJob
	wg       sync.WaitGroup
	buf      []byte
	boundary hash.Hash
}

type uploadJob struct {
	id   string
	data []byte
}

// Backup stores the parts as a new snapshot: every file is cut into chunks,
// chunks that are not on the target yet are uploaded, each part's entries
// are stored as pages, and the manifest is written last, after checking
// that every object it uses is on the target. A backup that fails leaves
// no snapshot.
//
// It holds the entries of one part in memory at a time (about 200 bytes
// each) and the ids of the objects on the target (about 40 bytes each).
func (r *Repo) Backup(ctx context.Context, parts []Part, opts BackupOptions) (BackupSummary, error) {
	if len(parts) == 0 || len(parts) > maxParts {
		return BackupSummary{}, errors.New("backup: no parts given")
	}
	names := make([]string, 0, len(parts))
	for _, p := range parts {
		if !validPartName(p.Name) || slices.Contains(names, p.Name) || (p.Tar == nil) == (p.File == nil) {
			return BackupSummary{}, fmt.Errorf("backup: bad part %q", p.Name)
		}
		names = append(names, p.Name)
	}
	start := r.now()
	ctx, lk, err := r.lock(ctx, lockOpBackup)
	if err != nil {
		return BackupSummary{}, err
	}
	defer lk.unlock()

	objs, err := r.listObjects(ctx)
	if err != nil {
		return BackupSummary{}, err
	}
	known := make(map[objKey]uint8, len(objs))
	for k := range objs {
		known[k] = 0
	}
	objs = nil

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	b := &backupRun{
		r: r, opts: opts, start: start, cache: r.loadCache(), known: known, cancel: cancel,
		newCache: make(map[string]cacheEntry),
		jobs:     make(chan uploadJob, r.opts.Concurrency),
		buf:      make([]byte, r.chunkSize),
		boundary: hmac.New(sha256.New, r.pageKey),
	}
	for range r.opts.Concurrency {
		b.wg.Add(1)
		go b.uploader(ctx)
	}
	for _, p := range parts {
		if err = b.part(ctx, p); err != nil {
			break
		}
	}
	close(b.jobs)
	b.wg.Wait()
	if err == nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		return BackupSummary{}, err
	}

	id := start.UTC().Format(snapshotTimeStyle) + "-" + randomHex(8)
	m := &manifest{
		Version:   formatVersion,
		ID:        id,
		Time:      start.UTC().Format(time.RFC3339Nano),
		Host:      r.host,
		ChunkSize: r.chunkSize,
		Parts:     b.parts,
	}
	if err := m.validate(); err != nil {
		return BackupSummary{}, fmt.Errorf("backup: %v", err)
	}
	sealed, err := r.sealManifest(m)
	if err != nil {
		return BackupSummary{}, err
	}
	if err := b.verifyObjects(ctx); err != nil {
		return BackupSummary{}, err
	}
	if err := lk.check(ctx); err != nil {
		return BackupSummary{}, err
	}
	if err := r.store.PutNew(ctx, snapshotName(id), bytes.NewReader(sealed), int64(len(sealed)), nil); err != nil {
		return BackupSummary{}, fmt.Errorf("backup: write snapshot: %w", err)
	}
	// The snapshot is safe; a cache that cannot be written only costs time
	// next run.
	_ = r.saveCache(b.newCache)

	b.sum.SnapshotID = id
	b.sum.Time = start
	b.sum.Uploaded = b.uploaded.Load() + int64(len(sealed))
	b.sum.Duration = r.now().Sub(start)
	return b.sum, nil
}

// verifyObjects lists the objects once more and makes sure every object the
// snapshot uses is there. Another writer that took the lock over (it
// thought this run dead) may have deleted objects this run took as present
// or had just uploaded; a snapshot written now would miss them.
func (b *backupRun) verifyObjects(ctx context.Context) error {
	objs, err := b.r.listObjects(ctx)
	if err != nil {
		return err
	}
	for k := range objs {
		if f, ok := b.known[k]; ok {
			b.known[k] = f | objPresent
		}
	}
	for _, f := range b.known {
		if f&objUsed != 0 && f&objPresent == 0 {
			return ErrObjectsRemoved
		}
	}
	return nil
}

func (b *backupRun) uploader(ctx context.Context) {
	defer b.wg.Done()
	for job := range b.jobs {
		if ctx.Err() != nil {
			continue // drain
		}
		n, err := b.r.putObject(ctx, job.id, job.data)
		if err != nil {
			b.cancel(err)
			continue
		}
		b.uploaded.Add(n)
	}
}

// use marks an object as needed by the snapshot and queues it for upload
// unless it is on the target. It reports whether it was new; data is
// copied.
func (b *backupRun) use(ctx context.Context, id string, data []byte) (bool, error) {
	k := keyOf(id)
	if f, ok := b.known[k]; ok {
		b.known[k] = f | objUsed
		return false, nil
	}
	b.known[k] = objUsed
	select {
	case b.jobs <- uploadJob{id: id, data: bytes.Clone(data)}:
		return true, nil
	case <-ctx.Done():
		return false, context.Cause(ctx)
	}
}

// part reads one part's stream, then stores its entries as pages. The
// writer runs in its own goroutine; when reading fails, the pipe is closed
// so the writer stops too.
func (b *backupRun) part(ctx context.Context, p Part) error {
	pr, pw := io.Pipe()
	done := make(chan error, 1)
	write := p.Tar
	if write == nil {
		write = p.File
	}
	go func() {
		err := write(pw)
		pw.CloseWithError(err)
		done <- err
	}()
	var err error
	if p.Tar != nil {
		err = b.readTar(ctx, p.Name, pr)
	} else {
		err = b.readFile(ctx, p.Name, pr)
	}
	if err != nil {
		pr.CloseWithError(err)
	}
	if werr := <-done; err == nil && werr != nil {
		err = werr
	}
	if err == nil {
		err = b.paginate(ctx, p.Name)
	}
	b.entries = nil
	if err != nil {
		return fmt.Errorf("backup: %s: %w", p.Name, err)
	}
	return nil
}

func (b *backupRun) readFile(ctx context.Context, name string, r io.Reader) error {
	e := entry{Path: name, Type: typeFile, Mode: 0o600, MTime: b.start.UnixNano()}
	if err := b.addEntry(e); err != nil {
		return err
	}
	return b.storeContent(ctx, name, &b.entries[len(b.entries)-1], r, -1, nil)
}

func (b *backupRun) readTar(ctx context.Context, part string, r io.Reader) error {
	tr := tar.NewReader(r)
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name, ok := cleanEntryName(hdr.Name)
		if !ok || !inPart(part, name) {
			return fmt.Errorf("unexpected entry %q", hdr.Name)
		}
		e := entry{Path: name, Mode: uint32(hdr.Mode) & 0o777, MTime: hdr.ModTime.UnixNano()}
		switch hdr.Typeflag {
		case tar.TypeDir:
			e.Type = typeDir
		case tar.TypeSymlink:
			if hdr.Linkname == "" || len(hdr.Linkname) > maxLinkLen || !printable(hdr.Linkname) {
				return fmt.Errorf("bad link %q", hdr.Name)
			}
			e.Type, e.Link = typeLink, hdr.Linkname
		case tar.TypeReg:
			e.Type = typeFile
		default:
			return fmt.Errorf("unexpected entry type of %q", hdr.Name)
		}
		if err := b.addEntry(e); err != nil {
			return err
		}
		if e.Type == typeFile {
			var id *fileID
			if ctime, ino, ok := fileIdentity(hdr.PAXRecords); ok {
				id = &fileID{ctime: ctime, ino: ino}
			}
			if err := b.storeContent(ctx, part, &b.entries[len(b.entries)-1], tr, hdr.Size, id); err != nil {
				return err
			}
		}
	}
	// Writers pad the stream after the end marker; read that, but not
	// without end.
	n, err := io.Copy(io.Discard, io.LimitReader(r, maxTarTrailer+1))
	if err != nil {
		return err
	}
	if n > maxTarTrailer {
		return errors.New("unexpected data after the end of the stream")
	}
	return nil
}

func (b *backupRun) addEntry(e entry) error {
	if len(b.entries) >= maxEntries {
		return errors.New("too many entries")
	}
	b.entries = append(b.entries, e)
	return nil
}

// fileID is what the producer of a stream told about a file besides its
// size and time (PAXChangeTime, PAXInode).
type fileID struct {
	ctime int64
	ino   uint64
}

// storeContent cuts the content of a file into chunks and queues the new
// ones for upload. size is the announced size (-1: unknown); with id the
// local cache may be used.
func (b *backupRun) storeContent(ctx context.Context, part string, e *entry, r io.Reader, size int64, id *fileID) error {
	if id != nil && size > 0 {
		if chunks, ok := b.r.cacheLookup(b.cache, b.known, e.Path, size, e.MTime, *id); ok {
			n, err := io.Copy(io.Discard, r)
			if err != nil {
				return err
			}
			if n != size {
				return fmt.Errorf("%q is shorter than announced", e.Path)
			}
			for _, c := range chunks {
				b.known[keyOf(c)] |= objUsed
			}
			e.Size, e.Chunks = size, slices.Clone(chunks)
			b.sum.CachedFiles++
			b.fileDone(part, e, id)
			return nil
		}
	}
	var total int64
	for {
		n, err := io.ReadFull(r, b.buf)
		if n > 0 {
			chunk := b.buf[:n]
			cid := b.r.objectID(chunk)
			e.Chunks = append(e.Chunks, cid)
			total += int64(n)
			isNew, uerr := b.use(ctx, cid, chunk)
			if uerr != nil {
				return uerr
			}
			if isNew {
				b.sum.NewObjects++
				b.sum.NewBytes += int64(n)
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return err
		}
	}
	if size >= 0 && total != size {
		return fmt.Errorf("%q is shorter than announced", e.Path)
	}
	e.Size = total
	b.fileDone(part, e, id)
	return nil
}

func (b *backupRun) fileDone(part string, e *entry, id *fileID) {
	b.sum.Files++
	b.sum.Bytes += e.Size
	racy := b.start.Add(-cacheRacy)
	if id != nil && e.Size > 0 && time.Unix(0, e.MTime).Before(racy) && time.Unix(0, id.ctime).Before(racy) {
		b.newCache[e.Path] = cacheEntry{Size: e.Size, MTime: e.MTime, CTime: id.ctime, Ino: id.ino, Chunks: e.Chunks}
	}
	if b.opts.Progress != nil {
		b.opts.Progress(BackupProgress{
			Part: part, Path: e.Path,
			Files: b.sum.Files, Bytes: b.sum.Bytes,
			NewObjects: b.sum.NewObjects, NewBytes: b.sum.NewBytes,
			Uploaded: b.uploaded.Load(),
		})
	}
}

// paginate sorts the part's entries into tree order, checks them as a
// restore will, and stores them as pages. A page ends after an entry whose
// path, hashed under the page key, ends in pageBits zero bits, if it holds
// pageMin entries; or once it is about pageMax bytes long. So an unchanged
// stretch of entries gives the same pages as last time, which are not
// uploaded again.
func (b *backupRun) paginate(ctx context.Context, part string) error {
	slices.SortFunc(b.entries, func(x, y entry) int { return cmpPath(x.Path, y.Path) })
	pl := partList{Name: part}
	c := newEntryCheck(part, b.r.chunkSize)
	start, size := 0, 0
	for i := range b.entries {
		e := &b.entries[i]
		if err := c.check(e); err != nil {
			return err
		}
		size += 100 + len(e.Path) + len(e.Link) + 67*len(e.Chunks)
		if i+1-start >= b.r.pageMin && b.endsPage(e.Path) || size >= b.r.pageMax {
			if err := b.storePage(ctx, &pl, b.entries[start:i+1]); err != nil {
				return err
			}
			start, size = i+1, 0
		}
	}
	if start < len(b.entries) {
		if err := b.storePage(ctx, &pl, b.entries[start:]); err != nil {
			return err
		}
	}
	if len(pl.Pages) > maxPagesPerPart {
		return errors.New("too many entries")
	}
	pl.Files, pl.Dirs, pl.Links, pl.Bytes = c.files, c.dirs, c.links, c.bytes
	b.sum.Dirs += c.dirs
	b.sum.Links += c.links
	b.parts = append(b.parts, pl)
	return nil
}

func (b *backupRun) endsPage(p string) bool {
	b.boundary.Reset()
	io.WriteString(b.boundary, p)
	var sum [sha256.Size]byte
	h := binary.LittleEndian.Uint64(b.boundary.Sum(sum[:0]))
	return h&(1<<b.r.pageBits-1) == 0
}

func (b *backupRun) storePage(ctx context.Context, pl *partList, es []entry) error {
	data, err := json.Marshal(page{Entries: es})
	if err != nil {
		return err
	}
	if len(data) > maxChunkSize {
		return fmt.Errorf("%q is too large to store", es[len(es)-1].Path)
	}
	id := b.r.objectID(data)
	pl.Pages = append(pl.Pages, id)
	_, err = b.use(ctx, id, data)
	return err
}

// cleanEntryName returns the clean form of a tar entry name, if it is a
// relative path without "..".
func cleanEntryName(name string) (string, bool) {
	if len(name) > maxPathLen || strings.ContainsRune(name, 0) || strings.HasPrefix(name, "/") {
		return "", false
	}
	clean := path.Clean(strings.TrimSuffix(name, "/"))
	if !validPath(clean) {
		return "", false
	}
	return clean, true
}
