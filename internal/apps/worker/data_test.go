package worker

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
)

func keyed(key string) apps.Spec {
	s := spec()
	s.DataKey = key
	return s
}

func quotas(t *testing.T, work string) string {
	t.Helper()
	data, _ := os.ReadFile(filepath.Join(work, dirState, dataQuotasFile))
	return string(data)
}

// The first version of an app gets the app's data folder with a limit,
// asked of root through the limits file; every version mounts the same
// folder, and the data outlives the versions until it is removed.
func TestDataFolderOfAnApp(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	in, err := e.w.RunVersion(ctx, "shop", "v1", keyed("k1"))
	if err != nil || in.State != apps.StateRunning {
		t.Fatalf("%+v %v", in, err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v2", keyed("k1")); err != nil {
		t.Fatal(err)
	}
	e.rt.mu.Lock()
	starts := append([]Start(nil), e.rt.starts...)
	prepared := append([]string(nil), e.rt.prepared...)
	e.rt.mu.Unlock()
	want := filepath.Join(work, "data", "shop", "files")
	for _, s := range starts {
		if s.DataDir != want {
			t.Errorf("%s mounts %q", s.Name, s.DataDir)
		}
	}
	if len(prepared) != 1 || prepared[0] != filepath.Join(work, "data", "shop") {
		t.Errorf("prepared %v", prepared)
	}
	// Default: the room (2 GB) shared by the 3 apps there may be, at most 1 GB.
	if got := quotas(t, work); got != "0 715128832\n" {
		t.Errorf("limits file %q", got)
	}
	d, err := e.w.DataOf("shop")
	if err != nil || d.LimitBytes != 682<<20 || d.State != apps.DataReady || d.Key != "k1" {
		t.Fatalf("%+v %v", d, err)
	}
	if fi, err := os.Stat(filepath.Join(work, "data")); err != nil || fi.Mode().Perm() != 0o711 {
		t.Errorf("data area %v %v", fi, err)
	}
	e.disk().mu.Lock()
	project := e.disk().projects[filepath.Join(work, "data", "shop")]
	e.disk().mu.Unlock()
	if project != projectDataBase {
		t.Errorf("project %d", project)
	}

	// Another key: the data of an earlier app of that name.
	if _, err := e.w.RunVersion(ctx, "shop", "v3", keyed("k2")); !isStatus(err, statusConflict) {
		t.Errorf("other key: %v", err)
	}
	// Data cannot go while versions exist.
	if err := e.w.RemoveData(ctx, "shop"); !isStatus(err, statusConflict) {
		t.Errorf("remove with versions: %v", err)
	}

	// The data and its slot survive the versions and a restart.
	for _, v := range []string{"v1", "v2"} {
		if err := e.w.RemoveVersion(ctx, "shop", v); err != nil {
			t.Fatal(err)
		}
	}
	os.WriteFile(filepath.Join(want, "kept"), []byte("x"), 0o600)
	e.close()
	e2 := start(t, work, e.rt)
	d, err = e2.w.DataOf("shop")
	if err != nil || d.LimitBytes != 682<<20 || d.Key != "k1" {
		t.Fatalf("after restart: %+v %v", d, err)
	}
	if _, err := os.Stat(filepath.Join(want, "kept")); err != nil {
		t.Error(err)
	}
	e2.rt.mu.Lock()
	e2.rt.images[testImage] = true // removing the versions removed it
	e2.rt.mu.Unlock()
	if in, err := e2.w.RunVersion(ctx, "shop", "v4", keyed("k1")); err != nil || in.State != apps.StateRunning {
		t.Fatalf("v4: %+v %v", in, err)
	}
	e2.rt.mu.Lock()
	prepared = append([]string(nil), e2.rt.prepared...)
	e2.rt.mu.Unlock()
	if len(prepared) != 1 {
		t.Errorf("an existing data folder was prepared again: %v", prepared)
	}
	if err := e2.w.RemoveVersion(ctx, "shop", "v4"); err != nil {
		t.Fatal(err)
	}
	if err := e2.w.RemoveData(ctx, "shop"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(work, "data", "shop")); !os.IsNotExist(err) {
		t.Error("the data is kept")
	}
	if got := quotas(t, work); got != "\n" {
		t.Errorf("limits file %q", got)
	}
	// A new app of that name starts empty, with its own key.
	e2.rt.mu.Lock()
	e2.rt.images[testImage] = true
	e2.rt.mu.Unlock()
	if _, err := e2.w.RunVersion(ctx, "shop", "v5", keyed("k2")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(want, "kept")); !os.IsNotExist(err) {
		t.Error("a new app got the data of an earlier one")
	}
}

func (e *env) disk() *fakeDisk { return e.cfg.Disk.(*fakeDisk) }

// A version does not start while root has not set its data's limit.
func TestNoStartWithoutDataLimit(t *testing.T) {
	old := dataQuotaWait
	dataQuotaWait = 100 * time.Millisecond
	defer func() { dataQuotaWait = old }()
	work := t.TempDir()
	e := start(t, work, nil)
	e.disk().mu.Lock()
	e.disk().noQuota = true
	e.disk().mu.Unlock()
	in, err := e.w.RunVersion(context.Background(), "shop", "v1", keyed("k"))
	if err != nil {
		t.Fatal(err)
	}
	if in.State == apps.StateRunning || !strings.Contains(in.Message, "size limit of the app's data") {
		t.Fatalf("%+v", in)
	}
	if e.rt.startCount() != 0 {
		t.Error("started without the limit")
	}
	e.disk().mu.Lock()
	e.disk().noQuota = false
	e.disk().mu.Unlock()
	e.clock.add(time.Hour)
	waitFor(t, "the start once the limit is in place", func() bool { return e.rt.running(containerName("shop", "v1")) })
}

// The limits of all apps together never exceed the room for data.
func TestDataRoom(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "a", "v1", keyed("k")); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		limit  int64
		status int
	}{{1 << 20, statusBadRequest}, {3 << 30, statusNoSpace}} {
		if _, err := e.w.SetDataLimit(ctx, "a", c.limit); !isStatus(err, c.status) {
			t.Errorf("limit %d: %v", c.limit, err)
		}
	}
	os.WriteFile(filepath.Join(work, "data", "a", "files", "big"), make([]byte, 40<<20), 0o600)
	if _, err := e.w.SetDataLimit(ctx, "a", 32<<20); !isStatus(err, statusConflict) {
		t.Errorf("below what it holds: %v", err)
	}
	d, err := e.w.SetDataLimit(ctx, "a", 1900<<20)
	if err != nil || d.LimitBytes != 1900<<20 || d.UsedBytes != 40<<20 {
		t.Fatalf("%+v %v", d, err)
	}
	if got := quotas(t, work); got != "0 1992294400\n" {
		t.Errorf("limits file %q", got)
	}
	// 148 MB are left: the next app gets them, the one after none.
	if _, err := e.w.RunVersion(ctx, "b", "v1", keyed("k")); err != nil {
		t.Fatal(err)
	}
	if d, _ := e.w.DataOf("b"); d.LimitBytes != 148<<20 {
		t.Errorf("b got %d", d.LimitBytes)
	}
	if _, err := e.w.RunVersion(ctx, "c", "v1", keyed("k")); !isStatus(err, statusNoSpace) {
		t.Errorf("c: %v", err)
	}
	e.w.mu.Lock()
	_, slot := e.w.slots["c"]
	_, data := e.w.data["c"]
	e.w.mu.Unlock()
	if slot || data {
		t.Error("a refused app kept a slot or data")
	}
	st := e.w.Status()
	if st.DataBytes != 2<<30 || st.DataAssignedBytes != 2048<<20 {
		t.Errorf("status %+v", st)
	}
}

// A version saved before apps had data gets its data when it starts, and
// the first key the panel gives.
func TestDataOfAnOlderVersion(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	if _, err := e.w.RunVersion(ctx, "shop", "v1", keyed("k1")); err != nil {
		t.Fatalf("the first key: %v", err)
	}
	if d, _ := e.w.DataOf("shop"); d.Key != "k1" {
		t.Errorf("key %q", d.Key)
	}
}

// Data without a key is taken over only by an app that is not newer than
// the data (#147 review L5).
func TestKeylessDataIsNotTakenByANewerApp(t *testing.T) {
	work := t.TempDir()
	e := start(t, work, nil)
	ctx := context.Background()
	if _, err := e.w.RunVersion(ctx, "shop", "v1", spec()); err != nil {
		t.Fatal(err)
	}
	d, _ := e.w.DataOf("shop")
	created, err := time.Parse(time.RFC3339, d.CreatedAt)
	if err != nil {
		t.Fatalf("created %q", d.CreatedAt)
	}
	newer := keyed("k2")
	newer.DataSince = created.Add(time.Hour).Unix()
	if _, err := e.w.RunVersion(ctx, "shop", "v2", newer); !isStatus(err, statusConflict) {
		t.Errorf("a newer app took the data: %v", err)
	}
	older := keyed("k1")
	older.DataSince = created.Add(-time.Hour).Unix()
	if _, err := e.w.RunVersion(ctx, "shop", "v2", older); err != nil {
		t.Fatal(err)
	}
	if d, _ := e.w.DataOf("shop"); d.Key != "k1" {
		t.Errorf("key %q", d.Key)
	}
}
