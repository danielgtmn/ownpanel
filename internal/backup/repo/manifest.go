package repo

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"iter"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/danielgtmn/depot"
)

// Limits on manifests, pages and the names in them.
const (
	maxPathLen      = 4096
	maxSegmentLen   = 255
	maxLinkLen      = 4096
	maxParts        = 64
	maxPartNameLen  = 64
	maxHostLen      = 255
	maxPagesPerPart = 1 << 22
	maxPageEntries  = 1 << 20
	// maxEntries bounds one part of one backup: Backup sorts a part's
	// entries in memory.
	maxEntries = 50_000_000
)

// How Backup cuts a part's entries into pages. Not part of the format (a
// reader takes the pages as they are), but changing it makes the next
// backup store every page anew.
const (
	pageBits = 9       // a page ends after an entry whose keyed path hash ends in 9 zero bits,
	pageMin  = 64      // once it has at least 64 entries,
	pageMax  = 1 << 20 // and in any case once it holds about 1 MiB.
)

// manifest is the stored form of a snapshot (gzip-compressed JSON, sealed
// under the snapshot's name). Field names are part of the format.
type manifest struct {
	Version   int        `json:"version"`
	ID        string     `json:"id"`
	Time      string     `json:"time"` // RFC 3339 with nanoseconds, UTC
	Host      string     `json:"host"`
	ChunkSize int        `json:"chunk_size"`
	Parts     []partList `json:"parts"`
}

// partList is one part of a snapshot: what it holds and the ids of its
// pages, in order.
type partList struct {
	Name  string   `json:"name"`
	Files int64    `json:"files"`
	Dirs  int64    `json:"dirs"`
	Links int64    `json:"links"`
	Bytes int64    `json:"bytes"`
	Pages []string `json:"pages"`
}

// page is the content of a page object: a stretch of a part's entries.
type page struct {
	Entries []entry `json:"entries"`
}

// entry is one file, folder or link. A part's entries are in tree order
// (cmpPath) across its pages; paths are slash-separated and relative, and
// lie at or below the part's name.
type entry struct {
	Path   string   `json:"path"`
	Type   string   `json:"type"` // typeFile, typeDir, typeLink
	Mode   uint32   `json:"mode"` // permission bits only
	MTime  int64    `json:"mtime"`
	Size   int64    `json:"size,omitempty"`
	Link   string   `json:"link,omitempty"`
	Chunks []string `json:"chunks,omitempty"`
}

const (
	typeFile = "file"
	typeDir  = "dir"
	typeLink = "link"
)

// SnapshotInfo is what the name of a snapshot tells, without reading it.
type SnapshotInfo struct {
	ID   string
	Time time.Time
}

// Snapshot is one backup, read from the target. Its entries are read page
// by page when they are walked (Entries, the restores).
type Snapshot struct {
	ID    string
	Time  time.Time
	Host  string
	Parts []string
	// Files, Dirs, Links count the entries; Bytes is the size of all files.
	Files, Dirs, Links int64
	Bytes              int64

	r *Repo
	m *manifest
}

// Entry describes one entry of a snapshot.
type Entry struct {
	Path    string
	Mode    fs.FileMode // permission bits plus fs.ModeDir or fs.ModeSymlink
	ModTime time.Time
	Size    int64
	Link    string // target of a link
}

// Entries returns the entries, part by part in tree order (a folder comes
// right before what it holds). The pages are read from the target as the
// loop goes on; an error (damaged data, a cancelled ctx) ends it.
func (s *Snapshot) Entries(ctx context.Context) iter.Seq2[Entry, error] {
	return func(yield func(Entry, error) bool) {
		stop := errors.New("stop")
		err := s.walk(ctx, func(e *entry) error {
			if !yield(e.public(), nil) {
				return stop
			}
			return nil
		})
		if err != nil && err != stop {
			yield(Entry{}, err)
		}
	}
}

func (e *entry) public() Entry {
	mode := fs.FileMode(e.Mode)
	switch e.Type {
	case typeDir:
		mode |= fs.ModeDir
	case typeLink:
		mode |= fs.ModeSymlink
	}
	return Entry{Path: e.Path, Mode: mode, ModTime: time.Unix(0, e.MTime), Size: e.Size, Link: e.Link}
}

// walk reads the pages of every part in order and calls fn with each entry
// after checking it against those before it. fn must not keep e.
func (s *Snapshot) walk(ctx context.Context, fn func(e *entry) error) error {
	for _, p := range s.m.Parts {
		c := newEntryCheck(p.Name, s.m.ChunkSize)
		for _, id := range p.Pages {
			if err := ctx.Err(); err != nil {
				return err
			}
			pg, err := s.r.readPage(ctx, id)
			if err != nil {
				return fmt.Errorf("backup: snapshot %s: %w", s.ID, err)
			}
			for i := range pg.Entries {
				if err := c.check(&pg.Entries[i]); err != nil {
					return fmt.Errorf("%w: snapshot %s: %v", ErrFormat, s.ID, err)
				}
				if err := fn(&pg.Entries[i]); err != nil {
					return err
				}
			}
		}
		if c.files != p.Files || c.dirs != p.Dirs || c.links != p.Links || c.bytes != p.Bytes {
			return fmt.Errorf("%w: snapshot %s: part %s does not hold what it says", ErrFormat, s.ID, p.Name)
		}
	}
	return nil
}

// readPage reads one page object. Its entries are checked by the caller.
func (r *Repo) readPage(ctx context.Context, id string) (*page, error) {
	data, err := r.readObject(ctx, id)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var pg page
	if err := dec.Decode(&pg); err != nil || dec.More() || len(pg.Entries) == 0 || len(pg.Entries) > maxPageEntries {
		return nil, fmt.Errorf("%w: page %s", ErrFormat, id)
	}
	return &pg, nil
}

func snapshotName(id string) string { return snapshotsPrefix + id }

// parseSnapshotID checks an id ("20060102T150405Z-<16 hex>") and returns
// its time.
func parseSnapshotID(id string) (time.Time, bool) {
	ts, rnd, ok := strings.Cut(id, "-")
	if !ok || !isHex(rnd, 16) || len(ts) != len(snapshotTimeStyle) {
		return time.Time{}, false
	}
	t, err := time.Parse(snapshotTimeStyle, ts)
	if err != nil || t.Format(snapshotTimeStyle) != ts {
		return time.Time{}, false
	}
	return t, true
}

// Snapshots lists the snapshots on the target, newest first. It reads only
// names; Snapshot reads one.
func (r *Repo) Snapshots(ctx context.Context) ([]SnapshotInfo, error) {
	var out []SnapshotInfo
	err := r.store.List(ctx, snapshotsPrefix, func(info depot.Info) error {
		id, _ := strings.CutPrefix(info.Name, snapshotsPrefix)
		if t, ok := parseSnapshotID(id); ok {
			out = append(out, SnapshotInfo{ID: id, Time: t})
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("backup: list snapshots: %w", err)
	}
	sortNewestFirst(out)
	return out, nil
}

func sortNewestFirst(s []SnapshotInfo) {
	slices.SortFunc(s, func(a, b SnapshotInfo) int {
		if c := b.Time.Compare(a.Time); c != 0 {
			return c
		}
		return strings.Compare(b.ID, a.ID)
	})
}

// Snapshot reads, opens and checks the manifest of one snapshot. Its pages
// are read (and checked) when its entries are walked.
func (r *Repo) Snapshot(ctx context.Context, id string) (*Snapshot, error) {
	t, ok := parseSnapshotID(id)
	if !ok {
		return nil, ErrSnapshotNotFound
	}
	sealed, err := readAll(ctx, r.store, snapshotName(id), maxManifestSize)
	if errors.Is(err, depot.ErrNotFound) {
		return nil, ErrSnapshotNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("backup: read snapshot %s: %w", id, err)
	}
	m, err := r.openManifest(id, sealed)
	if err != nil {
		return nil, err
	}
	mt, _ := time.Parse(time.RFC3339Nano, m.Time)
	if !mt.Truncate(time.Second).Equal(t) {
		return nil, fmt.Errorf("%w: snapshot %s", ErrFormat, id)
	}
	s := &Snapshot{ID: id, Time: mt, Host: m.Host, r: r, m: m}
	for _, p := range m.Parts {
		s.Parts = append(s.Parts, p.Name)
		s.Files += p.Files
		s.Dirs += p.Dirs
		s.Links += p.Links
		s.Bytes += p.Bytes
	}
	return s, nil
}

func (r *Repo) sealManifest(m *manifest) ([]byte, error) {
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	if err := json.NewEncoder(gz).Encode(m); err != nil {
		return nil, err
	}
	if err := gz.Close(); err != nil {
		return nil, err
	}
	sealed := r.box.Seal(buf.Bytes(), snapshotName(m.ID))
	if len(sealed) > maxManifestSize {
		return nil, errors.New("backup: the snapshot is too large to store")
	}
	return sealed, nil
}

func (r *Repo) openManifest(id string, sealed []byte) (*manifest, error) {
	bad := fmt.Errorf("%w: snapshot %s", ErrFormat, id)
	plain, err := r.box.Open(sealed, snapshotName(id))
	if err != nil {
		return nil, bad
	}
	gz, err := gzip.NewReader(bytes.NewReader(plain))
	if err != nil {
		return nil, bad
	}
	dec := json.NewDecoder(io.LimitReader(gz, maxManifestJSON))
	dec.DisallowUnknownFields()
	var m manifest
	if err := dec.Decode(&m); err != nil {
		return nil, bad
	}
	if m.ID != id {
		return nil, bad
	}
	if err := m.validate(); err != nil {
		return nil, fmt.Errorf("%w: snapshot %s: %v", ErrFormat, id, err)
	}
	return &m, nil
}

// validate checks the manifest itself; the entries are checked page by
// page (entryCheck).
func (m *manifest) validate() error {
	if m.Version != formatVersion {
		return fmt.Errorf("version %d", m.Version)
	}
	if _, err := time.Parse(time.RFC3339Nano, m.Time); err != nil {
		return errors.New("bad time")
	}
	if len(m.Host) > maxHostLen || !printable(m.Host) {
		return errors.New("bad host")
	}
	if m.ChunkSize <= 0 || m.ChunkSize > maxChunkSize {
		return errors.New("bad chunk size")
	}
	if len(m.Parts) == 0 || len(m.Parts) > maxParts {
		return errors.New("bad parts")
	}
	for i, p := range m.Parts {
		if !validPartName(p.Name) || slices.ContainsFunc(m.Parts[:i], func(o partList) bool { return o.Name == p.Name }) {
			return errors.New("bad parts")
		}
		if p.Files < 0 || p.Dirs < 0 || p.Links < 0 || p.Bytes < 0 || len(p.Pages) > maxPagesPerPart {
			return fmt.Errorf("bad part %s", p.Name)
		}
		for _, id := range p.Pages {
			if !isHex(id, 64) {
				return fmt.Errorf("bad part %s", p.Name)
			}
		}
	}
	return nil
}

// entryCheck checks a part's entries one after the other: each on its own,
// that they are in tree order, and that none lies below a file or a link
// (a restore would write through the link). It keeps only the entries
// above the current one.
type entryCheck struct {
	part      string
	chunkSize int
	n         int64
	prev      string
	above     []ancestor // entries the current one may lie below, outermost first

	files, dirs, links, bytes int64
}

type ancestor struct {
	path string
	dir  bool
}

func newEntryCheck(part string, chunkSize int) *entryCheck {
	return &entryCheck{part: part, chunkSize: chunkSize}
}

func (c *entryCheck) check(e *entry) error {
	if !validPath(e.Path) || !inPart(c.part, e.Path) {
		return fmt.Errorf("bad path %q", e.Path)
	}
	if c.n > 0 {
		switch d := cmpPath(c.prev, e.Path); {
		case d == 0:
			return fmt.Errorf("%q appears twice", e.Path)
		case d > 0:
			return errors.New("entries out of order")
		}
	}
	if e.Mode&^0o777 != 0 {
		return fmt.Errorf("bad mode of %q", e.Path)
	}
	switch e.Type {
	case typeFile:
		if e.Size < 0 || e.Link != "" || int64(len(e.Chunks)) != chunkCount(e.Size, c.chunkSize) {
			return fmt.Errorf("bad file %q", e.Path)
		}
		for _, id := range e.Chunks {
			if !isHex(id, 64) {
				return fmt.Errorf("bad file %q", e.Path)
			}
		}
	case typeDir:
		if e.Size != 0 || e.Link != "" || len(e.Chunks) != 0 {
			return fmt.Errorf("bad folder %q", e.Path)
		}
	case typeLink:
		if e.Size != 0 || len(e.Chunks) != 0 || e.Link == "" || len(e.Link) > maxLinkLen ||
			strings.ContainsRune(e.Link, 0) || !utf8.ValidString(e.Link) {
			return fmt.Errorf("bad link %q", e.Path)
		}
	default:
		return fmt.Errorf("bad type of %q", e.Path)
	}
	// In tree order, everything below an entry follows it directly, so the
	// entries above this one are a stack.
	for len(c.above) > 0 && !strings.HasPrefix(e.Path, c.above[len(c.above)-1].path+"/") {
		c.above = c.above[:len(c.above)-1]
	}
	if len(c.above) > 0 && !c.above[len(c.above)-1].dir {
		return fmt.Errorf("%q lies below a file or link", e.Path)
	}
	c.above = append(c.above, ancestor{path: e.Path, dir: e.Type == typeDir})
	c.prev = e.Path
	c.n++
	switch e.Type {
	case typeFile:
		c.files++
		c.bytes += e.Size
	case typeDir:
		c.dirs++
	case typeLink:
		c.links++
	}
	return nil
}

// inPart reports whether p is the part's name or lies below it.
func inPart(part, p string) bool { return p == part || strings.HasPrefix(p, part+"/") }

// cmpPath orders paths as a tree is walked: segment by segment, so that a
// folder comes right before everything below it ("a", "a/b", "a.b"). It
// compares bytes with '/' lowest (paths never hold a 0 byte).
func cmpPath(a, b string) int {
	n := min(len(a), len(b))
	for i := 0; i < n; i++ {
		x, y := a[i], b[i]
		if x == y {
			continue
		}
		if x == '/' {
			return -1
		}
		if y == '/' {
			return 1
		}
		return cmp.Compare(x, y)
	}
	return cmp.Compare(len(a), len(b))
}

func chunkCount(size int64, chunk int) int64 {
	return (size + int64(chunk) - 1) / int64(chunk)
}

// chunkLen is how long chunk i of a file of size bytes is.
func chunkLen(size int64, chunk, i int) int {
	return int(min(int64(chunk), size-int64(i)*int64(chunk)))
}

// validPath reports whether p is a clean relative slash path whose segments
// are neither empty, "." nor "..".
func validPath(p string) bool {
	if p == "" || len(p) > maxPathLen || !utf8.ValidString(p) || strings.ContainsRune(p, 0) {
		return false
	}
	for seg := range strings.SplitSeq(p, "/") {
		if seg == "" || seg == "." || seg == ".." || len(seg) > maxSegmentLen {
			return false
		}
	}
	return true
}

// validPartName reports whether name may name a part: one path segment of
// a–z, 0–9, '.', '_' and '-'.
func validPartName(name string) bool {
	if name == "" || name == "." || name == ".." || len(name) > maxPartNameLen {
		return false
	}
	for i := 0; i < len(name); i++ {
		c := name[i]
		if !('a' <= c && c <= 'z' || '0' <= c && c <= '9' || c == '.' || c == '_' || c == '-') {
			return false
		}
	}
	return true
}

func printable(s string) bool {
	if !utf8.ValidString(s) {
		return false
	}
	for _, c := range s {
		if c < 0x20 || c == 0x7f {
			return false
		}
	}
	return true
}
