package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/netip"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// Exposing a database on a public port (#240). A database version whose
// spec has a Public is published on that port of every address of the
// server (Podman's port forwarder, in the runtime's control group), on
// top of its port on the loopback. The engine then listens on TCP in its
// container with TLS required (dbengine.Engine.PublicArgs), its
// certificate and key in a folder of its own on the app disk:
//
//	tls/A/   the engine's TLS files of database A (PostgreSQL: cert.pem,
//	         key.pem, pg_hba.conf; MongoDB: server.pem, key and
//	         certificate), owned by the engine's user of A's range (key
//	         0600, folder 0700), mounted read-only at the engine's TLS
//	         folder
//
// Root's packet filter lets connections to a public port reach only a
// socket of the runtime's control group, only from the networks the
// spec allows, at a bounded rate per source. The service writes those
// networks to state/public-allow ("<port> <prefix>" per line, everyone as
// 0.0.0.0/0 and ::/0); ownpanel-apps-public.path has ownpanel-apps-setup
// check that file (ownpaneld apps-public-allow) and load it into the
// filter. A port not in the file is closed for everyone.

const (
	dirTLS          = "tls"
	publicAllowFile = "public-allow"
)

func (w *Worker) tlsDir(app string) string { return w.path(dirTLS, app) }

// tlsMountDir is the TLS folder as containers get it: below the mount
// without programs (Config.DataMount).
func (w *Worker) tlsMountDir(app string) string {
	if w.cfg.DataMount == "" {
		return w.tlsDir(app)
	}
	return filepath.Join(w.cfg.DataMount, dirTLS, app)
}

// publicEnabled tells whether this server exposes databases at all.
func (c Config) publicEnabled() bool { return c.FirstPublic != 0 }

// validatePublic checks the public range of the configuration.
func (c Config) validatePublic() error {
	if !c.publicEnabled() {
		if c.LastPublic != 0 {
			return errors.New("the public port range has no first port")
		}
		return nil
	}
	switch {
	case c.FirstPublic < 1024 || c.LastPublic > 65535 || c.LastPublic < c.FirstPublic:
		return errors.New("the public port range must be within 1024-65535")
	case c.FirstPublic <= c.LastPort && c.LastPublic >= c.FirstPort:
		return errors.New("the public port range must not overlap the ports of apps")
	}
	return nil
}

// checkPublicLocked checks the public port of a spec against the range and
// the other apps: a port belongs to one app (its versions may share it, a
// database runs one at a time).
func (w *Worker) checkPublicLocked(app string, spec apps.Spec) error {
	p := spec.Public
	if p == nil {
		return nil
	}
	if !w.cfg.publicEnabled() {
		return errorf(statusConflict, "this server does not expose databases (install.sh --db-public-ports turns it on)")
	}
	if p.Port < w.cfg.FirstPublic || p.Port > w.cfg.LastPublic {
		return errorf(statusBadRequest, "the public port must be within %d-%d", w.cfg.FirstPublic, w.cfg.LastPublic)
	}
	for k, v := range w.versions {
		if k.app != app && !v.gone && v.spec.Public != nil && v.spec.Public.Port == p.Port {
			return errorf(statusConflict, "the public port %d is taken by %s", p.Port, k.app)
		}
	}
	return nil
}

// publicAllowLocked is the content of the allow file: the allowed networks
// of every version that should run with a public port.
func (w *Worker) publicAllowLocked() []byte {
	var lines []string
	for _, v := range w.versions {
		if v.gone || v.desired != apps.DesiredRunning || v.spec.Public == nil {
			continue
		}
		allow := v.spec.Public.Allow
		if len(allow) == 0 {
			allow = []netip.Prefix{netip.MustParsePrefix("0.0.0.0/0"), netip.MustParsePrefix("::/0")}
		}
		for _, a := range allow {
			lines = append(lines, fmt.Sprintf("%d %s", v.spec.Public.Port, a.Masked()))
		}
	}
	slices.Sort(lines)
	lines = slices.Compact(lines)
	if len(lines) == 0 {
		return []byte{}
	}
	return []byte(strings.Join(lines, "\n") + "\n")
}

// writePublicAllowLocked writes the allow file when it changed (a new file
// renamed over the old one: root reads the old or the new one).
func (w *Worker) writePublicAllowLocked() error {
	data := w.publicAllowLocked()
	if w.allowWritten != nil && bytes.Equal(data, w.allowWritten) {
		return nil
	}
	file := w.path(dirState, publicAllowFile)
	tmp := file + ".new"
	if err := writeSynced(tmp, data); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		return err
	}
	w.allowWritten = data
	return nil
}

// ensureTLS writes the TLS folder of a database version that is exposed
// (anew at every start: a new certificate is a new container), and
// removes it for one that is not.
func (w *Worker) ensureTLS(ctx context.Context, v *version) error {
	e, ok := dbengine.Get(v.spec.Engine)
	if !ok {
		return nil
	}
	dir := w.tlsDir(v.app)
	if v.spec.Public == nil {
		if _, err := os.Lstat(dir); errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return w.cfg.Runtime.RemoveTree(ctx, dir)
	}
	w.mu.Lock()
	slot, known := w.slots[v.app]
	w.mu.Unlock()
	if !known {
		return unavailable(apps.UnavailableRuntime, "the database %s does not exist", v.app)
	}
	// Traversable for the apps' ids, so the runtime reaches the folder
	// it mounts (nothing else is below, and each folder is closed).
	if err := os.MkdirAll(w.path(dirTLS), 0o711); err != nil {
		return err
	}
	if err := os.Chmod(w.path(dirTLS), 0o711); err != nil {
		return err
	}
	tmp := dir + ".new"
	if err := w.cfg.Runtime.RemoveTree(ctx, tmp); err != nil {
		return err
	}
	if err := os.Mkdir(tmp, 0o700); err != nil {
		return err
	}
	// Counted against the database's data, like its socket folder.
	if err := w.cfg.Disk.SetProject(tmp, uint32(projectDataBase+slot)); err != nil {
		return err
	}
	key := v.spec.Public.Key
	if e.KeyWithCert {
		key = strings.TrimRight(key, "\n") + "\n" + v.spec.Public.Cert
	}
	for _, f := range []struct {
		name, content string
		mode          os.FileMode
	}{
		{e.CertFile, v.spec.Public.Cert, 0o644},
		{e.KeyFile, key, 0o600},
		{e.HBAFile, e.HBA, 0o644},
	} {
		if f.name == "" {
			continue
		}
		if err := writeSynced(filepath.Join(tmp, f.name), []byte(f.content)); err != nil {
			return fmt.Errorf("writing the TLS files of the database: %w", err)
		}
		if err := os.Chmod(filepath.Join(tmp, f.name), f.mode); err != nil {
			return err
		}
	}
	if err := w.cfg.Runtime.PrepareTLS(ctx, tmp, idBaseOf(slot)+e.UID); err != nil {
		return fmt.Errorf("giving the TLS files to the database: %w", err)
	}
	if err := w.cfg.Runtime.RemoveTree(ctx, dir); err != nil {
		return err
	}
	return os.Rename(tmp, dir)
}

// publicStartLocked is how the runtime exposes a version (nil: not).
func (w *Worker) publicStartLocked(v *version) *PublicStart {
	if v.spec.Public == nil || v.spec.Engine == "" {
		return nil
	}
	return &PublicStart{Port: v.spec.Public.Port, TLS: w.tlsMountDir(v.app)}
}
