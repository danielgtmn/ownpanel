package repo

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	mathrand "math/rand/v2"
	"os"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/danielgtmn/depot"
)

// Locks: every writer (Backup, Prune) puts its own lock locks/<random> with
// PutNew, then lists locks/. If it finds another lock that is not stale, it
// removes its own and gives up, so of two writers that start together at
// least one sees the other. A holder rewrites its lock every few minutes; a
// lock is stale when it was not rewritten for lockStale, or at once when it
// names this host and its process no longer runs. Stale locks are removed.
// A holder that could not renew its lock for nearly that long stops before
// it writes a snapshot or deletes anything, because another writer may
// already have removed it.
// Reading (Snapshots, Restore, Check) takes no lock.

// ErrLocked is matched (errors.Is) by a LockedError.
var ErrLocked = errors.New("backup: the target is in use")

// errLockLost cancels an operation whose lock disappeared (someone thought
// it stale and removed it).
var errLockLost = errors.New("backup: lost the lock on the target")

// LockedError says who holds the target.
type LockedError struct{ Holder LockInfo }

func (e *LockedError) Error() string {
	if e.Holder.Unreadable {
		return "backup: the target is in use (unreadable lock " + e.Holder.ID + ")"
	}
	return fmt.Sprintf("backup: the target is in use: %s on %s since %s", e.Holder.Op, e.Holder.Host, e.Holder.Time.UTC().Format(time.RFC3339))
}

func (e *LockedError) Is(target error) bool { return target == ErrLocked }

// LockInfo describes a lock on the target.
type LockInfo struct {
	ID   string
	Host string
	PID  int
	Op   string // "backup" or "prune"
	// Time is when the holder last renewed it.
	Time time.Time
	// Stale is true when the holder is gone (see the package's lock rule).
	Stale bool
	// Unreadable is true when the lock does not open (damaged, or written
	// with another key); then only Time (the blob's time) is known.
	Unreadable bool
}

type lockRecord struct {
	Host string `json:"host"`
	PID  int    `json:"pid"`
	Op   string `json:"op"`
	Time string `json:"time"`
}

func lockName(id string) string { return locksPrefix + id }

type heldLock struct {
	r      *Repo
	id     string
	op     string
	stop   context.CancelFunc
	wg     sync.WaitGroup
	cancel context.CancelCauseFunc

	mu      sync.Mutex
	lost    bool
	renewed time.Time // the time in the lock as last written
}

// lockAttempts: writers that start at the same moment see each other's lock
// and both give up; they try again after a random pause.
const lockAttempts = 3

// lock takes the target for op. The returned context is cancelled when the
// lock is lost; unlock must be called.
func (r *Repo) lock(ctx context.Context, op string) (context.Context, *heldLock, error) {
	var err error
	for attempt := range lockAttempts {
		if attempt > 0 {
			pause := time.Duration(100+mathrand.IntN(400)) * time.Millisecond
			select {
			case <-time.After(pause):
			case <-ctx.Done():
				return nil, nil, ctx.Err()
			}
		}
		var l *heldLock
		l, err = r.tryLock(ctx, op)
		if err == nil {
			opCtx, cancel := context.WithCancelCause(ctx)
			l.cancel = cancel
			refreshCtx, stop := context.WithCancel(context.WithoutCancel(ctx))
			l.stop = stop
			l.wg.Add(1)
			go l.refresh(refreshCtx)
			return opCtx, l, nil
		}
		if !errors.Is(err, ErrLocked) {
			return nil, nil, err
		}
	}
	return nil, nil, err
}

func (r *Repo) tryLock(ctx context.Context, op string) (*heldLock, error) {
	l := &heldLock{r: r, id: randomHex(16), op: op}
	data, t := r.sealLock(l.id, op)
	l.renewed = t
	if err := r.store.PutNew(ctx, lockName(l.id), bytes.NewReader(data), int64(len(data)), nil); err != nil {
		return nil, fmt.Errorf("backup: write lock: %w", err)
	}
	locks, err := r.Locks(ctx)
	if err != nil {
		r.removeLock(l.id)
		return nil, err
	}
	for _, other := range locks {
		if other.ID == l.id {
			continue
		}
		if other.Stale {
			if err := r.store.Delete(ctx, lockName(other.ID)); err != nil {
				r.removeLock(l.id)
				return nil, fmt.Errorf("backup: remove stale lock: %w", err)
			}
			continue
		}
		r.removeLock(l.id)
		return nil, &LockedError{Holder: other}
	}
	return l, nil
}

func (l *heldLock) refresh(ctx context.Context) {
	defer l.wg.Done()
	t := time.NewTicker(l.r.lockRefresh)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := l.renew(ctx); err != nil {
				if ctx.Err() != nil {
					return
				}
				if errors.Is(err, errLockLost) {
					l.mu.Lock()
					l.lost = true
					l.mu.Unlock()
					l.cancel(errLockLost)
					return
				}
				// A failed renewal is retried at the next tick; check
				// gives the lock up before others may call it stale.
			}
		}
	}
}

// expired reports whether so much time passed since the lock was last
// written that others may soon call it stale (a process that was paused,
// or renewals that kept failing). Its holder must then stop: another
// writer may have removed the lock even if it is there again.
func (l *heldLock) expired() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lost || l.r.now().Sub(l.renewed) > l.r.lockStale-l.r.lockRefresh
}

// renew rewrites the lock with the current time, after checking it is
// still there.
func (l *heldLock) renew(ctx context.Context) error {
	if l.expired() {
		return errLockLost
	}
	if _, err := l.r.store.Stat(ctx, lockName(l.id)); errors.Is(err, depot.ErrNotFound) {
		return errLockLost
	} else if err != nil {
		return err
	}
	data, t := l.r.sealLock(l.id, l.op)
	if err := l.r.store.Put(ctx, lockName(l.id), bytes.NewReader(data), int64(len(data)), nil); err != nil {
		return err
	}
	l.mu.Lock()
	l.renewed = t
	l.mu.Unlock()
	return nil
}

// check returns an error if the lock is gone or about to be called stale;
// called before a snapshot is written and while prune deletes.
func (l *heldLock) check(ctx context.Context) error {
	if l.expired() {
		return errLockLost
	}
	_, err := l.r.store.Stat(ctx, lockName(l.id))
	if errors.Is(err, depot.ErrNotFound) {
		return errLockLost
	}
	return err
}

func (l *heldLock) unlock() {
	l.stop()
	l.wg.Wait()
	l.cancel(nil)
	l.r.removeLock(l.id)
}

// removeLock deletes our own lock, also when the operation's context is done.
func (r *Repo) removeLock(id string) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	_ = r.store.Delete(ctx, lockName(id))
}

func (r *Repo) sealLock(id, op string) ([]byte, time.Time) {
	now := r.now()
	rec := lockRecord{Host: r.host, PID: os.Getpid(), Op: op, Time: now.UTC().Format(time.RFC3339Nano)}
	data, _ := json.Marshal(rec)
	return r.box.Seal(data, lockName(id)), now
}

// Locks lists the locks on the target.
func (r *Repo) Locks(ctx context.Context) ([]LockInfo, error) {
	var infos []depot.Info
	err := r.store.List(ctx, locksPrefix, func(info depot.Info) error {
		id, _ := strings.CutPrefix(info.Name, locksPrefix)
		if isHex(id, 32) {
			infos = append(infos, info)
		}
		return nil
	})
	if err != nil {
		return nil, fmt.Errorf("backup: list locks: %w", err)
	}
	var out []LockInfo
	for _, info := range infos {
		id := strings.TrimPrefix(info.Name, locksPrefix)
		li, err := r.readLock(ctx, id, info.ModTime)
		if errors.Is(err, depot.ErrNotFound) {
			continue // released meanwhile
		}
		if err != nil {
			return nil, err
		}
		out = append(out, li)
	}
	return out, nil
}

func (r *Repo) readLock(ctx context.Context, id string, modTime time.Time) (LockInfo, error) {
	li := LockInfo{ID: id, Time: modTime}
	sealed, err := readAll(ctx, r.store, lockName(id), maxLockSize)
	if errors.Is(err, depot.ErrNotFound) {
		return li, err
	}
	var rec lockRecord
	var t time.Time
	if err == nil {
		var plain []byte
		plain, err = r.box.Open(sealed, lockName(id))
		if err == nil {
			err = json.Unmarshal(plain, &rec)
		}
		if err == nil {
			t, err = time.Parse(time.RFC3339Nano, rec.Time)
		}
		if err == nil && (len(rec.Host) > maxHostLen || !printable(rec.Host) || len(rec.Op) > 32 || !printable(rec.Op)) {
			err = ErrFormat
		}
	}
	if err != nil {
		li.Unreadable = true
		li.Stale = r.now().Sub(modTime) > r.lockStale
		return li, nil
	}
	li.Host, li.PID, li.Op, li.Time = rec.Host, rec.PID, rec.Op, t
	li.Stale = r.now().Sub(t) > r.lockStale || (rec.Host == r.host && !r.pidAlive(rec.PID))
	return li, nil
}

// RemoveLock removes a lock, for an admin who knows its holder is gone
// although it is not stale yet.
func (r *Repo) RemoveLock(ctx context.Context, id string) error {
	if !isHex(id, 32) {
		return errors.New("backup: no such lock")
	}
	return r.store.Delete(ctx, lockName(id))
}

// pidAlive reports whether a process with this id runs on this host.
func pidAlive(pid int) bool {
	if pid <= 0 {
		return false
	}
	err := syscall.Kill(pid, 0)
	return err == nil || errors.Is(err, syscall.EPERM)
}
