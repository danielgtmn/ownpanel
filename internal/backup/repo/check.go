package repo

import (
	"context"
	"errors"
	"fmt"
	"strings"

	"github.com/danielgtmn/depot"
)

// ErrCheckFailed means Check found problems (listed in CheckResult).
var ErrCheckFailed = errors.New("backup: the check found problems")

// CheckOptions are optional settings of Check.
type CheckOptions struct {
	// ReadData downloads and verifies every object a snapshot uses,
	// instead of only checking that it exists.
	ReadData bool
	// Progress, if set, is called after every object read with ReadData.
	Progress func(CheckProgress)
}

// CheckProgress tells how far reading the chunks is.
type CheckProgress struct {
	Read, Total int64
}

// CheckResult describes the state of a target.
type CheckResult struct {
	Snapshots int
	// Objects is how many objects (chunks and pages) the snapshots use;
	// Unused how many are
	// on the target but used by none (Prune deletes them).
	Objects int64
	Unused  int64
	// Problems in words, without secrets; at most maxProblems.
	Problems []string
}

const maxProblems = 1000

func (c *CheckResult) problem(format string, args ...any) {
	if len(c.Problems) < maxProblems {
		c.Problems = append(c.Problems, fmt.Sprintf(format, args...))
	} else if len(c.Problems) == maxProblems {
		c.Problems = append(c.Problems, "… and more")
	}
}

// Check reads every snapshot with all its pages, checks them as a restore
// does, and checks that every object they use is on the target; with
// ReadData it also opens and verifies each chunk (pages are always read). It takes no
// lock: run during a prune, it may report objects the prune just removed.
// It returns ErrCheckFailed when it found problems.
func (r *Repo) Check(ctx context.Context, opts CheckOptions) (CheckResult, error) {
	var res CheckResult
	err := r.store.List(ctx, snapshotsPrefix, func(info depot.Info) error {
		if _, ok := parseSnapshotID(strings.TrimPrefix(info.Name, snapshotsPrefix)); !ok {
			res.problem("unexpected blob %s", info.Name)
		}
		return nil
	})
	if err != nil {
		return res, fmt.Errorf("backup: list snapshots: %w", err)
	}
	snaps, err := r.Snapshots(ctx)
	if err != nil {
		return res, err
	}
	res.Snapshots = len(snaps)
	// want is the length each used chunk must have; pages are the page
	// objects (read while walking).
	want := make(map[objKey]int)
	pages := make(map[objKey]struct{})
	for _, s := range snaps {
		snap, err := r.Snapshot(ctx, s.ID)
		if err == nil {
			for _, p := range snap.m.Parts {
				for _, id := range p.Pages {
					pages[keyOf(id)] = struct{}{}
				}
			}
			err = snap.walk(ctx, func(e *entry) error {
				for i, c := range e.Chunks {
					k, n := keyOf(c), chunkLen(e.Size, snap.m.ChunkSize, i)
					if old, ok := want[k]; ok && old != n {
						res.problem("object %s is used with different lengths", c)
					}
					want[k] = n
				}
				return nil
			})
		}
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.problem("snapshot %s cannot be read: %v", s.ID, err)
		}
	}
	for k := range pages {
		if _, ok := want[k]; !ok {
			want[k] = -1 // a page; its length was checked when it was read
		}
	}
	res.Objects = int64(len(want))

	have := make(map[objKey]int64)
	err = r.store.List(ctx, objectsPrefix, func(info depot.Info) error {
		id, ok := parseObjectName(info.Name)
		if !ok {
			res.problem("unexpected blob %s", info.Name)
			return nil
		}
		have[keyOf(id)] = info.Size
		if info.Size > r.maxObjectSize() {
			res.problem("object %s is too large", id)
		}
		return nil
	})
	if err != nil {
		return res, fmt.Errorf("backup: list objects: %w", err)
	}
	for k := range have {
		if _, ok := want[k]; !ok {
			res.Unused++
		}
	}
	var read, total int64
	for _, n := range want {
		if n >= 0 {
			total++
		}
	}
	for k, n := range want {
		if _, ok := have[k]; !ok {
			res.problem("object %s is missing", k.id())
			continue
		}
		if !opts.ReadData || n < 0 {
			continue
		}
		data, err := r.readObject(ctx, k.id())
		if err != nil {
			if ctx.Err() != nil {
				return res, ctx.Err()
			}
			res.problem("%v", err)
		} else if len(data) != n {
			res.problem("object %s has the wrong length", k.id())
		}
		read++
		if opts.Progress != nil {
			opts.Progress(CheckProgress{Read: read, Total: total})
		}
	}
	if len(res.Problems) > 0 {
		return res, ErrCheckFailed
	}
	return res, nil
}
