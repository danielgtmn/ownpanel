package repo

import (
	"bufio"
	"compress/gzip"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/binary"
	"hash"
	"io"
	"os"
	"path/filepath"
	"strconv"
	"time"
)

// The cache remembers, per target and part, which objects a file was cut
// into, keyed by its path, size, modification time, inode change time and
// inode number (the last two come from the producer as PAX records, see
// PAXChangeTime). A file found there with all of them the same is still
// read from the stream, but not hashed, and its objects are not looked at
// again. Files without the records are never taken from the cache.
//
// So the cache trusts that a file whose size, times and inode did not
// change did not change: a program that rewrites a file and then sets its
// times back still changes the change time. An entry is used only if every
// object it names is on the target, a damaged or missing cache is ignored
// from the damage on, and files changed within two seconds before a backup
// started are not remembered (their times could stay the same through
// another change in the same clock tick).
//
// Each part has its own file, <target id>.<part>.cache, which lists its
// files in tree order: the backup reads it alongside the part's stream,
// which comes in the same order, and holds one record at a time. (Entries
// of a producer that does not write tree order are looked up only while
// they happen to come in order, and only those are remembered.) The file
// is gzip of records, each a length (uvarint), the record and its
// HMAC-SHA256 under a key derived from the naming key, so a record that was
// changed, or belongs to another target, is not used. The first record
// names the format, the part and the chunk size.

const (
	cacheMagic     = "ownpanel-backup-cache 3\n"
	maxCacheRecord = 8 << 20
	cacheRacy      = 2 * time.Second
	cacheKeyInfo   = "ownpanel-backup/v1/local-cache"
)

// cacheRec is what the cache knows of one file.
type cacheRec struct {
	path        string
	size, mtime int64
	ctime       int64
	ino         uint64
	chunks      []objKey
}

func (r *Repo) cacheMAC() hash.Hash {
	key, _ := hkdf.Key(sha256.New, r.nameKey, nil, cacheKeyInfo, 32)
	return hmac.New(sha256.New, key)
}

func (r *Repo) cachePath(part string) string {
	if r.opts.CacheDir == "" {
		return ""
	}
	return filepath.Join(r.opts.CacheDir, r.id+"."+part+".cache")
}

func (r *Repo) cacheHeader(part string) []byte {
	return []byte(cacheMagic + part + "\n" + strconv.Itoa(r.chunkSize))
}

// cacheReader reads a part's cache forward, alongside the part's entries.
// All its methods may be called on nil.
type cacheReader struct {
	f    *os.File
	gz   *gzip.Reader
	br   *bufio.Reader
	mac  hash.Hash
	cur  *cacheRec
	last string
	n    int
}

// openCache opens a part's cache; nil if there is none or it is unusable.
func (r *Repo) openCache(part string) *cacheReader {
	p := r.cachePath(part)
	if p == "" {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	gz, err := gzip.NewReader(bufio.NewReader(f))
	if err != nil {
		f.Close()
		return nil
	}
	c := &cacheReader{f: f, gz: gz, br: bufio.NewReader(gz), mac: r.cacheMAC()}
	if hdr, ok := c.record(); !ok || string(hdr) != string(r.cacheHeader(part)) {
		c.close()
		return nil
	}
	return c
}

func (c *cacheReader) close() {
	if c != nil && c.f != nil {
		c.gz.Close()
		c.f.Close()
		c.f = nil
	}
}

// record reads and verifies the next record.
func (c *cacheReader) record() ([]byte, bool) {
	n, err := binary.ReadUvarint(c.br)
	if err != nil || n > maxCacheRecord {
		return nil, false
	}
	buf := make([]byte, n+sha256.Size)
	if _, err := io.ReadFull(c.br, buf); err != nil {
		return nil, false
	}
	body, sum := buf[:n], buf[n:]
	c.mac.Reset()
	c.mac.Write(body)
	if !hmac.Equal(sum, c.mac.Sum(nil)) {
		return nil, false
	}
	return body, true
}

// next reads the next file; at the end, or at anything wrong, the cache is
// closed and lookups find nothing more.
func (c *cacheReader) next() bool {
	body, ok := c.record()
	var rec *cacheRec
	if ok {
		rec, ok = parseCacheRec(body)
	}
	if !ok || !validPath(rec.path) || (c.n > 0 && cmpPath(c.last, rec.path) >= 0) {
		c.close()
		return false
	}
	c.cur, c.last = rec, rec.path
	c.n++
	return true
}

// lookup returns what the cache knows of p, which must come after the path
// of the last lookup in tree order (else nothing is found).
func (c *cacheReader) lookup(p string) *cacheRec {
	if c == nil {
		return nil
	}
	for {
		if c.cur == nil {
			if c.f == nil || !c.next() {
				return nil
			}
		}
		switch d := cmpPath(c.cur.path, p); {
		case d < 0:
			c.cur = nil
		case d == 0:
			rec := c.cur
			c.cur = nil
			return rec
		default:
			return nil
		}
	}
}

func appendCacheRec(b []byte, rec *cacheRec) []byte {
	b = binary.AppendUvarint(b, uint64(len(rec.path)))
	b = append(b, rec.path...)
	b = binary.AppendVarint(b, rec.size)
	b = binary.AppendVarint(b, rec.mtime)
	b = binary.AppendVarint(b, rec.ctime)
	b = binary.AppendUvarint(b, rec.ino)
	b = binary.AppendUvarint(b, uint64(len(rec.chunks)))
	for _, k := range rec.chunks {
		b = append(b, k[:]...)
	}
	return b
}

func parseCacheRec(b []byte) (*cacheRec, bool) {
	var rec cacheRec
	var bad bool
	uv := func() uint64 {
		v, n := binary.Uvarint(b)
		if n <= 0 {
			bad = true
			return 0
		}
		b = b[n:]
		return v
	}
	sv := func() int64 {
		v, n := binary.Varint(b)
		if n <= 0 {
			bad = true
			return 0
		}
		b = b[n:]
		return v
	}
	n := uv()
	if bad || n > uint64(len(b)) {
		return nil, false
	}
	rec.path, b = string(b[:n]), b[n:]
	rec.size, rec.mtime, rec.ctime, rec.ino = sv(), sv(), sv(), uv()
	nc := uv()
	if bad || nc > maxFileChunks || uint64(len(b)) != nc*32 {
		return nil, false
	}
	rec.chunks = make([]objKey, nc)
	for i := range rec.chunks {
		copy(rec.chunks[i][:], b[i*32:])
	}
	return &rec, true
}

// cacheWriter writes a part's new cache next to the old one; commit puts
// it in place after the snapshot was written. Errors only mean no cache:
// all its methods may be called on nil and after a failure.
type cacheWriter struct {
	r    *Repo
	part string
	tmp  *os.File
	bw   *bufio.Writer
	gz   *gzip.Writer
	mac  hash.Hash
	buf  []byte
	last string
	n    int
	err  error
}

func (r *Repo) newCacheWriter(part string) *cacheWriter {
	if r.opts.CacheDir == "" {
		return nil
	}
	if err := os.MkdirAll(r.opts.CacheDir, 0o700); err != nil {
		return nil
	}
	tmp, err := os.CreateTemp(r.opts.CacheDir, ".cache-*")
	if err != nil {
		return nil
	}
	w := &cacheWriter{r: r, part: part, tmp: tmp, bw: bufio.NewWriter(tmp), mac: r.cacheMAC()}
	w.gz, _ = gzip.NewWriterLevel(w.bw, gzip.BestSpeed)
	w.write(r.cacheHeader(part))
	return w
}

func (w *cacheWriter) write(body []byte) {
	if w.err != nil {
		return
	}
	w.mac.Reset()
	w.mac.Write(body)
	var n [binary.MaxVarintLen64]byte
	if _, err := w.gz.Write(binary.AppendUvarint(n[:0], uint64(len(body)))); err != nil {
		w.err = err
		return
	}
	if _, err := w.gz.Write(body); err != nil {
		w.err = err
		return
	}
	if _, err := w.gz.Write(w.mac.Sum(nil)); err != nil {
		w.err = err
	}
}

// add remembers a file; files that do not come after the last one in tree
// order are left out, so the file stays in order.
func (w *cacheWriter) add(rec *cacheRec) {
	if w == nil || w.err != nil || (w.n > 0 && cmpPath(w.last, rec.path) >= 0) {
		return
	}
	w.buf = appendCacheRec(w.buf[:0], rec)
	if len(w.buf) > maxCacheRecord {
		return
	}
	w.write(w.buf)
	w.last = rec.path
	w.n++
}

// finish completes the file. Its errors are not the backup's: the cache is
// dropped.
func (w *cacheWriter) finish() {
	if w == nil || w.err != nil {
		return
	}
	err := w.gz.Close()
	if err == nil {
		err = w.bw.Flush()
	}
	if err == nil {
		err = w.tmp.Sync()
	}
	if err != nil {
		w.err = err
	}
}

func (w *cacheWriter) commit() {
	if w == nil || w.tmp == nil {
		return
	}
	name := w.tmp.Name()
	if err := w.tmp.Close(); err == nil && w.err == nil {
		if os.Rename(name, w.r.cachePath(w.part)) == nil {
			w.tmp = nil
			return
		}
	}
	os.Remove(name)
	w.tmp = nil
}

func (w *cacheWriter) discard() {
	if w == nil || w.tmp == nil {
		return
	}
	w.tmp.Close()
	os.Remove(w.tmp.Name())
	w.tmp = nil
}
