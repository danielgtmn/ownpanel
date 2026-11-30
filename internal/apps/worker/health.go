package worker

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// Health checks. The service asks each running version with a check for
// its health path on the version's port on 127.0.0.1. The packet filter
// lets only the web server's user and the app service's own user (never
// an id of a container: those are the app user's subordinate ids) connect
// to those ports, so the service can do this and the panel cannot.
//
// A failed check is reported, never acted on: restarting an app because
// it answers slowly makes a busy app busier (and a slow start never ends),
// and whether an unhealthy version should be replaced, rolled back or left
// alone depends on the site (#143 makes a new version live only once it is
// healthy). Crashes are restarted already.

// health is the health check state of a version.
type health struct {
	state    string
	since    time.Time
	failures int
	message  string
	next     time.Time
	checking bool
}

// resetHealthLocked starts the check over for a version that (re)started
// at started.
func (w *Worker) resetHealthLocked(v *version, started time.Time) {
	v.health = health{}
	if _, ok := checkOf(v.spec); !ok {
		return
	}
	v.health.state, v.health.since = apps.HealthStarting, started
	v.health.next = started
}

// clearHealthLocked: the version does not run.
func clearHealthLocked(v *version) { v.health = health{} }

// healthChecks starts the checks that are due; each runs on its own and
// records its result.
func (w *Worker) healthChecks() {
	now := w.cfg.Now()
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, v := range w.versions {
		check, ok := checkOf(v.spec)
		if !ok || v.state != apps.StateRunning || v.health.checking || now.Before(v.health.next) {
			continue
		}
		if v.health.state == "" {
			w.resetHealthLocked(v, v.started)
		}
		v.health.checking = true
		v.health.next = now.Add(time.Duration(check.IntervalSeconds) * time.Second)
		addr := w.cfg.HealthAddr(v.hostPort)
		name, engine := containerName(v.app, v.version), v.spec.Engine
		go func() {
			var err error
			if engine != "" {
				err = w.engineReady(name, engine, check)
			} else {
				err = probe(addr, check)
			}
			w.mu.Lock()
			defer w.mu.Unlock()
			v.health.checking = false
			if _, ok := checkOf(v.spec); w.versions[key{v.app, v.version}] != v || v.state != apps.StateRunning || !ok {
				return
			}
			w.recordHealthLocked(v, check, err)
		}()
	}
}

func (w *Worker) recordHealthLocked(v *version, check apps.HealthCheck, err error) {
	now := w.cfg.Now()
	h := &v.health
	if err == nil {
		if h.state != apps.HealthHealthy {
			h.state, h.since = apps.HealthHealthy, now
			w.log.Info("app is healthy", "app", v.app, "version", v.version)
		}
		h.failures, h.message = 0, ""
		w.notifyLocked()
		return
	}
	h.failures++
	h.message = err.Error()
	inStart := h.state == apps.HealthStarting && now.Sub(v.started) < time.Duration(check.StartSeconds)*time.Second
	if !inStart && h.failures >= apps.HealthFailures && h.state != apps.HealthUnhealthy {
		h.state, h.since = apps.HealthUnhealthy, now
		w.log.Warn("app is unhealthy", "app", v.app, "version", v.version, "reason", h.message)
	}
	w.notifyLocked()
}

// probe asks for the check's path once. The answer is never read beyond a
// little, never followed (a redirect is an answer), and goes through no
// proxy.
func probe(addr string, check apps.HealthCheck) error {
	timeout := time.Duration(check.TimeoutSeconds) * time.Second
	hc := &http.Client{
		Timeout: timeout,
		Transport: &http.Transport{
			Proxy:             nil,
			DialContext:       (&net.Dialer{Timeout: timeout}).DialContext,
			DisableKeepAlives: true,
		},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://"+addr+check.Path, nil)
	if err != nil {
		return fmt.Errorf("the health check's address is not valid")
	}
	req.Header.Set("User-Agent", "ownpanel-health-check")
	resp, err := hc.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return fmt.Errorf("no answer within %d s", check.TimeoutSeconds)
		}
		return fmt.Errorf("no answer: the app does not accept connections on its port")
	}
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	if !check.Accepts(resp.StatusCode) {
		return fmt.Errorf("it answered %d", resp.StatusCode)
	}
	return nil
}

// engineCheck is the readiness check of a database (#239): its engine's
// Ready command every 10 seconds, at most 10 seconds each; failures in the
// first 2 minutes do not count (the first start sets the database up).
var engineCheck = apps.HealthCheck{Path: "/", IntervalSeconds: 10, TimeoutSeconds: 10, StartSeconds: 120}

// checkOf is the check of a version: its engine's readiness, its HTTP
// check, or none.
func checkOf(spec apps.Spec) (apps.HealthCheck, bool) {
	switch {
	case spec.Engine != "":
		return engineCheck.Resolved(), true
	case spec.Health != nil:
		return spec.Health.Resolved(), true
	}
	return apps.HealthCheck{}, false
}

// engineReady runs the engine's Ready command in the container.
func (w *Worker) engineReady(name, engine string, check apps.HealthCheck) error {
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(check.TimeoutSeconds)*time.Second)
	defer cancel()
	res, err := w.cfg.Runtime.Exec(ctx, name, engine, ExecReady, nil, nil)
	switch {
	case ctx.Err() != nil:
		return fmt.Errorf("no answer within %d s", check.TimeoutSeconds)
	case err != nil:
		return errors.New("the readiness check could not be run")
	case res.Exit != 0:
		return errors.New("the database does not accept connections yet")
	}
	return nil
}

func defaultHealthAddr(port int) string { return net.JoinHostPort("127.0.0.1", strconv.Itoa(port)) }
