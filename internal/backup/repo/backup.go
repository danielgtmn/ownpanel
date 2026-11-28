package repo

import (
	"archive/tar"
	"bytes"
	"context"
	"errors"
	"fmt"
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
// folders and links whose clean names lie at or below Name are accepted.
type Part struct {
	Name string
	// Tar writes an uncompressed tar stream (backup.WriteMail, or a
	// folder as the archive holds it).
	Tar func(w io.Writer) error
	// File writes the content of the single file Name (backup.WriteDB).
	// It is stored with mode 0600 and the time of the backup.
	File func(w io.Writer) error
}

// BackupOptions are optional settings of a backup.
type BackupOptions struct {
	// Progress, if set, is called after every entry.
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
	// NewObjects and NewBytes: chunks that were not on the target yet and
	// their plain size. Uploaded is what was sent.
	NewObjects int64
	NewBytes   int64
	Uploaded   int64
	// CachedFiles were found unchanged in the local cache and not hashed.
	CachedFiles int64
	Duration    time.Duration
}

const (
	maxTarTrailer = 1 << 20
	lockOpBackup  = "backup"
)

type backupRun struct {
	r      *Repo
	opts   BackupOptions
	start  time.Time
	cache  map[string]cacheEntry
	known  map[objKey]struct{}
	cancel context.CancelCauseFunc

	entries  []entry
	seen     map[string]bool
	newCache map[string]cacheEntry
	sum      BackupSummary
	uploaded atomic.Int64

	jobs chan uploadJob
	wg   sync.WaitGroup
	buf  []byte
}

type uploadJob struct {
	id   string
	data []byte
}

// Backup stores the parts as a new snapshot: every file is cut into chunks,
// chunks that are not on the target yet are uploaded, and the manifest is
// written last. A backup that fails leaves no snapshot.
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
	known := make(map[objKey]struct{}, len(objs))
	for k := range objs {
		known[k] = struct{}{}
	}
	objs = nil

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	b := &backupRun{
		r: r, opts: opts, start: start, cache: r.loadCache(), known: known, cancel: cancel,
		seen: make(map[string]bool), newCache: make(map[string]cacheEntry),
		jobs: make(chan uploadJob, r.opts.Concurrency),
		buf:  make([]byte, r.chunkSize),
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

	slices.SortFunc(b.entries, func(x, y entry) int { return strings.Compare(x.Path, y.Path) })
	id := start.UTC().Format(snapshotTimeStyle) + "-" + randomHex(8)
	m := &manifest{
		Version:   formatVersion,
		ID:        id,
		Time:      start.UTC().Format(time.RFC3339Nano),
		Host:      r.host,
		Parts:     names,
		ChunkSize: r.chunkSize,
		Entries:   b.entries,
	}
	if err := m.validate(); err != nil {
		return BackupSummary{}, fmt.Errorf("backup: %v", err)
	}
	sealed, err := r.sealManifest(m)
	if err != nil {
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

// part reads one part's stream. The writer runs in its own goroutine; when
// reading fails, the pipe is closed so the writer stops too.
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
	return b.storeContent(ctx, name, &b.entries[len(b.entries)-1], r, -1, false)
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
		if !ok || partOf([]string{part}, name) == "" {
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
			if err := b.storeContent(ctx, part, &b.entries[len(b.entries)-1], tr, hdr.Size, true); err != nil {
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
	if b.seen[e.Path] {
		return fmt.Errorf("%q appears twice", e.Path)
	}
	if len(b.entries) >= maxEntries {
		return errors.New("too many entries")
	}
	b.seen[e.Path] = true
	b.entries = append(b.entries, e)
	switch e.Type {
	case typeDir:
		b.sum.Dirs++
	case typeLink:
		b.sum.Links++
	}
	return nil
}

// storeContent cuts the content of a file into chunks and queues the new
// ones for upload. size is the announced size (-1: unknown); useCache
// allows the local cache.
func (b *backupRun) storeContent(ctx context.Context, part string, e *entry, r io.Reader, size int64, useCache bool) error {
	if useCache && size > 0 {
		if chunks, ok := b.r.cacheLookup(b.cache, b.known, e.Path, size, e.MTime); ok {
			n, err := io.Copy(io.Discard, r)
			if err != nil {
				return err
			}
			if n != size {
				return fmt.Errorf("%q is shorter than announced", e.Path)
			}
			e.Size, e.Chunks = size, slices.Clone(chunks)
			b.sum.CachedFiles++
			b.fileDone(part, e, useCache)
			return nil
		}
	}
	var total int64
	for {
		n, err := io.ReadFull(r, b.buf)
		if n > 0 {
			chunk := b.buf[:n]
			id := b.r.objectID(chunk)
			e.Chunks = append(e.Chunks, id)
			total += int64(n)
			if k := keyOf(id); !b.has(k) {
				b.known[k] = struct{}{}
				b.sum.NewObjects++
				b.sum.NewBytes += int64(n)
				select {
				case b.jobs <- uploadJob{id: id, data: bytes.Clone(chunk)}:
				case <-ctx.Done():
					return context.Cause(ctx)
				}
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
	b.fileDone(part, e, useCache)
	return nil
}

func (b *backupRun) has(k objKey) bool {
	_, ok := b.known[k]
	return ok
}

func (b *backupRun) fileDone(part string, e *entry, useCache bool) {
	b.sum.Files++
	b.sum.Bytes += e.Size
	if useCache && e.Size > 0 && time.Unix(0, e.MTime).Before(b.start.Add(-cacheRacy)) {
		b.newCache[e.Path] = cacheEntry{Size: e.Size, MTime: e.MTime, Chunks: e.Chunks}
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
