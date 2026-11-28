package worker

import (
	"context"
	"errors"
	"testing"
)

// stuckRuntime fails to stop one container: it keeps running, as when
// `podman rm --force` times out or fails.
type stuckRuntime struct {
	*fakeRuntime
	stuck string
}

func (s *stuckRuntime) Stop(ctx context.Context, name string) error {
	if name == s.stuck {
		s.mu.Lock()
		s.stops = append(s.stops, name)
		s.mu.Unlock()
		return errors.New("podman rm: timed out")
	}
	return s.fakeRuntime.Stop(ctx, name)
}

// A removed version whose container could not be stopped must keep its
// slot (user id range) and its host port until the container is gone.
func TestReviewRemoveWithFailedStopKeepsSlotAndPort(t *testing.T) {
	rt := &stuckRuntime{fakeRuntime: newFakeRuntime()}
	work := t.TempDir()
	cfg := testConfig(t, work)
	cl := &clock{}
	g := &fakeGuard{}
	d := &fakeDisk{projects: map[string]uint32{}}
	cfg.Runtime, cfg.Guard, cfg.Now, cfg.Disk = rt, g, cl.Now, d
	w, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.cfg = &w.cfg
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "ready", func() bool { return w.Status().Available })

	a, err := w.RunVersion(ctx, "alpha", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	rt.stuck = containerName("alpha", "v1")
	if err := w.RemoveVersion(ctx, "alpha", "v1"); err != nil {
		t.Logf("remove: %v", err)
	}
	if !rt.running(containerName("alpha", "v1")) {
		t.Fatal("setup: the stuck container should still run")
	}
	b, err := w.RunVersion(ctx, "beta", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	var sa, sb Start
	for _, s := range rt.fakeRuntime.starts {
		switch s.App {
		case "alpha":
			sa = s
		case "beta":
			sb = s
		}
	}
	t.Logf("alpha (still running): port %s idbase %d; beta: port %s idbase %d, state %s", a.Upstream, sa.IDBase, b.Upstream, sb.IDBase, b.State)
	if a.Upstream == b.Upstream {
		t.Errorf("beta got the host port %s of alpha's container, which still runs", b.Upstream)
	}
	if sb.IDBase != 0 && sa.IDBase == sb.IDBase {
		t.Errorf("beta got the user id range (base %d) of alpha's container, which still runs", sb.IDBase)
	}
}

// lingerRuntime removes the container of one version but a process of it
// is left (it did not end when killed): Stop fails until it ends.
type lingerRuntime struct {
	*fakeRuntime
	lingering string
}

func (l *lingerRuntime) Stop(ctx context.Context, name string) error {
	l.fakeRuntime.Stop(ctx, name)
	l.mu.Lock()
	defer l.mu.Unlock()
	if name == l.lingering {
		return errors.New("processes of " + name + " are still running after they were killed")
	}
	return nil
}

// A removed version whose container is gone but a process of which is
// left keeps its port and id range until that process is gone too
// (security re-review L-e).
func TestRemovedVersionWaitsForItsProcesses(t *testing.T) {
	rt := &lingerRuntime{fakeRuntime: newFakeRuntime()}
	work := t.TempDir()
	cfg := testConfig(t, work)
	cl := &clock{}
	g := &fakeGuard{}
	d := &fakeDisk{projects: map[string]uint32{}}
	cfg.Runtime, cfg.Guard, cfg.Now, cfg.Disk = rt, g, cl.Now, d
	w, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	d.cfg = &w.cfg
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { w.Run(ctx); close(done) }()
	defer func() { cancel(); <-done }()
	waitFor(t, "ready", func() bool { return w.Status().Available })

	a, err := w.RunVersion(ctx, "alpha", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	rt.mu.Lock()
	rt.lingering = containerName("alpha", "v1")
	rt.mu.Unlock()
	if err := w.RemoveVersion(ctx, "alpha", "v1"); err == nil {
		t.Fatal("the removal finished while a process of the version is left")
	}
	if rt.running(containerName("alpha", "v1")) {
		t.Fatal("setup: the container should be gone")
	}
	b, err := w.RunVersion(ctx, "beta", "v1", spec())
	if err != nil {
		t.Fatal(err)
	}
	var sa, sb Start
	for _, s := range rt.fakeRuntime.starts {
		switch s.App {
		case "alpha":
			sa = s
		case "beta":
			sb = s
		}
	}
	if a.Upstream == b.Upstream || sa.IDBase == sb.IDBase {
		t.Fatalf("beta got alpha's port %s or id range %d while a process of alpha is left (beta: %s, %d)", a.Upstream, sa.IDBase, b.Upstream, sb.IDBase)
	}
	// The process ends: the version is forgotten.
	rt.mu.Lock()
	rt.lingering = ""
	rt.mu.Unlock()
	w.poke()
	waitFor(t, "alpha forgotten", func() bool {
		_, err := w.Get("alpha", "v1")
		return err != nil
	})
}
