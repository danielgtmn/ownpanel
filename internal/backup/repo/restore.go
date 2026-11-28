package repo

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"strings"
	"time"
)

// RestoreOptions choose what a restore writes and where.
type RestoreOptions struct {
	// Filter, if set, selects the entries (by their path in the snapshot)
	// to restore; see Under. nil restores everything.
	Filter func(path string) bool
	// Strip, if set, is a folder in the snapshot ("mail" or
	// "sites/blog/releases"): only entries below it are restored, with it
	// removed from their paths.
	Strip string
	// Progress, if set, is called after every file.
	Progress func(RestoreProgress)
}

// RestoreProgress tells how far a restore is.
type RestoreProgress struct {
	Path         string
	Files, Bytes int64
}

// RestoreSummary describes a finished restore.
type RestoreSummary struct {
	Files, Dirs, Links, Bytes int64
}

// Under returns a filter that selects the given paths and everything below
// them, such as "mail/messages/<storage id>" or "sites/<site>/releases/<id>".
// A trailing '/' does not matter. Parents of a selected path are created as
// needed but not restored themselves.
func Under(paths ...string) func(string) bool {
	clean := make([]string, len(paths))
	for i, p := range paths {
		clean[i] = strings.TrimSuffix(p, "/")
	}
	return func(p string) bool {
		for _, c := range clean {
			if p == c || strings.HasPrefix(p, c+"/") {
				return true
			}
		}
		return false
	}
}

// selected returns the entries to restore and the path each one gets.
func (o *RestoreOptions) selected(s *Snapshot) ([]*entry, []string, error) {
	strip := strings.TrimSuffix(o.Strip, "/")
	if strip != "" && !validPath(strip) {
		return nil, nil, errors.New("backup: bad folder to strip")
	}
	var es []*entry
	var names []string
	for i := range s.m.Entries {
		e := &s.m.Entries[i]
		if o.Filter != nil && !o.Filter(e.Path) {
			continue
		}
		name := e.Path
		if strip != "" {
			rest, ok := strings.CutPrefix(e.Path, strip+"/")
			if !ok {
				continue
			}
			name = rest
		}
		es = append(es, e)
		names = append(names, name)
	}
	return es, names, nil
}

// RestoreTar writes the selected entries of a snapshot to w as a tar
// stream, with the names they have in the snapshot (as in the archive of
// `ownpaneld backup`).
func (r *Repo) RestoreTar(ctx context.Context, id string, w io.Writer, opts RestoreOptions) (RestoreSummary, error) {
	var sum RestoreSummary
	s, err := r.Snapshot(ctx, id)
	if err != nil {
		return sum, err
	}
	es, names, err := opts.selected(s)
	if err != nil {
		return sum, err
	}
	tw := tar.NewWriter(w)
	for i, e := range es {
		hdr := &tar.Header{Name: names[i], Mode: int64(e.Mode), ModTime: time.Unix(0, e.MTime), Format: tar.FormatPAX}
		switch e.Type {
		case typeDir:
			hdr.Typeflag, hdr.Name = tar.TypeDir, hdr.Name+"/"
			sum.Dirs++
		case typeLink:
			hdr.Typeflag, hdr.Linkname = tar.TypeSymlink, e.Link
			sum.Links++
		case typeFile:
			hdr.Typeflag, hdr.Size = tar.TypeReg, e.Size
		}
		if err := tw.WriteHeader(hdr); err != nil {
			return sum, err
		}
		if e.Type == typeFile {
			if err := r.writeContent(ctx, tw, e, s.m.ChunkSize); err != nil {
				return sum, err
			}
			sum.Files++
			sum.Bytes += e.Size
			if opts.Progress != nil {
				opts.Progress(RestoreProgress{Path: e.Path, Files: sum.Files, Bytes: sum.Bytes})
			}
		}
	}
	return sum, tw.Close()
}

// RestoreFiles writes the selected entries of a snapshot below root. It
// never overwrites: an existing file or link is an error, existing folders
// are used as they are. Owners are not set (the caller does that).
func (r *Repo) RestoreFiles(ctx context.Context, id string, root *os.Root, opts RestoreOptions) (RestoreSummary, error) {
	var sum RestoreSummary
	s, err := r.Snapshot(ctx, id)
	if err != nil {
		return sum, err
	}
	es, names, err := opts.selected(s)
	if err != nil {
		return sum, err
	}
	type dirMeta struct {
		name  string
		mode  fs.FileMode
		mtime time.Time
	}
	var dirs []dirMeta
	for i, e := range es {
		if err := ctx.Err(); err != nil {
			return sum, err
		}
		name := names[i]
		if dir := path.Dir(name); dir != "." {
			if err := root.MkdirAll(dir, 0o700); err != nil {
				return sum, err
			}
		}
		mtime := time.Unix(0, e.MTime)
		switch e.Type {
		case typeDir:
			if err := root.Mkdir(name, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
				return sum, err
			}
			if fi, err := root.Lstat(name); err != nil || !fi.IsDir() {
				return sum, fmt.Errorf("backup: %s exists and is not a folder", name)
			}
			dirs = append(dirs, dirMeta{name, fs.FileMode(e.Mode), mtime})
			sum.Dirs++
		case typeLink:
			if err := root.Symlink(e.Link, name); err != nil {
				return sum, err
			}
			sum.Links++
		case typeFile:
			if err := r.restoreFile(ctx, root, name, e, s.m.ChunkSize); err != nil {
				return sum, err
			}
			sum.Files++
			sum.Bytes += e.Size
			if opts.Progress != nil {
				opts.Progress(RestoreProgress{Path: e.Path, Files: sum.Files, Bytes: sum.Bytes})
			}
		}
	}
	// Folders get their mode and time last: writing into them changed the
	// time, and a read-only folder could not have been filled.
	for i := len(dirs) - 1; i >= 0; i-- {
		d := dirs[i]
		if err := root.Chmod(d.name, d.mode); err != nil {
			return sum, err
		}
		if err := root.Chtimes(d.name, d.mtime, d.mtime); err != nil {
			return sum, err
		}
	}
	return sum, nil
}

func (r *Repo) restoreFile(ctx context.Context, root *os.Root, name string, e *entry, chunkSize int) error {
	f, err := root.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = r.writeContent(ctx, f, e, chunkSize)
	if err == nil {
		err = f.Chmod(fs.FileMode(e.Mode))
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		mtime := time.Unix(0, e.MTime)
		err = root.Chtimes(name, mtime, mtime)
	}
	if err != nil {
		root.Remove(name)
	}
	return err
}

// writeContent writes a file's chunks, each checked against its id and the
// length the manifest promises.
func (r *Repo) writeContent(ctx context.Context, w io.Writer, e *entry, chunkSize int) error {
	for i, id := range e.Chunks {
		data, err := r.readObject(ctx, id)
		if err != nil {
			return err
		}
		if len(data) != chunkLen(e.Size, chunkSize, i) {
			return fmt.Errorf("%w: object %s has the wrong length", ErrFormat, id)
		}
		if _, err := w.Write(data); err != nil {
			return err
		}
	}
	return nil
}
