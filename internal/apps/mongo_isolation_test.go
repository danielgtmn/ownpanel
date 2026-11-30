//go:build podman && linux

package apps_test

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/pbkdf2"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/danielgtmn/ownpanel/internal/apps"
	"github.com/danielgtmn/ownpanel/internal/dbengine"
)

// MongoDB as a database engine (#242), checked on a real server like
// PostgreSQL: a linked app (another id range) connects over the socket
// with the password, an app that is not linked sees no socket, a dump
// comes back with a restore, a restart of the service adopts both, and an
// exposed database answers only with TLS.
//
// The pinned image is pulled by root's Podman (Internet needed) and
// loaded into the app service's store; OWNPANEL_APPTEST_MONGODB names an
// archive of it (podman save) instead. On amd64 MongoDB needs a processor
// with AVX.

// mongoHandler is the linked app's side: /mongo?socket=&password=&op=
// runs one fixed operation over the socket folder as root and answers
// "OK <n>" or the error; tls=1 asks for TLS without checking the
// certificate (the socket of an exposed database).
func mongoHandler(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var conf *tls.Config
	if q.Get("tls") == "1" {
		conf = &tls.Config{InsecureSkipVerify: true}
	}
	n, err := mongoOp("unix", filepath.Join(q.Get("socket"), dbengine.MongoDB.SocketName), conf, q.Get("password"), q.Get("op"))
	if err != nil {
		fmt.Fprint(w, "ERROR ", err)
		return
	}
	fmt.Fprint(w, "OK ", n)
}

// mongoOp logs in as root and runs op: ping, insert (a document into
// shop.kept), count (of shop.kept) or drop (of the database shop).
func mongoOp(network, addr string, conf *tls.Config, password, op string) (int, error) {
	c, err := net.DialTimeout(network, addr, 5*time.Second)
	if err != nil {
		return 0, err
	}
	defer c.Close()
	c.SetDeadline(time.Now().Add(30 * time.Second))
	if conf != nil {
		tc := tls.Client(c, conf)
		if err := tc.Handshake(); err != nil {
			return 0, err
		}
		c = tc
	}
	m := &mongoConn{c: c}
	if err := m.login("root", password); err != nil {
		return 0, err
	}
	var cmd bdoc
	switch op {
	case "ping":
		cmd = bdoc{{"ping", int32(1)}, {"$db", "admin"}}
	case "insert":
		cmd = bdoc{{"insert", "kept"}, {"documents", []any{bdoc{{"x", int32(7)}}}}, {"$db", "shop"}}
	case "count":
		cmd = bdoc{{"count", "kept"}, {"$db", "shop"}}
	case "drop":
		cmd = bdoc{{"dropDatabase", int32(1)}, {"$db", "shop"}}
	default:
		return 0, errors.New("unknown operation")
	}
	ans, err := m.cmd(cmd)
	if err != nil {
		return 0, err
	}
	return int(num(ans["n"])), nil
}

// A minimal MongoDB client: OP_MSG with the BSON it needs, and
// SCRAM-SHA-256.

type bkv struct {
	k string
	v any
}

// bdoc is a BSON document in order.
type bdoc []bkv

func bsonDoc(d bdoc) []byte {
	b := []byte{0, 0, 0, 0}
	for _, e := range d {
		b = bsonElem(b, e.k, e.v)
	}
	b = append(b, 0)
	binary.LittleEndian.PutUint32(b, uint32(len(b)))
	return b
}

func bsonElem(b []byte, k string, v any) []byte {
	key := append([]byte(k), 0)
	switch x := v.(type) {
	case string:
		b = append(append(b, 0x02), key...)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(x)+1))
		return append(append(b, x...), 0)
	case int32:
		b = append(append(b, 0x10), key...)
		return binary.LittleEndian.AppendUint32(b, uint32(x))
	case bool:
		b = append(append(b, 0x08), key...)
		if x {
			return append(b, 1)
		}
		return append(b, 0)
	case []byte:
		b = append(append(b, 0x05), key...)
		b = binary.LittleEndian.AppendUint32(b, uint32(len(x)))
		return append(append(b, 0), x...)
	case bdoc:
		return append(append(append(b, 0x03), key...), bsonDoc(x)...)
	case []any:
		var arr bdoc
		for i, e := range x {
			arr = append(arr, bkv{strconv.Itoa(i), e})
		}
		return append(append(append(b, 0x04), key...), bsonDoc(arr)...)
	}
	panic(fmt.Sprintf("bson: %T", v))
}

// bsonParse reads a document into a map (arrays as maps with "0", "1"…).
func bsonParse(b []byte) (map[string]any, error) {
	if len(b) < 5 || int(binary.LittleEndian.Uint32(b)) != len(b) {
		return nil, errors.New("bson: bad length")
	}
	out := map[string]any{}
	p := b[4 : len(b)-1]
	for len(p) > 0 {
		typ := p[0]
		i := bytes.IndexByte(p[1:], 0)
		if i < 0 {
			return nil, errors.New("bson: bad key")
		}
		key := string(p[1 : 1+i])
		p = p[2+i:]
		var n int
		switch typ {
		case 0x01:
			out[key], n = math.Float64frombits(binary.LittleEndian.Uint64(p)), 8
		case 0x02:
			l := int(binary.LittleEndian.Uint32(p))
			out[key], n = string(p[4:4+l-1]), 4+l
		case 0x03, 0x04:
			l := int(binary.LittleEndian.Uint32(p))
			d, err := bsonParse(p[:l])
			if err != nil {
				return nil, err
			}
			out[key], n = d, l
		case 0x05:
			l := int(binary.LittleEndian.Uint32(p))
			out[key], n = slices.Clone(p[5:5+l]), 5+l
		case 0x07:
			n = 12
		case 0x08:
			out[key], n = p[0] == 1, 1
		case 0x09, 0x11:
			n = 8
		case 0x0A:
			n = 0
		case 0x10:
			out[key], n = float64(int32(binary.LittleEndian.Uint32(p))), 4
		case 0x12:
			out[key], n = float64(int64(binary.LittleEndian.Uint64(p))), 8
		default:
			return nil, fmt.Errorf("bson: type %#x", typ)
		}
		p = p[n:]
	}
	return out, nil
}

func num(v any) float64 {
	f, _ := v.(float64)
	return f
}

type mongoConn struct {
	c  net.Conn
	id uint32
}

// cmd sends one command (OP_MSG) and returns the answer; ok: 0 is an
// error with its message.
func (m *mongoConn) cmd(d bdoc) (map[string]any, error) {
	m.id++
	body := append([]byte{0, 0, 0, 0, 0}, bsonDoc(d)...)
	h := binary.LittleEndian.AppendUint32(nil, uint32(16+len(body)))
	h = binary.LittleEndian.AppendUint32(h, m.id)
	h = binary.LittleEndian.AppendUint32(h, 0)
	h = binary.LittleEndian.AppendUint32(h, 2013)
	if _, err := m.c.Write(append(h, body...)); err != nil {
		return nil, err
	}
	var rh [16]byte
	if _, err := io.ReadFull(m.c, rh[:]); err != nil {
		return nil, err
	}
	l := binary.LittleEndian.Uint32(rh[:])
	if l < 21 || l > 48<<20 || binary.LittleEndian.Uint32(rh[12:]) != 2013 {
		return nil, errors.New("not an OP_MSG answer")
	}
	rb := make([]byte, l-16)
	if _, err := io.ReadFull(m.c, rb); err != nil {
		return nil, err
	}
	if rb[4] != 0 {
		return nil, errors.New("unexpected section")
	}
	ans, err := bsonParse(rb[5:])
	if err != nil {
		return nil, err
	}
	if num(ans["ok"]) != 1 {
		msg, _ := ans["errmsg"].(string)
		return ans, errors.New(msg)
	}
	return ans, nil
}

// login authenticates as user in admin with SCRAM-SHA-256.
func (m *mongoConn) login(user, password string) error {
	nonce := make([]byte, 18)
	rand.Read(nonce)
	clientBare := "n=" + strings.NewReplacer("=", "=3D", ",", "=2C").Replace(user) + ",r=" + base64.StdEncoding.EncodeToString(nonce)
	ans, err := m.cmd(bdoc{{"saslStart", int32(1)}, {"mechanism", "SCRAM-SHA-256"}, {"payload", []byte("n,," + clientBare)},
		{"options", bdoc{{"skipEmptyExchange", true}}}, {"$db", "admin"}})
	if err != nil {
		return err
	}
	serverFirst := string(ans["payload"].([]byte))
	attrs := map[string]string{}
	for _, kv := range strings.Split(serverFirst, ",") {
		if k, v, ok := strings.Cut(kv, "="); ok {
			attrs[k] = v
		}
	}
	salt, _ := base64.StdEncoding.DecodeString(attrs["s"])
	iter, _ := strconv.Atoi(attrs["i"])
	salted, err := pbkdf2.Key(sha256.New, password, salt, iter, 32)
	if err != nil {
		return err
	}
	mac := func(key []byte, s string) []byte {
		h := hmac.New(sha256.New, key)
		h.Write([]byte(s))
		return h.Sum(nil)
	}
	clientKey := mac(salted, "Client Key")
	stored := sha256.Sum256(clientKey)
	final := "c=biws,r=" + attrs["r"]
	auth := clientBare + "," + serverFirst + "," + final
	sig := mac(stored[:], auth)
	proof := make([]byte, len(clientKey))
	for i := range proof {
		proof[i] = clientKey[i] ^ sig[i]
	}
	ans, err = m.cmd(bdoc{{"saslContinue", int32(1)}, {"conversationId", int32(num(ans["conversationId"]))},
		{"payload", []byte(final + ",p=" + base64.StdEncoding.EncodeToString(proof))}, {"$db", "admin"}})
	if err != nil {
		return err
	}
	want := "v=" + base64.StdEncoding.EncodeToString(mac(mac(salted, "Server Key"), auth))
	if p, _ := ans["payload"].([]byte); string(p) != want {
		return errors.New("the server's signature is wrong")
	}
	if done, _ := ans["done"].(bool); !done {
		return errors.New("the login did not end")
	}
	return nil
}

var (
	mongoOnce    sync.Once
	mongoImg     string
	mongoArchive string
	mongoErr     error
)

// mongoImage loads the pinned MongoDB image into the app service's store
// (again whenever the service removed it) and returns its ID.
func mongoImage(t *testing.T) string {
	t.Helper()
	mongoOnce.Do(func() {
		ref, _ := dbengine.MongoDB.Image("8.0")
		mongoArchive = os.Getenv("OWNPANEL_APPTEST_MONGODB")
		if mongoArchive == "" {
			dir, err := os.MkdirTemp("/var/tmp", "apptest-mongo-")
			if err != nil {
				mongoErr = err
				return
			}
			mongoArchive = filepath.Join(dir, "mongo.tar")
			for _, args := range [][]string{{"pull", "-q", ref}, {"save", "-q", "--format", "docker-archive", "-o", mongoArchive, ref}} {
				if out, err := exec.Command("podman", args...).CombinedOutput(); err != nil {
					mongoErr = fmt.Errorf("podman %s: %v\n%s", args[0], err, out)
					return
				}
			}
		}
		out, err := exec.Command("podman", "image", "inspect", "--format", "{{.Id}}", ref).Output()
		if err != nil {
			mongoErr = fmt.Errorf("the ID of %s: %v", ref, err)
			return
		}
		mongoImg = "sha256:" + strings.TrimPrefix(strings.TrimSpace(string(out)), "sha256:")
	})
	if mongoErr != nil {
		t.Fatal(mongoErr)
	}
	imgs, err := socketClient().Images(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !slices.ContainsFunc(imgs, func(i apps.Image) bool { return i.ID == mongoImg }) {
		file := filepath.Join(appsHome, "apptest-mongo.tar")
		if out, err := exec.Command("cp", "--", mongoArchive, file).CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		defer os.Remove(file)
		uid, gid, _ := lookupIDs(appsUser)
		os.Chown(file, uid, gid)
		cmd := exec.Command("runuser", "-u", appsUser, "--", "env", "HOME="+appsHome, "/usr/local/bin/ownpaneld", "app-service", "-load-image", file)
		cmd.Dir = "/"
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("loading mongo: %v\n%s", err, out)
		}
	}
	return mongoImg
}

// startMongo runs a MongoDB version (exposed on pub, when set) and waits
// until it is ready.
func startMongo(t *testing.T, c *apps.Client, app string, pub *apps.Public) *version {
	t.Helper()
	img := mongoImage(t)
	v := &version{c: c, app: app, ver: "t" + strconv.FormatUint(nextID.Add(1), 10)}
	in, err := c.Run(context.Background(), app, v.ver, apps.Spec{
		Image: img, Port: dbengine.MongoDB.Port, Engine: "mongodb",
		Secrets: map[string]string{"MONGO_INITDB_ROOT_PASSWORD": dbPassword},
		Limits:  apps.Limits{MemoryBytes: 768 << 20},
		Public:  pub,
	})
	if err != nil {
		t.Fatalf("run mongodb: %v", err)
	}
	v.in = in
	t.Cleanup(func() {
		c.Remove(context.Background(), app, v.ver)
		c.RemoveData(context.Background(), app)
	})
	waitFor(t, "mongodb to be ready", 4*time.Minute, func() bool {
		in := v.get(t)
		if in.State != apps.StateRunning && in.State != apps.StateStarting {
			t.Fatalf("mongodb does not run: %+v\n%s", in, v.log(t))
		}
		return in.Health == apps.HealthHealthy
	})
	v.in = v.get(t)
	return v
}

func mongo(t *testing.T, v *version, socket, password, op string) string {
	t.Helper()
	q := url.Values{"socket": {socket}, "password": {password}, "op": {op}}
	return get(t, v, "/mongo?"+q.Encode())
}

func TestMongoDBOverSocket(t *testing.T) {
	c := client(t)
	db := startMongo(t, c, "iso-mongo", nil)
	sock := apps.SocketsPath + "/iso-mongo"
	linked := startUsing(t, c, "iso-mongo-app", "iso-mongo")
	other := startUsing(t, c, "iso-mongo-other")

	if got := mongo(t, linked, sock, dbPassword, "ping"); got != "OK 0" {
		t.Fatalf("the linked app over the socket: %s\n%s", got, db.log(t))
	}
	if got := mongo(t, linked, sock, "wrong-password", "ping"); !strings.Contains(got, "Authentication failed") {
		t.Errorf("a wrong password: %s", got)
	}
	if got := get(t, linked, "/pg/write?socket="+url.QueryEscape(sock)); !strings.Contains(got, "read-only file system") {
		t.Errorf("writing into the socket folder: %s", got)
	}
	for _, s := range []string{sock, dbengine.MongoDB.Socket} {
		if got := mongo(t, other, s, dbPassword, "ping"); !strings.Contains(got, "no such file") {
			t.Errorf("an app that is not linked, at %s: %s", s, got)
		}
	}
	var st syscall.Stat_t
	dir := filepath.Join(socketsRoot, "iso-mongo")
	if err := syscall.Stat(dir, &st); err != nil {
		t.Fatal(err)
	}
	appsUID, _, _ := lookupUID(t, appsUser)
	if int(st.Uid) == appsUID || st.Mode&0o002 != 0 {
		t.Errorf("socket folder: uid %d mode %o", st.Uid, st.Mode&0o7777)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != dbengine.MongoDB.SocketName {
		t.Errorf("the socket folder holds %v", entries)
	}
	for _, who := range []string{"ownpanel", "caddy", "nobody"} {
		if uid, gid, ok := lookupUID(t, who); ok {
			if out := as(t, uid, gid, "read", filepath.Join(dataRoot, "iso-mongo", "files", "mongodb", "WiredTiger")); strings.Contains(out, "READABLE "+filepath.Join(dataRoot, "iso-mongo")) {
				t.Errorf("%s reads the database's files: %s", who, out)
			}
		}
	}
	// The cache follows the memory limit (768 MB: MongoDB's smallest).
	if !strings.Contains(db.log(t), "cache_size=256M,") {
		t.Error("the cache size is not the one for the memory limit")
	}
}

func TestMongoDBDumpRestore(t *testing.T) {
	c := client(t)
	startMongo(t, c, "iso-mongo-dump", nil)
	sock := apps.SocketsPath + "/iso-mongo-dump"
	app := startUsing(t, c, "iso-mongo-dump-app", "iso-mongo-dump")
	if got := mongo(t, app, sock, dbPassword, "insert"); got != "OK 1" {
		t.Fatal(got)
	}
	ctx := context.Background()
	rc, err := c.Dump(ctx, "iso-mongo-dump")
	if err != nil {
		t.Fatal(err)
	}
	dump, err := io.ReadAll(rc)
	rc.Close()
	if err != nil || !bytes.Contains(dump, []byte("kept")) {
		t.Fatalf("dump (%d bytes): %v", len(dump), err)
	}
	if got := mongo(t, app, sock, dbPassword, "drop"); strings.HasPrefix(got, "ERROR") {
		t.Fatal(got)
	}
	if got := mongo(t, app, sock, dbPassword, "count"); got != "OK 0" {
		t.Fatalf("after the drop: %s", got)
	}
	// Twice: --drop replaces what is there instead of failing on it.
	for range 2 {
		if err := c.Restore(ctx, "iso-mongo-dump", bytes.NewReader(dump)); err != nil {
			t.Fatal(err)
		}
	}
	if got := mongo(t, app, sock, dbPassword, "count"); got != "OK 1" {
		t.Errorf("after the restore: %s", got)
	}
	if err := c.Restore(ctx, "iso-mongo-dump", strings.NewReader("not a dump")); err == nil {
		t.Error("a broken dump was restored")
	}
	out, _ := exec.Command("journalctl", "-u", "ownpanel-apps", "-u", "ownpanel-apps-runtime", "--since", "-10min", "--no-pager").Output()
	if bytes.Contains(out, []byte(dbPassword)) {
		t.Error("the journal holds the password")
	}
}

func TestMongoDBAdoptedAfterRestart(t *testing.T) {
	c := client(t)
	db := startMongo(t, c, "iso-mongo-adopt", nil)
	sock := apps.SocketsPath + "/iso-mongo-adopt"
	app := startUsing(t, c, "iso-mongo-adopt-app", "iso-mongo-adopt")
	if got := mongo(t, app, sock, dbPassword, "ping"); got != "OK 0" {
		t.Fatal(got)
	}
	run(t, "systemctl", "restart", "ownpanel-apps")
	c = client(t)
	for _, v := range []*version{db, app} {
		in := v.get(t)
		if in.State != apps.StateRunning || in.StartedAt != v.in.StartedAt || in.Restarts != 0 {
			t.Errorf("%s after the restart: %+v (started %s before)", v.app, in, v.in.StartedAt)
		}
	}
	if journal := run(t, "journalctl", "-u", "ownpanel-apps", "--since", "-1min", "--no-pager"); strings.Contains(journal, "is not what it should be") {
		t.Errorf("a container was not adopted:\n%s", journal)
	}
	if got := mongo(t, app, sock, dbPassword, "ping"); got != "OK 0" {
		t.Errorf("after the restart: %s", got)
	}
}

func TestMongoDBPublicPort(t *testing.T) {
	c := client(t)
	first, _ := publicRange(t)
	ip := serverIPv4(t)
	port := first + 3
	addr := netip.AddrPortFrom(ip, uint16(port)).String()
	pool, cert, key := testCA(t, ip)
	pub := &apps.Public{Port: port, Cert: cert, Key: key, Allow: []netip.Prefix{netip.PrefixFrom(ip, 32)}}
	db := startMongo(t, c, "iso-mongo-pub", pub)
	conf := &tls.Config{RootCAs: pool, ServerName: ip.String(), MinVersion: tls.VersionTLS12}

	var err error
	waitFor(t, "the public port to answer", time.Minute, func() bool {
		_, err = mongoOp("tcp", addr, conf, dbPassword, "ping")
		return err == nil
	})
	if _, err := mongoOp("tcp", addr, conf, "wrong-password", "ping"); err == nil || !strings.Contains(err.Error(), "Authentication failed") {
		t.Errorf("a wrong password: %v", err)
	}
	// Without TLS the server ends the connection.
	if _, err := mongoOp("tcp", addr, nil, dbPassword, "ping"); err == nil {
		t.Error("a connection without TLS was accepted")
	}
	old := conf.Clone()
	old.MinVersion, old.MaxVersion = tls.VersionTLS10, tls.VersionTLS11
	if _, err := mongoOp("tcp", addr, old, dbPassword, "ping"); err == nil {
		t.Error("TLS 1.1 was accepted")
	}
	// A linked app keeps the socket, with TLS (MongoDB asks for it there
	// too while exposed).
	app := startUsing(t, c, "iso-mongo-pub-app", "iso-mongo-pub")
	sock := apps.SocketsPath + "/iso-mongo-pub"
	if got := get(t, app, "/mongo?"+url.Values{"socket": {sock}, "password": {dbPassword}, "op": {"ping"}, "tls": {"1"}}.Encode()); got != "OK 0" {
		t.Errorf("the linked app over the socket with TLS: %s", got)
	}
	// The key and certificate in one file of the database's user.
	dir := filepath.Join(tlsRoot, "iso-mongo-pub")
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 || entries[0].Name() != "server.pem" {
		t.Errorf("the TLS folder holds %v", entries)
	}
	var fst syscall.Stat_t
	if err := syscall.Stat(filepath.Join(dir, "server.pem"), &fst); err != nil {
		t.Fatal(err)
	}
	appsUID, _, _ := lookupUID(t, appsUser)
	if int(fst.Uid) == appsUID || fst.Mode&0o077 != 0 {
		t.Errorf("server.pem: uid %d mode %o", fst.Uid, fst.Mode&0o7777)
	}
	// Dump and readiness work over the socket with TLS.
	rc, err := c.Dump(context.Background(), "iso-mongo-pub")
	if err != nil {
		t.Fatal(err)
	}
	n, _ := io.Copy(io.Discard, rc)
	rc.Close()
	if n == 0 {
		t.Error("an empty dump")
	}
	// A restart of the app service adopts the exposed database.
	run(t, "systemctl", "restart", "ownpanel-apps")
	c = client(t)
	if in := db.get(t); in.State != apps.StateRunning || in.StartedAt != db.in.StartedAt {
		t.Errorf("after the restart: %+v (started %s before)", in, db.in.StartedAt)
	}
}
