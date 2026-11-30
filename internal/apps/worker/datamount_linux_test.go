//go:build linux

package worker

import (
	"slices"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

var acmeData = []kernelMount{{point: "/data", root: "/data/acme/files", write: true}}

// The adoption check accepts exactly the app's own data folder at /data,
// from the app disk, with nosuid, nodev and noexec.
func TestCheckMountinfo(t *testing.T) {
	good := "4756 4761 7:1 /data/acme/files /data rw,nosuid,nodev,noexec,noatime - ext4 /dev/loop1 rw,prjquota\n" +
		"4000 4761 0:50 / /tmp rw,nosuid,nodev - tmpfs tmpfs rw\n"
	if err := checkMountinfo(good, "7:1", acmeData); err != nil {
		t.Fatal(err)
	}
	for name, info := range map[string]string{
		"no noexec":     "1 2 7:1 /data/acme/files /data rw,nosuid,nodev,noatime - ext4 /dev/loop1 rw\n",
		"another app":   "1 2 7:1 /data/other/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"another disk":  "1 2 8:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/sda1 rw\n",
		"read-only":     "1 2 7:1 /data/acme/files /data ro,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"nothing":       "",
		"one below":     "1 2 7:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n3 1 0:9 / /data/x rw,nosuid,nodev,noexec - tmpfs t rw\n",
		"twice":         "1 2 7:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n3 1 7:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"escaped other": "1 2 7:1 /data/acme\\040x/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"a database":    "1 2 7:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n3 1 7:1 /sockets/db /run/ownpanel/db/db ro,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
	} {
		if err := checkMountinfo(info, "7:1", acmeData); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}

// An app that uses a database has its socket folder read-only at
// /run/ownpanel/db/<db>; the database has its own writable at its socket.
func TestCheckMountinfoSockets(t *testing.T) {
	data := "1 2 7:1 /data/acme/files /data rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n"
	sock := "3 2 7:1 /sockets/db /run/ownpanel/db/db ro,nosuid,nodev,noexec,noatime - ext4 /dev/loop1 rw\n"
	want := append(slices.Clone(acmeData), kernelMount{point: "/run/ownpanel/db/db", root: "/sockets/db"})
	if err := checkMountinfo(data+sock, "7:1", want); err != nil {
		t.Fatal(err)
	}
	for name, info := range map[string]string{
		"missing":         data,
		"writable":        data + strings.Replace(sock, " ro,", " rw,", 1),
		"exec":            data + strings.Replace(sock, ",noexec", "", 1),
		"another db":      data + strings.Replace(sock, "/sockets/db ", "/sockets/other ", 1),
		"its data":        data + strings.Replace(sock, "/sockets/db ", "/data/db/files ", 1),
		"another disk":    data + strings.Replace(sock, "7:1", "8:1", 1),
		"one more":        data + sock + "4 2 7:1 /sockets/x /run/ownpanel/db/x ro,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"below the mount": data + sock + "4 3 0:9 / /run/ownpanel/db/db/x ro,nosuid,nodev,noexec - tmpfs t rw\n",
	} {
		if err := checkMountinfo(info, "7:1", want); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	db := []kernelMount{acmeData[0], {point: "/run/postgresql", root: "/sockets/acme", write: true}}
	if err := checkMountinfo(data+"3 2 7:1 /sockets/acme /run/postgresql rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n", "7:1", db); err != nil {
		t.Fatal(err)
	}
	if err := checkMountinfo(data+"3 2 7:1 /sockets/acme /run/postgresql ro,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n", "7:1", db); err == nil {
		t.Error("a read-only socket folder of the database was accepted")
	}
}

func TestMountsOK(t *testing.T) {
	data := wantMount{"/m/data/a/files", "/data", true}
	m := []inspectedMount{{Type: "bind", Source: "/m/data/a/files", Destination: "/data", RW: true, Options: []string{"nosuid", "nodev", "noexec", "rbind"}}}
	b := []string{"/m/data/a/files:/data:rw,nosuid,nodev,noexec,rprivate"}
	if !mountsOK(m, b, []wantMount{data}) {
		t.Fatal("refused")
	}
	if mountsOK(m, b, []wantMount{{"/m/data/b/files", "/data", true}}) || mountsOK(append(m, m[0]), b, []wantMount{data}) || mountsOK(nil, nil, []wantMount{data}) ||
		mountsOK(m, []string{"/m/data/a/files:/data:ro,nosuid,nodev,noexec"}, []wantMount{data}) {
		t.Error("accepted")
	}
	sock := wantMount{"/m/sockets/db", "/run/ownpanel/db/db", false}
	ms := append(slices.Clone(m), inspectedMount{Type: "bind", Source: "/m/sockets/db", Destination: "/run/ownpanel/db/db", RW: false})
	bs := append(slices.Clone(b), "/m/sockets/db:/run/ownpanel/db/db:ro,nosuid,nodev,noexec,rprivate")
	if !mountsOK(ms, bs, []wantMount{data, sock}) {
		t.Fatal("refused the socket folder")
	}
	if mountsOK(ms, bs, []wantMount{data}) || mountsOK(m, b, []wantMount{data, sock}) {
		t.Error("accepted another number of mounts")
	}
	rw := slices.Clone(ms)
	rw[1].RW = true
	if mountsOK(rw, bs, []wantMount{data, sock}) {
		t.Error("accepted a writable socket folder")
	}
	bw := slices.Clone(bs)
	bw[1] = "/m/sockets/db:/run/ownpanel/db/db:rw,nosuid,nodev,noexec"
	if mountsOK(ms, bw, []wantMount{data, sock}) {
		t.Error("accepted socket options without ro")
	}
}

func TestEngineOK(t *testing.T) {
	if !engineOK("", nil, "") || !engineOK("1000", []string{"x"}, "") {
		t.Error("an app was refused")
	}
	if !engineOK("999:999", dbengine.Postgres.Args, "postgres") {
		t.Error("postgres was refused")
	}
	if engineOK("", dbengine.Postgres.Args, "postgres") || engineOK("999:999", []string{"postgres"}, "postgres") || engineOK("999:999", dbengine.Postgres.Args, "nope") {
		t.Error("accepted")
	}
}

// The mount the data comes from is the whole app disk, once, without
// programs.
func TestCheckDataMountInfo(t *testing.T) {
	work := "1 2 7:1 / /w rw,nosuid,nodev - ext4 /dev/loop1 rw,prjquota\n"
	good := work + "3 2 7:1 / /m rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw,prjquota\n"
	if err := checkDataMountInfo(good, "/w", "/m"); err != nil {
		t.Fatal(err)
	}
	for name, info := range map[string]string{
		"missing":   work,
		"exec":      work + "3 2 7:1 / /m rw,nosuid,nodev - ext4 /dev/loop1 rw\n",
		"subfolder": work + "3 2 7:1 /data /m rw,nosuid,nodev,noexec - ext4 /dev/loop1 rw\n",
		"other dev": work + "3 2 8:1 / /m rw,nosuid,nodev,noexec - ext4 /dev/sda1 rw\n",
		"twice":     good + "4 3 0:9 / /m rw,nosuid,nodev - tmpfs t rw\n",
	} {
		if err := checkDataMountInfo(info, "/w", "/m"); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
