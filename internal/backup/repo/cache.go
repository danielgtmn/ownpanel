package repo

import (
	"bytes"
	"compress/gzip"
	"crypto/hkdf"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"time"
)

// The cache remembers, per target, which objects a file was cut into, keyed
// by its path, size, modification time, inode change time and inode number
// (the last two come from the producer as PAX records, see PAXChangeTime).
// A file found there with all of them the same is still read from the
// stream, but not hashed, and its objects are not looked at again. Files
// without the records are never taken from the cache.
//
// So the cache trusts that a file whose size, times and inode did not
// change did not change: a program that rewrites a file and then sets its
// times back still changes the change time. An entry is used only if every
// object it names is on the target, a damaged or missing cache is ignored,
// and files changed within two seconds before a backup started are not
// remembered (their times could stay the same through another change in
// the same clock tick). The file is gzip of an HMAC-SHA256 (under a key
// derived from the naming key) followed by the JSON it covers, so a cache
// that was changed, or belongs to another target, is not used.

const (
	cacheVersion = 2
	maxCacheSize = 4 << 30
	cacheRacy    = 2 * time.Second
	cacheKeyInfo = "ownpanel-backup/v1/local-cache"
)

func (r *Repo) cacheMAC(body []byte) []byte {
	key, _ := hkdf.Key(sha256.New, r.nameKey, nil, cacheKeyInfo, 32)
	m := hmac.New(sha256.New, key)
	m.Write(body)
	return m.Sum(nil)
}

type cacheFile struct {
	Version   int                   `json:"version"`
	ChunkSize int                   `json:"chunk_size"`
	Files     map[string]cacheEntry `json:"files"`
}

type cacheEntry struct {
	Size   int64    `json:"size"`
	MTime  int64    `json:"mtime"`
	CTime  int64    `json:"ctime"`
	Ino    uint64   `json:"ino"`
	Chunks []string `json:"chunks"`
}

func (r *Repo) cachePath() string {
	if r.opts.CacheDir == "" {
		return ""
	}
	return filepath.Join(r.opts.CacheDir, r.id+".cache")
}

// loadCache returns the cache, empty if there is none or it is unusable.
func (r *Repo) loadCache() map[string]cacheEntry {
	p := r.cachePath()
	if p == "" {
		return nil
	}
	f, err := os.Open(p)
	if err != nil {
		return nil
	}
	defer f.Close()
	gz, err := gzip.NewReader(f)
	if err != nil {
		return nil
	}
	data, err := io.ReadAll(io.LimitReader(gz, maxCacheSize+1))
	if err != nil || len(data) > maxCacheSize || len(data) < sha256.Size {
		return nil
	}
	mac, body := data[:sha256.Size], data[sha256.Size:]
	if !hmac.Equal(mac, r.cacheMAC(body)) {
		return nil
	}
	var c cacheFile
	if err := json.Unmarshal(body, &c); err != nil {
		return nil
	}
	if c.Version != cacheVersion || c.ChunkSize != r.chunkSize {
		return nil
	}
	return c.Files
}

// cacheLookup returns the chunks of a file if the cache knows it unchanged
// and all of its objects are on the target.
func (r *Repo) cacheLookup(c map[string]cacheEntry, known map[objKey]uint8, path string, size, mtime int64, id fileID) ([]string, bool) {
	e, ok := c[path]
	if !ok || e.Size != size || e.MTime != mtime || e.CTime != id.ctime || e.Ino != id.ino || size <= 0 || int64(len(e.Chunks)) != chunkCount(size, r.chunkSize) {
		return nil, false
	}
	for _, id := range e.Chunks {
		if !isHex(id, 64) {
			return nil, false
		}
		if _, ok := known[keyOf(id)]; !ok {
			return nil, false
		}
	}
	return e.Chunks, true
}

// saveCache replaces the cache file (0600), written next to it and renamed.
func (r *Repo) saveCache(files map[string]cacheEntry) error {
	p := r.cachePath()
	if p == "" {
		return nil
	}
	if err := os.MkdirAll(r.opts.CacheDir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(r.opts.CacheDir, ".cache-*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	body, err := json.Marshal(cacheFile{Version: cacheVersion, ChunkSize: r.chunkSize, Files: files})
	if err != nil {
		tmp.Close()
		return err
	}
	gz := gzip.NewWriter(tmp)
	_, err = io.Copy(gz, io.MultiReader(bytes.NewReader(r.cacheMAC(body)), bytes.NewReader(body)))
	if err == nil {
		err = gz.Close()
	}
	if err == nil {
		err = tmp.Sync()
	}
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(tmp.Name(), p)
}
