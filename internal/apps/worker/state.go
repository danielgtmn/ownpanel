package worker

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// What should run is kept in state/apps.json on the app disk (mode 0600,
// the service's user only), so apps come back after the service or the
// server restarts, also while the panel is stopped. It holds the variables
// of every version: Podman keeps them in the containers' configuration in
// the same user's storage anyway. The panel's database stays the source of
// truth: the panel tells the service again what should run (#143).

const stateFile = "apps.json"

// maxStateBytes bounds the file (every version with its variables).
const maxStateBytes = 64 << 20

type savedVersion struct {
	App      string    `json:"app"`
	Version  string    `json:"version"`
	Spec     apps.Spec `json:"spec"`
	Desired  string    `json:"desired"`
	HostPort int       `json:"host_port"`
}

type savedState struct {
	// Slots is the slot of every app: its disk project and id range.
	Slots    map[string]int `json:"slots"`
	Versions []savedVersion `json:"versions"`
	// Data is the data of every app that has some (#147).
	Data map[string]savedData `json:"data,omitempty"`
}

func (w *Worker) statePath() string { return w.path(dirState, stateFile) }

// load reads the state once, when the service prepares. Anything that is
// not valid is left out (and logged), never run.
func (w *Worker) load() error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.loaded {
		return nil
	}
	f, err := os.Open(w.statePath())
	if errors.Is(err, os.ErrNotExist) {
		w.loaded = true
		return nil
	}
	if err != nil {
		return err
	}
	defer f.Close()
	var st savedState
	if err := json.NewDecoder(io.LimitReader(f, maxStateBytes)).Decode(&st); err != nil {
		return fmt.Errorf("%s is not readable: %v", w.statePath(), err)
	}
	usedSlot := map[int]bool{}
	for app, slot := range st.Slots {
		if !apps.ValidApp(app) || slot < 0 || slot >= w.cfg.MaxApps || usedSlot[slot] {
			w.log.Warn("leaving out an app of the state file", "app", app)
			continue
		}
		usedSlot[slot] = true
		w.slots[app] = slot
	}
	w.loadDataLocked(st.Data)
	usedPort := map[int]bool{}
	for _, sv := range st.Versions {
		_, hasSlot := w.slots[sv.App]
		switch {
		case !apps.ValidApp(sv.App) || !apps.ValidVersion(sv.Version) || !hasSlot,
			sv.Spec.Validate() != nil,
			sv.Desired != apps.DesiredRunning && sv.Desired != apps.DesiredStopped,
			sv.HostPort < w.cfg.FirstPort || sv.HostPort > w.cfg.LastPort || usedPort[sv.HostPort],
			// A public port the server no longer has (the administrator
			// changed the range or turned exposing off), or one another
			// app has.
			w.checkPublicLocked(sv.App, sv.Spec) != nil,
			w.versions[key{sv.App, sv.Version}] != nil:
			w.log.Warn("leaving out a version of the state file", "app", sv.App, "version", sv.Version)
			continue
		}
		limits, err := sv.Spec.Limits.Resolve(w.defaults, w.maxima)
		if err != nil {
			w.log.Warn("leaving out a version of the state file", "app", sv.App, "version", sv.Version, "err", err)
			continue
		}
		sv.Spec.Limits = limits
		usedPort[sv.HostPort] = true
		state := apps.StateStarting
		if sv.Desired == apps.DesiredStopped {
			state = apps.StateStopped
		}
		w.versions[key{sv.App, sv.Version}] = &version{
			app: sv.App, version: sv.Version, spec: sv.Spec, desired: sv.Desired,
			hostPort: sv.HostPort, state: state, since: w.cfg.Now(),
		}
	}
	w.loaded = true
	return nil
}

// saveLocked writes the state: a new file, synced, renamed over the old
// one, so a crash leaves the old or the new state, never half of one.
func (w *Worker) saveLocked() error {
	st := savedState{Slots: map[string]int{}, Versions: []savedVersion{}, Data: map[string]savedData{}}
	for app, slot := range w.slots {
		st.Slots[app] = slot
	}
	for app, d := range w.data {
		st.Data[app] = savedData{Key: d.key, Limit: d.limit, Created: d.created}
	}
	for _, v := range w.versions {
		if v.gone {
			continue // its slot stays saved until its app's folder is gone
		}
		st.Versions = append(st.Versions, savedVersion{App: v.app, Version: v.version, Spec: v.spec, Desired: v.desired, HostPort: v.hostPort})
	}
	slices.SortFunc(st.Versions, func(a, b savedVersion) int {
		return strings.Compare(a.App+"/"+a.Version, b.App+"/"+b.Version)
	})
	data, err := json.Marshal(st)
	if err != nil {
		return err
	}
	tmp := w.statePath() + ".new"
	if err := writeSynced(tmp, data); err != nil {
		os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, w.statePath()); err != nil {
		return err
	}
	if err := w.writeDataQuotasLocked(); err != nil {
		return err
	}
	return w.writePublicAllowLocked()
}

func writeSynced(path string, data []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_TRUNC|os.O_EXCL, 0o600)
	if err != nil {
		if errors.Is(err, os.ErrExist) {
			if err := os.Remove(path); err != nil {
				return err
			}
			f, err = os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
		}
		if err != nil {
			return err
		}
	}
	if _, err := f.Write(data); err != nil {
		f.Close()
		return err
	}
	if err := f.Sync(); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// writeEnvFile writes the variables of a version for the runtime to read
// when it makes the container: one NAME=value per line (Spec.Validate
// refuses line breaks), in a file only the service's user can read,
// removed right after. Neither names nor values are ever on a command line.
func writeEnvFile(path string, spec apps.Spec) error {
	var b bytes.Buffer
	b.WriteString("# Written by the ownpanel app service.\n")
	all := []map[string]string{spec.Env, spec.Secrets}
	if e, ok := dbengine.Get(spec.Engine); ok {
		// The engine's fixed variables, and its password under every name
		// it is needed (Spec.Validate refused these names in the spec).
		fixed := maps.Clone(e.Env)
		for _, name := range e.Password[1:] {
			fixed[name] = spec.Secrets[e.Password[0]]
		}
		all = append(all, fixed)
	}
	for _, vars := range all {
		names := make([]string, 0, len(vars))
		for name := range vars {
			names = append(names, name)
		}
		slices.Sort(names)
		for _, name := range names {
			b.WriteString(name + "=" + vars[name] + "\n")
		}
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	return writeSynced(path, b.Bytes())
}
