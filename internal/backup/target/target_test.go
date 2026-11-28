package target

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/depot"
)

const secret = "very-secret-value-123"

func parse(t *testing.T, text string) (Config, error) {
	t.Helper()
	return Parse(strings.NewReader(text), func(name string) ([]byte, error) {
		if name == "/keys/id" {
			return []byte("PRIVATE " + secret), nil
		}
		return nil, os.ErrNotExist
	})
}

func TestParseS3(t *testing.T) {
	c, err := parse(t, `{
  "type": "s3",
  "endpoint": "https://fsn1.your-objectstorage.com",
  "region": "fsn1",
  "bucket": "backups",
  "prefix": "server1/ownpanel",
  "path_style": true,
  "access_key_id": "AKID",
  "secret_access_key": "`+secret+`"
}`)
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != S3 || c.Endpoint != "https://fsn1.your-objectstorage.com" || c.Region != "fsn1" || c.Bucket != "backups" ||
		c.Prefix != "server1/ownpanel" || !c.PathStyle || c.AccessKeyID != "AKID" || c.SecretAccessKey != secret {
		t.Fatalf("got %#v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestParseSFTP(t *testing.T) {
	c, err := parse(t, `{"type": "sftp",
  "addr": "u12345.your-storagebox.de:23", "user": "u12345",
  "private_key_file": "/keys/id", "private_key_passphrase": "`+secret+`",
  "host_keys": ["[u12345.your-storagebox.de]:23 ssh-ed25519 AAAAC3NzaC1lZDI1NTE5AAAAIA", "ssh-rsa AAAAB3NzaC1yc2E"],
  "root": "backups"}`)
	if err != nil {
		t.Fatal(err)
	}
	if c.Kind != SFTP || c.Addr != "u12345.your-storagebox.de:23" || c.User != "u12345" || c.PrivateKeyFile != "" ||
		c.PrivateKey != "PRIVATE "+secret || len(c.HostKeys) != 2 || c.Root != "backups" {
		t.Fatalf("got %#v", c)
	}
	if err := c.Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestParseErrors(t *testing.T) {
	for _, tc := range []struct{ text, want string }{
		{`{"type": "s3"} {}`, "unexpected data"},
		{`type = s3`, "not valid JSON"},
		{`{"type": "s3", "acess_key_id": "x"}`, "unknown setting"},
		{`{"type": "s3", "` + secret + `": "x"}`, "unknown setting"},
		{`{"type": "s3", "password": "` + secret + ``, "cut off"},
		{`{"path_style": "` + secret + `"}`, "path_style has the wrong type"},
		{`{"private_key_file": "/nope"}`, "private_key_file"},
		{`{"private_key": "` + secret + `"}`, "not inline"},
		{``, "empty"},
	} {
		_, err := parse(t, tc.text)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: got %v, want %q", tc.text, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%q: error shows the secret: %v", tc.text, err)
		}
	}
	if _, err := Parse(strings.NewReader(`{"private_key_file": "x"}`), nil); err == nil {
		t.Error("private_key_file without readFile was accepted")
	}
	if _, err := Parse(strings.NewReader(`{"root": "`+strings.Repeat("x", maxFileSize)+`"}`), nil); err == nil {
		t.Error("a huge file was accepted")
	}
}

func TestValidate(t *testing.T) {
	s3 := Config{Kind: S3, Region: "r", Bucket: "b", AccessKeyID: "a", SecretAccessKey: secret}
	sftp := Config{Kind: SFTP, Addr: "h:23", User: "u", Password: secret, HostKeys: []string{"ssh-ed25519 AAAA"}}
	for _, tc := range []struct {
		name string
		c    Config
		want string
	}{
		{"no type", Config{}, "type is missing"},
		{"bad type", Config{Kind: secret}, "unknown type"},
		{"s3 no region", with(s3, func(c *Config) { c.Region = "" }), "region"},
		{"s3 region upper case", with(s3, func(c *Config) { c.Region = "EU" }), "region"},
		{"s3 region slash", with(s3, func(c *Config) { c.Region = "eu/../x" }), "region"},
		{"s3 region space", with(s3, func(c *Config) { c.Region = "eu central" }), "region"},
		{"s3 no bucket", with(s3, func(c *Config) { c.Bucket = "" }), "bucket"},
		{"s3 no secret", with(s3, func(c *Config) { c.SecretAccessKey = "" }), "secret_access_key"},
		{"s3 http", with(s3, func(c *Config) { c.Endpoint = "http://s3.example.com" }), "https"},
		{"s3 ftp", with(s3, func(c *Config) { c.Endpoint = "ftp://s3.example.com" }), "https"},
		{"s3 path", with(s3, func(c *Config) { c.Endpoint = "https://s3.example.com/bucket" }), "base URL"},
		{"s3 user", with(s3, func(c *Config) { c.Endpoint = "https://a:" + secret + "@s3.example.com" }), "base URL"},
		{"s3 prefix", with(s3, func(c *Config) { c.Prefix = "../x" }), "prefix"},
		{"sftp no host key", with(sftp, func(c *Config) { c.HostKeys = nil }), "host_keys is required"},
		{"sftp no auth", with(sftp, func(c *Config) { c.Password = "" }), "password or private_key_file"},
		{"sftp no user", with(sftp, func(c *Config) { c.User = "" }), "user"},
		{"sftp bad address", with(sftp, func(c *Config) { c.Addr = "user@host" }), "addr"},
		{"sftp bad root", with(sftp, func(c *Config) { c.Root = "a/../b" }), "root"},
		{"local relative", Config{Kind: Local, Dir: "backups"}, "absolute"},
		{"local unclean", Config{Kind: Local, Dir: "/a/../b"}, "absolute"},
	} {
		err := tc.c.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: got %v, want %q", tc.name, err, tc.want)
		}
		if err != nil && strings.Contains(err.Error(), secret) {
			t.Errorf("%s: error shows the secret: %v", tc.name, err)
		}
	}
	for _, ok := range []Config{
		s3,
		with(s3, func(c *Config) { c.Endpoint = "http://127.0.0.1:9000" }),
		with(s3, func(c *Config) { c.Endpoint = "http://localhost:9000/" }),
		with(s3, func(c *Config) { c.Region = "eu-central-1" }),
		sftp,
		with(sftp, func(c *Config) { c.Addr = "host" }),
		with(sftp, func(c *Config) { c.Root = "/srv/backups" }),
		{Kind: Local, Dir: "/mnt/backup"},
	} {
		if err := ok.Validate(); err != nil {
			t.Errorf("%v: %v", ok, err)
		}
	}
}

func with(c Config, f func(*Config)) Config {
	c.HostKeys = append([]string(nil), c.HostKeys...)
	f(&c)
	return c
}

func TestNoSecretsInStrings(t *testing.T) {
	for _, c := range []Config{
		{Kind: S3, Region: "r", Bucket: "b", AccessKeyID: "a", SecretAccessKey: secret},
		{Kind: SFTP, Addr: "h", User: "u", Password: secret, PrivateKey: secret, PrivateKeyPassphrase: secret, HostKeys: []string{"k"}},
	} {
		for _, s := range []string{c.String(), fmt.Sprint(c), fmt.Sprintf("%v %+v %#v %s", c, c, c, c), fmt.Sprint(&c)} {
			if strings.Contains(s, secret) {
				t.Errorf("secret in %q", s)
			}
		}
	}
	// The JSON form keeps them: it is what the uploading process gets.
	c := Config{Kind: S3, SecretAccessKey: secret}
	data, _ := json.Marshal(c)
	var back Config
	if err := json.Unmarshal(data, &back); err != nil || back.SecretAccessKey != secret {
		t.Fatalf("JSON round trip: %v %v", err, back.SecretAccessKey == secret)
	}
}

func TestApplyEnv(t *testing.T) {
	c := Config{Kind: S3, Region: "r", Bucket: "b", AccessKeyID: "from-file"}
	env := map[string]string{
		"OWNPANEL_BACKUP_SECRET_ACCESS_KEY": secret,
		"OWNPANEL_BACKUP_ACCESS_KEY_ID":     " from-env ",
		"OWNPANEL_BACKUP_PATH_STYLE":        "true",
	}
	if err := c.ApplyEnv(func(k string) string { return env[k] }); err != nil {
		t.Fatal(err)
	}
	if c.SecretAccessKey != secret || c.AccessKeyID != "from-env" || !c.PathStyle || c.Region != "r" {
		t.Fatalf("got %+v", c)
	}
	// Secrets are taken as they are; a password may start or end with a space.
	env["OWNPANEL_BACKUP_SECRET_ACCESS_KEY"] = " " + secret + " "
	env["OWNPANEL_BACKUP_PASSWORD"] = "pass "
	env["OWNPANEL_BACKUP_PRIVATE_KEY_PASSPHRASE"] = "\tphrase"
	if err := c.ApplyEnv(func(k string) string { return env[k] }); err != nil {
		t.Fatal(err)
	}
	if c.SecretAccessKey != " "+secret+" " || c.Password != "pass " || c.PrivateKeyPassphrase != "\tphrase" {
		t.Fatalf("secrets were changed: %q %q %q", c.SecretAccessKey, c.Password, c.PrivateKeyPassphrase)
	}
	env["OWNPANEL_BACKUP_PATH_STYLE"] = "nope"
	if err := c.ApplyEnv(func(k string) string { return env[k] }); err == nil {
		t.Fatal("bad value accepted")
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	key := filepath.Join(dir, "id")
	if err := os.WriteFile(key, []byte("KEY"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "target.conf")
	text := `{"type": "sftp", "addr": "h", "user": "u", "private_key_file": "id", "host_keys": ["ssh-ed25519 AAAA"]}`
	if err := os.WriteFile(conf, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(conf)
	if err != nil {
		t.Fatal(err)
	}
	if c.PrivateKey != "KEY" {
		t.Fatalf("private key %q", c.PrivateKey)
	}

	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(conf); err == nil || !strings.Contains(err.Error(), "readable by others") {
		t.Fatalf("readable key file: %v", err)
	}
	if err := os.Chmod(conf, 0o640); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(conf); err == nil || !strings.Contains(err.Error(), "chmod 600") {
		t.Fatalf("readable settings: %v", err)
	}
	if _, err := Load(filepath.Join(dir, "missing")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("missing file: %v", err)
	}
	if _, err := Load(dir); err == nil {
		t.Fatal("a directory was accepted")
	}
}

func TestOpenLocal(t *testing.T) {
	dir := t.TempDir()
	s, err := Config{Kind: Local, Dir: dir}.Open(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx := context.Background()
	if err := s.Put(ctx, "a/b", bytes.NewReader([]byte("hi")), 2, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a", "b")); err != nil {
		t.Fatal(err)
	}
	if _, err := (Config{Kind: Local, Dir: filepath.Join(dir, "missing")}).Open(ctx); err == nil {
		t.Fatal("missing directory opened")
	}
	if _, err := (Config{Kind: S3}).Open(ctx); err == nil {
		t.Fatal("invalid settings opened")
	}
	var _ depot.Store = s
}

func TestRemoveTemp(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	s, err := Config{Kind: Local, Dir: dir}.Open(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	old := filepath.Join(dir, depot.ReservedPrefix+"cut-off")
	fresh := filepath.Join(dir, depot.ReservedPrefix+"running")
	for _, f := range []string{old, fresh} {
		if err := os.WriteFile(f, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	long := time.Now().Add(-48 * time.Hour)
	os.Chtimes(old, long, long)
	n, err := RemoveTemp(ctx, s)
	if err != nil || n != 1 {
		t.Fatalf("removed %d: %v", n, err)
	}
	if _, err := os.Stat(fresh); err != nil {
		t.Fatal("a recent temporary file was removed")
	}
	if n, err := RemoveTemp(ctx, nopCloser{}); n != 0 || err != nil {
		t.Fatalf("store without temporary files: %d %v", n, err)
	}
}
