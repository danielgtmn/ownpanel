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
	// removed from their paths. If Strip or Filter select nothing, the
	// restore fails with ErrNothingSelected.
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

// ErrNothingSelected means a restore with Strip or Filter found nothing to
// restore: the path is not in the snapshot, or Strip names a file or a
// link instead of a folder.
var ErrNothingSelected = errors.New("backup: nothing in the snapshot matches what was chosen to restore")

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

// pick reports whether an entry is restored and the path it gets.
func (o *RestoreOptions) pick(strip, p string) (string, bool) {
	if o.Filter != nil && !o.Filter(p) {
		return "", false
	}
	if strip == "" {
		return p, true
	}
	return strings.CutPrefix(p, strip+"/")
}

func (o *RestoreOptions) strip() (string, error) {
	strip := strings.TrimSuffix(o.Strip, "/")
	if strip != "" && !validPath(strip) {
		return "", errors.New("backup: bad folder to strip")
	}
	return strip, nil
}

// selection counts what a restore picked, to tell when it picked nothing.
type selection struct {
	strip      string
	n          int64
	notAFolder bool // Strip names a file or a link
}

func (o *RestoreOptions) pickCounted(sel *selection, e *entry) (string, bool) {
	if sel.strip != "" && e.Path == sel.strip {
		if e.Type != typeDir {
			sel.notAFolder = true
		} else {
			sel.n++ // the folder itself: an empty one is restored as empty
		}
	}
	name, ok := o.pick(sel.strip, e.Path)
	if ok {
		sel.n++
	}
	return name, ok
}

// done returns ErrNothingSelected if Strip or Filter chose nothing.
func (o *RestoreOptions) done(sel *selection) error {
	if sel.n > 0 || (sel.strip == "" && o.Filter == nil) {
		return nil
	}
	if sel.notAFolder {
		return fmt.Errorf("%w (%q is not a folder)", ErrNothingSelected, sel.strip)
	}
	return ErrNothingSelected
}

// RestoreTar writes the selected entries of a snapshot to w as a tar
// stream, with the names they have in the snapshot (as in the archive of
// `ownpaneld backup`), in tree order. Nothing in it lies below a link.
func (r *Repo) RestoreTar(ctx context.Context, id string, w io.Writer, opts RestoreOptions) (RestoreSummary, error) {
	var sum RestoreSummary
	strip, err := opts.strip()
	if err != nil {
		return sum, err
	}
	s, err := r.Snapshot(ctx, id)
	if err != nil {
		return sum, err
	}
	tw := tar.NewWriter(w)
	sel := &selection{strip: strip}
	err = s.walk(ctx, func(e *entry) error {
		name, ok := opts.pickCounted(sel, e)
		if !ok {
			return nil
		}
		hdr := &tar.Header{Name: name, Mode: int64(e.Mode), ModTime: time.Unix(0, e.MTime), Format: tar.FormatPAX}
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
			return err
		}
		if e.Type == typeFile {
			if err := r.writeContent(ctx, tw, e, s.m.ChunkSize); err != nil {
				return err
			}
			sum.Files++
			sum.Bytes += e.Size
			if opts.Progress != nil {
				opts.Progress(RestoreProgress{Path: e.Path, Files: sum.Files, Bytes: sum.Bytes})
			}
		}
		return nil
	})
	if err == nil {
		err = opts.done(sel)
	}
	if err != nil {
		return sum, err
	}
	return sum, tw.Close()
}

// RestoreFiles writes the selected entries of a snapshot below root. It
// never overwrites: an existing file or link is an error, existing folders
// are used as they are (their mode and time are left alone). Links are
// created last, after every file and folder, so nothing is written through
// one. Links inside root that were there before are followed (os.Root keeps
// it all below root): restore into a folder you control.
//
// Owners are not set. A caller that sets them must use Lchown (or
// os.Root.Lchown), never Chown: a restored link may point anywhere.
func (r *Repo) RestoreFiles(ctx context.Context, id string, root *os.Root, opts RestoreOptions) (RestoreSummary, error) {
	var sum RestoreSummary
	strip, err := opts.strip()
	if err != nil {
		return sum, err
	}
	s, err := r.Snapshot(ctx, id)
	if err != nil {
		return sum, err
	}
	type dirMeta struct {
		name  string
		mode  fs.FileMode
		mtime time.Time
	}
	type link struct{ name, target string }
	var dirs []dirMeta
	var links []link
	sel := &selection{strip: strip}
	err = s.walk(ctx, func(e *entry) error {
		name, ok := opts.pickCounted(sel, e)
		if !ok {
			return nil
		}
		if dir := path.Dir(name); dir != "." {
			if err := root.MkdirAll(dir, 0o700); err != nil {
				return err
			}
		}
		switch e.Type {
		case typeDir:
			err := root.Mkdir(name, 0o700)
			switch {
			case err == nil:
				// Only folders made here get the mode and time of the
				// snapshot.
				dirs = append(dirs, dirMeta{name, fs.FileMode(e.Mode), time.Unix(0, e.MTime)})
			case errors.Is(err, fs.ErrExist):
				if fi, err := root.Lstat(name); err != nil || !fi.IsDir() {
					return fmt.Errorf("backup: %s exists and is not a folder", name)
				}
			default:
				return err
			}
			sum.Dirs++
		case typeLink:
			links = append(links, link{name, e.Link})
		case typeFile:
			if err := r.restoreFile(ctx, root, name, e, s.m.ChunkSize); err != nil {
				return err
			}
			sum.Files++
			sum.Bytes += e.Size
			if opts.Progress != nil {
				opts.Progress(RestoreProgress{Path: e.Path, Files: sum.Files, Bytes: sum.Bytes})
			}
		}
		return nil
	})
	if err == nil {
		err = opts.done(sel)
	}
	if err != nil {
		return sum, err
	}
	for _, l := range links {
		if err := root.Symlink(l.target, l.name); err != nil {
			return sum, err
		}
		sum.Links++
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
	for i, k := range e.Chunks {
		id := k.id()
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
