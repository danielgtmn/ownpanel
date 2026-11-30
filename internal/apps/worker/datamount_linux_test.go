//go:build linux

package worker

import (
	"slices"
	"strings"
	"testing"

	"github.com/danielgtmn/ownpanel/internal/apps"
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
	pg := dbengine.Postgres
	st := func(engine string, public bool) Start {
		s := Start{Engine: engine, Limits: apps.Limits{MemoryBytes: 512 << 20}}
		if public {
			s.Public = &PublicStart{Port: 15432, TLS: "/m/tls/db"}
		}
		return s
	}
	if !engineOK("", nil, st("", false)) || !engineOK("1000", []string{"x"}, st("", false)) {
		t.Error("an app was refused")
	}
	if !engineOK("999:999", pg.Args, st("postgres", false)) {
		t.Error("postgres was refused")
	}
	exposed := append(slices.Clone(pg.Args), pg.PublicArgs...)
	if !engineOK("999:999", exposed, st("postgres", true)) {
		t.Error("an exposed postgres was refused")
	}
	if engineOK("", pg.Args, st("postgres", false)) || engineOK("999:999", []string{"postgres"}, st("postgres", false)) || engineOK("999:999", pg.Args, st("nope", false)) {
		t.Error("accepted")
	}
	// An exposed database without TLS, a database with TLS arguments it
	// should not have, an app that is "exposed".
	if engineOK("999:999", pg.Args, st("postgres", true)) || engineOK("999:999", exposed, st("postgres", false)) || engineOK("", nil, st("", true)) {
		t.Error("accepted other arguments")
	}
	// MongoDB: its cache follows the memory limit, so another limit is
	// another command.
	m := dbengine.MongoDB
	local := m.ServerArgs(512<<20, false)
	if !engineOK("999:999", local, st("mongodb", false)) || !engineOK("999:999", m.ServerArgs(512<<20, true), st("mongodb", true)) {
		t.Error("mongodb was refused")
	}
	other := st("mongodb", false)
	other.Limits.MemoryBytes = 4 << 30
	if engineOK("999:999", local, other) || engineOK("999:999", m.Args, st("mongodb", false)) || engineOK("999:999", local, st("mongodb", true)) {
		t.Error("mongodb with other arguments was accepted")
	}
	// An app that asked for a user runs as exactly that one.
	asked := st("", false)
	asked.User = "10001:10001"
	if !engineOK("10001:10001", nil, asked) {
		t.Error("an app with its user was refused")
	}
	if engineOK("", nil, asked) || engineOK("0:0", nil, asked) {
		t.Error("an app with another user than it asked for was accepted")
	}
}

func TestPortsOK(t *testing.T) {
	app := Start{Port: 3000, HostPort: 20001}
	db := Start{Port: 5432, HostPort: 20002, Engine: "postgres", Public: &PublicStart{Port: 15432, TLS: "/m/tls/db"}}
	loop := func(c string, p string) map[string][]portBinding {
		return map[string][]portBinding{c: {{HostIP: "127.0.0.1", HostPort: p}}}
	}
	if !portsOK(loop("3000/tcp", "20001"), app) {
		t.Error("an app was refused")
	}
	both := map[string][]portBinding{"5432/tcp": {{HostIP: "127.0.0.1", HostPort: "20002"}, {HostIP: "", HostPort: "15432"}}}
	if !portsOK(both, db) {
		t.Error("an exposed database was refused")
	}
	for name, c := range map[string]struct {
		b map[string][]portBinding
		s Start
	}{
		"app on all addresses":    {map[string][]portBinding{"3000/tcp": {{HostIP: "", HostPort: "20001"}}}, app},
		"app with a second port":  {map[string][]portBinding{"3000/tcp": {{HostIP: "127.0.0.1", HostPort: "20001"}, {HostIP: "", HostPort: "15432"}}}, app},
		"database without public": {loop("5432/tcp", "20002"), db},
		"public port on loopback": {map[string][]portBinding{"5432/tcp": {{HostIP: "127.0.0.1", HostPort: "20002"}, {HostIP: "127.0.0.1", HostPort: "15432"}}}, db},
		"another public port":     {map[string][]portBinding{"5432/tcp": {{HostIP: "127.0.0.1", HostPort: "20002"}, {HostIP: "", HostPort: "15433"}}}, db},
		"public to another port":  {map[string][]portBinding{"5432/tcp": {{HostIP: "127.0.0.1", HostPort: "20002"}}, "22/tcp": {{HostIP: "", HostPort: "15432"}}}, db},
		"exposed app (no engine)": {loop("3000/tcp", "20001"), Start{Port: 3000, HostPort: 20001, Public: db.Public}},
	} {
		if portsOK(c.b, c.s) {
			t.Errorf("%s: accepted", name)
		}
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
