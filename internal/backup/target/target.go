// Package target holds the settings of a backup target (S3 or S3-compatible
// object storage, an SFTP server such as a Hetzner Storage Box, or a local
// directory) and opens a depot.Store from them.
//
// The settings come from a JSON file (Parse, Load), from environment
// variables (ApplyEnv), or are built by the panel. Config carries secrets
// (keys, passwords): String and GoString leave them out, so a Config may be
// logged; its JSON form keeps them and is meant only for handing the
// settings to the process that talks to the target, or for sealing.
//
// The file is the JSON form of Config, except that an SFTP private key is
// given as private_key_file (read by Load) instead of inline:
//
//	{"type": "s3", "endpoint": "https://fsn1.your-objectstorage.com",
//	 "region": "fsn1", "bucket": "my-backups", "prefix": "server1",
//	 "access_key_id": "…", "secret_access_key": "…"}
//
//	{"type": "sftp", "addr": "u12345.your-storagebox.de:23", "user": "u12345",
//	 "password": "…", "host_keys": ["ssh-ed25519 AAAA…"], "root": "ownpanel"}
//
//	{"type": "local", "dir": "/mnt/backup/ownpanel"}
//
// Unknown fields are refused. A new kind (such as Azure Blob Storage) adds
// its own fields.
package target

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/depot/s3"
	"github.com/danielgtmn/depot/sftp"
)

// Kind is the type of a target.
type Kind string

// The kinds of targets.
const (
	S3    Kind = "s3"
	SFTP  Kind = "sftp"
	Local Kind = "local"
)

// DefaultFile is where the command line looks for the target settings.
const DefaultFile = "/etc/ownpanel/backup-target.json"

// EnvPrefix starts the environment variables ApplyEnv reads: the field name
// in upper case after it, such as OWNPANEL_BACKUP_SECRET_ACCESS_KEY.
const EnvPrefix = "OWNPANEL_BACKUP_"

// Limits on what Parse accepts.
const (
	maxFileSize    = 256 << 10
	maxKeyFileSize = 64 << 10
	maxHostKeys    = 32
)

// Config are the settings of a target. Only the fields of its Kind are
// used. Fields marked secret never appear in String, GoString or errors.
type Config struct {
	Kind Kind `json:"type"`

	// S3: Endpoint is the service's base URL ("" means Amazon S3 in
	// Region); https is required except on a loopback address.
	Endpoint        string `json:"endpoint,omitempty"`
	Region          string `json:"region,omitempty"`
	Bucket          string `json:"bucket,omitempty"`
	Prefix          string `json:"prefix,omitempty"`
	PathStyle       bool   `json:"path_style,omitempty"`
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"` // secret

	// SFTP: Addr is host:port (port 22 if left out). HostKeys are the
	// server's public keys in authorized_keys or known_hosts form; the
	// server must present one of them. PrivateKeyFile is only read from a
	// settings file (Parse puts the key into PrivateKey).
	Addr                 string   `json:"addr,omitempty"`
	User                 string   `json:"user,omitempty"`
	Password             string   `json:"password,omitempty"` // secret
	PrivateKeyFile       string   `json:"private_key_file,omitempty"`
	PrivateKey           string   `json:"private_key,omitempty"`            // secret
	PrivateKeyPassphrase string   `json:"private_key_passphrase,omitempty"` // secret
	HostKeys             []string `json:"host_keys,omitempty"`
	Root                 string   `json:"root,omitempty"`

	// Local: Dir is an absolute directory that must exist.
	Dir string `json:"dir,omitempty"`
}

// envKeys are the fields ApplyEnv reads (host keys and the private key
// come only from the file).
var envKeys = []string{
	"type", "endpoint", "region", "bucket", "prefix", "path_style", "access_key_id",
	"secret_access_key", "addr", "user", "password", "private_key_passphrase", "root", "dir",
}

// secretKeys are the envKeys that hold secrets.
var secretKeys = map[string]bool{"secret_access_key": true, "password": true, "private_key_passphrase": true}

// validRegion reports whether s looks like a region name ([a-z0-9-]+).
func validRegion(s string) bool {
	if s == "" || len(s) > 64 {
		return false
	}
	for _, r := range s {
		if (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' {
			return false
		}
	}
	return true
}

// Parse reads a settings file. private_key_file is read with readFile
// (nil: not allowed); a key inline in the file is refused. The result is
// not validated yet. Errors never quote the file.
func Parse(r io.Reader, readFile func(name string) ([]byte, error)) (Config, error) {
	data, err := io.ReadAll(io.LimitReader(r, maxFileSize+1))
	if err != nil {
		return Config{}, fmt.Errorf("backup target: %w", err)
	}
	if len(data) > maxFileSize {
		return Config{}, errors.New("backup target: the settings are too long")
	}
	var c Config
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&c); err != nil {
		return Config{}, fmt.Errorf("backup target: %s", jsonProblem(err))
	}
	if dec.More() {
		return Config{}, errors.New("backup target: unexpected data after the settings")
	}
	if c.PrivateKey != "" {
		return Config{}, errors.New("backup target: give the SSH key as private_key_file, not inline")
	}
	if len(c.HostKeys) > maxHostKeys {
		return Config{}, errors.New("backup target: too many host_keys")
	}
	if c.PrivateKeyFile != "" {
		if readFile == nil {
			return Config{}, errors.New("backup target: private_key_file is not allowed here")
		}
		key, err := readFile(c.PrivateKeyFile)
		if err != nil {
			return Config{}, fmt.Errorf("backup target: private_key_file: %w", err)
		}
		c.PrivateKey, c.PrivateKeyFile = string(key), ""
	}
	return c, nil
}

// jsonProblem describes a decoding error without quoting the input (a
// value pasted at the wrong place must not end up in a log).
func jsonProblem(err error) string {
	var syn *json.SyntaxError
	var typ *json.UnmarshalTypeError
	switch {
	case errors.As(err, &syn):
		return fmt.Sprintf("not valid JSON (at byte %d)", syn.Offset)
	case errors.As(err, &typ):
		return fmt.Sprintf("%s has the wrong type (want %s)", typ.Field, typ.Type)
	case strings.HasPrefix(err.Error(), "json: unknown field"):
		return "unknown setting (a typo?)"
	case errors.Is(err, io.EOF), errors.Is(err, io.ErrUnexpectedEOF):
		return "the settings are empty or cut off"
	}
	return "not valid settings"
}

func (c *Config) set(k, v string) error {
	switch k {
	case "type":
		c.Kind = Kind(v)
	case "endpoint":
		c.Endpoint = v
	case "region":
		c.Region = v
	case "bucket":
		c.Bucket = v
	case "prefix":
		c.Prefix = v
	case "path_style":
		b, err := strconv.ParseBool(v)
		if err != nil {
			return errors.New("path_style must be true or false")
		}
		c.PathStyle = b
	case "access_key_id":
		c.AccessKeyID = v
	case "secret_access_key":
		c.SecretAccessKey = v
	case "addr":
		c.Addr = v
	case "user":
		c.User = v
	case "password":
		c.Password = v
	case "private_key_passphrase":
		c.PrivateKeyPassphrase = v
	case "root":
		c.Root = v
	case "dir":
		c.Dir = v
	default:
		return errors.New("unknown setting")
	}
	return nil
}

// ApplyEnv sets every setting for which getenv returns a value for
// EnvPrefix plus the key in upper case (OWNPANEL_BACKUP_SECRET_ACCESS_KEY,
// OWNPANEL_BACKUP_PASSWORD, …), over what the file said. Host keys and the
// private key come only from the file.
//
// Values are trimmed of surrounding spaces, except secrets: a password may
// start or end with one.
func (c *Config) ApplyEnv(getenv func(string) string) error {
	for _, k := range envKeys {
		name := EnvPrefix + strings.ToUpper(k)
		v := getenv(name)
		if !secretKeys[k] {
			v = strings.TrimSpace(v)
		}
		if v != "" {
			if err := c.set(k, v); err != nil {
				return fmt.Errorf("backup target: %s: %w", name, err)
			}
		}
	}
	return nil
}

// Load reads the settings file at path, which must belong to the user
// running this (or root) and must not be readable by others (mode 0600),
// since it holds credentials. A private_key_file must be protected the same
// way.
func Load(path string) (Config, error) {
	data, err := readPrivateFile(path, maxFileSize)
	if err != nil {
		return Config{}, err
	}
	return Parse(bytes.NewReader(data), func(name string) ([]byte, error) {
		if !filepath.IsAbs(name) {
			name = filepath.Join(filepath.Dir(path), name)
		}
		return readPrivateFile(name, maxKeyFileSize)
	})
}

// readPrivateFile reads a regular file that only its owner (us or root) can
// read.
func readPrivateFile(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !fi.Mode().IsRegular() {
		return nil, fmt.Errorf("%s is not a regular file", path)
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, fmt.Errorf("%s holds credentials and must not be readable by others (chmod 600 %s)", path, path)
	}
	if err := checkOwner(fi); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s is too large", path)
	}
	return data, nil
}

// Validate checks the settings without contacting the target.
func (c Config) Validate() error {
	var err error
	switch c.Kind {
	case S3:
		err = c.validateS3()
	case SFTP:
		err = c.validateSFTP()
	case Local:
		if c.Dir == "" || !filepath.IsAbs(c.Dir) || filepath.Clean(c.Dir) != c.Dir {
			err = errors.New("dir must be an absolute, clean directory name")
		}
	case "":
		err = errors.New("type is missing (s3, sftp or local)")
	default:
		err = errors.New("unknown type (use s3, sftp or local)")
	}
	if err != nil {
		return fmt.Errorf("backup target: %w", err)
	}
	return nil
}

func (c Config) validateS3() error {
	switch {
	case c.Region == "":
		return errors.New("region is missing")
	case !validRegion(c.Region):
		return errors.New("region may only hold lower-case letters, digits and '-' (such as fsn1 or eu-central-1)")
	case c.Bucket == "":
		return errors.New("bucket is missing")
	case c.AccessKeyID == "" || c.SecretAccessKey == "":
		return errors.New("access_key_id and secret_access_key are required")
	}
	if c.Prefix != "" {
		if err := depot.ValidPrefix(c.Prefix); err != nil {
			return errors.New("prefix is not a valid name (letters, digits, '-', '_', '.', '/')")
		}
	}
	if c.Endpoint != "" {
		u, err := url.Parse(c.Endpoint)
		if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" || u.Fragment != "" {
			return errors.New("endpoint must be a base URL such as https://fsn1.your-objectstorage.com")
		}
		switch u.Scheme {
		case "https":
		case "http":
			if !loopback(u.Hostname()) {
				return errors.New("endpoint must use https (http only on a loopback address, for testing)")
			}
		default:
			return errors.New("endpoint must use https")
		}
	}
	return nil
}

func (c Config) validateSFTP() error {
	switch {
	case c.Addr == "":
		return errors.New("addr is missing")
	case c.User == "":
		return errors.New("user is missing")
	case c.Password == "" && c.PrivateKey == "":
		return errors.New("password or private_key_file is required")
	case len(c.HostKeys) == 0:
		return errors.New("host_keys is required: the server's public key (see ssh-keyscan)")
	}
	host := c.Addr
	if h, _, err := net.SplitHostPort(c.Addr); err == nil {
		host = h
	}
	if host == "" || strings.ContainsAny(host, " /@") {
		return errors.New("addr must be host or host:port")
	}
	if c.Root != "" {
		if err := depot.ValidPrefix(strings.TrimPrefix(c.Root, "/")); err != nil {
			return errors.New("root is not a valid directory name")
		}
	}
	return nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// Store is an opened target. Close it when done. Local and SFTP stores
// also implement depot.TempCleaner (see RemoveTemp).
type Store interface {
	depot.Store
	io.Closer
}

// Open validates the settings and opens the target. For SFTP it connects
// (checking the host key); S3 is contacted only by the first request.
func (c Config) Open(ctx context.Context) (Store, error) {
	if err := c.Validate(); err != nil {
		return nil, err
	}
	switch c.Kind {
	case S3:
		s, err := s3.New(s3.Config{
			Endpoint: c.Endpoint, Region: c.Region, Bucket: c.Bucket, Prefix: c.Prefix,
			PathStyle: c.PathStyle, AccessKeyID: c.AccessKeyID, SecretAccessKey: c.SecretAccessKey,
		})
		if err != nil {
			return nil, fmt.Errorf("backup target: %w", err)
		}
		return nopCloser{s}, nil
	case SFTP:
		s, err := sftp.New(ctx, sftp.Config{
			Addr: c.Addr, User: c.User, Password: c.Password,
			PrivateKey: []byte(c.PrivateKey), PrivateKeyPassphrase: c.PrivateKeyPassphrase,
			HostKeys: slices.Clone(c.HostKeys), Root: c.Root,
		})
		if err != nil {
			return nil, fmt.Errorf("backup target: %w", err)
		}
		return s, nil
	default:
		s, err := local.New(c.Dir)
		if err != nil {
			return nil, fmt.Errorf("backup target: %w", err)
		}
		return s, nil
	}
}

// RemoveTemp deletes temporary files that uploads cut off by a crash left
// on the target more than a day ago, if the store keeps such files (local,
// SFTP); it returns how many it deleted. Call it before a backup or prune.
func RemoveTemp(ctx context.Context, s depot.Store) (int, error) {
	tc, ok := s.(depot.TempCleaner)
	if !ok {
		return 0, nil
	}
	return tc.RemoveTemp(ctx, 24*time.Hour)
}

type nopCloser struct{ depot.Store }

func (nopCloser) Close() error { return nil }

// String describes the target without secrets, such as
// "s3 bucket my-backups/server1 at https://fsn1.your-objectstorage.com".
func (c Config) String() string {
	switch c.Kind {
	case S3:
		where := c.Bucket
		if c.Prefix != "" {
			where += "/" + c.Prefix
		}
		endpoint := c.Endpoint
		if endpoint == "" {
			endpoint = "Amazon S3 " + c.Region
		}
		return fmt.Sprintf("s3 bucket %s at %s", where, endpoint)
	case SFTP:
		root := c.Root
		if root == "" {
			root = "~"
		}
		return fmt.Sprintf("sftp %s@%s in %s", c.User, c.Addr, root)
	case Local:
		return "local directory " + c.Dir
	}
	return "backup target of unknown type"
}

// GoString keeps secrets out of %#v.
func (c Config) GoString() string { return "target.Config{" + c.String() + "}" }
