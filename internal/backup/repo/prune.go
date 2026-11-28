package repo

import (
	"context"
	"errors"
	"fmt"
	"time"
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

const lockOpPrune = "prune"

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
	for _, s := range sum.Kept {
		snap, err := r.Snapshot(ctx, s.ID)
		if err != nil {
			return sum, fmt.Errorf("backup: prune stopped, nothing deleted: %w", err)
		}
		for _, e := range snap.m.Entries {
			for _, c := range e.Chunks {
				used[keyOf(c)] = struct{}{}
			}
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
	for _, s := range sum.Removed {
		if err := r.store.Delete(ctx, snapshotName(s.ID)); err != nil {
			return sum, fmt.Errorf("backup: delete snapshot: %w", err)
		}
	}
	for i, k := range unused {
		if i%1000 == 0 {
			if err := lk.check(ctx); err != nil {
				return sum, err
			}
		}
		if err := r.store.Delete(ctx, objectName(k.id())); err != nil {
			return sum, fmt.Errorf("backup: delete object: %w", err)
		}
	}
	return sum, nil
}
