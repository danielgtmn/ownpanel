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
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/apps/appdata"
	"github.com/danielgtmn/ownpanel/internal/sandbox"
)

// The data of apps (#147). Every app has a folder data/<app>/ on the app
// disk with a project of its own (projectDataBase + its slot) and the
// limit root sets for that project; its files/ is mounted into every
// version of the app at apps.DataPath. data/<app>/ belongs to the app's
// root (the first id of its range, mode 0700) and files/ too (0777, so
// every user of the app can write): nobody but the app, and the app user
// inside its namespace, reaches them. The service itself never opens
// anything below data/<app>/: it looks at the folder (statfs reports the
// project's use and limit), and Pack, Unpack and Swap run in the app
// user's namespace through the runtime (`ownpaneld app-data`).
//
// Only root sets quotas. The service writes the limits it wants to
// state/data-quotas ("<slot> <bytes>" per line); ownpanel-apps-data.path
// has ownpanel-apps-setup check them (together never more than the room
// for data, Config.DataBytes) and set them. A version starts only once
// the folder reports its limit.
//
// The data belongs to the app, not to a version: the app keeps its slot
// (its project and id range) as long as it has data, also without any
// version, until the panel removes the data.

// ProjectDataBase is the project of the data of the app in slot 0 (the
// others follow; ownpanel-apps-setup sets their quotas).
const ProjectDataBase = projectDataBase

const (
	projectDataBase = 2000
	dirData         = "data"
	dataQuotasFile  = "data-quotas"
)

// dataQuotaWait is how long the service waits for root to set a limit.
var dataQuotaWait = 20 * time.Second

// appData is the data of one app.
type appData struct {
	key   string
	limit int64
	// created is when the data was claimed.
	created time.Time
	// restoring: a restore runs; holding: its versions are kept stopped
	// while the folders are swapped; removing: the data is being removed;
	// packing counts the copies being read.
	restoring, holding, removing bool
	packing                      int
	message                      string
}

type savedData struct {
	Key     string    `json:"key,omitempty"`
	Limit   int64     `json:"limit"`
	Created time.Time `json:"created,omitempty"`
}

func (w *Worker) dataDir(app string) string   { return w.path(dirData, app) }
func (w *Worker) dataFiles(app string) string { return w.path(dirData, app, "files") }

// dataMountFiles is files/ of an app's data as the container gets it:
// below the mount without programs (Config.DataMount).
func (w *Worker) dataMountFiles(app string) string {
	if w.cfg.DataMount == "" {
		return w.dataFiles(app)
	}
	return filepath.Join(w.cfg.DataMount, dirData, app, "files")
}

func idBaseOf(slot int) int64 { return 1 + int64(slot)*IDsPerApp }

// dataAssignedLocked is how much of the room the limits take, without
// skip's.
func (w *Worker) dataAssignedLocked(skip string) int64 {
	var n int64
	for app, d := range w.data {
		if app != skip {
			n += d.limit
		}
	}
	return n
}

// newDataLimitLocked is the limit of a new app's data: its share of the
// room (the room divided by the number of apps there may be, so every app
// that may exist gets its share), at most DefaultDataBytes; less when
// administrators gave others more, but at least MinDataBytes; 0 when not
// even that is left.
func (w *Worker) newDataLimitLocked() int64 {
	left := w.cfg.DataBytes - w.dataAssignedLocked("")
	limit := min(apps.DefaultDataBytes, w.cfg.DataBytes/int64(w.cfg.MaxApps), left) &^ (1<<20 - 1)
	if limit < apps.MinDataBytes {
		if left >= apps.MinDataBytes {
			return apps.MinDataBytes
		}
		return 0
	}
	return limit
}

// dataQuotasLocked is the content of the limits file.
func (w *Worker) dataQuotasLocked() []byte {
	var lines []string
	for app, d := range w.data {
		if slot, ok := w.slots[app]; ok {
			lines = append(lines, fmt.Sprintf("%d %d", slot, d.limit))
		}
	}
	slices.Sort(lines)
	return []byte(strings.Join(lines, "\n") + "\n")
}

// writeDataQuotasLocked writes the limits file when it changed (a new
// file renamed over the old one: root reads the old or the new one).
func (w *Worker) writeDataQuotasLocked() error {
	data := w.dataQuotasLocked()
	if bytes.Equal(data, w.quotasWritten) {
		return nil
	}
	file := w.path(dirState, dataQuotasFile)
	tmp := file + ".new"
	if err := writeSynced(tmp, data); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, file); err != nil {
		return err
	}
	w.quotasWritten = data
	return nil
}

// dataUsage reads use and limit of an app's data folder (statfs reports
// those of its project); ok false while the folder does not exist.
func (w *Worker) dataUsage(app string) (sandbox.Usage, bool, error) {
	if _, err := os.Lstat(w.dataDir(app)); errors.Is(err, os.ErrNotExist) {
		return sandbox.Usage{}, false, nil
	}
	u, err := w.cfg.Disk.Usage(w.dataDir(app))
	return u, err == nil, err
}

// waitDataLimit waits until the app's folder reports limit (root sets it
// shortly after the limits file changed).
func (w *Worker) waitDataLimit(ctx context.Context, app string, limit int64) error {
	deadline := time.Now().Add(dataQuotaWait)
	for {
		u, ok, err := w.dataUsage(app)
		if err == nil && ok && sandbox.Near(u.TotalBytes, limit) && u.TotalBytes <= limit+limit/50 {
			return nil
		}
		if time.Now().After(deadline) {
			return unavailable(apps.UnavailableDisk, "the size limit of the app's data is not in place (is ownpanel-apps-data.path running? journalctl -u ownpanel-apps-data)")
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(250 * time.Millisecond):
		}
	}
}

// ensureDataDir makes the data folder of an app (new: with its project,
// then given to the app's root) and checks that its limit is in place.
// An existing folder is not touched: the app may have changed the mode or
// owner of its /data.
func (w *Worker) ensureDataDir(ctx context.Context, app string, slot int, limit int64) error {
	if err := os.MkdirAll(w.path(dirData), 0o711); err != nil {
		return err
	}
	// Traversable for the apps' ids, so each app's root reaches its own
	// folder (and only that: data/<app>/ is 0700 and its root's).
	if err := os.Chmod(w.path(dirData), 0o711); err != nil {
		return err
	}
	dir := w.dataDir(app)
	fi, err := os.Lstat(dir)
	switch {
	case errors.Is(err, os.ErrNotExist):
		if err := os.Mkdir(dir, 0o700); err != nil {
			return err
		}
		if err := w.cfg.Disk.SetProject(dir, uint32(projectDataBase+slot)); err != nil {
			return err
		}
		if err := os.Mkdir(w.dataFiles(app), 0o700); err != nil {
			return err
		}
		if err := os.Chmod(w.dataFiles(app), 0o777); err != nil {
			return err
		}
		if err := w.cfg.Runtime.PrepareData(ctx, dir, idBaseOf(slot)); err != nil {
			return fmt.Errorf("giving the data folder to the app: %w", err)
		}
	case err != nil:
		return err
	case !fi.IsDir():
		return fmt.Errorf("%s is not a folder", dir)
	}
	return w.waitDataLimit(ctx, app, limit)
}

// dataInfoLocked is the view of an app's data (usage read by the caller).
func (w *Worker) dataInfoLocked(app string, d *appData) apps.Data {
	out := apps.Data{App: app, Key: d.key, CreatedAt: stamp(d.created), LimitBytes: d.limit, FilesLimit: apps.DataFilesLimit(d.limit), State: apps.DataReady, Message: d.message,
		Engine: w.engineOfLocked(app)}
	if d.restoring {
		out.State = apps.DataRestoring
	}
	return out
}

func (w *Worker) fillUsage(out *apps.Data) {
	u, ok, err := w.dataUsage(out.App)
	switch {
	case err != nil:
		w.log.Warn("reading the use of an app's data", "app", out.App, "err", err)
	case !ok:
		if out.State == apps.DataReady {
			out.State = apps.DataNew
		}
	default:
		out.UsedBytes = max(u.UsedBytes(), 0)
		out.Files = max(u.Files-u.FreeFiles, 0)
		out.FilesLimit = u.Files
	}
}

// DataList returns the data of every app.
func (w *Worker) DataList() []apps.Data {
	w.mu.Lock()
	var out []apps.Data
	for app, d := range w.data {
		out = append(out, w.dataInfoLocked(app, d))
	}
	w.mu.Unlock()
	slices.SortFunc(out, func(a, b apps.Data) int { return strings.Compare(a.App, b.App) })
	for i := range out {
		w.fillUsage(&out[i])
	}
	return out
}

// DataOf returns the data of an app.
func (w *Worker) DataOf(app string) (apps.Data, error) {
	if !apps.ValidApp(app) {
		return apps.Data{}, errorf(statusBadRequest, "the app name is not valid")
	}
	w.mu.Lock()
	d := w.data[app]
	if d == nil {
		w.mu.Unlock()
		return apps.Data{}, errorf(statusNotFound, "the app %s has no data", app)
	}
	out := w.dataInfoLocked(app, d)
	w.mu.Unlock()
	w.fillUsage(&out)
	return out, nil
}

// SetDataLimit changes how much an app's data may hold: at least
// MinDataBytes and what it holds now, at most what the room has left.
func (w *Worker) SetDataLimit(ctx context.Context, app string, limit int64) (apps.Data, error) {
	cur, err := w.DataOf(app)
	if err != nil {
		return cur, err
	}
	limit = (limit + 1<<20 - 1) &^ (1<<20 - 1)
	w.mu.Lock()
	d := w.data[app]
	switch {
	case d == nil:
		w.mu.Unlock()
		return apps.Data{}, errorf(statusNotFound, "the app %s has no data", app)
	case limit < apps.MinDataBytes:
		w.mu.Unlock()
		return apps.Data{}, errorf(statusBadRequest, "the data of an app may hold at least %d MB", apps.MinDataBytes>>20)
	case limit < cur.UsedBytes:
		w.mu.Unlock()
		return apps.Data{}, errorf(statusConflict, "the app holds %d MB of data already; the limit cannot be lower", (cur.UsedBytes+1<<20-1)>>20)
	case limit > w.cfg.DataBytes-w.dataAssignedLocked(app):
		left := w.cfg.DataBytes - w.dataAssignedLocked(app)
		w.mu.Unlock()
		return apps.Data{}, errorf(statusNoSpace, "the room for the data of apps has %d MB left for this app (OWNPANEL_APPS_DATA_SIZE)", left>>20)
	}
	old := d.limit
	d.limit = limit
	if err := w.saveLocked(); err != nil {
		d.limit = old
		w.mu.Unlock()
		return apps.Data{}, fmt.Errorf("saving the limit: %w", err)
	}
	w.mu.Unlock()
	w.log.Info("limit of an app's data changed", "app", app, "bytes", limit)
	if cur.State != apps.DataNew {
		if err := w.waitDataLimit(ctx, app, limit); err != nil {
			return apps.Data{}, err
		}
	}
	return w.DataOf(app)
}

// RemoveData removes an app's data. No version of the app may be known.
func (w *Worker) RemoveData(ctx context.Context, app string) error {
	if !apps.ValidApp(app) {
		return errorf(statusBadRequest, "the app name is not valid")
	}
	w.mu.Lock()
	d := w.data[app]
	switch {
	case d == nil:
		w.mu.Unlock()
		return errorf(statusNotFound, "the app %s has no data", app)
	case w.countVersionsLocked(app) > 0 || w.clearing[app]:
		w.mu.Unlock()
		return errorf(statusConflict, "the app %s still has versions; remove them first", app)
	case d.restoring || d.removing || d.packing > 0:
		w.mu.Unlock()
		return errorf(statusConflict, "the data of %s is being copied or restored; try again in a moment", app)
	case len(w.usersLocked(app)) > 0:
		users := w.usersLocked(app)
		w.mu.Unlock()
		return errorf(statusConflict, "the database %s is still used by %s", app, strings.Join(users, ", "))
	}
	d.removing = true
	w.mu.Unlock()
	// The socket folder of a database goes with its data.
	err := w.cfg.Runtime.RemoveTree(context.WithoutCancel(ctx), w.socketDir(app))
	if err == nil {
		err = w.cfg.Runtime.RemoveTree(context.WithoutCancel(ctx), w.dataDir(app))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	d.removing = false
	if err != nil {
		return err
	}
	delete(w.data, app)
	if w.countVersionsLocked(app) == 0 {
		delete(w.slots, app)
	}
	w.log.Info("data of an app removed", "app", app)
	return w.saveLocked()
}

// beginData marks a copy (pack) or restore of an app's data; the returned
// function ends it.
func (w *Worker) beginData(app string, restore bool) (int, *appData, func(), error) {
	if !apps.ValidApp(app) {
		return 0, nil, nil, errorf(statusBadRequest, "the app name is not valid")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	d := w.data[app]
	slot, ok := w.slots[app]
	switch {
	case d == nil || !ok:
		return 0, nil, nil, errorf(statusNotFound, "the app %s has no data", app)
	case d.restoring || d.removing || (restore && d.packing > 0):
		return 0, nil, nil, errorf(statusConflict, "the data of %s is being copied, restored or removed; try again in a moment", app)
	}
	if restore {
		d.restoring = true
		return slot, d, func() {
			w.mu.Lock()
			d.restoring, d.holding = false, false
			w.notifyLocked()
			w.mu.Unlock()
			w.poke()
		}, nil
	}
	d.packing++
	return slot, d, func() {
		w.mu.Lock()
		d.packing--
		w.mu.Unlock()
	}, nil
}

// PackData writes an app's data as a stream (apps.PathData) to out.
func (w *Worker) PackData(ctx context.Context, app string, out io.Writer) error {
	slot, d, end, err := w.beginData(app, false)
	if err != nil {
		return err
	}
	defer end()
	w.mu.Lock()
	budget := appdata.PackBudget(d.limit, d.key)
	w.mu.Unlock()
	if _, err := os.Lstat(w.dataDir(app)); errors.Is(err, os.ErrNotExist) {
		// No version ran yet: no data.
		return appdata.Empty(out, app, budget.Key)
	}
	return w.cfg.Runtime.PackData(ctx, w.dataFiles(app), app, idBaseOf(slot), budget, out)
}

// RestoreData replaces an app's data with the stream r. The stream is
// written into a new folder next to the data while the app runs (it must
// fit next to the data within the limit); then the app's versions stop,
// the folders are swapped, and the versions start again.
func (w *Worker) RestoreData(ctx context.Context, app string, r io.Reader) (apps.Data, error) {
	if err := w.available(); err != nil {
		return apps.Data{}, err
	}
	slot, d, end, err := w.beginData(app, true)
	if err != nil {
		return apps.Data{}, err
	}
	ended := false
	defer func() {
		if !ended {
			end()
		}
	}()
	fail := func(err error) (apps.Data, error) {
		w.mu.Lock()
		d.message = "restoring the data failed: " + err.Error()
		w.mu.Unlock()
		return apps.Data{}, err
	}
	w.mu.Lock()
	limit := d.limit
	w.mu.Unlock()
	if err := w.ensureDataDir(ctx, app, slot, limit); err != nil {
		return fail(err)
	}
	if err := w.cfg.Runtime.UnpackData(ctx, w.dataDir(app), app, idBaseOf(slot), r); err != nil {
		var u *Unavailable
		if !errors.As(err, &u) {
			err = errorf(statusBadRequest, "%v", err)
		}
		return fail(err)
	}
	// Hold the app's versions: no pass of Reconcile is under way after
	// busy was taken, and none starts one of them while holding is set.
	w.mu.Lock()
	d.holding = true
	var names []string
	for k := range w.versions {
		if k.app == app {
			names = append(names, containerName(k.app, k.version))
		}
	}
	w.mu.Unlock()
	// All at once: each may take its 10 seconds to end.
	w.busy.Lock()
	errs := make(chan error, len(names))
	for _, name := range names {
		go func() { errs <- w.cfg.Runtime.Stop(context.WithoutCancel(ctx), name) }()
	}
	var stopErr error
	for range names {
		if err := <-errs; err != nil {
			stopErr = err
		}
	}
	w.busy.Unlock()
	if stopErr != nil {
		return fail(fmt.Errorf("the app's versions could not be stopped: %v", stopErr))
	}
	if err := w.cfg.Runtime.SwapData(context.WithoutCancel(ctx), w.dataDir(app)); err != nil {
		return fail(err)
	}
	w.mu.Lock()
	d.message = ""
	for k, v := range w.versions {
		if k.app == app && v.desired == apps.DesiredRunning && !v.gone {
			v.retryAt = time.Time{}
			w.setState(v, apps.StateStarting, "")
		}
	}
	w.mu.Unlock()
	w.log.Info("data of an app restored", "app", app)
	end()
	ended = true
	// The data the restore replaced goes while the app runs again; a
	// failure is only a warning (the next start of the service retries).
	// Only old-*: another restore may already be writing restore/.
	go func() {
		if err := w.cfg.Runtime.DropData(context.WithoutCancel(ctx), w.dataDir(app)); err != nil {
			w.log.Warn("removing the data a restore replaced", "app", app, "err", err)
		}
	}()
	return w.DataOf(app)
}

// heldLocked tells whether the versions of app are held stopped.
func (w *Worker) heldLocked(app string) bool {
	d := w.data[app]
	return d != nil && d.holding
}

// claimDataLocked gives a new app its data (or checks the key of the data
// it has). It returns an error for the panel.
func (w *Worker) claimDataLocked(app, key string, since int64) (created bool, _ error) {
	d := w.data[app]
	switch {
	case d == nil:
		limit := w.newDataLimitLocked()
		if limit == 0 {
			return false, errorf(statusNoSpace, "the room for the data of apps is taken by the other apps (raise OWNPANEL_APPS_DATA_SIZE, or lower the limit of another app's data)")
		}
		w.data[app] = &appData{key: key, limit: limit, created: w.cfg.Now()}
		return true, nil
	case d.key == "" && key != "" && (d.created.IsZero() || d.created.Unix() >= since):
		// Data claimed without a key (a version saved before keys
		// existed) takes the first key given, unless it is older than
		// the app it is given for (since: when its site was created;
		// data from before creation times were kept counts as not):
		// then it is an earlier app's, and the panel removes it.
		d.key = key
	case d.key != key:
		return false, errorf(statusConflict, "the data of an earlier app named %s is still there; it is removed first, try again in a moment", app)
	case d.removing:
		return false, errorf(statusConflict, "the data of %s is being removed; try again in a moment", app)
	}
	return false, nil
}

// loadDataLocked takes the saved data of the apps (their slots are
// loaded already); what is not valid is left out.
func (w *Worker) loadDataLocked(saved map[string]savedData) {
	for app, sd := range saved {
		if _, ok := w.slots[app]; !ok || !apps.ValidApp(app) || !apps.ValidDataKey(sd.Key) || sd.Limit < apps.MinDataBytes {
			w.log.Warn("leaving out the data of an app of the state file", "app", app)
			continue
		}
		w.data[app] = &appData{key: sd.Key, limit: sd.Limit, created: sd.Created}
	}
}

// repairData has the runtime put every app's data folder in order (a
// restore or swap may have been cut off when the service stopped).
func (w *Worker) repairData(ctx context.Context) error {
	w.mu.Lock()
	type one struct {
		app  string
		slot int
	}
	var list []one
	for app := range w.data {
		if slot, ok := w.slots[app]; ok {
			list = append(list, one{app, slot})
		}
	}
	w.mu.Unlock()
	for _, o := range list {
		if _, err := os.Lstat(w.dataDir(o.app)); errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err := w.cfg.Runtime.RepairData(ctx, w.dataDir(o.app), idBaseOf(o.slot)); err != nil {
			return fmt.Errorf("putting the data of %s in order: %v", o.app, err)
		}
	}
	return nil
}

// appOfDataDir is the app of its data folder data/<app>.
func appOfDataDir(dir string) string { return filepath.Base(dir) }
