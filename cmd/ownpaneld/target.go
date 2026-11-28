package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"

	"github.com/danielgtmn/depot"
	"github.com/danielgtmn/depot/local"
	"github.com/danielgtmn/depot/s3"
	"github.com/danielgtmn/depot/sftp"
)

// TODO(#160): replace with the target settings package of the backup to a
// target, so that backup and restore read the same file.

// targetSettings is a backup target's settings file (JSON, mode 0600).
type targetSettings struct {
	Type string `json:"type"` // "s3", "sftp" or "local"

	// s3
	Endpoint        string `json:"endpoint,omitempty"`
	Region          string `json:"region,omitempty"`
	Bucket          string `json:"bucket,omitempty"`
	Prefix          string `json:"prefix,omitempty"`
	PathStyle       bool   `json:"path_style,omitempty"`
	AccessKeyID     string `json:"access_key_id,omitempty"`
	SecretAccessKey string `json:"secret_access_key,omitempty"`

	// sftp
	Addr           string   `json:"addr,omitempty"`
	User           string   `json:"user,omitempty"`
	Password       string   `json:"password,omitempty"`
	PrivateKeyFile string   `json:"private_key_file,omitempty"`
	HostKeys       []string `json:"host_keys,omitempty"`
	Root           string   `json:"root,omitempty"`

	// local
	Dir string `json:"dir,omitempty"`
}

// openTarget opens a backup target: a local folder, or a settings file.
func openTarget(ctx context.Context, target string) (depot.Store, func(), error) {
	fi, err := os.Stat(target)
	if err != nil {
		return nil, nil, fmt.Errorf("backup target: %w", err)
	}
	if fi.IsDir() {
		s, err := local.New(target)
		if err != nil {
			return nil, nil, err
		}
		return s, func() { s.Close() }, nil
	}
	if fi.Mode().Perm()&0o077 != 0 {
		return nil, nil, fmt.Errorf("backup target: %s holds credentials and must be readable only by its owner (chmod 600)", target)
	}
	data, err := readSmall(target, 64<<10)
	if err != nil {
		return nil, nil, fmt.Errorf("backup target: %w", err)
	}
	var t targetSettings
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&t); err != nil {
		return nil, nil, fmt.Errorf("backup target: %s: %w", target, err)
	}
	switch t.Type {
	case "local":
		if t.Dir == "" {
			return nil, nil, errors.New("backup target: local needs dir")
		}
		s, err := local.New(t.Dir)
		if err != nil {
			return nil, nil, err
		}
		return s, func() { s.Close() }, nil
	case "s3":
		s, err := s3.New(s3.Config{
			Endpoint: t.Endpoint, Region: t.Region, Bucket: t.Bucket, Prefix: t.Prefix, PathStyle: t.PathStyle,
			AccessKeyID: t.AccessKeyID, SecretAccessKey: t.SecretAccessKey,
		})
		if err != nil {
			return nil, nil, err
		}
		return s, func() {}, nil
	case "sftp":
		cfg := sftp.Config{Addr: t.Addr, User: t.User, Password: t.Password, HostKeys: t.HostKeys, Root: t.Root}
		if len(t.HostKeys) == 0 {
			return nil, nil, errors.New("backup target: sftp needs host_keys (the server's host key, e.g. from ssh-keyscan)")
		}
		if t.PrivateKeyFile != "" {
			if cfg.PrivateKey, err = readSmall(t.PrivateKeyFile, 64<<10); err != nil {
				return nil, nil, fmt.Errorf("backup target: %w", err)
			}
		}
		s, err := sftp.New(ctx, cfg)
		if err != nil {
			return nil, nil, err
		}
		return s, func() { s.Close() }, nil
	default:
		return nil, nil, fmt.Errorf("backup target: unknown type %q (s3, sftp or local)", t.Type)
	}
}

func readSmall(name string, limit int64) ([]byte, error) {
	f, err := os.Open(name)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is too large", name)
	}
	return b, nil
}
