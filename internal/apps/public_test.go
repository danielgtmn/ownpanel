package apps

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"math/big"
	"net/netip"
	"strings"
	"testing"
	"time"
)

// testPair is a self-signed certificate and its key in PEM.
func testPair(t *testing.T) (cert, key string) {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "db"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		DNSNames: []string{"db.example.org"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	kd, err := x509.MarshalPKCS8PrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		string(pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: kd}))
}

func TestPublicValidate(t *testing.T) {
	cert, key := testPair(t)
	_, otherKey := testPair(t)
	db := func(p *Public) Spec {
		return Spec{Image: img, Port: 5432, Engine: "postgres", Secrets: map[string]string{"POSTGRES_PASSWORD": "secret-pw"}, Public: p}
	}
	good := &Public{Port: 15432, Allow: []netip.Prefix{netip.MustParsePrefix("203.0.113.0/24"), netip.MustParsePrefix("2001:db8::/32")}, Cert: cert, Key: key}
	if err := db(good).Validate(); err != nil {
		t.Fatal(err)
	}
	if err := db(&Public{Port: 15432, Cert: cert, Key: key}).Validate(); err != nil {
		t.Errorf("no allowed networks (everyone): %v", err)
	}
	keyBody := strings.Split(key, "\n")[1]
	for name, s := range map[string]Spec{
		"not a database":    {Image: img, Port: 80, Public: good},
		"low port":          db(&Public{Port: 80, Cert: cert, Key: key}),
		"no cert":           db(&Public{Port: 15432, Key: key}),
		"no key":            db(&Public{Port: 15432, Cert: cert}),
		"key of another":    db(&Public{Port: 15432, Cert: cert, Key: otherKey}),
		"key as cert":       db(&Public{Port: 15432, Cert: key, Key: key}),
		"unmasked network":  db(&Public{Port: 15432, Cert: cert, Key: key, Allow: []netip.Prefix{netip.MustParsePrefix("203.0.113.7/24")}}),
		"mapped network":    db(&Public{Port: 15432, Cert: cert, Key: key, Allow: []netip.Prefix{netip.MustParsePrefix("::ffff:203.0.113.0/120")}}),
		"zero network":      db(&Public{Port: 15432, Cert: cert, Key: key, Allow: []netip.Prefix{{}}}),
		"network twice":     db(&Public{Port: 15432, Cert: cert, Key: key, Allow: []netip.Prefix{netip.MustParsePrefix("10.0.0.0/8"), netip.MustParsePrefix("10.0.0.0/8")}}),
		"too many networks": db(&Public{Port: 15432, Cert: cert, Key: key, Allow: make([]netip.Prefix, MaxPublicAllow+1)}),
		"huge key":          db(&Public{Port: 15432, Cert: cert, Key: strings.Repeat("A", MaxPEMBytes+1)}),
	} {
		err := s.Validate()
		if err == nil {
			t.Errorf("%s: accepted", name)
			continue
		}
		if strings.Contains(err.Error(), keyBody) || strings.Contains(err.Error(), "PRIVATE") {
			t.Errorf("%s: the error quotes the key: %v", name, err)
		}
	}
	s := db(good)
	if str := fmt.Sprintf("%v %+v %#v %s %v %#v", s, s, s, s, *s.Public, *s.Public); strings.Contains(str, keyBody) || strings.Contains(str, "PRIVATE") {
		t.Errorf("a printed spec shows the key: %s", str)
	}
}
