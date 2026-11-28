// Package target holds the settings of a backup target (S3 or S3-compatible
// object storage, an SFTP server such as a Hetzner Storage Box, or a local
// directory) and opens a depot.Store from them.
//
// The settings come from a file (Parse, Load) in a simple "key = value"
// format, from environment variables (ApplyEnv), or are built by the panel.
// Config carries secrets (keys, passwords): String and GoString leave them
// out, so a Config may be logged; its JSON form keeps them and is meant
// only for handing the settings to the process that uploads, or for sealing.
//
// The file format:
//
//	# comment
//	kind = s3                 # s3, sftp or local
//
//	# s3
//	endpoint = https://fsn1.your-objectstorage.com   # empty: Amazon S3
//	region = fsn1
//	bucket = my-backups
//	prefix = server1          # optional
//	path_style = false        # true for MinIO
//	access_key_id = …
//	secret_access_key = …
//
//	# sftp
//	address = u12345.your-storagebox.de:23
//	user = u12345
//	password = …              # or private_key_file
//	private_key_file = /etc/ownpanel/backup-target-ssh-key
//	private_key_passphrase = …   # optional
//	host_key = ssh-ed25519 AAAA…   # required; repeatable
//	root = backups/server1    # optional; must exist
//
//	# local
//	path = /mnt/backup/ownpanel
//
// Keys are lower case; values run to the end of the line, surrounding
// spaces removed. A key may appear once, except host_key.
package target

import (
	"bufio"
	"bytes"
	"context"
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
const DefaultFile = "/etc/ownpanel/backup-target.conf"

// EnvPrefix starts the environment variables ApplyEnv reads: the key in
// upper case after it, such as OWNPANEL_BACKUP_SECRET_ACCESS_KEY.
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
	Kind Kind `json:"kind"`

	// S3: Endpoint is the service's base URL ("" means Amazon S3 in
	// Region); https is required except on a loopback address.
	Endpoint        string `json:"endpoint,omitempty"`
	Region          string `json:"region,omitempty"`
	Bucket          string `json:"bucket,omitempty"`
	Prefix          string `json:"prefix,omitempty"`
	PathStyle       bool   `json:"path_style,omitempty"`
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"` // secret

	// SFTP: Address is host:port (port 22 if left out). HostKeys are the
	// server's public keys in authorized_keys or known_hosts form; the
	// server must present one of them.
	Address              string   `json:"address,omitempty"`
	User                 string   `json:"user,omitempty"`
	Password             string   `json:"password,omitempty"`               // secret
	PrivateKey           string   `json:"private_key,omitempty"`            // secret
	PrivateKeyPassphrase string   `json:"private_key_passphrase,omitempty"` // secret
	HostKeys             []string `json:"host_keys,omitempty"`
	Root                 string   `json:"root,omitempty"`

	// Local: Path is an absolute directory that must exist.
	Path string `json:"path,omitempty"`
}

// keys of the file format; the value is whether it may repeat.
var keys = map[string]bool{
	"kind": false, "endpoint": false, "region": false, "bucket": false, "prefix": false,
	"path_style": false, "access_key_id": false, "secret_access_key": false,
	"address": false, "user": false, "password": false, "private_key_file": false,
	"private_key_passphrase": false, "host_key": true, "root": false, "path": false,
}

// envKeys are the keys ApplyEnv reads (private_key_file is read by Load,
// host keys come only from the file).
var envKeys = []string{
	"kind", "endpoint", "region", "bucket", "prefix", "path_style", "access_key_id",
	"secret_access_key", "address", "user", "password", "private_key_passphrase", "root", "path",
}

// Parse reads settings in the file format. private_key_file is read with
// readFile (nil: not allowed). The result is not validated yet.
func Parse(r io.Reader, readFile func(name string) ([]byte, error)) (Config, error) {
	var c Config
	seen := map[string]bool{}
	sc := bufio.NewScanner(io.LimitReader(r, maxFileSize+1))
	sc.Buffer(make([]byte, 0, 4096), maxFileSize+1)
	n, total := 0, 0
	for sc.Scan() {
		n++
		total += len(sc.Bytes()) + 1
		if total > maxFileSize {
			return Config{}, errors.New("backup target: the settings are too long")
		}
		line := strings.TrimSpace(sc.Text())
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		k, v = strings.TrimSpace(k), strings.TrimSpace(v)
		if !ok || k == "" {
			return Config{}, fmt.Errorf("backup target: line %d: expected key = value", n)
		}
		repeat, known := keys[k]
		if !known {
			return Config{}, fmt.Errorf("backup target: line %d: unknown setting (a typo?)", n)
		}
		if seen[k] && !repeat {
			return Config{}, fmt.Errorf("backup target: line %d: %s is set twice", n, k)
		}
		seen[k] = true
		if k == "private_key_file" {
			if readFile == nil {
				return Config{}, fmt.Errorf("backup target: line %d: private_key_file is not allowed here", n)
			}
			key, err := readFile(v)
			if err != nil {
				return Config{}, fmt.Errorf("backup target: private_key_file: %w", err)
			}
			c.PrivateKey = string(key)
			continue
		}
		if err := c.set(k, v); err != nil {
			return Config{}, fmt.Errorf("backup target: line %d: %w", n, err)
		}
	}
	if err := sc.Err(); err != nil {
		if errors.Is(err, bufio.ErrTooLong) {
			return Config{}, errors.New("backup target: the settings are too long")
		}
		return Config{}, fmt.Errorf("backup target: %w", err)
	}
	return c, nil
}

func (c *Config) set(k, v string) error {
	switch k {
	case "kind":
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
	case "address":
		c.Address = v
	case "user":
		c.User = v
	case "password":
		c.Password = v
	case "private_key_passphrase":
		c.PrivateKeyPassphrase = v
	case "host_key":
		if len(c.HostKeys) >= maxHostKeys {
			return errors.New("too many host keys")
		}
		c.HostKeys = append(c.HostKeys, v)
	case "root":
		c.Root = v
	case "path":
		c.Path = v
	default:
		return errors.New("unknown setting")
	}
	return nil
}

// ApplyEnv sets every setting for which getenv returns a value for
// EnvPrefix plus the key in upper case (OWNPANEL_BACKUP_SECRET_ACCESS_KEY,
// OWNPANEL_BACKUP_PASSWORD, …), over what the file said. Host keys and the
// private key come only from the file.
func (c *Config) ApplyEnv(getenv func(string) string) error {
	for _, k := range envKeys {
		name := EnvPrefix + strings.ToUpper(k)
		if v := strings.TrimSpace(getenv(name)); v != "" {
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
		if c.Path == "" || !filepath.IsAbs(c.Path) || filepath.Clean(c.Path) != c.Path {
			err = errors.New("path must be an absolute, clean directory name")
		}
	case "":
		err = errors.New("kind is missing (s3, sftp or local)")
	default:
		err = errors.New("unknown kind (use s3, sftp or local)")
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
	case c.Address == "":
		return errors.New("address is missing")
	case c.User == "":
		return errors.New("user is missing")
	case c.Password == "" && c.PrivateKey == "":
		return errors.New("password or private_key_file is required")
	case len(c.HostKeys) == 0:
		return errors.New("host_key is required: the server's public key (see ssh-keyscan)")
	}
	host := c.Address
	if h, _, err := net.SplitHostPort(c.Address); err == nil {
		host = h
	}
	if host == "" || strings.ContainsAny(host, " /@") {
		return errors.New("address must be host or host:port")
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

// Store is an opened target. Close it when done.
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
			Addr: c.Address, User: c.User, Password: c.Password,
			PrivateKey: []byte(c.PrivateKey), PrivateKeyPassphrase: c.PrivateKeyPassphrase,
			HostKeys: slices.Clone(c.HostKeys), Root: c.Root,
		})
		if err != nil {
			return nil, fmt.Errorf("backup target: %w", err)
		}
		return s, nil
	default:
		s, err := local.New(c.Path)
		if err != nil {
			return nil, fmt.Errorf("backup target: %w", err)
		}
		return nopCloser{s}, nil
	}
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
		return fmt.Sprintf("sftp %s@%s in %s", c.User, c.Address, root)
	case Local:
		return "local directory " + c.Path
	}
	return "backup target of unknown kind"
}

// GoString keeps secrets out of %#v.
func (c Config) GoString() string { return "target.Config{" + c.String() + "}" }
