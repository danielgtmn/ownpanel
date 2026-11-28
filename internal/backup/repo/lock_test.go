package repo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openAs(t *testing.T, r *Repo, host string) *Repo {
	t.Helper()
	return openWith(t, r, Options{Host: host})
}

func openWith(t *testing.T, r *Repo, opts Options) *Repo {
	t.Helper()
	o, err := Open(ctx, r.store, testKey, opts)
	if err != nil {
		t.Fatal(err)
	}
	return tune(o)
}

// A prune cannot start while a backup runs, and the other way round.
func TestBackupBlocksPrune(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{Host: "srv1"})
	other := openAs(t, r, "srv2")
	started, release := make(chan struct{}), make(chan struct{})
	done := make(chan error, 1)
	go func() {
		_, err := r.Backup(ctx, []Part{{Name: "sites", Tar: func(w io.Writer) error {
			close(started)
			<-release
			return tarOf(file{name: "sites/a", body: "a"})(w)
		}}}, BackupOptions{})
		done <- err
	}()
	<-started
	_, err := other.Prune(ctx, Policy{Last: 1}, PruneOptions{})
	var le *LockedError
	if !errors.As(err, &le) || !errors.Is(err, ErrLocked) || le.Holder.Op != "backup" || le.Holder.Host != "srv1" {
		t.Fatalf("prune during backup: %v", err)
	}
	if _, err := other.Backup(ctx, []Part{{Name: "sites", Tar: tarOf()}}, BackupOptions{}); !errors.Is(err, ErrLocked) {
		t.Fatalf("second backup: %v", err)
	}
	close(release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if _, err := other.Prune(ctx, Policy{Last: 1}, PruneOptions{}); err != nil {
		t.Fatal(err)
	}
	if l := blobs(t, store, "locks/"); len(l) != 0 {
		t.Fatalf("locks left: %v", l)
	}
}

// Many writers at once: never two hold the target.
func TestConcurrentLock(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	var holders, maxHeld, wins atomic.Int32
	var wg sync.WaitGroup
	for i := range 16 {
		o := openAs(t, r, fmt.Sprint("host", i))
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 5 {
				_, l, err := o.lock(ctx, "test")
				if errors.Is(err, ErrLocked) {
					continue
				}
				if err != nil {
					t.Error(err)
					return
				}
				n := holders.Add(1)
				if n > maxHeld.Load() {
					maxHeld.Store(n)
				}
				wins.Add(1)
				time.Sleep(time.Millisecond)
				holders.Add(-1)
				l.unlock()
			}
		}()
	}
	wg.Wait()
	if maxHeld.Load() > 1 {
		t.Fatalf("%d writers held the target at once", maxHeld.Load())
	}
	if wins.Load() == 0 {
		t.Fatal("nobody got the lock")
	}
	if l := blobs(t, store, "locks/"); len(l) != 0 {
		t.Fatalf("locks left: %v", l)
	}
}

// ageLock sets the storage time of a lock back by d.
func ageLock(t *testing.T, dir, id string, d time.Duration) {
	t.Helper()
	p := filepath.Join(dir, "locks", id)
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	old := fi.ModTime().Add(-d)
	if err := os.Chtimes(p, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestStaleLocks(t *testing.T) {
	store, dir := newStore(t)
	r, _ := testRepo(t, store, Options{Host: "srv1"})
	_, held, err := r.lock(ctx, "backup")
	if err != nil {
		t.Fatal(err)
	}

	// Another host whose clock runs two hours ahead: the lock is fresh by
	// the storage's times, whatever the clocks say.
	other := openAs(t, r, "srv2")
	clockOf(other).add(2 * time.Hour)
	if _, _, err := other.lock(ctx, "prune"); !errors.Is(err, ErrLocked) {
		t.Fatalf("fresh lock, clock ahead: %v", err)
	}
	ageLock(t, dir, held.id, 10*time.Minute)
	if _, _, err := other.lock(ctx, "prune"); !errors.Is(err, ErrLocked) {
		t.Fatalf("fresh lock: %v", err)
	}
	ageLock(t, dir, held.id, 21*time.Minute)
	_, l2, err := other.lock(ctx, "prune")
	if err != nil {
		t.Fatalf("stale lock not taken over: %v", err)
	}
	// The first holder finds out before it writes anything.
	if err := held.check(ctx); !errors.Is(err, errLockLost) {
		t.Fatalf("lost lock: %v", err)
	}
	held.unlock()
	l2.unlock()

	// A lock that does not open counts by its storage time.
	garbage := filepath.Join(dir, "locks", "0123456789abcdef0123456789abcdef")
	os.MkdirAll(filepath.Dir(garbage), 0o700)
	writeFile(t, garbage, []byte("garbage"))
	fresh := openAs(t, r, "srv3")
	var le *LockedError
	if _, _, err := fresh.lock(ctx, "prune"); !errors.As(err, &le) || !le.Holder.Unreadable {
		t.Fatalf("unreadable lock: %v", err)
	}
	ageLock(t, dir, "0123456789abcdef0123456789abcdef", time.Hour)
	_, l4, err := fresh.lock(ctx, "prune")
	if err != nil {
		t.Fatalf("old unreadable lock: %v", err)
	}
	l4.unlock()

	// An admin can remove a lock by hand.
	_, held, _ = r.lock(ctx, "backup")
	locks, _ := r.Locks(ctx)
	if len(locks) != 1 || locks[0].Op != "backup" || locks[0].Host != "srv1" {
		t.Fatalf("locks %+v", locks)
	}
	if err := r.RemoveLock(ctx, locks[0].ID); err != nil {
		t.Fatal(err)
	}
	if err := held.check(ctx); !errors.Is(err, errLockLost) {
		t.Fatal(err)
	}
	held.unlock()
	if err := r.RemoveLock(ctx, "../config"); err == nil {
		t.Fatal("bad lock id accepted")
	}
}

// A lock whose process is gone is taken over at once only by the same
// installation in the same boot, PID namespace and host name; a server with
// the same host name (a restored copy), a container on the same kernel
// (same boot id, other PID namespace) or a renamed host waits for the lock
// to go stale.
func TestDeadProcessLocks(t *testing.T) {
	store, _ := newStore(t)
	cacheA, cacheB := t.TempDir(), t.TempDir()
	r, _ := testRepo(t, store, Options{Host: "srv1", CacheDir: cacheA})
	r.bootID = func() string { return "boot-1" }
	r.pidNS = func() string { return "pid:[4026531836]" }
	_, held, err := r.lock(ctx, "backup")
	if err != nil {
		t.Fatal(err)
	}
	defer held.unlock()
	on := func(o *Repo, boot, ns string, alive bool) *Repo {
		o.bootID = func() string { return boot }
		o.pidNS = func() string { return ns }
		o.pidAlive = func(int) bool { return alive }
		return o
	}
	const ns = "pid:[4026531836]"
	dead := func(o *Repo, boot string) *Repo { return on(o, boot, ns, false) }
	cases := []struct {
		name     string
		o        *Repo
		takeOver bool
	}{
		{"same name, other installation", dead(openWith(t, r, Options{Host: "srv1", CacheDir: cacheB}), "boot-1"), false},
		{"same installation, other boot", dead(openWith(t, r, Options{Host: "srv1", CacheDir: cacheA}), "boot-2"), false},
		{"same name, no cache folder", dead(openWith(t, r, Options{Host: "srv1"}), "boot-1"), false},
		{"no boot id", dead(openWith(t, r, Options{Host: "srv1", CacheDir: cacheA}), ""), false},
		{"same installation, process alive", on(openWith(t, r, Options{Host: "srv1", CacheDir: cacheA}), "boot-1", ns, true), false},
		{"other PID namespace", on(openWith(t, r, Options{Host: "srv1", CacheDir: cacheA}), "boot-1", "pid:[4026532001]", false), false},
		{"no PID namespace", on(openWith(t, r, Options{Host: "srv1", CacheDir: cacheA}), "boot-1", "", false), false},
		{"other host name", dead(openWith(t, r, Options{Host: "other-name", CacheDir: cacheA}), "boot-1"), false},
		{"same installation, boot, namespace and name", dead(openWith(t, r, Options{Host: "srv1", CacheDir: cacheA}), "boot-1"), true},
	}
	for _, c := range cases {
		_, l, err := c.o.lock(ctx, "prune")
		if c.takeOver != (err == nil) {
			t.Fatalf("%s: %v", c.name, err)
		}
		if err == nil {
			l.unlock()
		} else if !errors.Is(err, ErrLocked) {
			t.Fatalf("%s: %v", c.name, err)
		}
	}
	// The installation id is created once.
	id, err := os.ReadFile(filepath.Join(cacheA, installationFile))
	if err != nil || !isHex(strings.TrimSpace(string(id)), 32) || r.installationID() != strings.TrimSpace(string(id)) {
		t.Fatalf("installation id %q %v", id, err)
	}
}

// The holder renews its lock and stops when it is taken away.
func TestLockRenewal(t *testing.T) {
	store, _ := newStore(t)
	r, clock := testRepo(t, store, Options{})
	r.lockRefresh = 5 * time.Millisecond
	r.lockStale = 2 * time.Hour
	opCtx, l, err := r.lock(ctx, "backup")
	if err != nil {
		t.Fatal(err)
	}
	clock.add(time.Hour)
	deadline := time.Now().Add(5 * time.Second)
	for {
		locks, _ := r.Locks(ctx)
		if len(locks) == 1 && locks[0].Time.Equal(clock.now()) {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lock not renewed: %+v", locks)
		}
		time.Sleep(5 * time.Millisecond)
	}
	// Removed (a renewal running at that moment may write it once more).
	deadline = time.Now().Add(5 * time.Second)
	for opCtx.Err() == nil {
		r.RemoveLock(ctx, l.id)
		if time.Now().After(deadline) {
			t.Fatal("lost lock not noticed")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if !errors.Is(context.Cause(opCtx), errLockLost) {
		t.Fatal(context.Cause(opCtx))
	}
	l.unlock()

	// A holder that could not renew for nearly lockStale gives up, even if
	// its lock is still there.
	r.lockRefresh = time.Hour // no renewals now
	_, l, err = r.lock(ctx, "backup")
	if err != nil {
		t.Fatal(err)
	}
	clock.add(r.lockStale - time.Minute)
	if err := l.check(ctx); !errors.Is(err, errLockLost) {
		t.Fatalf("expired lock: %v", err)
	}
	l.unlock()
}

// A backup whose lock is taken away writes no snapshot.
func TestBackupWithLostLock(t *testing.T) {
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{})
	_, err := r.Backup(ctx, []Part{{Name: "sites", Tar: func(w io.Writer) error {
		locks, _ := r.Locks(ctx)
		for _, l := range locks {
			r.RemoveLock(ctx, l.ID)
		}
		return tarOf(file{name: "sites/a", body: "a"})(w)
	}}}, BackupOptions{})
	if !errors.Is(err, errLockLost) {
		t.Fatalf("got %v", err)
	}
	if s := blobs(t, store, "snapshots/"); len(s) != 0 {
		t.Fatal("snapshot written")
	}
}

// A renewal that took so long that the lock may have been removed and
// written again meanwhile counts as lost.
func TestRenewNoticesRecreatedLock(t *testing.T) {
	base, _ := newStore(t)
	store := &hookStore{Store: base}
	r, clock := testRepo(t, store, Options{})
	r.lockRefresh = time.Hour // no renewals but the one below
	r.lockStale = 2 * time.Hour
	_, l, err := r.lock(ctx, "backup")
	if err != nil {
		t.Fatal(err)
	}
	defer l.unlock()
	clock.add(30 * time.Minute)
	store.set(&store.put, func(name string) {
		if name == lockName(l.id) {
			// Stat saw the lock; while the Put hung, another writer
			// removed it as stale.
			base.Delete(ctx, name)
			clock.add(r.lockStale)
		}
	})
	if err := l.renew(ctx); !errors.Is(err, errLockLost) {
		t.Fatalf("renew: %v", err)
	}
}

// Prune checks its lock by time while it deletes, not by count.
func TestPruneChecksLockWhileDeleting(t *testing.T) {
	base, _ := newStore(t)
	store := &hookStore{Store: base}
	r, clock := testRepo(t, store, Options{})
	r.pruneBatch = 1
	var files []file
	for i := range 20 {
		files = append(files, file{name: fmt.Sprintf("sites/f%02d", i), body: big(fmt.Sprint(i), 100)})
	}
	mustBackup(t, r, Part{Name: "sites", Tar: tarOf(files...)})
	clock.add(time.Hour)
	mustBackup(t, r, Part{Name: "sites", Tar: tarOf(file{name: "sites/x", body: "x"})})
	before := len(blobs(t, store, "objects/"))
	deletes := 0
	store.set(&store.del, func(name string) {
		if !strings.HasPrefix(name, "objects/") {
			return
		}
		deletes++
		if deletes == 1 {
			// Another writer takes the target over; time goes on.
			for _, n := range blobs(t, base, "locks/") {
				base.Delete(ctx, n)
			}
			clock.add(time.Minute)
		}
	})
	_, err := r.Prune(ctx, Policy{Last: 1}, PruneOptions{})
	if !errors.Is(err, errLockLost) {
		t.Fatalf("prune: %v", err)
	}
	if deletes > 2 || len(blobs(t, base, "objects/")) < before-2 {
		t.Fatalf("went on deleting: %d deletes", deletes)
	}
}

// A backup whose objects vanish while it runs (a clean-up that took the
// target over) writes no snapshot that would miss them.
func TestBackupChecksObjectsBeforeSnapshot(t *testing.T) {
	store, dir := newStore(t)
	r, clock := testRepo(t, store, Options{})
	parts := func(hook func()) []Part {
		return []Part{{Name: "sites", Tar: func(w io.Writer) error {
			if hook != nil {
				hook()
			}
			return tarOf(file{name: "sites/a", body: big("a", 3*testChunk)}, file{name: "sites/b", body: "b"})(w)
		}}}
	}
	first := mustBackup(t, r, parts(nil)...)
	clock.add(time.Hour)
	chunk := entriesOf(t, r, first.SnapshotID)[0].Chunks[1]
	_, err := r.Backup(ctx, parts(func() { os.Remove(objectPath(dir, chunk)) }), BackupOptions{})
	if !errors.Is(err, ErrObjectsRemoved) {
		t.Fatalf("got %v", err)
	}
	if s := blobs(t, store, "snapshots/"); len(s) != 1 {
		t.Fatalf("snapshots %v", s)
	}
	// The next run uploads it again.
	sum := mustBackup(t, r, parts(nil)...)
	if sum.NewObjects != 1 {
		t.Fatalf("%+v", sum)
	}
	if _, err := r.Check(ctx, CheckOptions{ReadData: true}); err != nil {
		t.Fatal(err)
	}
}

// On Linux, a lock carries the real boot id and PID namespace.
func TestLinuxIdentity(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	ns := readPIDNamespace()
	if !strings.HasPrefix(ns, "pid:[") || !strings.HasSuffix(ns, "]") || readBootID() == "" {
		t.Fatalf("pid namespace %q, boot id %q", ns, readBootID())
	}
	store, _ := newStore(t)
	r, _ := testRepo(t, store, Options{CacheDir: t.TempDir()})
	if id := r.identity(); !id.complete() || id.pidNS != ns {
		t.Fatalf("%+v", id)
	}
}
