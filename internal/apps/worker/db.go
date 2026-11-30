package worker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// Databases (#239). A version whose spec names an Engine runs that
// engine's server: as the engine's user of the app's id range, with the
// engine's fixed arguments and variables, its files in the app's data
// folder, and its socket in a folder of its own on the app disk:
//
//	sockets/A/   the socket folder of database A: the project of A's data,
//	             owned by the engine's user of A's range, 0755
//
// It is mounted writable at the engine's Socket in A's versions, and
// read-only at apps.SocketsPath/A in the versions of every app that uses A
// (Spec.Uses): those apps can connect to the socket (and must give the
// password), but cannot write there, and see no other file of A. An app
// that does not use A has no mount of it.
//
// A database runs one version at a time: two servers on the same files
// would destroy them (each would take the other's lock file for a stale
// one, they cannot see each other's processes).

const dirSockets = "sockets"

func (w *Worker) socketDir(app string) string { return w.path(dirSockets, app) }

// socketMountDir is a socket folder as containers get it: below the mount
// without programs (Config.DataMount).
func (w *Worker) socketMountDir(app string) string {
	if w.cfg.DataMount == "" {
		return w.socketDir(app)
	}
	return filepath.Join(w.cfg.DataMount, dirSockets, app)
}

// engineOfLocked is the engine of app's versions ("" when it has none, or
// no version is known).
func (w *Worker) engineOfLocked(app string) string {
	for k, v := range w.versions {
		if k.app == app && !v.gone && v.spec.Engine != "" {
			return v.spec.Engine
		}
	}
	return ""
}

// checkSpecLocked checks what a spec says about databases against what the
// service knows: every version of an app has the same engine (or none), a
// database runs one version at a time, and every database it uses exists.
func (w *Worker) checkSpecLocked(app, ver string, spec apps.Spec) error {
	for k, v := range w.versions {
		if k.app != app || k.version == ver || v.gone {
			continue
		}
		if v.spec.Engine != spec.Engine {
			return errorf(statusConflict, "the versions of %s must all be the same kind (a database of one engine, or an app)", app)
		}
		if spec.Engine != "" && v.desired == apps.DesiredRunning {
			return errorf(statusConflict, "the database %s runs version %s; stop or remove it first (a database runs one version at a time)", app, k.version)
		}
	}
	for _, db := range spec.Uses {
		if db == app {
			return errorf(statusBadRequest, "an app cannot use itself as a database")
		}
		if w.engineOfLocked(db) == "" {
			return errorf(statusNotFound, "there is no database %s", db)
		}
	}
	return nil
}

// usersLocked lists the apps whose known versions use the database db.
func (w *Worker) usersLocked(db string) []string {
	var out []string
	for k, v := range w.versions {
		if !v.gone && slices.Contains(v.spec.Uses, db) && !slices.Contains(out, k.app) {
			out = append(out, k.app)
		}
	}
	slices.Sort(out)
	return out
}

// socketsLocked are the socket mounts of a version.
func (w *Worker) socketsLocked(v *version) []SocketMount {
	if e, ok := dbengine.Get(v.spec.Engine); ok {
		return []SocketMount{{Source: w.socketMountDir(v.app), Target: e.Socket, Write: true}}
	}
	var out []SocketMount
	for _, db := range v.spec.Uses {
		out = append(out, SocketMount{Source: w.socketMountDir(db), Target: apps.SocketsPath + "/" + db})
	}
	return out
}

// ensureSocketDir makes the socket folder of the database app (new: with
// the project of its data, given to the engine's user of its range). An
// existing folder is not touched.
func (w *Worker) ensureSocketDir(ctx context.Context, app string) error {
	w.mu.Lock()
	slot, ok := w.slots[app]
	engine := w.engineOfLocked(app)
	w.mu.Unlock()
	dir := w.socketDir(app)
	fi, err := os.Lstat(dir)
	switch {
	case err == nil && fi.IsDir():
		return nil
	case err == nil:
		return fmt.Errorf("%s is not a folder", dir)
	case !errors.Is(err, os.ErrNotExist):
		return err
	}
	e, known := dbengine.Get(engine)
	if !ok || !known {
		return unavailable(apps.UnavailableRuntime, "the database %s does not exist", app)
	}
	// Traversable for the apps' ids, so each reaches the folders mounted
	// into it (and only those: nothing else is below).
	if err := os.MkdirAll(w.path(dirSockets), 0o711); err != nil {
		return err
	}
	if err := os.Chmod(w.path(dirSockets), 0o711); err != nil {
		return err
	}
	tmp := dir + ".new"
	if err := w.cfg.Runtime.RemoveTree(ctx, tmp); err != nil {
		return err
	}
	if err := os.Mkdir(tmp, 0o755); err != nil {
		return err
	}
	// Whatever the database writes there counts against its data.
	if err := w.cfg.Disk.SetProject(tmp, uint32(projectDataBase+slot)); err != nil {
		return err
	}
	if err := os.Chmod(tmp, 0o755); err != nil {
		return err
	}
	if err := w.cfg.Runtime.PrepareSocket(ctx, tmp, idBaseOf(slot)+e.UID); err != nil {
		return fmt.Errorf("giving the socket folder to the database: %w", err)
	}
	return os.Rename(tmp, dir)
}

// ensureSockets makes the socket folders a version needs: its own, or
// those of the databases it uses.
func (w *Worker) ensureSockets(ctx context.Context, v *version) error {
	if v.spec.Engine != "" {
		return w.ensureSocketDir(ctx, v.app)
	}
	for _, db := range v.spec.Uses {
		if _, err := os.Lstat(w.socketDir(db)); err == nil {
			continue
		}
		if err := w.ensureSocketDir(ctx, db); err != nil {
			return err
		}
	}
	return nil
}

// otherContainerOf tells whether have holds a container of another version
// of app.
func otherContainerOf(have map[string]Container, app, ver string) bool {
	prefix := containerName(app, "")
	for name := range have {
		if strings.HasPrefix(name, prefix) && name != containerName(app, ver) {
			return true
		}
	}
	return false
}

// runningEngine is the running version of the database app.
func (w *Worker) runningEngine(app string) (name, engine string, limit int64, err error) {
	if !apps.ValidApp(app) {
		return "", "", 0, errorf(statusBadRequest, "the app name is not valid")
	}
	if err := w.available(); err != nil {
		return "", "", 0, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	known := false
	for k, v := range w.versions {
		if k.app != app || v.gone {
			continue
		}
		known = true
		if v.spec.Engine == "" {
			return "", "", 0, errorf(statusConflict, "%s is not a database", app)
		}
		if v.state == apps.StateRunning {
			if d := w.data[app]; d != nil {
				limit = d.limit
			}
			if d := w.data[app]; d != nil && (d.restoring || d.removing) {
				return "", "", 0, errorf(statusConflict, "the data of %s is being restored or removed; try again in a moment", app)
			}
			return containerName(k.app, k.version), v.spec.Engine, limit, nil
		}
	}
	if !known {
		return "", "", 0, errorf(statusNotFound, "there is no database %s", app)
	}
	return "", "", 0, errorf(statusConflict, "the database %s does not run", app)
}

// Dump writes the engine's dump of the running version of the database
// app to out, at most apps.DumpLimit of its data limit. Nothing of it is
// logged; a dump that fails or is too large is an error (after the first
// byte, the caller cuts the connection).
func (w *Worker) Dump(ctx context.Context, app string, out io.Writer) error {
	name, engine, limit, err := w.runningEngine(app)
	if err != nil {
		return err
	}
	lw := &limitWriter{w: out, n: apps.DumpLimit(limit)}
	res, err := w.cfg.Runtime.Exec(ctx, name, engine, ExecDump, nil, lw)
	switch {
	case lw.over:
		return errorf(statusNoSpace, "the dump of %s is larger than %d MB", app, apps.DumpLimit(limit)>>20)
	case err != nil:
		return err
	case res.Exit != 0:
		return errorf(statusConflict, "the dump of %s failed (exit code %d, %d errors)", app, res.Exit, res.Errors)
	}
	w.log.Info("database dumped", "app", app, "bytes", lw.written)
	return nil
}

// Restore reads a dump from r into the running version of the database
// app: at most its data limit. The engine's errors are counted, never
// kept (they may quote the dump).
func (w *Worker) Restore(ctx context.Context, app string, r io.Reader) error {
	name, engine, limit, err := w.runningEngine(app)
	if err != nil {
		return err
	}
	lr := &limitReader{r: r, n: limit}
	res, err := w.cfg.Runtime.Exec(ctx, name, engine, ExecRestore, lr, nil)
	switch {
	case lr.over:
		return errorf(statusNoSpace, "the dump is larger than the %d MB of the database's data", limit>>20)
	case err != nil:
		return err
	case res.Exit != 0:
		return errorf(statusBadRequest, "restoring the dump into %s failed (exit code %d, %d errors)", app, res.Exit, res.Errors)
	}
	w.log.Info("dump restored into a database", "app", app, "bytes", lr.read, "errors", res.Errors)
	return nil
}

// SetPassword gives the superuser of the running version of the database
// app the password pw (dbengine.ValidPassword), through the engine's fixed
// SetPassword command. The password is only in its standard input, never
// logged; the engine's errors are counted, never kept. The container's
// own variables keep the old one until the panel runs it with the new one.
func (w *Worker) SetPassword(ctx context.Context, app, pw string) error {
	name, engine, _, err := w.runningEngine(app)
	if err != nil {
		return err
	}
	e, _ := dbengine.Get(engine)
	in, ok := e.PasswordInput(pw)
	if !ok {
		return errorf(statusBadRequest, "the password must be %d to %d letters, digits, - and _", dbengine.MinPasswordLen, dbengine.MaxPasswordLen)
	}
	res, err := w.cfg.Runtime.Exec(ctx, name, engine, ExecPassword, bytes.NewReader(in), nil)
	clear(in)
	switch {
	case err != nil:
		return err
	case res.Exit != 0:
		return errorf(statusConflict, "changing the password of %s failed (exit code %d, %d errors)", app, res.Exit, res.Errors)
	}
	w.log.Info("database password changed", "app", app)
	return nil
}

// limitWriter passes on at most n bytes; then it fails.
type limitWriter struct {
	w       io.Writer
	n       int64
	written int64
	over    bool
}

func (l *limitWriter) Write(p []byte) (int, error) {
	if l.written+int64(len(p)) > l.n {
		l.over = true
		return 0, errors.New("the dump is too large")
	}
	n, err := l.w.Write(p)
	l.written += int64(n)
	return n, err
}

// limitReader reads at most n bytes; more is an error, never a silent cut
// (half a dump would be restored as if it were whole).
type limitReader struct {
	r    io.Reader
	n    int64
	read int64
	over bool
}

func (l *limitReader) Read(p []byte) (int, error) {
	if l.over {
		return 0, errors.New("the dump is too large")
	}
	if int64(len(p)) > l.n-l.read+1 {
		p = p[:l.n-l.read+1]
	}
	n, err := l.r.Read(p)
	l.read += int64(n)
	if l.read > l.n {
		l.over = true
		return 0, errors.New("the dump is too large")
	}
	return n, err
}
