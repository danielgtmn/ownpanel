package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"

	"github.com/danielgtmn/depot"

	backuprepo "github.com/danielgtmn/ownpanel/internal/backup/repo"
	"github.com/danielgtmn/ownpanel/internal/backup/target"
	"github.com/danielgtmn/ownpanel/internal/panel"
)

// What the panel does on backup targets itself (#162): set one up, test
// it, list its backups. It goes through the same child process as
// backup-target and the worker (backuptarget_child.go), run as the panel's
// own user, so the settings and the recovery key only travel through a
// pipe and the panel's memory never holds the target's connections.

// childTargets is the panel's panel.BackupTargets.
type childTargets struct{}

var (
	_ panel.BackupTargets   = childTargets{}
	_ panel.BackupMailboxes = childTargets{}
)

func (childTargets) Init(ctx context.Context, c target.Config, key string) (string, error) {
	resp, err := runTargetChild(ctx, targetRequest{Op: "init", Target: c, Key: key}, nil)
	if err != nil {
		return "", err
	}
	return resp.TargetID, nil
}

func (childTargets) Test(ctx context.Context, c target.Config, key string) (panel.BackupTest, error) {
	resp, err := runTargetChild(ctx, targetRequest{Op: "test", Target: c, Key: key}, nil)
	if err != nil {
		return panel.BackupTest{}, err
	}
	if resp.Test == nil {
		return panel.BackupTest{}, errors.New("no result from the test")
	}
	return panel.BackupTest{SetUp: resp.Test.SetUp, Opens: resp.Test.Opens, RepositoryID: clean(resp.TargetID)}, nil
}

func (childTargets) Snapshots(ctx context.Context, c target.Config, key string) ([]panel.BackupSnapshot, error) {
	resp, err := runTargetChild(ctx, targetRequest{Op: "list", Target: c, Key: key}, nil)
	if err != nil {
		return nil, err
	}
	out := make([]panel.BackupSnapshot, 0, len(resp.Snapshots))
	for _, s := range resp.Snapshots {
		parts := make([]string, 0, len(s.Parts))
		for _, p := range s.Parts {
			parts = append(parts, clean(p))
		}
		out = append(out, panel.BackupSnapshot{ID: clean(s.ID), Time: s.Time, Host: clean(s.Host), Parts: parts,
			Files: s.Files, Bytes: s.Bytes, Error: clean(s.Error), Code: s.Code})
	}
	return out, nil
}

func (childTargets) RestoreMailbox(ctx context.Context, c target.Config, key string, req panel.BackupMailboxRequest,
	progress func(panel.BackupMailboxProgress)) (panel.BackupMailboxArchive, error) {
	treq := targetRequest{Op: "mailbox", Target: c, Key: key, Snapshot: req.Snapshot, StorageID: req.StorageID,
		Folder: req.Folder, WorkDir: req.WorkDir}
	resp, err := runTargetChildProgress(ctx, treq, nil, func(line []byte) {
		var p mailboxProgress
		if progress != nil && json.Unmarshal(line, &p) == nil {
			progress(panel.BackupMailboxProgress{Messages: p.Messages, Bytes: p.Bytes})
		}
	})
	if err != nil {
		return panel.BackupMailboxArchive{}, err
	}
	m := resp.Mailbox
	if m == nil {
		return panel.BackupMailboxArchive{}, errors.New("no result from the restore")
	}
	return panel.BackupMailboxArchive{Zip: m.Zip, Size: m.Size, Messages: m.Messages, Bytes: m.Bytes, Folders: m.Folders,
		Deleted: m.Deleted, TooLarge: m.TooLarge, Unindexed: m.Unindexed, Renamed: m.Renamed, NoIndex: m.NoIndex}, nil
}

// testResult is what the "test" operation found.
type testResult struct {
	SetUp bool `json:"set_up"`
	Opens bool `json:"opens"`
}

// testObjectSize is the size of the object the test writes.
const testObjectSize = 64

// serveTest is the child's "test": write, read back and delete a small
// object under a scratch name, then look whether the target is set up and,
// with a key, whether the key opens it. The recovery key is optional here.
func serveTest(ctx context.Context, req targetRequest) (targetResponse, error) {
	var resp targetResponse
	store, err := req.Target.Open(ctx)
	if err != nil {
		return resp, err
	}
	defer store.Close()

	var rnd [8]byte
	data := make([]byte, testObjectSize)
	if _, err := rand.Read(rnd[:]); err != nil {
		return resp, err
	}
	if _, err := rand.Read(data); err != nil {
		return resp, err
	}
	name := "ownpanel-test-" + hex.EncodeToString(rnd[:])
	if err := store.Put(ctx, name, bytes.NewReader(data), int64(len(data)), nil); err != nil {
		return resp, fmt.Errorf("could not write to the target: %w", err)
	}
	got, gerr := readTestObject(ctx, store, name)
	derr := store.Delete(ctx, name)
	switch {
	case gerr != nil:
		return resp, fmt.Errorf("could not read back from the target: %w", gerr)
	case !bytes.Equal(got, data):
		return resp, errors.New("the target gave back something else than was written")
	case derr != nil:
		return resp, fmt.Errorf("could not delete from the target: %w", derr)
	}

	res := &testResult{}
	// "config" is the name of a target's settings in the backup format
	// (internal/backup/repo).
	if _, err := store.Stat(ctx, "config"); err == nil {
		res.SetUp = true
	} else if !errors.Is(err, depot.ErrNotFound) {
		return resp, err
	}
	if res.SetUp && req.Key != "" {
		key, err := backuprepo.ParseRecoveryKey(req.Key)
		req.Key = ""
		if err != nil {
			return resp, err
		}
		r, err := backuprepo.Open(ctx, store, key, backuprepo.Options{})
		switch {
		case err == nil:
			res.Opens, resp.TargetID = true, r.ID()
		case !errors.Is(err, backuprepo.ErrWrongKey):
			return resp, err
		}
	}
	resp.Test = res
	return resp, nil
}

func readTestObject(ctx context.Context, store depot.Store, name string) ([]byte, error) {
	rc, err := store.Get(ctx, name)
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(io.LimitReader(rc, testObjectSize+1))
}
