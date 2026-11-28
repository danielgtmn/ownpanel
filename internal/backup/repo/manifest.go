package repo

import (
	"bytes"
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

// Limits on manifests and the names in them.
const (
	maxEntries     = 50_000_000
	maxPathLen     = 4096
	maxSegmentLen  = 255
	maxLinkLen     = 4096
	maxParts       = 64
	maxPartNameLen = 64
	maxHostLen     = 255
)

// manifest is the stored form of a snapshot (gzip-compressed JSON, sealed
// under the snapshot's name). Field names are part of the format.
type manifest struct {
	Version   int      `json:"version"`
	ID        string   `json:"id"`
	Time      string   `json:"time"` // RFC 3339 with nanoseconds, UTC
	Host      string   `json:"host"`
	Parts     []string `json:"parts"`
	ChunkSize int      `json:"chunk_size"`
	Entries   []entry  `json:"entries"`
}

// entry is one file, folder or link. Entries are sorted by path, which is
// slash-separated and relative, and lies at or below one of the parts.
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

// Snapshot is one backup, read from the target.
type Snapshot struct {
	ID    string
	Time  time.Time
	Host  string
	Parts []string
	// Files, Dirs, Links count the entries; Bytes is the size of all files.
	Files, Dirs, Links int64
	Bytes              int64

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

// Entries returns the entries in path order.
func (s *Snapshot) Entries() iter.Seq[Entry] {
	return func(yield func(Entry) bool) {
		for i := range s.m.Entries {
			if !yield(s.m.Entries[i].public()) {
				return
			}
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

// Snapshot reads, opens and checks one snapshot.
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
	s := &Snapshot{ID: id, Time: mt, Host: m.Host, Parts: m.Parts, m: m}
	for _, e := range m.Entries {
		switch e.Type {
		case typeFile:
			s.Files++
			s.Bytes += e.Size
		case typeDir:
			s.Dirs++
		case typeLink:
			s.Links++
		}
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

// validate checks everything a restore relies on.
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
	if len(m.Parts) == 0 || len(m.Parts) > maxParts {
		return errors.New("bad parts")
	}
	for i, p := range m.Parts {
		if !validPartName(p) || slices.Contains(m.Parts[:i], p) {
			return errors.New("bad parts")
		}
	}
	if m.ChunkSize <= 0 || m.ChunkSize > maxChunkSize {
		return errors.New("bad chunk size")
	}
	if len(m.Entries) > maxEntries {
		return errors.New("too many entries")
	}
	for i := range m.Entries {
		e := &m.Entries[i]
		if !validPath(e.Path) || partOf(m.Parts, e.Path) == "" {
			return fmt.Errorf("bad path %q", e.Path)
		}
		if i > 0 && m.Entries[i-1].Path >= e.Path {
			return errors.New("entries out of order")
		}
		if e.Mode&^0o777 != 0 {
			return fmt.Errorf("bad mode of %q", e.Path)
		}
		switch e.Type {
		case typeFile:
			if e.Size < 0 || e.Link != "" || int64(len(e.Chunks)) != chunkCount(e.Size, m.ChunkSize) {
				return fmt.Errorf("bad file %q", e.Path)
			}
			for _, c := range e.Chunks {
				if !isHex(c, 64) {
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
	}
	return nil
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

// partOf returns the part p lies in, or "".
func partOf(parts []string, p string) string {
	top, _, _ := strings.Cut(p, "/")
	if slices.Contains(parts, top) {
		return top
	}
	return ""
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
