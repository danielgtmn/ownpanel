package worker

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"net"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// apiError is an answer to the panel that is not a success.
type apiError struct {
	status int
	msg    string
}

func (e *apiError) Error() string { return e.msg }

func errorf(status int, format string, args ...any) error {
	return &apiError{status, fmt.Sprintf(format, args...)}
}

const (
	statusBadRequest  = 400
	statusNotFound    = 404
	statusConflict    = 409
	statusTooMany     = 429
	statusUnavailable = 503
	statusNoSpace     = 507
)

// Status describes the service.
func (w *Worker) Status() apps.Status {
	w.mu.Lock()
	st := apps.Status{
		Available:      w.ready,
		Runtime:        w.info.Name,
		Apps:           len(w.slots),
		MaxApps:        w.cfg.MaxApps,
		DefaultLimits:  w.defaults,
		MaxLimits:      w.maxima,
		AppBytes:       w.cfg.AppBytes,
		ImagesBytes:    w.cfg.ImagesBytes,
		AppImagesBytes: w.cfg.AppImagesBytes,
		DataBytes:      w.cfg.DataBytes,
		PublicFirst:    w.cfg.FirstPublic,
		PublicLast:     w.cfg.LastPublic,
	}
	st.DataAssignedBytes = w.dataAssignedLocked("")
	for _, v := range w.versions {
		switch v.state {
		case apps.StateRunning:
			st.Running++
		case apps.StateCrashLoop, apps.StateFailed:
			st.Failing++
		}
		if v.health.state == apps.HealthUnhealthy {
			st.Unhealthy++
		}
	}
	if w.down != nil {
		st.Reason, st.Detail = w.down.Reason, w.down.Detail
	}
	w.mu.Unlock()
	if u, err := w.cfg.Disk.Usage(w.cfg.Work); err == nil {
		st.DiskBytes, st.FreeBytes = u.TotalBytes, u.FreeBytes
	}
	return st
}

func (w *Worker) view(v *version) apps.Instance {
	in := apps.Instance{
		App: v.app, Version: v.version, Image: v.spec.Image, Port: v.spec.Port,
		Desired: v.desired, State: v.state,
		Since: stamp(v.since), StartedAt: stamp(v.started), RetryAt: stamp(v.retryAt),
		Restarts: v.restarts, ExitCode: v.exitCode, OutOfMemory: v.oom, Message: v.message,
		Limits: v.spec.Limits,
		Health: v.health.state, HealthSince: stamp(v.health.since), HealthFailures: v.health.failures, HealthMessage: v.health.message,
		LongUnhealthy: v.health.state == apps.HealthUnhealthy && w.cfg.Now().Sub(v.health.since) >= apps.UnhealthyLong,
	}
	if v.spec.Public != nil {
		in.PublicPort = v.spec.Public.Port
	}
	if v.state == apps.StateRunning {
		in.Usage = w.usageOf(v.app, v.version)
	}
	// Only a running version has an address: the port of one that does not
	// run may be taken by someone else.
	if v.state == apps.StateRunning {
		in.Upstream = net.JoinHostPort("127.0.0.1", strconv.Itoa(v.hostPort))
	}
	return in
}

func stamp(t time.Time) string {
	if t.IsZero() {
		return ""
	}
	return t.UTC().Format(time.RFC3339)
}

func checkNames(app, ver string) error {
	if !apps.ValidApp(app) {
		return errorf(statusBadRequest, "the app name is not valid")
	}
	if !apps.ValidVersion(ver) {
		return errorf(statusBadRequest, "the version is not valid")
	}
	return nil
}

func (w *Worker) getLocked(app, ver string) (*version, error) {
	v := w.versions[key{app, ver}]
	if v == nil || v.gone {
		return nil, errorf(statusNotFound, "there is no version %s of the app %s", ver, app)
	}
	return v, nil
}

// List returns every version, by app and version.
func (w *Worker) List() []apps.Instance {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make([]apps.Instance, 0, len(w.versions))
	for _, v := range w.versions {
		if !v.gone {
			out = append(out, w.view(v))
		}
	}
	slices.SortFunc(out, func(a, b apps.Instance) int {
		return strings.Compare(a.App+"/"+a.Version, b.App+"/"+b.Version)
	})
	return out
}

// Get returns one version.
func (w *Worker) Get(app, ver string) (apps.Instance, error) {
	if err := checkNames(app, ver); err != nil {
		return apps.Instance{}, err
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	v, err := w.getLocked(app, ver)
	if err != nil {
		return apps.Instance{}, err
	}
	return w.view(v), nil
}

// RunVersion makes a version run as spec says (see apps.Client.Run) and
// waits until it started, could not start, or StartWait passed.
func (w *Worker) RunVersion(ctx context.Context, app, ver string, spec apps.Spec) (apps.Instance, error) {
	if err := checkNames(app, ver); err != nil {
		return apps.Instance{}, err
	}
	if err := spec.Validate(); err != nil {
		return apps.Instance{}, errorf(statusBadRequest, "%v", err)
	}
	if err := w.available(); err != nil {
		return apps.Instance{}, err
	}
	has, err := w.cfg.Runtime.HasImage(ctx, spec.Image)
	if err != nil {
		return apps.Instance{}, err
	}
	if !has {
		return apps.Instance{}, errorf(statusNotFound, "the app service holds no image %s", spec.Image)
	}
	if err := w.checkImageBudget(ctx, app, ver, spec.Image); err != nil {
		return apps.Instance{}, err
	}
	var oldImage string

	w.mu.Lock()
	limits, err := spec.Limits.Resolve(w.defaults, w.maxima)
	if err != nil {
		w.mu.Unlock()
		return apps.Instance{}, errorf(statusBadRequest, "%v", err)
	}
	spec.Limits = limits
	spec.Env, spec.Secrets = maps.Clone(spec.Env), maps.Clone(spec.Secrets)
	if w.clearing[app] {
		w.mu.Unlock()
		return apps.Instance{}, errorf(statusConflict, "the app %s is being removed; try again in a moment", app)
	}
	if _, ok := w.slots[app]; !ok && w.freeSlotLocked() < 0 {
		w.mu.Unlock()
		return apps.Instance{}, errorf(statusTooMany, "this server runs at most %d apps", w.cfg.MaxApps)
	}
	if err := w.checkSpecLocked(app, ver, spec); err != nil {
		w.mu.Unlock()
		return apps.Instance{}, err
	}
	if err := w.checkPublicLocked(app, spec); err != nil {
		w.mu.Unlock()
		return apps.Instance{}, err
	}
	created, err := w.claimDataLocked(app, spec.DataKey, spec.DataSince)
	if err != nil {
		w.mu.Unlock()
		return apps.Instance{}, err
	}
	undo := func() {
		if created {
			delete(w.data, app)
		}
		w.mu.Unlock()
	}
	v := w.versions[key{app, ver}]
	switch {
	case v != nil && v.gone:
		undo()
		return apps.Instance{}, errorf(statusConflict, "version %s of %s is being removed; try again in a moment", ver, app)
	case v != nil && v.desired == apps.DesiredRunning && sameSpec(v.spec, spec):
		// Asked for what runs (or is being started) already.
		out := w.view(v)
		w.mu.Unlock()
		return out, nil
	case v != nil && v.desired == apps.DesiredRunning && sameContainer(v.spec, spec):
		// Only the health check or the allowed networks changed: no new
		// container (root's filter takes the networks from the allow file
		// saveLocked writes).
		v.spec.Health = spec.Health
		v.spec.Public = spec.Public
		w.resetHealthLocked(v, v.started)
		if v.state != apps.StateRunning {
			clearHealthLocked(v)
		}
		err := w.saveLocked()
		out := w.view(v)
		w.mu.Unlock()
		if err != nil {
			return apps.Instance{}, fmt.Errorf("saving what should run: %w", err)
		}
		return out, nil
	case v != nil:
		if v.spec.Image != spec.Image {
			oldImage = v.spec.Image
		}
		v.replace = v.state != apps.StateStopped
		v.spec, v.desired = spec, apps.DesiredRunning
		w.resetLocked(v)
	default:
		if n := w.countVersionsLocked(app); n >= apps.MaxVersionsPerApp {
			undo()
			return apps.Instance{}, errorf(statusTooMany, "the app %s has %d versions already; remove one first", app, n)
		}
		if _, ok := w.slots[app]; !ok {
			slot := w.freeSlotLocked()
			if slot < 0 {
				undo()
				return apps.Instance{}, errorf(statusTooMany, "this server runs at most %d apps", w.cfg.MaxApps)
			}
			w.slots[app] = slot
		}
		port := w.freePortLocked()
		if port < 0 {
			undo()
			return apps.Instance{}, errorf(statusTooMany, "all %d ports for apps are taken", w.cfg.LastPort-w.cfg.FirstPort+1)
		}
		v = &version{app: app, version: ver, spec: spec, desired: apps.DesiredRunning, hostPort: port}
		w.versions[key{app, ver}] = v
		w.resetLocked(v)
	}
	if err := w.saveLocked(); err != nil {
		w.mu.Unlock()
		return apps.Instance{}, fmt.Errorf("saving what should run: %w", err)
	}
	w.mu.Unlock()
	w.log.Info("app version to run", "app", app, "version", ver, "image", spec.Image)
	w.poke()
	in, err := w.await(ctx, app, ver, func(v *version) bool {
		return !v.replace && v.state != apps.StateStarting
	})
	if oldImage != "" && err == nil && in.State != apps.StateStarting {
		w.pruneImage(ctx, oldImage)
	}
	return in, err
}

// checkImageBudget: the images the versions of an app run (each of which
// Podman keeps a copy of with the app's user ids, so it costs its full
// size once per app) must fit into the app's share of the images area,
// AppImagesBytes: no single app can fill the area for the others. The
// images themselves can only arrive through the service's owner (loaded,
// later built, #142); containers cannot write to them (read-only root,
// image volumes in memory).
func (w *Worker) checkImageBudget(ctx context.Context, app, ver, image string) error {
	imgs, err := w.cfg.Runtime.Images(ctx)
	if err != nil {
		return err
	}
	size := map[string]int64{}
	for _, img := range imgs {
		size[img.ID] = img.Bytes
	}
	used := map[string]bool{image: true}
	w.mu.Lock()
	for k, v := range w.versions {
		if k.app == app && k.version != ver {
			used[v.spec.Image] = true
		}
	}
	w.mu.Unlock()
	w.keptImages(app, used)
	var total int64
	for id := range used {
		total += size[id]
	}
	if total > w.cfg.AppImagesBytes {
		return errorf(statusNoSpace, "the images of the versions of %s would take %d MB, more than the %d MB an app may use; remove a version first", app, total>>20, w.cfg.AppImagesBytes>>20)
	}
	return nil
}

// pruneImage removes an image no version uses any more, with the copies
// Podman keeps of it for the apps' user ids. An image no version ever used
// (loaded for later) stays.
func (w *Worker) pruneImage(ctx context.Context, id string) {
	w.mu.Lock()
	for _, v := range w.versions {
		if v.spec.Image == id {
			w.mu.Unlock()
			return
		}
	}
	w.mu.Unlock()
	if w.imageKept(id) {
		return
	}
	if err := w.cfg.Runtime.RemoveImage(context.WithoutCancel(ctx), id); err != nil {
		w.log.Warn("removing an image no version uses", "image", id, "err", err)
		return
	}
	w.log.Info("removed an image no version uses", "image", id)
}

func (w *Worker) resetLocked(v *version) {
	v.retryAt, v.backoff, v.crashes = time.Time{}, 0, nil
	v.exitCode, v.oom, v.message = 0, false, ""
	w.setState(v, apps.StateStarting, "")
}

// sameSpec: nothing about the container would change.
func sameSpec(a, b apps.Spec) bool {
	norm := func(m map[string]string) map[string]string {
		if len(m) == 0 {
			return nil
		}
		return m
	}
	a.Env, a.Secrets = norm(a.Env), norm(a.Secrets)
	b.Env, b.Secrets = norm(b.Env), norm(b.Secrets)
	if len(a.Uses) == 0 {
		a.Uses = nil
	}
	if len(b.Uses) == 0 {
		b.Uses = nil
	}
	for _, s := range []*apps.Spec{&a, &b} {
		if s.Public != nil && len(s.Public.Allow) == 0 {
			p := *s.Public
			p.Allow = nil
			s.Public = &p
		}
	}
	return reflect.DeepEqual(a, b)
}

// sameContainer: the two specs make the same container (they may differ
// in their health check).
func sameContainer(a, b apps.Spec) bool {
	a.Health, b.Health = nil, nil
	for _, s := range []*apps.Spec{&a, &b} {
		if s.Public != nil {
			p := *s.Public
			p.Allow = nil
			s.Public = &p
		}
	}
	return sameSpec(a, b)
}

func (w *Worker) countVersionsLocked(app string) int {
	n := 0
	for k := range w.versions {
		if k.app == app {
			n++
		}
	}
	return n
}

func (w *Worker) freeSlotLocked() int {
	used := map[int]bool{}
	for _, s := range w.slots {
		used[s] = true
	}
	for s := range w.cfg.MaxApps {
		if !used[s] {
			return s
		}
	}
	return -1
}

// freePortLocked hands out ports in turn, starting after the one handed out
// last, so a port that was just freed goes to another version only once
// all others were used: a web server config that still names the old
// version's port (until the panel catches up) does not reach another app.
func (w *Worker) freePortLocked() int {
	used := map[int]bool{}
	for _, v := range w.versions {
		used[v.hostPort] = true
	}
	n := w.cfg.LastPort - w.cfg.FirstPort + 1
	if w.lastPort == 0 {
		// After a restart: go on after the highest port in use.
		for p := range used {
			w.lastPort = max(w.lastPort, p)
		}
	}
	start := w.lastPort + 1
	if start < w.cfg.FirstPort || start > w.cfg.LastPort {
		start = w.cfg.FirstPort
	}
	for i := range n {
		p := w.cfg.FirstPort + (start-w.cfg.FirstPort+i)%n
		if !used[p] {
			w.lastPort = p
			return p
		}
	}
	return -1
}

func (w *Worker) available() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.ready {
		return errorf(statusUnavailable, "apps are unavailable on this server: %s", w.down.Detail)
	}
	return nil
}

// await waits until done says the version is where it should be, it is
// removed, ctx ends or StartWait passed, and returns its state.
func (w *Worker) await(ctx context.Context, app, ver string, done func(*version) bool) (apps.Instance, error) {
	timeout := time.NewTimer(w.cfg.StartWait)
	defer timeout.Stop()
	for {
		w.mu.Lock()
		v, err := w.getLocked(app, ver)
		if err != nil {
			w.mu.Unlock()
			return apps.Instance{}, err
		}
		out := w.view(v)
		if done(v) {
			w.mu.Unlock()
			return out, nil
		}
		ch := w.changed
		w.mu.Unlock()
		select {
		case <-ch:
		case <-ctx.Done():
			return out, nil
		case <-timeout.C:
			return out, nil
		}
	}
}

// StopVersion stops a version and keeps it, stopped.
func (w *Worker) StopVersion(ctx context.Context, app, ver string) (apps.Instance, error) {
	if err := checkNames(app, ver); err != nil {
		return apps.Instance{}, err
	}
	w.mu.Lock()
	v, err := w.getLocked(app, ver)
	if err != nil {
		w.mu.Unlock()
		return apps.Instance{}, err
	}
	if v.desired != apps.DesiredStopped {
		v.desired = apps.DesiredStopped
		v.retryAt = time.Time{}
		if err := w.saveLocked(); err != nil {
			w.mu.Unlock()
			return apps.Instance{}, fmt.Errorf("saving what should run: %w", err)
		}
	}
	w.mu.Unlock()
	w.poke()
	return w.await(ctx, app, ver, func(v *version) bool { return v.state == apps.StateStopped })
}

// StartVersion runs a stopped version again.
func (w *Worker) StartVersion(ctx context.Context, app, ver string) (apps.Instance, error) {
	if err := checkNames(app, ver); err != nil {
		return apps.Instance{}, err
	}
	if err := w.available(); err != nil {
		return apps.Instance{}, err
	}
	w.mu.Lock()
	v, err := w.getLocked(app, ver)
	if err != nil {
		w.mu.Unlock()
		return apps.Instance{}, err
	}
	if v.desired != apps.DesiredRunning {
		v.desired = apps.DesiredRunning
		w.resetLocked(v)
		if err := w.saveLocked(); err != nil {
			w.mu.Unlock()
			return apps.Instance{}, fmt.Errorf("saving what should run: %w", err)
		}
	}
	w.mu.Unlock()
	w.poke()
	return w.await(ctx, app, ver, func(v *version) bool { return v.state != apps.StateStarting })
}

// RemoveVersion stops a version and forgets it with its log; the last
// version of an app takes the app's folder and slot with it. Until its
// container is really gone, its id range and port stay taken: a new app
// never gets those of a container that still runs.
func (w *Worker) RemoveVersion(ctx context.Context, app, ver string) error {
	return w.removeVersion(ctx, app, ver, false)
}

// ForgetVersion is RemoveVersion for a version whose image stays kept, so
// it can be run again later (apps.Client.Forget). A version that only
// keeps an image is fine.
func (w *Worker) ForgetVersion(ctx context.Context, app, ver string) error {
	err := w.removeVersion(ctx, app, ver, true)
	var e *apiError
	if errors.As(err, &e) && e.status == statusNotFound && w.keepsImage(app, ver) {
		return nil
	}
	return err
}

// keepsImage tells whether the version keeps an image.
func (w *Worker) keepsImage(app, ver string) bool {
	w.images.mu.Lock()
	defer w.images.mu.Unlock()
	_, ok := w.keptLocked()[keptKey(app, ver)]
	return ok
}

func (w *Worker) removeVersion(ctx context.Context, app, ver string, keepImage bool) error {
	if err := checkNames(app, ver); err != nil {
		return err
	}
	var kept string
	if !keepImage {
		// For good: the log kept of it when it failed goes too.
		w.dropFailedLog(app, ver)
		var err error
		if kept, err = w.releaseImage(app, ver); err != nil {
			return err
		}
	}
	if kept != "" {
		defer w.pruneImage(context.WithoutCancel(ctx), kept)
	}
	w.mu.Lock()
	v, err := w.getLocked(app, ver)
	if err != nil {
		w.mu.Unlock()
		if kept != "" {
			return nil // it only kept an image
		}
		return err
	}
	// A version let go while it is not up failed: the end of its log is
	// kept, so why can still be read (failedlogs.go).
	src := logSource{k: key{app, ver}, secrets: secretValues(v.spec), logBytes: v.spec.Limits.LogBytes}
	failed := keepImage && !(v.state == apps.StateRunning && v.health.state == apps.HealthHealthy)
	v.gone, v.desired, v.retryAt = true, apps.DesiredStopped, time.Time{}
	if err := w.saveLocked(); err != nil {
		w.mu.Unlock()
		return fmt.Errorf("saving what should run: %w", err)
	}
	w.mu.Unlock()
	w.log.Info("app version removed", "app", app, "version", ver)
	w.poke()

	// Wait until the pass forgot it, which it does once its container is
	// gone.
	deadline := time.Now().Add(w.cfg.StartWait)
	for {
		w.mu.Lock()
		forgotten := w.versions[key{app, ver}] != v
		ch := w.changed
		w.mu.Unlock()
		if forgotten {
			break
		}
		if time.Now().After(deadline) || ctx.Err() != nil {
			return errorf(statusConflict, "version %s of %s could not be stopped yet; it is removed as soon as it is", ver, app)
		}
		select {
		case <-ch:
		case <-ctx.Done():
		case <-time.After(time.Second):
		}
	}
	if failed {
		w.keepFailedLog(src)
	}
	w.removeLogs(app, ver)
	w.pruneImage(ctx, v.spec.Image)
	w.mu.Lock()
	last := w.countVersionsLocked(app) == 0 && !w.clearing[app]
	if last {
		w.clearing[app] = true
	}
	w.mu.Unlock()
	if !last {
		return nil
	}
	err = w.cfg.Runtime.RemoveTree(context.WithoutCancel(ctx), w.appDir(app))
	if _, lerr := os.Lstat(w.tlsDir(app)); err == nil && lerr == nil {
		// The certificate and key of a database go with its last version.
		err = w.cfg.Runtime.RemoveTree(context.WithoutCancel(ctx), w.tlsDir(app))
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	delete(w.clearing, app)
	if err != nil {
		return err
	}
	if w.countVersionsLocked(app) == 0 && w.data[app] == nil {
		delete(w.slots, app)
		return w.saveLocked()
	}
	return nil
}

// Images lists the images the service holds.
func (w *Worker) Images(ctx context.Context) ([]apps.Image, error) {
	imgs, err := w.cfg.Runtime.Images(ctx)
	w.addKept(imgs)
	return imgs, err
}
