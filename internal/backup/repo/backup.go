package repo

import (
	"archive/tar"
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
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

// Part is one part of a backup, such as the database or the sites. Its
// Name is the top folder (or the single file) it has in a snapshot, as in
// the archive of `ownpaneld backup`: "ownpanel.db", "secret.key", "sites",
// "caddy", "app-data", "databases" (backups from versions with e-mail also
// hold "mail-tls" and "mail"). Exactly one of Tar and File is set.
//
// The streams come from children that run as the owner of the data (see
// cmd/ownpaneld) and are checked like untrusted input: a name outside Name
// (absolute, "..", another part), a duplicate or anything below a file or
// a link fails the part. Entries the format cannot hold (special files,
// hard links, names or files beyond its limits) and those the producer
// reports with PAXSkipped are left out and reported in BackupSummary.
type Part struct {
	Name string
	// Tar writes an uncompressed tar stream (backup.WriteAppData,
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
	// NewObjects and NewBytes: objects (chunks of file content and pages
	// of entries) that were not on the target yet and their plain size.
	// Uploaded is what was sent, the manifest included.
	NewObjects int64
	NewBytes   int64
	Uploaded   int64
	// CachedFiles were found unchanged in the local cache and not hashed.
	CachedFiles int64
	// Skipped counts the entries that could not be stored and are not in
	// the snapshot (a file that could not be read or disappeared, a
	// special file, a name or file too large for the format); SkippedFirst
	// names the first maxSkippedReported of them. The rest of the snapshot
	// is complete.
	Skipped      int64
	SkippedFirst []SkippedEntry
	Duration     time.Duration
	// Parts are the sizes of each part, in the order given.
	Parts []PartSummary
}

// PartSummary is the size of one part of a backup: its files, their size,
// and the plain size of what was new on the target (its pages included).
type PartSummary struct {
	Name                   string
	Files, Bytes, NewBytes int64
}

// SkippedEntry names an entry a backup left out, and why. Path is the
// bytes the file system gave (print it with %q).
type SkippedEntry struct {
	Path, Reason string
}

// PAXSkipped is the PAX record with which a producer of a tar stream
// reports an entry it could not write: a header with this record (its
// value says why, in a few words) and no content stands for the entry
// named in it. Right after a regular file of the same name, it withdraws
// that file (it changed size while it was copied, and the content written
// is not what it held).
const PAXSkipped = "OWNPANEL.skipped"

// ErrObjectsRemoved means objects a backup needed were removed from the
// target while it ran (by a clean-up that took the target over). No
// snapshot was written; the next backup uploads them again.
var ErrObjectsRemoved = errors.New("backup: data this backup needs was removed from the target while it ran; nothing was saved, run the backup again")

const (
	maxTarTrailer      = 1 << 20
	lockOpBackup       = "backup"
	maxSkippedReported = 100
	maxReasonLen       = 128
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
	known  map[objKey]uint8 // objects on the target or uploaded by this run
	cancel context.CancelCauseFunc

	pw     *partWriter // the part being read
	parts  []partList
	caches []*cacheWriter // the new cache of each part, put in place after the snapshot
	sum    BackupSummary

	uploaded atomic.Int64
	jobs     chan uploadJob
	wg       sync.WaitGroup
	inflight sync.WaitGroup // queued uploads
	buf      []byte
	boundary hash.Hash
}

type uploadJob struct {
	id   objKey
	data []byte
}

// partWriter cuts one part's entries into pages. Producers that write
// their stream in tree order (WriteTree, WriteAppData, a single file) have
// each entry put into the current page as it comes, so only one page is
// held. At the first entry out of order, the part's pages so far are read
// back and the entries are kept and sorted at the end instead.
type partWriter struct {
	name   string
	check  *entryCheck
	n      int64
	prev   string
	sorted bool
	sorts  []entry // the entries, once they came out of order

	page  []byte // the current page's entries, as JSON separated by ','
	pageN int
	pages []objKey

	old   *cacheReader
	cache *cacheWriter
}

// Backup stores the parts as a new snapshot: every file is cut into chunks,
// chunks that are not on the target yet are uploaded, each part's entries
// are stored as pages, and the manifest is written last, after checking
// that every object it uses is on the target. A backup that fails leaves
// no snapshot. Entries that cannot be stored are skipped and reported
// (BackupSummary.Skipped); a part whose producer fails fails the backup.
//
// Memory, measured with Go 1.27 on a 64-bit machine: the ids of the objects
// on the target (about 84 bytes each, a map of 32-byte keys), one page per
// part (about 1 MiB) and one record of the local cache, however many
// files there are. A part whose producer does not write tree order is held
// whole until it is sorted: about 120 bytes plus the path per entry, and
// 32 bytes per chunk (180 bytes for a mail message with a 59-byte path).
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
		r: r, opts: opts, start: start, known: known, cancel: cancel,
		jobs:     make(chan uploadJob, r.opts.Concurrency),
		buf:      make([]byte, r.chunkSize),
		boundary: hmac.New(sha256.New, r.pageKey),
	}
	defer func() {
		for _, c := range b.caches {
			c.discard()
		}
	}()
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
	// Between this check and the PutNew below there is a short gap (one
	// round trip to the storage) in which the lock could be taken over and
	// objects deleted. It cannot be closed without a storage that writes
	// on a condition; lockStale (30 minutes) against the few seconds the
	// gap lasts keeps it theoretical, and Check would find such a snapshot.
	if err := lk.check(ctx); err != nil {
		return BackupSummary{}, err
	}
	if err := r.store.PutNew(ctx, snapshotName(id), bytes.NewReader(sealed), int64(len(sealed)), nil); err != nil {
		return BackupSummary{}, fmt.Errorf("backup: write snapshot: %w", err)
	}
	// The snapshot is safe; a cache that cannot be written only costs time
	// next run.
	for _, c := range b.caches {
		c.commit()
	}
	b.caches = nil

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
		if ctx.Err() == nil {
			n, err := b.r.putObject(ctx, job.id.id(), job.data)
			if err != nil {
				b.cancel(err)
			} else {
				b.uploaded.Add(n)
			}
		}
		b.inflight.Done()
	}
}

// drain waits until every queued upload is done.
func (b *backupRun) drain(ctx context.Context) error {
	b.inflight.Wait()
	return context.Cause(ctx)
}

// use marks an object as needed by the snapshot and queues it for upload
// unless it is on the target, counting it as new. data is copied unless
// owned (then it must not be changed afterwards).
func (b *backupRun) use(ctx context.Context, id objKey, data []byte, owned bool) error {
	if f, ok := b.known[id]; ok {
		b.known[id] = f | objUsed
		return nil
	}
	b.known[id] = objUsed
	if !owned {
		data = bytes.Clone(data)
	}
	b.inflight.Add(1)
	select {
	case b.jobs <- uploadJob{id: id, data: data}:
		b.sum.NewObjects++
		b.sum.NewBytes += int64(len(data))
		return nil
	case <-ctx.Done():
		b.inflight.Done()
		return context.Cause(ctx)
	}
}

// skip reports an entry that is not stored.
func (b *backupRun) skip(p, reason string) {
	if len(reason) > maxReasonLen || reason == "" || !printable(reason) {
		reason = "it could not be read"
	}
	if len(p) > maxLinkLen {
		p = p[:maxLinkLen] + "…"
	}
	b.sum.Skipped++
	if len(b.sum.SkippedFirst) < maxSkippedReported {
		b.sum.SkippedFirst = append(b.sum.SkippedFirst, SkippedEntry{Path: p, Reason: reason})
	}
}

// part reads one part's stream into pages. The producer runs in its own
// goroutine; when reading fails, the pipe is closed so it stops too.
func (b *backupRun) part(ctx context.Context, p Part) error {
	b.pw = &partWriter{
		name:   p.Name,
		check:  newEntryCheck(p.Name, b.r.chunkSize),
		sorted: true,
		old:    b.r.openCache(p.Name),
		cache:  b.r.newCacheWriter(p.Name),
	}
	defer func() {
		b.pw.old.close()
		b.pw = nil
	}()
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
	files0, bytes0, new0 := b.sum.Files, b.sum.Bytes, b.sum.NewBytes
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
		err = b.finishPart(ctx)
	}
	if err != nil {
		b.pw.cache.discard()
		return fmt.Errorf("backup: %s: %w", p.Name, err)
	}
	b.pw.cache.finish()
	b.caches = append(b.caches, b.pw.cache)
	b.sum.Parts = append(b.sum.Parts, PartSummary{Name: p.Name, Files: b.sum.Files - files0,
		Bytes: b.sum.Bytes - bytes0, NewBytes: b.sum.NewBytes - new0})
	return nil
}

func (b *backupRun) readFile(ctx context.Context, name string, r io.Reader) error {
	e := entry{Path: name, Type: typeFile, Mode: 0o600, MTime: clampTime(b.start)}
	if _, err := b.storeContent(ctx, &e, r, -1, nil); err != nil {
		return err
	}
	return b.commit(ctx, &e, nil, false)
}

// Verdicts on a name in a tar stream.
const (
	nameOK      = iota
	nameTooLong // a sound name the format cannot hold: skipped
	nameBad     // outside the part, absolute, "..": the stream is refused
)

// cleanEntryName returns the clean form of a tar entry name and whether it
// may be stored in part.
func cleanEntryName(part, name string) (string, int) {
	if strings.IndexByte(name, 0) >= 0 || strings.HasPrefix(name, "/") {
		return "", nameBad
	}
	clean := path.Clean(strings.TrimSuffix(name, "/"))
	if !inPart(part, clean) {
		return "", nameBad
	}
	long := len(clean) > maxPathLen
	for seg := range strings.SplitSeq(clean, "/") {
		switch {
		case seg == "" || seg == "." || seg == "..":
			return "", nameBad
		case len(seg) > maxSegmentLen:
			long = true
		}
	}
	if long {
		return clean, nameTooLong
	}
	return clean, nameOK
}

// pendingFile is a file whose entry waits for the next header, which may
// withdraw it (PAXSkipped).
type pendingFile struct {
	e      entry
	id     *fileID
	cached bool
}

func (b *backupRun) readTar(ctx context.Context, part string, r io.Reader) error {
	tr := tar.NewReader(r)
	var pending *pendingFile
	flush := func() error {
		if pending == nil {
			return nil
		}
		p := pending
		pending = nil
		return b.commit(ctx, &p.e, p.id, p.cached)
	}
	for {
		hdr, err := tr.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			return err
		}
		name, verdict := cleanEntryName(part, hdr.Name)
		if reason, ok := hdr.PAXRecords[PAXSkipped]; ok {
			if verdict == nameBad {
				return fmt.Errorf("unexpected report of %q", hdr.Name)
			}
			if pending != nil && verdict != nameBad && name == pending.e.Path {
				pending = nil // withdrawn
			} else if err := flush(); err != nil {
				return err
			}
			b.skip(name, reason)
			continue
		}
		if err := flush(); err != nil {
			return err
		}
		switch verdict {
		case nameBad:
			return fmt.Errorf("unexpected entry %q", hdr.Name)
		case nameTooLong:
			b.skip(name, "its name is too long")
			continue
		}
		e := entry{Path: name, Mode: uint32(hdr.Mode) & 0o777, MTime: clampTime(hdr.ModTime)}
		switch hdr.Typeflag {
		case tar.TypeDir:
			e.Type = typeDir
		case tar.TypeSymlink:
			if !validLink(hdr.Linkname) {
				b.skip(name, "its link target is too long")
				continue
			}
			e.Type, e.Link = typeLink, hdr.Linkname
		case tar.TypeReg:
			e.Type = typeFile
		default:
			b.skip(name, "special file")
			continue
		}
		if e.Type != typeFile {
			if err := b.commit(ctx, &e, nil, false); err != nil {
				return err
			}
			continue
		}
		if hdr.Size < 0 || chunkCount(hdr.Size, b.r.chunkSize) > int64(b.r.fileChunks) {
			b.skip(name, "the file is too large")
			continue
		}
		var id *fileID
		if ctime, ino, ok := fileIdentity(hdr.PAXRecords); ok {
			id = &fileID{ctime: ctime, ino: ino}
		}
		cached, err := b.storeContent(ctx, &e, tr, hdr.Size, id)
		if err != nil {
			return err
		}
		pending = &pendingFile{e: e, id: id, cached: cached}
	}
	if err := flush(); err != nil {
		return err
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

// fileID is what the producer of a stream told about a file besides its
// size and time (PAXChangeTime, PAXInode).
type fileID struct {
	ctime int64
	ino   uint64
}

// storeContent cuts the content of a file into chunks and queues the new
// ones for upload. size is the announced size (-1: unknown); with id the
// local cache may be used, which it reports.
func (b *backupRun) storeContent(ctx context.Context, e *entry, r io.Reader, size int64, id *fileID) (bool, error) {
	if id != nil && size > 0 {
		if chunks, ok := b.cacheLookup(e.Path, size, e.MTime, *id); ok {
			n, err := io.Copy(io.Discard, r)
			if err != nil {
				return false, err
			}
			if n != size {
				return false, fmt.Errorf("%q is shorter than announced", e.Path)
			}
			for _, c := range chunks {
				b.known[c] |= objUsed
			}
			e.Size, e.Chunks = size, chunks
			return true, nil
		}
	}
	var total int64
	if size > 0 {
		e.Chunks = make([]objKey, 0, chunkCount(size, b.r.chunkSize))
	}
	for {
		n, err := io.ReadFull(r, b.buf)
		if n > 0 {
			if len(e.Chunks) >= b.r.fileChunks {
				return false, fmt.Errorf("%q is too large to store", e.Path)
			}
			chunk := b.buf[:n]
			cid := b.r.objectKey(chunk)
			e.Chunks = append(e.Chunks, cid)
			total += int64(n)
			if uerr := b.use(ctx, cid, chunk, false); uerr != nil {
				return false, uerr
			}
		}
		if err == io.EOF || err == io.ErrUnexpectedEOF {
			break
		}
		if err != nil {
			return false, err
		}
	}
	if size >= 0 && total != size {
		return false, fmt.Errorf("%q is shorter than announced", e.Path)
	}
	e.Size = total
	return false, nil
}

// cacheLookup returns the chunks of a file if the cache knows it unchanged
// and all of its objects are on the target.
func (b *backupRun) cacheLookup(p string, size, mtime int64, id fileID) ([]objKey, bool) {
	c := b.pw.old.lookup(p)
	if c == nil || c.size != size || c.mtime != mtime || c.ctime != id.ctime || c.ino != id.ino ||
		int64(len(c.chunks)) != chunkCount(size, b.r.chunkSize) {
		return nil, false
	}
	for _, k := range c.chunks {
		if _, ok := b.known[k]; !ok {
			return nil, false
		}
	}
	return c.chunks, true
}

// commit adds an entry to the part: into the current page while the
// entries come in tree order, else to those sorted at the end.
func (b *backupRun) commit(ctx context.Context, e *entry, id *fileID, cached bool) error {
	pw := b.pw
	if pw.n > 0 && pw.sorted {
		switch d := cmpPath(pw.prev, e.Path); {
		case d == 0:
			return fmt.Errorf("%q appears twice", e.Path)
		case d > 0:
			if err := b.unsort(ctx); err != nil {
				return err
			}
		}
	}
	if pw.sorted {
		if err := pw.check.check(e); err != nil {
			return err
		}
		if err := b.addToPage(ctx, e); err != nil {
			return err
		}
		pw.prev = e.Path
	} else {
		if len(pw.sorts) >= maxEntries {
			return errors.New("too many entries")
		}
		pw.sorts = append(pw.sorts, *e)
	}
	pw.n++
	if e.Type == typeFile {
		b.fileDone(e, id, cached)
	}
	return nil
}

// unsort turns to sorting the part's entries at the end: the pages so far
// are read back (after their uploads finished) and dropped.
func (b *backupRun) unsort(ctx context.Context) error {
	pw := b.pw
	if err := b.drain(ctx); err != nil {
		return err
	}
	for _, k := range pw.pages {
		es, err := b.r.readPage(ctx, k.id())
		if err != nil {
			return err
		}
		pw.sorts = append(pw.sorts, es...)
	}
	if pw.pageN > 0 {
		es, err := decodePage(pw.pageData())
		if err != nil {
			return err
		}
		pw.sorts = append(pw.sorts, es...)
	}
	pw.pages, pw.page, pw.pageN, pw.sorted = nil, nil, 0, false
	return nil
}

func (b *backupRun) fileDone(e *entry, id *fileID, cached bool) {
	b.sum.Files++
	b.sum.Bytes += e.Size
	if cached {
		b.sum.CachedFiles++
	}
	racy := b.start.Add(-cacheRacy)
	if id != nil && e.Size > 0 && time.Unix(0, e.MTime).Before(racy) && time.Unix(0, id.ctime).Before(racy) {
		b.pw.cache.add(&cacheRec{path: e.Path, size: e.Size, mtime: e.MTime, ctime: id.ctime, ino: id.ino, chunks: e.Chunks})
	}
	if b.opts.Progress != nil {
		b.opts.Progress(BackupProgress{
			Part: b.pw.name, Path: e.Path,
			Files: b.sum.Files, Bytes: b.sum.Bytes,
			NewObjects: b.sum.NewObjects, NewBytes: b.sum.NewBytes,
			Uploaded: b.uploaded.Load(),
		})
	}
}

// finishPart stores what is left of the part's entries (all of them, in
// tree order, if they came out of order) and adds the part to the
// snapshot.
func (b *backupRun) finishPart(ctx context.Context) error {
	pw := b.pw
	if !pw.sorted {
		slices.SortFunc(pw.sorts, func(x, y entry) int { return cmpPath(x.Path, y.Path) })
		pw.check = newEntryCheck(pw.name, b.r.chunkSize)
		for i := range pw.sorts {
			if err := pw.check.check(&pw.sorts[i]); err != nil {
				return err
			}
			if err := b.addToPage(ctx, &pw.sorts[i]); err != nil {
				return err
			}
		}
		pw.sorts = nil
	}
	if pw.pageN > 0 {
		if err := b.storePage(ctx); err != nil {
			return err
		}
	}
	c := pw.check
	pl := partList{Name: pw.name, Files: c.files, Dirs: c.dirs, Links: c.links, Bytes: c.bytes, Pages: make([]string, len(pw.pages))}
	for i, k := range pw.pages {
		pl.Pages[i] = k.id()
	}
	b.sum.Dirs += c.dirs
	b.sum.Links += c.links
	b.parts = append(b.parts, pl)
	return nil
}

// addToPage adds a checked entry to the current page. A page ends after an
// entry whose path, hashed under the page key, ends in pageBits zero bits,
// if it holds pageMin entries; or once its entries are pageMax bytes of
// JSON long. So an unchanged stretch of entries gives the same pages as
// last time, which are not uploaded again.
func (b *backupRun) addToPage(ctx context.Context, e *entry) error {
	pw := b.pw
	data, err := e.marshal()
	if err != nil {
		return err
	}
	if len(data) > maxEntryJSON {
		return fmt.Errorf("%q is too large to store", e.Path)
	}
	if pw.pageN > 0 {
		pw.page = append(pw.page, ',')
	}
	pw.page = append(pw.page, data...)
	pw.pageN++
	if pw.pageN >= b.r.pageMin && b.endsPage(e.Path) || len(pw.page) >= b.r.pageMax {
		return b.storePage(ctx)
	}
	return nil
}

const pageStart, pageEnd = `{"entries":[`, `]}`

// pageData is the current page as stored.
func (pw *partWriter) pageData() []byte {
	data := make([]byte, 0, len(pageStart)+len(pw.page)+len(pageEnd))
	data = append(data, pageStart...)
	data = append(data, pw.page...)
	return append(data, pageEnd...)
}

func (b *backupRun) endsPage(p string) bool {
	b.boundary.Reset()
	io.WriteString(b.boundary, p)
	var sum [sha256.Size]byte
	h := binary.LittleEndian.Uint64(b.boundary.Sum(sum[:0]))
	return h&(1<<b.r.pageBits-1) == 0
}

func (b *backupRun) storePage(ctx context.Context) error {
	pw := b.pw
	data := pw.pageData()
	if len(data) > maxChunkSize {
		return errors.New("a page is too large to store")
	}
	if len(pw.pages) >= maxPagesPerPart {
		return errors.New("too many entries")
	}
	id := b.r.objectKey(data)
	pw.pages = append(pw.pages, id)
	pw.page, pw.pageN = pw.page[:0], 0
	return b.use(ctx, id, data, true)
}
