package repo

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/danielgtmn/depot"
)

// Policy says which snapshots Prune keeps: the Last newest, and the newest
// of each of the last Daily days, Weekly weeks (ISO weeks) and Monthly
// months that have a snapshot, in UTC. The newest snapshot is always kept.
// For example {Daily: 7, Weekly: 4, Monthly: 6}.
type Policy struct {
	Last, Daily, Weekly, Monthly int
}

// PruneOptions are optional settings of Prune.
type PruneOptions struct {
	// DryRun only reports what would be removed.
	DryRun bool
}

// PruneSummary describes what Prune removed (or would remove).
type PruneSummary struct {
	Kept, Removed []SnapshotInfo
	// DeletedObjects and DeletedBytes (as stored) are the objects no kept
	// snapshot uses, also those left by failed backups.
	DeletedObjects int64
	DeletedBytes   int64
}

const (
	lockOpPrune = "prune"
	// lockCheckEvery is how often Prune makes sure it still holds the
	// target while it deletes.
	lockCheckEvery = 30 * time.Second
)

// Keep returns which of the snapshots (in any order) the policy keeps and
// which it removes, both newest first.
func (p Policy) Keep(snaps []SnapshotInfo) (keep, remove []SnapshotInfo) {
	sorted := append([]SnapshotInfo(nil), snaps...)
	sortNewestFirst(sorted)
	type bucket struct {
		n    int
		last string
		key  func(time.Time) string
	}
	buckets := []*bucket{
		{n: p.Daily, key: func(t time.Time) string { return t.Format("2006-01-02") }},
		{n: p.Weekly, key: func(t time.Time) string { y, w := t.ISOWeek(); return fmt.Sprintf("%d-%02d", y, w) }},
		{n: p.Monthly, key: func(t time.Time) string { return t.Format("2006-01") }},
	}
	for i, s := range sorted {
		kept := i == 0 || i < p.Last
		t := s.Time.UTC()
		for _, b := range buckets {
			if b.n <= 0 {
				continue
			}
			if k := b.key(t); k != b.last {
				b.last = k
				b.n--
				kept = true
			}
		}
		if kept {
			keep = append(keep, s)
		} else {
			remove = append(remove, s)
		}
	}
	return keep, remove
}

// Prune removes the snapshots the policy does not keep, then every object
// that no remaining snapshot uses. It holds the lock, so it never runs
// during a backup. If any kept snapshot cannot be read, nothing is deleted.
func (r *Repo) Prune(ctx context.Context, policy Policy, opts PruneOptions) (PruneSummary, error) {
	var sum PruneSummary
	if policy.Last < 0 || policy.Daily < 0 || policy.Weekly < 0 || policy.Monthly < 0 ||
		policy.Last+policy.Daily+policy.Weekly+policy.Monthly == 0 {
		return sum, errors.New("backup: the retention policy keeps nothing")
	}
	ctx, lk, err := r.lock(ctx, lockOpPrune)
	if err != nil {
		return sum, err
	}
	defer lk.unlock()

	snaps, err := r.Snapshots(ctx)
	if err != nil {
		return sum, err
	}
	sum.Kept, sum.Removed = policy.Keep(snaps)
	used := make(map[objKey]struct{})
	pagesRead := make(map[objKey]struct{})
	for _, s := range sum.Kept {
		if err := r.markUsed(ctx, s.ID, used, pagesRead); err != nil {
			if ctx.Err() != nil {
				return sum, err
			}
			return sum, fmt.Errorf("backup: prune stopped, nothing deleted: snapshot %s cannot be read (if it is damaged for good, forget it to let the clean-up go on): %w", s.ID, err)
		}
	}
	objs, err := r.listObjects(ctx)
	if err != nil {
		return sum, err
	}
	var unused []objKey
	for k, size := range objs {
		if _, ok := used[k]; !ok {
			unused = append(unused, k)
			sum.DeletedBytes += size
		}
	}
	sum.DeletedObjects = int64(len(unused))
	if opts.DryRun {
		return sum, nil
	}
	if err := lk.check(ctx); err != nil {
		return sum, err
	}
	// Snapshots first: until the last one is gone, no object it uses is
	// deleted. Lock checks go by time, between batches.
	names := make([]string, 0, len(sum.Removed)+len(unused))
	for _, s := range sum.Removed {
		names = append(names, snapshotName(s.ID))
	}
	for _, k := range unused {
		names = append(names, objectName(k.id()))
	}
	return sum, r.deleteAll(ctx, lk, names)
}

// deleteAll deletes the names in batches (one by one where the storage
// deletes only one at a time). Right before every delete it makes sure,
// by this process's own clock, that the lock cannot have been called stale
// meanwhile, and every lockCheckEvery that it is still on the target. The
// check and the delete are not one step; the gap is one call, against a
// lock that others call stale only after lockStale.
func (r *Repo) deleteAll(ctx context.Context, lk *heldLock, names []string) error {
	_, batched := r.store.(depot.BatchDeleter)
	checked := r.now()
	for len(names) > 0 {
		if elapsed(checked, r.now()) >= lockCheckEvery {
			if err := lk.check(ctx); err != nil {
				return err
			}
			checked = r.now()
		}
		if lk.expired() {
			return errLockLost
		}
		if !batched {
			if err := r.store.Delete(ctx, names[0]); err != nil && !errors.Is(err, depot.ErrNotFound) {
				return fmt.Errorf("backup: delete: %w", err)
			}
			names = names[1:]
			continue
		}
		n := min(r.pruneBatch, len(names))
		if err := depot.DeleteMany(ctx, r.store, names[:n]); err != nil {
			return fmt.Errorf("backup: delete: %w", err)
		}
		names = names[n:]
	}
	return nil
}

// Forget removes one snapshot, for one that cannot be read any more and
// keeps Prune from going on. Its objects are deleted by the next Prune
// unless another snapshot uses them. It takes the lock like Prune.
func (r *Repo) Forget(ctx context.Context, id string) error {
	if _, ok := parseSnapshotID(id); !ok {
		return ErrSnapshotNotFound
	}
	ctx, lk, err := r.lock(ctx, lockOpPrune)
	if err != nil {
		return err
	}
	defer lk.unlock()
	if _, err := r.store.Stat(ctx, snapshotName(id)); errors.Is(err, depot.ErrNotFound) {
		return ErrSnapshotNotFound
	} else if err != nil {
		return fmt.Errorf("backup: forget: %w", err)
	}
	if err := lk.check(ctx); err != nil {
		return err
	}
	return r.deleteAll(ctx, lk, []string{snapshotName(id)})
}

// markUsed adds the pages of a snapshot and the chunks they name to used.
// A page in pagesRead was read for another snapshot already and is skipped.
func (r *Repo) markUsed(ctx context.Context, id string, used, pagesRead map[objKey]struct{}) error {
	snap, err := r.Snapshot(ctx, id)
	if err != nil {
		return err
	}
	for _, p := range snap.m.Parts {
		for _, pid := range p.Pages {
			k := keyOf(pid)
			if _, ok := pagesRead[k]; ok {
				continue
			}
			es, err := r.readPage(ctx, pid)
			if err != nil {
				return fmt.Errorf("snapshot %s: %w", id, err)
			}
			for _, e := range es {
				for _, c := range e.Chunks {
					used[c] = struct{}{}
				}
			}
			used[k] = struct{}{}
			pagesRead[k] = struct{}{}
		}
	}
	return nil
}
