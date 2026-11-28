package worker

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// usageRuntime is a fake runtime that also measures versions.
type usageRuntime struct {
	*fakeRuntime
	mu    sync.Mutex
	usage map[string]cgroupUsage
}

func (r *usageRuntime) Usage(_ context.Context, name string) (cgroupUsage, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	u, ok := r.usage[name]
	if !ok {
		return cgroupUsage{}, errors.New("not running")
	}
	return u, nil
}

func TestUsage(t *testing.T) {
	cfg := testConfig(t, t.TempDir())
	rt := &usageRuntime{fakeRuntime: newFakeRuntime(), usage: map[string]cgroupUsage{}}
	cl := &clock{now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)}
	cfg.Runtime, cfg.Guard, cfg.Disk, cfg.Now = rt, &fakeGuard{}, &fakeDisk{projects: map[string]uint32{}}, cl.Now
	w, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	run := &version{app: "shop", version: "v1", state: apps.StateRunning, spec: spec()}
	stopped := &version{app: "shop", version: "v2", state: apps.StateStopped, spec: spec()}
	w.versions[key{"shop", "v1"}] = run
	w.versions[key{"shop", "v2"}] = stopped
	name := containerName("shop", "v1")
	rt.usage[name] = cgroupUsage{MemoryBytes: 100 << 20, CPUMicros: 1_000_000, Processes: 7}
	rt.usage[containerName("shop", "v2")] = cgroupUsage{MemoryBytes: 1}

	ctx := context.Background()
	w.measureUsage(ctx)
	if u := w.usageOf("shop", "v1"); u != nil {
		t.Errorf("a rate after one reading: %+v", u)
	}
	cl.add(5 * time.Second)
	rt.usage[name] = cgroupUsage{MemoryBytes: 120 << 20, CPUMicros: 3_500_000, Processes: 9}
	w.measureUsage(ctx)
	u := w.usageOf("shop", "v1")
	if u == nil || u.MemoryBytes != 120<<20 || u.CPUMillis != 500 || u.Processes != 9 || u.At != "2026-11-28T12:00:05Z" {
		t.Fatalf("usage: %+v", u)
	}
	if w.usageOf("shop", "v2") != nil {
		t.Error("a stopped version has a usage")
	}
	w.mu.Lock()
	in := w.view(run)
	w.mu.Unlock()
	if in.Usage == nil || in.Usage.CPUMillis != 500 {
		t.Errorf("the instance does not carry the usage: %+v", in.Usage)
	}

	// Started again: the counter went back; no rate until the next reading.
	cl.add(5 * time.Second)
	rt.usage[name] = cgroupUsage{MemoryBytes: 10 << 20, CPUMicros: 1000}
	w.measureUsage(ctx)
	if w.usageOf("shop", "v1") != nil {
		t.Error("a rate across a restart")
	}
	// It stops: forgotten.
	run.state = apps.StateStopped
	w.measureUsage(ctx)
	if len(w.usage.samples) != 0 {
		t.Errorf("samples of versions that do not run: %v", w.usage.samples)
	}
}

func TestReadCgroupUsage(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("memory.current", "209715200\n")
	write("memory.stat", "anon 100\nfile 104857600\ninactive_file 52428800\nactive_file 1\n")
	write("cpu.stat", "usage_usec 123456\nuser_usec 100000\nsystem_usec 23456\n")
	write("pids.current", "12\n")
	u, err := readCgroupUsage(dir)
	if err != nil {
		t.Fatal(err)
	}
	if u.MemoryBytes != 150<<20 || u.CPUMicros != 123456 || u.Processes != 12 {
		t.Errorf("usage: %+v", u)
	}
	os.Remove(filepath.Join(dir, "memory.current"))
	if _, err := readCgroupUsage(dir); err == nil {
		t.Error("no error without memory.current")
	}
}
