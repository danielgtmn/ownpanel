package repo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func openAs(t *testing.T, r *Repo, host string) *Repo {
	t.Helper()
	o, err := Open(ctx, r.store, testKey, Options{Host: host})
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
	// depot/local removes a folder that became empty on Delete; on macOS a
	// PutNew racing with that fails with EINVAL or EEXIST (depot only
	// retries ENOENT). Keep locks/ from becoming empty; Locks ignores the
	// name.
	if err := store.Put(ctx, "locks/keep", strings.NewReader(""), 0, nil); err != nil {
		t.Fatal(err)
	}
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
	if l := blobs(t, store, "locks/"); len(l) != 1 {
		t.Fatalf("locks left: %v", l)
	}
}

func TestStaleLocks(t *testing.T) {
	store, dir := newStore(t)
	r, clock := testRepo(t, store, Options{Host: "srv1"})
	_, held, err := r.lock(ctx, "backup")
	if err != nil {
		t.Fatal(err)
	}

	// Another host: the lock is fresh, then stale after lockStale.
	other := openAs(t, r, "srv2")
	clockOf(other).t = clock.now().Add(10 * time.Minute)
	if _, _, err := other.lock(ctx, "prune"); !errors.Is(err, ErrLocked) {
		t.Fatalf("fresh lock: %v", err)
	}
	clockOf(other).t = clock.now().Add(31 * time.Minute)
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

	// Same host: stale as soon as the process is gone.
	_, held, err = r.lock(ctx, "backup")
	if err != nil {
		t.Fatal(err)
	}
	same := openAs(t, r, "srv1")
	clockOf(same).t = clock.now()
	if _, _, err := same.lock(ctx, "prune"); !errors.Is(err, ErrLocked) {
		t.Fatalf("live process: %v", err)
	}
	same.pidAlive = func(int) bool { return false }
	_, l3, err := same.lock(ctx, "prune")
	if err != nil {
		t.Fatalf("dead process: %v", err)
	}
	held.unlock()
	l3.unlock()

	// A lock that does not open counts by its file time.
	garbage := filepath.Join(dir, "locks", "0123456789abcdef0123456789abcdef")
	os.MkdirAll(filepath.Dir(garbage), 0o700)
	writeFile(t, garbage, []byte("garbage"))
	fresh := openAs(t, r, "srv3")
	clockOf(fresh).t = time.Now()
	var le *LockedError
	if _, _, err := fresh.lock(ctx, "prune"); !errors.As(err, &le) || !le.Holder.Unreadable {
		t.Fatalf("unreadable lock: %v", err)
	}
	clockOf(fresh).t = time.Now().Add(time.Hour)
	_, l4, err := fresh.lock(ctx, "prune")
	if err != nil {
		t.Fatalf("old unreadable lock: %v", err)
	}
	l4.unlock()

	// An admin can remove a lock by hand.
	_, held, _ = r.lock(ctx, "backup")
	locks, _ := r.Locks(ctx)
	if len(locks) != 1 || locks[0].Op != "backup" || locks[0].Stale {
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
