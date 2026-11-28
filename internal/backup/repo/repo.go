// Package repo is the encrypted, deduplicating backup format that ownpanel
// writes to a backup target (any depot.Store: S3, SFTP, a local directory).
//
// # Format (version 1)
//
// Everything below is part of the stored format and must not change; a new
// format gets a new version in config. testdata/v1 pins it.
//
//	config                         JSON, see below; written once with PutNew
//	objects/<hh>/<64 hex>          a chunk of file content or a page of entries, sealed
//	snapshots/<UTC time>-<16 hex>  the manifest of one backup, sealed
//	locks/<32 hex>                 a writer's lock, sealed; written with PutNew
//
// config is {"format":"ownpanel-backup","version":1,"id":<32 hex>,"key":<b64>}
// where key is the random 32-byte data key sealed with panzerschrank under
// the recovery key and the name "ownpanel-backup/v1/config/<id>".
//
// From the data key, HKDF-SHA256 (no salt) derives the seal key (info
// "ownpanel-backup/v1/seal") for a panzerschrank Box that seals every
// object, manifest and lock under its full name (so a blob only opens under
// the name it was written to), and the naming key (info
// "ownpanel-backup/v1/object-names"). An object's id is HMAC-SHA256 of its
// plain content under the naming key, so equal content is stored once and the
// provider cannot check whether the target holds a known file.
//
// A sealed object is one flag byte (0 plain, 1 deflate) and the data, at
// most 16 MiB unpacked. Files are cut into chunks of the manifest's chunk
// size (8 MiB when written here); every chunk but the last is exactly that
// long, an empty file has none.
//
// A snapshot's manifest is gzip-compressed JSON naming its parts; each part
// lists the ids of its pages ([] for a part without entries). A page is an
// object holding JSON {"entries":[…]}: the part's files, folders and links
// in tree order (see cmpPath), continued across the part's pages. An entry
// is {"path"|"path_b64", "type": "file"|"dir"|"link", "mode", "mtime",
// "size", "link"|"link_b64", "chunks"} (see entryJSON): names are the bytes
// the file system gave, stored as they are when they are valid UTF-8 and
// in base64 (with padding) only when they are not; exactly one of each pair
// is set. mtime is nanoseconds since 1970 in an int64 (1677 to 2262; times
// outside are stored as the nearest end). Pages are cut where a keyed
// hash of an entry's path ends a page (see backupRun.addToPage), so the
// unchanged stretches of a part give the same pages, which are stored once
// like any other object. Readers take pages as they are and never need the
// whole list of entries in memory.
//
// Limits: a path is at most 64 KiB and each of its names at most 255 bytes,
// a link target at most 4096 bytes, none holds a 0 byte; a file has at
// most 225 000 chunks (about 1.7 TiB with 8 MiB chunks), so its entry fits
// in one page. Backup skips and reports entries beyond them.
//
// Snapshot names carry the UTC time ("20060102T150405Z") and a random id.
// Snapshots are written last, after checking that every object they use is
// on the target, so a backup that dies leaves only unreferenced objects,
// which the next prune deletes.
//
// Everything read from a target is treated as hostile: sizes are limited,
// names and manifests strictly validated (nothing may lie below a file or
// a link), and restored files written only below an os.Root.
package repo

import (
	"bytes"
	"context"
	"crypto/hkdf"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/panzerschrank"
)

// Names and strings that are part of the stored format.
const (
	formatName    = "ownpanel-backup"
	formatVersion = 1

	configName        = "config"
	configPurpose     = "ownpanel-backup/v1/config/" // + repository id
	sealKeyInfo       = "ownpanel-backup/v1/seal"
	namingKeyInfo     = "ownpanel-backup/v1/object-names"
	pageKeyInfo       = "ownpanel-backup/v1/page-boundaries"
	objectsPrefix     = "objects/"
	snapshotsPrefix   = "snapshots/"
	locksPrefix       = "locks/"
	snapshotTimeStyle = "20060102T150405Z"

	flagPlain   = 0
	flagDeflate = 1
)

// ChunkSize is how large the pieces are that files are cut into.
const ChunkSize = 8 << 20

// Limits on what is read back from a target.
const (
	maxConfigSize   = 64 << 10
	maxChunkSize    = 16 << 20
	maxManifestSize = 64 << 20
	maxManifestJSON = 256 << 20
	maxLockSize     = 4 << 10
)

var (
	// ErrNoRepository means the target has no config: nothing was set up there.
	ErrNoRepository = errors.New("backup: the target holds no backups (not set up)")
	// ErrExists means Init found a target that is already set up.
	ErrExists = errors.New("backup: the target is already set up")
	// ErrWrongKey means the recovery key does not open the target.
	ErrWrongKey = errors.New("backup: the recovery key does not fit this target")
	// ErrFormat means something on the target is damaged, was changed or is
	// of an unknown format version.
	ErrFormat = errors.New("backup: damaged or unknown data on the target")
	// ErrSnapshotNotFound means there is no snapshot with the given id.
	ErrSnapshotNotFound = errors.New("backup: no such snapshot")
)

// Options configure a Repo. The zero value works.
type Options struct {
	// Host names this server in locks and snapshots; "" means os.Hostname.
	Host string
	// CacheDir keeps the local cache (path, size, times, inode → objects),
	// so unchanged files are not hashed again, and the random id of this
	// installation that lets a crashed writer's lock be taken over at once.
	// "" means neither. The cache holds file names and object ids, not
	// content; it is written 0600.
	CacheDir string
	// Concurrency is how many objects are uploaded at once; 0 means 4.
	Concurrency int
}

// Repo is an opened backup target.
type Repo struct {
	store   depot.Store
	id      string
	box     *panzerschrank.Box
	nameKey []byte
	pageKey []byte
	host    string
	opts    Options

	// For tests.
	chunkSize   int
	pageBits    int
	pageMin     int
	pageMax     int
	now         func() time.Time
	pidAlive    func(pid int) bool
	bootID      func() string
	pidNS       func() string
	lockStale   time.Duration
	lockRefresh time.Duration
	pruneBatch  int
	fileChunks  int
}

type config struct {
	Format  string `json:"format"`
	Version int    `json:"version"`
	ID      string `json:"id"`
	Key     string `json:"key"`
}

// Init sets up an empty target: it writes config with a new random data key
// sealed under key. It refuses a target that is already set up (ErrExists).
func Init(ctx context.Context, store depot.Store, key RecoveryKey, opts Options) (*Repo, error) {
	if key.isZero() {
		return nil, errors.New("backup: empty recovery key")
	}
	id := randomHex(16)
	dataKey := panzerschrank.GenerateKey()
	rbox, err := panzerschrank.New(key.bytes())
	if err != nil {
		return nil, err
	}
	cfg := config{
		Format:  formatName,
		Version: formatVersion,
		ID:      id,
		Key:     base64.StdEncoding.EncodeToString(rbox.Seal(dataKey, configPurpose+id)),
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	err = store.PutNew(ctx, configName, bytes.NewReader(data), int64(len(data)), nil)
	if errors.Is(err, depot.ErrExists) {
		return nil, ErrExists
	}
	if err != nil {
		return nil, fmt.Errorf("backup: write config: %w", err)
	}
	return newRepo(store, id, dataKey, opts)
}

// Open opens a target that Init set up.
func Open(ctx context.Context, store depot.Store, key RecoveryKey, opts Options) (*Repo, error) {
	if key.isZero() {
		return nil, ErrWrongKey
	}
	data, err := readAll(ctx, store, configName, maxConfigSize)
	if errors.Is(err, depot.ErrNotFound) {
		return nil, ErrNoRepository
	}
	if err != nil {
		return nil, fmt.Errorf("backup: read config: %w", err)
	}
	var cfg config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&cfg); err != nil || cfg.Format != formatName {
		return nil, fmt.Errorf("%w: config", ErrFormat)
	}
	if cfg.Version != formatVersion {
		return nil, fmt.Errorf("%w: format version %d is not supported", ErrFormat, cfg.Version)
	}
	if !isHex(cfg.ID, 32) {
		return nil, fmt.Errorf("%w: config", ErrFormat)
	}
	sealed, err := base64.StdEncoding.Strict().DecodeString(cfg.Key)
	if err != nil {
		return nil, fmt.Errorf("%w: config", ErrFormat)
	}
	rbox, err := panzerschrank.New(key.bytes())
	if err != nil {
		return nil, err
	}
	dataKey, err := rbox.Open(sealed, configPurpose+cfg.ID)
	if err != nil {
		return nil, ErrWrongKey
	}
	if len(dataKey) != panzerschrank.KeySize {
		return nil, fmt.Errorf("%w: config", ErrFormat)
	}
	return newRepo(store, cfg.ID, dataKey, opts)
}

func newRepo(store depot.Store, id string, dataKey []byte, opts Options) (*Repo, error) {
	sealKey, err := hkdf.Key(sha256.New, dataKey, nil, sealKeyInfo, 32)
	if err != nil {
		return nil, err
	}
	nameKey, err := hkdf.Key(sha256.New, dataKey, nil, namingKeyInfo, 32)
	if err != nil {
		return nil, err
	}
	pageKey, err := hkdf.Key(sha256.New, dataKey, nil, pageKeyInfo, 32)
	if err != nil {
		return nil, err
	}
	clear(dataKey)
	box, err := panzerschrank.New(sealKey)
	if err != nil {
		return nil, err
	}
	clear(sealKey)
	host := opts.Host
	if host == "" {
		host, _ = os.Hostname()
	}
	if opts.Concurrency <= 0 {
		opts.Concurrency = 4
	}
	return &Repo{
		store: store, id: id, box: box, nameKey: nameKey, pageKey: pageKey, host: host, opts: opts,
		chunkSize:   ChunkSize,
		pageBits:    pageBits,
		pageMin:     pageMin,
		pageMax:     pageMax,
		now:         time.Now,
		pidAlive:    pidAlive,
		bootID:      readBootID,
		pidNS:       readPIDNamespace,
		lockStale:   30 * time.Minute,
		lockRefresh: 5 * time.Minute,
		pruneBatch:  1000,
		fileChunks:  maxFileChunks,
	}, nil
}

// maxObjectSize is how large a sealed object may be: flag, data, nonce
// and tag.
func (r *Repo) maxObjectSize() int64 { return 1 + maxChunkSize + int64(r.box.Overhead()) }

// ID is the random id of the target, fixed when it was set up.
func (r *Repo) ID() string { return r.id }

// readAll reads a whole blob of at most limit bytes.
func readAll(ctx context.Context, store depot.Store, name string, limit int64) ([]byte, error) {
	rc, err := store.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	data, err := io.ReadAll(io.LimitReader(rc, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%w: %s is too large", ErrFormat, name)
	}
	return data, nil
}

func randomHex(n int) string {
	b := make([]byte, n)
	rand.Read(b)
	return hex.EncodeToString(b)
}

// isHex reports whether s is n lower-case hex digits.
func isHex(s string, n int) bool {
	if len(s) != n {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f') {
			return false
		}
	}
	return true
}
