package worker

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

// What running versions use. The runtime reads the counters of a
// version's control group (the app and its helpers, see Agent.place) every
// usageEvery; processor time per second is the difference between two
// readings.

// usageEvery is how often running versions are measured.
var usageEvery = 5 * time.Second

// usageReader is a runtime that can measure a version (Podman, through the
// runtime agent). Runtimes without it report no use.
type usageReader interface {
	Usage(ctx context.Context, name string) (cgroupUsage, error)
}

// cgroupUsage are the counters of a version's control group.
type cgroupUsage struct {
	MemoryBytes int64 `json:"memory_bytes"`
	CPUMicros   int64 `json:"cpu_usec"`
	Processes   int   `json:"processes"`
}

type usageSample struct {
	at  time.Time
	raw cgroupUsage
	// out is what is reported; nil until two readings exist.
	out *apps.Usage
}

type usageState struct {
	mu      sync.Mutex
	samples map[key]usageSample
}

// usageLoop measures the running versions every usageEvery until ctx ends.
func (w *Worker) usageLoop(ctx context.Context) {
	tick := time.NewTicker(usageEvery)
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
		}
		w.measureUsage(ctx)
	}
}

// measureUsage reads the counters of every running version and forgets
// those of versions that do not run.
func (w *Worker) measureUsage(ctx context.Context) {
	ur, ok := w.cfg.Runtime.(usageReader)
	if !ok {
		return
	}
	w.mu.Lock()
	var running []key
	for k, v := range w.versions {
		if v.state == apps.StateRunning && !v.gone {
			running = append(running, k)
		}
	}
	w.mu.Unlock()
	got := map[key]cgroupUsage{}
	for _, k := range running {
		if ctx.Err() != nil {
			return
		}
		raw, err := ur.Usage(ctx, containerName(k.app, k.version))
		if err == nil {
			got[k] = raw
		}
	}
	now := w.cfg.Now()
	u := &w.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	if u.samples == nil {
		u.samples = map[key]usageSample{}
	}
	for k := range u.samples {
		if _, ok := got[k]; !ok {
			delete(u.samples, k)
		}
	}
	for k, raw := range got {
		next := usageSample{at: now, raw: raw}
		if prev, ok := u.samples[k]; ok {
			wall := now.Sub(prev.at).Microseconds()
			if cpu := raw.CPUMicros - prev.raw.CPUMicros; wall > 0 && cpu >= 0 {
				next.out = &apps.Usage{
					MemoryBytes: raw.MemoryBytes,
					CPUMillis:   int(cpu * 1000 / wall),
					Processes:   raw.Processes,
					At:          stamp(now),
				}
			}
			// The counter went back: the version was started again; the
			// next reading has a rate again.
		}
		u.samples[k] = next
	}
}

// usageOf is what a version uses, or nil when it is not known (it does not
// run, or was measured only once so far).
func (w *Worker) usageOf(app, ver string) *apps.Usage {
	u := &w.usage
	u.mu.Lock()
	defer u.mu.Unlock()
	s, ok := u.samples[key{app, ver}]
	if !ok || s.out == nil {
		return nil
	}
	out := *s.out
	return &out
}

// readCgroupUsage reads the counters of the control group at dir: memory
// in use without the file contents the kernel may drop (inactive_file),
// processor time and the number of processes.
func readCgroupUsage(dir string) (cgroupUsage, error) {
	var u cgroupUsage
	mem, err := readNumber(filepath.Join(dir, "memory.current"))
	if err != nil {
		return u, err
	}
	if stat, err := os.ReadFile(filepath.Join(dir, "memory.stat")); err == nil {
		if inactive, ok := field(string(stat), "inactive_file"); ok {
			mem = max(mem-inactive, 0)
		}
	}
	u.MemoryBytes = mem
	cpu, err := os.ReadFile(filepath.Join(dir, "cpu.stat"))
	if err != nil {
		return u, err
	}
	u.CPUMicros, _ = field(string(cpu), "usage_usec")
	pids, err := readNumber(filepath.Join(dir, "pids.current"))
	if err != nil {
		return u, err
	}
	u.Processes = int(pids)
	return u, nil
}

func readNumber(path string) (int64, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, err
	}
	return strconv.ParseInt(strings.TrimSpace(string(data)), 10, 64)
}

// field is the number after name in a file of "name value" lines.
func field(text, name string) (int64, bool) {
	for _, line := range strings.Split(text, "\n") {
		if v, ok := strings.CutPrefix(line, name+" "); ok {
			n, err := strconv.ParseInt(strings.TrimSpace(v), 10, 64)
			return n, err == nil
		}
	}
	return 0, false
}
